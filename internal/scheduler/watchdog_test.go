package scheduler

// v0.3.9: сторож (watchdog) — тесты на каждое сочетание из таблицы
// допустимых (разрешённые не чинят) и на несовместимые (восстановление
// после stuck_sec).

import (
	"encoding/json"
	"testing"
	"time"

	"runpilot/internal/model"
	"runpilot/internal/store"
)

// stuckDur — watchdog.stuck_sec из конфига теста (120 с по умолчанию).
func (h *harn) stuckDur() time.Duration {
	return time.Duration(h.cfg.Watchdog.StuckSec) * time.Second
}

// setStuck — установить состояние с StateChangedAt в прошлом (stuck).
func (h *harn) setStuck(sid string, st model.SessionState) {
	h.t.Helper()
	past := h.clk.Now().Add(-h.stuckDur() - time.Second)
	if err := h.st.SetSessionState(sid, st, "", past); err != nil {
		h.t.Fatalf("setStuck %s → %s: %v", sid, st, err)
	}
}

// TestWatchdogAllowedNoRepair — допустимые сочетания не чинятся.
func TestWatchdogAllowedNoRepair(t *testing.T) {
	cases := []struct {
		name   string
		state  model.SessionState
		lease  model.LeaseState // "" = нет аренды
		queue  bool
	}{
		{"IDLE нет аренды нет очереди", model.SessionIdle, "", false},
		{"QUEUED нет аренды очередь", model.SessionQueued, "", true},
		{"DISPATCHING PENDING нет очереди", model.SessionDispatching, model.LeasePending, false},
		{"RUNNING ACTIVE нет очереди", model.SessionRunning, model.LeaseActive, false},
		{"DETACHED нет аренды очередь", model.SessionDetached, "", true},
		{"HOLD нет аренды нет очереди", model.SessionHold, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarn(t, []ServerView{srv("s", 10, 1)})
			sid := "w1"
			h.addSession(sid, "W1", "host", tc.state, model.ClassNormal, model.NoConstraint)
			// Сделай состояние «застрявшим» (StateChangedAt в прошлом).
			h.setStuck(sid, tc.state)
			// Аренда.
			if tc.lease != "" {
				if _, err := h.st.LeaseCreate(model.Lease{
					SID: sid, Server: "s", Slot: 1,
					State: tc.lease, Origin: model.LeaseOriginDispatch,
					GrantedAt: h.clk.Now(),
				}); err != nil {
					t.Fatal(err)
				}
			}
			// Очередь.
			if tc.queue {
				if err := h.st.QueueUpsert(model.QueueEntry{
					SID: sid, Class: model.ClassRealtime,
					EnqueuedAt: h.clk.Now(),
					Mode:       model.QueueModeResume,
				}); err != nil {
					t.Fatal(err)
				}
			}
			// Тик (сторож запустится — watchdogNext = zero).
			h.tick()
			// Состояние не должно измениться.
			if st := h.sessionState(sid); st != tc.state {
				t.Fatalf("после тика: state=%s, хочу %s (не должно меняться)", st, tc.state)
			}
			// WATCHDOG_REPAIR события нет.
			events, _ := h.st.EventList(0, 50)
			for _, ev := range events {
				if ev.Kind == model.KindWatchdogRepair {
					t.Fatalf("допустимое сочетание: WATCHDOG_REPAIR записан")
				}
			}
		})
	}
}

// TestWatchdogRunningNoLease — RUNNING без аренды (нарушение инварианта) →
// восстановление: сессия → QUEUED (запись очереди). WATCHDOG_REPAIR пишется
// асинхронно (QueueWrite) — здесь проверяем синхронные эффекты (state, queue).
func TestWatchdogRunningNoLease(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	sid := "w2"
	h.addSession(sid, "W2", "host", model.SessionRunning, model.ClassNormal, model.NoConstraint)
	h.setStuck(sid, model.SessionRunning)
	// Аренды нет — нарушение инварианта.
	if _, ok := h.leaseOf(sid); ok {
		t.Fatal("предпосылка: аренда есть")
	}

	h.tick()

	// Сессия → QUEUED (запись очереди создана).
	if st := h.sessionState(sid); st != model.SessionQueued {
		t.Fatalf("после восстановления: state=%s, хочу QUEUED", st)
	}
	if _, ok := h.queueEntry(sid); !ok {
		t.Fatal("после восстановления: нет записи очереди")
	}
	// Аренда не появилась (не было).
	if _, ok := h.leaseOf(sid); ok {
		t.Fatal("аренда появилась после восстановления")
	}
}

// TestWatchdogDispatchingNoLease — DISPATCHING без аренды → QUEUED.
func TestWatchdogDispatchingNoLease(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	sid := "w3"
	h.addSession(sid, "W3", "host", model.SessionDispatching, model.ClassNormal, model.NoConstraint)
	h.setStuck(sid, model.SessionDispatching)

	h.tick()

	if st := h.sessionState(sid); st != model.SessionQueued {
		t.Fatalf("после восстановления: state=%s, хочу QUEUED", st)
	}
	if _, ok := h.queueEntry(sid); !ok {
		t.Fatal("нет записи очереди")
	}
}

// TestWatchdogQueuedNoEntry — QUEUED без записи очереди (застряла) →
// восстановление: запись очереди создана.
func TestWatchdogQueuedNoEntry(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	sid := "w4"
	h.addSession(sid, "W4", "host", model.SessionQueued, model.ClassNormal, model.NoConstraint)
	h.setStuck(sid, model.SessionQueued)
	// Записи очереди нет.
	if _, ok := h.queueEntry(sid); ok {
		t.Fatal("предпосылка: запись очереди есть")
	}

	h.tick()

	// Состояние остаётся QUEUED, но запись очереди создана.
	if st := h.sessionState(sid); st != model.SessionQueued {
		t.Fatalf("state=%s, хочу QUEUED", st)
	}
	if _, ok := h.queueEntry(sid); !ok {
		t.Fatal("после восстановления: нет записи очереди")
	}
}

// TestWatchdogDetachedNoEntry — DETACHED без записи очереди → QUEUED + запись.
func TestWatchdogDetachedNoEntry(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	sid := "w5"
	h.addSession(sid, "W5", "host", model.SessionDetached, model.ClassNormal, model.NoConstraint)
	h.setStuck(sid, model.SessionDetached)

	h.tick()

	// DETACHED без очереди → QUEUED (запись создана).
	if st := h.sessionState(sid); st != model.SessionQueued {
		t.Fatalf("state=%s, хочу QUEUED", st)
	}
	if _, ok := h.queueEntry(sid); !ok {
		t.Fatal("нет записи очереди")
	}
}

// TestWatchdogIdleWithActiveLease — IDLE с ACTIVE арендой (несовместимо) →
// аренда снята, сессия остаётся IDLE.
func TestWatchdogIdleWithActiveLease(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	sid := "w6"
	h.addSession(sid, "W6", "host", model.SessionIdle, model.ClassNormal, model.NoConstraint)
	h.setStuck(sid, model.SessionIdle)
	if _, err := h.st.LeaseCreate(model.Lease{
		SID: sid, Server: "s", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginImplicit,
		GrantedAt: h.clk.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	h.tick()

	// Аренда снята.
	if _, ok := h.leaseOf(sid); ok {
		t.Fatal("аренда не снята")
	}
	// Сессия остаётся IDLE (очереди нет, held нет).
	if st := h.sessionState(sid); st != model.SessionIdle {
		t.Fatalf("state=%s, хочу IDLE", st)
	}
}

// TestWatchdogHoldWithActiveLease — HOLD с ACTIVE арендой → аренда снята,
// сессия → IDLE (очереди нет).
func TestWatchdogHoldWithActiveLease(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	sid := "w7"
	h.addSession(sid, "W7", "host", model.SessionHold, model.ClassNormal, model.NoConstraint)
	h.setStuck(sid, model.SessionHold)
	if _, err := h.st.LeaseCreate(model.Lease{
		SID: sid, Server: "s", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginDispatch,
		GrantedAt: h.clk.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	h.tick()

	// Аренда снята.
	if _, ok := h.leaseOf(sid); ok {
		t.Fatal("аренда не снята")
	}
	// HOLD + нет очереди + нет held → IDLE.
	if st := h.sessionState(sid); st != model.SessionIdle {
		t.Fatalf("state=%s, хочу IDLE", st)
	}
}

// TestWatchdogHoldHeldNoRepair — HOLD с удержанным запросом при
// недоступном сервере (слота нет — выдача невозможна) — допустимое
// сочетание (владелец 2026-12-16, вариант 1): сторож НЕ чинит, запись
// очереди и held-пометка сохраняются — сессия ждёт слот в очереди.
func TestWatchdogHoldHeldNoRepair(t *testing.T) {
	downSrv := srv("s", 10, 1)
	downSrv.State = model.ServerDown
	h := newHarn(t, []ServerView{downSrv})
	sid := "wh1"
	h.addSession(sid, "WH1", "host", model.SessionHold, model.ClassNormal, model.NoConstraint)
	_ = h.st.SetSessionState(sid, model.SessionHold, model.HoldPaneUnknown,
		h.clk.Now().Add(-h.stuckDur()-time.Second))
	enq := h.clk.Now().Add(-h.stuckDur() - time.Second)
	if err := h.st.QueueUpsert(model.QueueEntry{
		SID: sid, Class: model.ClassNormal,
		EnqueuedAt: enq, NotBefore: enq,
		Mode:        model.QueueModeSubmit,
		HeldRequest: true, HeldSince: enq,
	}); err != nil {
		t.Fatal(err)
	}

	h.tick()

	// Сочетание допустимо: ни ремонта, ни снятия записи.
	if st := h.sessionState(sid); st != model.SessionHold {
		t.Fatalf("state=%s, хочу HOLD (held-запись не чинится)", st)
	}
	e, ok := h.queueEntry(sid)
	if !ok {
		t.Fatal("запись очереди снята сторожем")
	}
	if !e.HeldRequest {
		t.Fatal("held_request снят сторожем")
	}
}

// TestWatchdogHoldHeldGrant — HOLD с удержанным запросом и свободным
// UP-сервером → выдача: неявная аренда, сессия RUNNING (EvResumeRequest —
// выход из HOLD), запись очереди снята, heldClosed не вызван.
func TestWatchdogHoldHeldGrant(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	sid := "wh2"
	h.addSession(sid, "WH2", "host", model.SessionHold, model.ClassNormal, model.NoConstraint)
	_ = h.st.SetSessionState(sid, model.SessionHold, model.HoldPaneUnknown,
		h.clk.Now().Add(-time.Minute))
	enq := h.clk.Now().Add(-time.Minute)
	if err := h.st.QueueUpsert(model.QueueEntry{
		SID: sid, Class: model.ClassNormal,
		EnqueuedAt: enq, NotBefore: enq,
		Mode:        model.QueueModeSubmit,
		HeldRequest: true, HeldSince: enq,
	}); err != nil {
		t.Fatal(err)
	}

	h.tick()

	if st := h.sessionState(sid); st != model.SessionRunning {
		t.Fatalf("после выдачи: state=%s, хочу RUNNING", st)
	}
	l, ok := h.leaseOf(sid)
	if !ok {
		t.Fatal("аренда не выдана удержанному запросу HOLD-сессии")
	}
	if l.State != model.LeaseActive {
		t.Fatalf("аренда state=%s, хочу ACTIVE", l.State)
	}
	if _, ok := h.queueEntry(sid); ok {
		t.Fatal("запись очереди не снята после выдачи")
	}
	if h.heldClosed[sid] != 0 {
		t.Fatalf("HeldClose вызван при свободном сервере (хотел 0, было %d)", h.heldClosed[sid])
	}
}

// TestWatchdogHoldWithLeaseAndQueue — HOLD с ACTIVE арендой и записью
// очереди (несовместимое сочетание) → аренда снята, сессия → QUEUED:
// запись сохраняется, позиция не теряется (владелец 2026-12-16,
// вариант 2 — раньше ремонт уходил в IDLE со снятием записи).
func TestWatchdogHoldWithLeaseAndQueue(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	sid := "wh3"
	h.addSession(sid, "WH3", "host", model.SessionHold, model.ClassNormal, model.NoConstraint)
	h.setStuck(sid, model.SessionHold)
	if _, err := h.st.LeaseCreate(model.Lease{
		SID: sid, Server: "s", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginDispatch,
		GrantedAt: h.clk.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	enq := h.clk.Now().Add(-time.Second)
	if err := h.st.QueueUpsert(model.QueueEntry{
		SID: sid, Class: model.ClassRealtime,
		EnqueuedAt: enq, NotBefore: enq,
		Mode: model.QueueModeResume,
	}); err != nil {
		t.Fatal(err)
	}

	h.tick()

	// Аренда снята.
	if _, ok := h.leaseOf(sid); ok {
		t.Fatal("аренда не снята")
	}
	// Сессия → QUEUED, запись очереди на месте (вариант 2).
	if st := h.sessionState(sid); st != model.SessionQueued {
		t.Fatalf("state=%s, хочу QUEUED", st)
	}
	if _, ok := h.queueEntry(sid); !ok {
		t.Fatal("запись очереди потеряна при восстановлении")
	}
}

// TestWatchdogNotStuckYet — несовместимое сочетание, но не дольше stuck_sec
// → ещё не чинят (транзитное).
func TestWatchdogNotStuckYet(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	sid := "w8"
	h.addSession(sid, "W8", "host", model.SessionRunning, model.ClassNormal, model.NoConstraint)
	// StateChangedAt = now (не застряло).
	_ = h.st.SetSessionState(sid, model.SessionRunning, "", h.clk.Now())

	h.tick()

	// Не должно меняться (ещё не прошло stuck_sec).
	if st := h.sessionState(sid); st != model.SessionRunning {
		t.Fatalf("state=%s, хочу RUNNING (ещё не stuck)", st)
	}
}

// TestWatchdogHeldWithFreeServer — удержанный запрос ждёт > stuck_sec при
// наличии свободного UP-сервера → запрос выдан (tickGrant) или held-пометка
// снята (watchdogHeldRequests). В любом случае застревание разрешено.
func TestWatchdogHeldWithFreeServer(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	sid := "w9"
	h.addSession(sid, "W9", "host", model.SessionQueued, model.ClassNormal, model.NoConstraint)
	h.setStuck(sid, model.SessionQueued)
	// Удержанный запрос в очереди.
	enq := h.clk.Now().Add(-h.stuckDur() - time.Second)
	if err := h.st.QueueUpsert(model.QueueEntry{
		SID: sid, Class: model.ClassNormal,
		EnqueuedAt: enq, NotBefore: enq,
		Mode:        model.QueueModeSubmit,
		HeldRequest: true, HeldSince: enq,
	}); err != nil {
		t.Fatal(err)
	}

	h.tick()

	// v0.3.9 (п.2.2): при свободном сервере запрос выдан (аренда, RUNNING).
	// Закрытия (503) нет — HeldClose не вызван.
	if h.heldClosed[sid] != 0 {
		t.Fatalf("HeldClose вызван при свободном сервере (хотел 0, было %d)", h.heldClosed[sid])
	}
	if st := h.sessionState(sid); st != model.SessionRunning {
		t.Fatalf("после выдачи: state=%s, хочу RUNNING", st)
	}
	if _, ok := h.leaseOf(sid); !ok {
		t.Fatal("аренда не выдана удержанному запросу")
	}
}

// TestWatchdogHeldNoFreeServer — удержанный запрос ждёт > stuck_sec, но
// свободных серверов нет → не чинят.
func TestWatchdogHeldNoFreeServer(t *testing.T) {
	// Сервер DOWN — свободных слотов нет.
	downSrv := srv("s", 10, 1)
	downSrv.State = model.ServerDown
	h := newHarn(t, []ServerView{downSrv})
	sid := "w10"
	h.addSession(sid, "W10", "host", model.SessionQueued, model.ClassNormal, model.NoConstraint)
	h.setStuck(sid, model.SessionQueued)
	enq := h.clk.Now().Add(-h.stuckDur() - time.Second)
	if err := h.st.QueueUpsert(model.QueueEntry{
		SID: sid, Class: model.ClassNormal,
		EnqueuedAt: enq, NotBefore: enq,
		Mode:        model.QueueModeSubmit,
		HeldRequest: true, HeldSince: enq,
	}); err != nil {
		t.Fatal(err)
	}

	h.tick()

	// Held-пометка НЕ снята (нет свободных серверов).
	e, ok := h.queueEntry(sid)
	if !ok {
		t.Fatal("запись очереди пропала")
	}
	if !e.HeldRequest {
		t.Fatal("held_request снят без свободного сервера")
	}
}

// TestWatchdogHeldNoFreeNoClose — v0.3.9 (п.2.2): удержанный запрос ждёт
// > stuck_sec, но свободного UP-допущенного сервера НЕТ → запрос НЕ
// закрывается (кодер продолжает ждать; ответит gateway hold_max_sec).
// Held-пометка остаётся, HeldClose не вызывается.
func TestWatchdogHeldNoFreeNoClose(t *testing.T) {
	downSrv := srv("s", 10, 1)
	downSrv.State = model.ServerDown
	h := newHarn(t, []ServerView{downSrv})
	sid := "wc1"
	h.addSession(sid, "WC1", "host", model.SessionQueued, model.ClassNormal, model.NoConstraint)
	h.setStuck(sid, model.SessionQueued)
	enq := h.clk.Now().Add(-h.stuckDur() - time.Second)
	if err := h.st.QueueUpsert(model.QueueEntry{
		SID: sid, Class: model.ClassNormal,
		EnqueuedAt: enq, NotBefore: enq,
		Mode:        model.QueueModeSubmit,
		HeldRequest: true, HeldSince: enq,
	}); err != nil {
		t.Fatal(err)
	}

	h.tick()

	// Запрос не закрыт: held-пометка на месте, HeldClose не вызван.
	if h.heldClosed[sid] != 0 {
		t.Fatalf("HeldClose вызван без свободного сервера (хотел 0, было %d)", h.heldClosed[sid])
	}
	e, ok := h.queueEntry(sid)
	if !ok {
		t.Fatal("запись очереди пропала")
	}
	if !e.HeldRequest {
		t.Fatal("held_request снят без свободного сервера")
	}
}

// TestWatchdogCadence — сторож не спамит: после первого ремонта в том же
// 15-с интервале не повторяется (watchdogNext продвинут).
func TestWatchdogCadence(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	sid := "w11"
	h.addSession(sid, "W11", "host", model.SessionRunning, model.ClassNormal, model.NoConstraint)
	h.setStuck(sid, model.SessionRunning)

	// Первый тик: сторож сработал (watchdogNext = zero → сразу).
	h.tick()
	if st := h.sessionState(sid); st != model.SessionQueued {
		t.Fatalf("после ремонта: state=%s, хочу QUEUED", st)
	}
	// Сбросим состояние обратно (симулируем новый сбой) и тикаем ещё раз
	// в том же 15-с интервале: сторож не должен сработать повторно.
	_ = h.st.SetSessionState(sid, model.SessionRunning, "", h.clk.Now())
	h.tick()
	// watchdogNext ещё не наступил (15с не прошло) → не чинят.
	if st := h.sessionState(sid); st != model.SessionRunning {
		t.Fatalf("повторный тик: state=%s, хочу RUNNING (watchdog ещё не тикает)", st)
	}
}

// --- v0.3.58: плановая запись API-псевдосессии (Kind=API, без панели) ---

// addAPISession — API-псевдосессия (Kind=API) без панели: создаётся
// напрямую, т.к. addSession Kind не выставляет (образец полей —
// store.EnsureAPISession).
func (h *harn) addAPISession(sid, name string, state model.SessionState) {
	h.t.Helper()
	rec := store.SessionRecord{
		SID: sid, Name: name, Kind: model.KindAPI,
		State: state, StateChangedAt: h.clk.Now(),
		Class: model.ClassNormal, CreatedAt: h.clk.Now(),
	}
	if err := h.st.CreateSession(rec); err != nil {
		h.t.Fatalf("create API session %s: %v", sid, err)
	}
}

// TestWatchdogAPIStuckPlanEntry — прод-сценарий api:openclaw (v0.3.58):
// API-псевдосессия (Kind=API, панели нет) застряла RUNNING без аренды →
// сторож чинит (QUEUED + RESUME-запись), затем плановая запись
// выдаётся БЕЗ диспетчеризации узлу (ветка JOB/API): аренда ACTIVE
// сразу, сессия RUNNING, запись очереди снята, событие LEASE_GRANT с
// пометкой api=true. Раньше запись застревала навсегда: eligible()
// требовал снимок панели («нет снимка панели»), а при выдаче runDispatch
// зацикливался errNoPane → release+requeue.
func TestWatchdogAPIStuckPlanEntry(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	sid := "api:oc"
	h.addAPISession(sid, "openclaw", model.SessionRunning)
	h.setStuck(sid, model.SessionRunning)
	// Снимка панели нет — API-псевдосессия не имеет tmux-панели.

	// Тик 1: сторож (после tickGrant) чинит → QUEUED + RESUME-запись.
	h.tick()
	if st := h.sessionState(sid); st != model.SessionQueued {
		t.Fatalf("после ремонта: state=%s, хочу QUEUED", st)
	}
	e, ok := h.queueEntry(sid)
	if !ok {
		t.Fatal("после ремонта: нет записи очереди")
	}
	if e.Mode != model.QueueModeResume || e.Class != model.ClassRealtime {
		t.Fatalf("запись: mode=%q class=%q, хочу resume/realtime", e.Mode, e.Class)
	}
	if _, ok := h.leaseOf(sid); ok {
		t.Fatal("аренда появилась при ремонте")
	}

	// Тик 2: выдача плановой записи API-сессии (свободный сервер есть).
	h.advance(time.Second)
	h.tick()
	if st := h.sessionState(sid); st != model.SessionRunning {
		t.Fatalf("после выдачи: state=%s, хочу RUNNING", st)
	}
	l, ok := h.leaseOf(sid)
	if !ok {
		t.Fatalf("аренда не выдана (reason=%q)", h.queueReason(sid))
	}
	if l.State != model.LeaseActive {
		t.Fatalf("аренда: state=%s, хочу ACTIVE", l.State)
	}
	if _, ok := h.queueEntry(sid); ok {
		t.Fatal("запись очереди не снята после выдачи")
	}
	// Событие выдачи с пометкой api=true (не job).
	evs, err := h.st.EventList(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, ev := range evs {
		if ev.SID != sid || ev.Kind != model.KindLeaseGrant {
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(ev.Payload, &p)
		if p["api"] == true {
			found = true
		}
	}
	if !found {
		t.Fatal("событие LEASE_GRANT с api=true не найдено")
	}
}

// TestAPIPlanEntryGranted — плановая запись API-псевдосессии (QUEUED +
// RESUME, панели нет) выдаётся при свободном сервере (v0.3.58): раньше —
// навсегда stale_snapshot.
func TestAPIPlanEntryGranted(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	sid := "api:cherry"
	h.addAPISession(sid, "Cherry-A", model.SessionQueued)
	h.enqueue(sid, model.ClassRealtime, model.NoConstraint, model.QueueModeResume)

	h.tick()

	if st := h.sessionState(sid); st != model.SessionRunning {
		t.Fatalf("state=%s, хочу RUNNING", st)
	}
	if l, ok := h.leaseOf(sid); !ok || l.State != model.LeaseActive {
		t.Fatalf("аренда: %+v, хочу ACTIVE", l)
	}
	if _, ok := h.queueEntry(sid); ok {
		t.Fatal("запись очереди не снята после выдачи")
	}
}

// TestPaneSessionNoSnapshotStillStale — регрессия v0.3.58: сессия с
// панелью (Kind не API/JOB) без снимка по-прежнему не выдаётся
// (stale_snapshot) — пропуск проверок панели действует только для
// JOB и API-псевдосессий.
func TestPaneSessionNoSnapshotStillStale(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("pn", "PN", "host", model.SessionQueued, model.ClassNormal, model.NoConstraint)
	h.enqueue("pn", model.ClassNormal, model.NoConstraint, model.QueueModeSubmit)

	h.tick()

	if _, ok := h.leaseOf("pn"); ok {
		t.Fatal("сессия без снимка панели получила слот")
	}
	if got := h.queueReason("pn"); got != model.ReasonStaleSnapshot {
		t.Fatalf("reason=%q, хочу stale_snapshot", got)
	}
}
