package scheduler

// v0.3.68 (ТЗ 1.3): возврат узла — первый успешный полный список панелей
// (NodeReturn) возвращает сессии HOLD(NODE_LOST) по таблице:
//
//	IDLE                  любая                    IDLE
//	QUEUED, DISPATCHING   любая                    QUEUED с прежними местом
//	                                                              и приоритетом
//	RUNNING/DETACHED;     кодер в простое          IDLE, ход закрыт как OK
//	  ход успел завершиться
//	RUNNING/DETACHED;     кодер в простое/ошибка   QUEUED в режиме resume
//	  ход не завершён
//	RUNNING/DETACHED      кодер занят              QUEUED; удержанный запрос
//	                                                  получает аренду
//	RUNNING/DETACHED      ждёт подтверждения       HOLD(APPROVAL_TIMEOUT)
//	любое                 кодера нет, терм. жив    HOLD(AGENT_EXITED)
//
// Плюс: resume_text — не более одного раза на один обрыв
// (node_lost_resume_sent: сброс новым обрывом и подтверждением старта).

import (
	"strings"
	"testing"
	"time"

	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/store"
)

// outageRunning — RUNNING-сессия узла node1 с активной арендой, открытым
// ходом и BUSY-панелью; обрыв узла → HOLD(NODE_LOST) (предпосылка строк
// 3–7 таблицы 1.3). NodeSeen имитирует реконнект: таймер обрыва сброшен,
// возврат узла — дело NodeReturn.
func outageRunning(t *testing.T, sid string) *harn {
	t.Helper()
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession(sid, sid, "node1", model.SessionRunning, model.ClassNormal, model.NoConstraint)
	if _, err := h.st.LeaseCreate(model.Lease{SID: sid, Server: "s", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginImplicit, GrantedAt: h.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.TurnStart(sid, h.clk.Now()); err != nil {
		t.Fatal(err)
	}
	h.setPane(sid, "node1", model.PaneBusy, 1, false)
	h.sch.NodeLost("node1")
	h.advance(120 * time.Second)
	h.tick()
	r := h.session(sid)
	if r.State != model.SessionHold || r.HoldReason != model.HoldNodeLost {
		t.Fatalf("предпосылка: state=%s hold=%q, хочу HOLD(NODE_LOST)", r.State, r.HoldReason)
	}
	h.sch.NodeSeen("node1")
	return h
}

// Строка 1: IDLE → любая панель → IDLE (состояние панели не важно).
func TestNodeReturnIdle(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "node1", model.SessionIdle, model.ClassNormal, model.NoConstraint)
	h.setPane("s1", "node1", model.PaneBusy, 1, false) // панель любая
	h.sch.NodeLost("node1")
	h.advance(120 * time.Second)
	h.tick()
	r := h.session("s1")
	if r.State != model.SessionHold || r.HoldReason != model.HoldNodeLost ||
		r.NodeLostPrevState != string(model.SessionIdle) {
		t.Fatalf("предпосылка: state=%s hold=%q prev=%q", r.State, r.HoldReason, r.NodeLostPrevState)
	}
	h.sch.NodeSeen("node1")
	h.sch.NodeReturn("node1")
	r = h.session("s1")
	if r.State != model.SessionIdle || r.HoldReason != "" || r.NodeLostPrevState != "" {
		t.Fatalf("строка 1: state=%s hold=%q prev=%q, хочу IDLE/''/''",
			r.State, r.HoldReason, r.NodeLostPrevState)
	}
}

// Строка 2: QUEUED → QUEUED с прежними местом и приоритетом — запись
// очереди не пересоздаётся (enqueued_at, класс, приоритет, режим прежние).
func TestNodeReturnQueuedKeepsRank(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "node1", model.SessionQueued, model.ClassHigh, model.NoConstraint)
	old := h.clk.Now().Add(-30 * time.Minute)
	if err := h.st.QueueUpsert(model.QueueEntry{SID: "s1", Class: model.ClassHigh,
		Priority: 7, EnqueuedAt: old, NotBefore: old,
		Constraint: model.NoConstraint, Mode: model.QueueModeSubmit}); err != nil {
		t.Fatal(err)
	}
	h.sch.NodeLost("node1")
	h.advance(120 * time.Second)
	h.tick()
	if r := h.session("s1"); r.NodeLostPrevState != string(model.SessionQueued) {
		t.Fatalf("предпосылка: prev=%q, хочу QUEUED", r.NodeLostPrevState)
	}
	h.sch.NodeSeen("node1")
	h.setPane("s1", "node1", model.PaneIdle, 1, false)
	h.sch.NodeReturn("node1")
	r := h.session("s1")
	if r.State != model.SessionQueued || r.HoldReason != "" || r.NodeLostPrevState != "" {
		t.Fatalf("строка 2: state=%s hold=%q prev=%q, хочу QUEUED/''/''",
			r.State, r.HoldReason, r.NodeLostPrevState)
	}
	e, ok := h.queueEntry("s1")
	if !ok {
		t.Fatal("строка 2: запись очереди потеряна")
	}
	if !e.EnqueuedAt.Equal(old) || e.Class != model.ClassHigh ||
		e.Priority != 7 || e.Mode != model.QueueModeSubmit {
		t.Fatalf("строка 2: запись пересоздана: enqueued_at=%s class=%s priority=%d mode=%s",
			e.EnqueuedAt, e.Class, e.Priority, e.Mode)
	}
}

// Строка 3: ход успел завершиться (последний запрос 2xx раньше момента
// возврата) → IDLE, ход закрыт как OK.
func TestNodeReturnTurnFinishedOK(t *testing.T) {
	h := outageRunning(t, "s1")
	// Запрос завершился во время обрыва: TEnd раньше момента возврата
	// (turnFinishedOK с cutoff = now возврата).
	if err := h.st.RequestRecord(model.Request{SID: "s1", Server: "s",
		Path: "/v1/chat/completions", Status: 200,
		TStart: h.clk.Now().Add(-10 * time.Second), TEnd: h.clk.Now().Add(-5 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	// RequestRecord — QueueWrite (асинхронно): без дренирования turnFinishedOK
	// внутри NodeReturn может не увидеть запрос (гонка под -count=50).
	h.flushWrites(t)
	h.setPane("s1", "node1", model.PaneIdle, 1, false)
	h.sch.NodeReturn("node1")
	r := h.session("s1")
	if r.State != model.SessionIdle || r.HoldReason != "" || r.NodeLostPrevState != "" {
		t.Fatalf("строка 3: state=%s hold=%q prev=%q, хочу IDLE/''/''",
			r.State, r.HoldReason, r.NodeLostPrevState)
	}
	if oc, ok := h.turnOutcome(t, "s1"); !ok || oc != model.TurnOK {
		t.Fatalf("строка 3: исход хода=%q (найдено=%v), хочу OK", oc, ok)
	}
	if n := h.turnRequests(t, "s1"); n != 1 {
		t.Fatalf("строка 3: requests хода=%d, хочу 1", n)
	}
}

// Строка 4: ход не завершён → QUEUED в режиме resume (после выдачи аренды
// кодер продолжает сам); запись очереди — класс и приоритет сессии.
func TestNodeReturnTurnNotFinished(t *testing.T) {
	h := outageRunning(t, "s1")
	h.setPane("s1", "node1", model.PaneIdle, 1, false)
	h.sch.NodeReturn("node1")
	r := h.session("s1")
	if r.State != model.SessionQueued || r.HoldReason != "" || r.NodeLostPrevState != "" {
		t.Fatalf("строка 4: state=%s hold=%q prev=%q, хочу QUEUED/''/''",
			r.State, r.HoldReason, r.NodeLostPrevState)
	}
	e, ok := h.queueEntry("s1")
	if !ok {
		t.Fatal("строка 4: записи очереди нет")
	}
	if e.Mode != model.QueueModeResume || e.Class != model.ClassNormal {
		t.Fatalf("строка 4: запись: mode=%s class=%s, хочу resume/normal", e.Mode, e.Class)
	}
}

// Строка 5: кодер занят → QUEUED; удержанный запрос получает неявную
// аренду (held-ветка grant), resume_text не отправляется (dispatch нет).
func TestNodeReturnBusyHeldRequest(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	// Сторож (stuck_sec по умолчанию 120 с) во время обрыва снял бы
	// предпосылку: tickNodeLost освобождает аренду, слот свободен —
	// сторож выдаёт held-запросу неявную аренду и сессия уходит из
	// HOLD(NODE_LOST) до возврата узла. Выдачу held-аренды проверяет
	// сам тик возврата (tickGrant, held-ветка grant) — сторож здесь
	// не при делах. stuck_sec — рабочий лист: правка через БД (reload
	// на каждом тике перечитывает настройки из БД).
	h.cfg.Watchdog.StuckSec = 3600
	snap, err := h.cfg.WorkingSnapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if _, err := h.st.SaveWorkingSettings(snap, "test", "test", h.clk.Now()); err != nil {
		t.Fatalf("save working: %v", err)
	}
	h.addSession("s1", "s1", "node1", model.SessionRunning, model.ClassNormal, model.NoConstraint)
	if _, err := h.st.LeaseCreate(model.Lease{SID: "s1", Server: "s", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginImplicit, GrantedAt: h.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.TurnStart("s1", h.clk.Now()); err != nil {
		t.Fatal(err)
	}
	h.setPane("s1", "node1", model.PaneBusy, 1, false)
	// Удержанный запрос (сторож удержал при занятом codere): прежний
	// enqueued_at и режим — при возврате не трогаются.
	old := h.clk.Now().Add(-time.Minute)
	if err := h.st.QueueUpsert(model.QueueEntry{SID: "s1", Class: model.ClassNormal,
		EnqueuedAt: old, NotBefore: old, Constraint: model.NoConstraint,
		Mode: model.QueueModeSubmit, HeldRequest: true, HeldSince: old}); err != nil {
		t.Fatal(err)
	}
	h.sch.NodeLost("node1")
	h.advance(120 * time.Second)
	h.tick()
	if r := h.session("s1"); r.State != model.SessionHold ||
		r.HoldReason != model.HoldNodeLost ||
		r.NodeLostPrevState != string(model.SessionRunning) {
		t.Fatalf("предпосылка: state=%s hold=%q prev=%q", r.State, r.HoldReason, r.NodeLostPrevState)
	}
	h.sch.NodeSeen("node1")
	h.sch.NodeReturn("node1") // панель BUSY (из предпосылки)
	r := h.session("s1")
	if r.State != model.SessionQueued || r.HoldReason != "" || r.NodeLostPrevState != "" {
		t.Fatalf("строка 5: state=%s hold=%q prev=%q, хочу QUEUED/''/''",
			r.State, r.HoldReason, r.NodeLostPrevState)
	}
	e, ok := h.queueEntry("s1")
	if !ok || !e.HeldRequest || e.Mode != model.QueueModeSubmit || !e.EnqueuedAt.Equal(old) {
		t.Fatalf("строка 5: удержанная запись изменена: %+v (ok=%v)", e, ok)
	}
	// Неявная аренда: held-ветка grant — без dispatch (resume_text не слан).
	h.advance(3 * time.Second)
	h.tick()
	if l, ok := h.leaseOf("s1"); !ok || l.State != model.LeaseActive ||
		l.Origin != model.LeaseOriginImplicit {
		t.Fatalf("строка 5: аренда=%+v (ok=%v), хочу ACTIVE/implicit", l, ok)
	}
	if _, ok := h.sch.dispatched["s1"]; ok {
		t.Fatal("строка 5: held-ветка не должна слать dispatch (resume_text)")
	}
	if st := h.sessionState("s1"); st != model.SessionRunning {
		t.Fatalf("строка 5: state=%s, хочу RUNNING", st)
	}
}

// Строка 6: панель ждёт подтверждения → HOLD(APPROVAL_TIMEOUT) + запись
// resume; далее по действующим правилам — кодер ушёл из PROMPT, неявная
// аренда.
func TestNodeReturnApprovalTimeout(t *testing.T) {
	h := outageRunning(t, "s1")
	h.setPane("s1", "node1", model.PanePrompt, 1, false)
	h.sch.NodeReturn("node1")
	r := h.session("s1")
	if r.State != model.SessionHold || r.HoldReason != model.HoldApprovalTimeout ||
		r.NodeLostPrevState != "" {
		t.Fatalf("строка 6: state=%s hold=%q prev=%q, хочу HOLD/APPROVAL_TIMEOUT/''",
			r.State, r.HoldReason, r.NodeLostPrevState)
	}
	e, ok := h.queueEntry("s1")
	if !ok || e.Mode != model.QueueModeResume {
		t.Fatalf("строка 6: запись=%+v (ok=%v), хочу resume", e, ok)
	}
	// Действующие правила: кодер ушёл из PROMPT → выдача (неявная аренда).
	h.setPane("s1", "node1", model.PaneBusy, 2, false)
	h.advance(3 * time.Second)
	h.tick()
	if l, ok := h.leaseOf("s1"); !ok || l.State != model.LeaseActive ||
		l.Origin != model.LeaseOriginImplicit {
		t.Fatalf("строка 6: аренда=%+v (ok=%v), хочу ACTIVE/implicit", l, ok)
	}
	if st := h.sessionState("s1"); st != model.SessionRunning {
		t.Fatalf("строка 6: state=%s, хочу RUNNING", st)
	}
}

// Строка 7: кодера нет, терминал жив (@runpilot_exit в полном списке) →
// HOLD(AGENT_EXITED), ход LOST, уведомление; повторный возврат — no-op.
func TestNodeReturnAgentExited(t *testing.T) {
	h := outageRunning(t, "s1")
	h.sch.PaneUpdate(model.PaneKeyOf("node1", "p-s1"), "s1",
		model.PaneUnknown, 0, h.clk.Now(), "137", false)
	h.sch.NodeReturn("node1")
	r := h.session("s1")
	if r.State != model.SessionHold || r.HoldReason != model.HoldAgentExited ||
		r.NodeLostPrevState != "" {
		t.Fatalf("строка 7: state=%s hold=%q prev=%q, хочу HOLD/AGENT_EXITED/''",
			r.State, r.HoldReason, r.NodeLostPrevState)
	}
	if oc, ok := h.turnOutcome(t, "s1"); !ok || oc != model.TurnLost {
		t.Fatalf("строка 7: исход хода=%q (найдено=%v), хочу LOST", oc, ok)
	}
	found := false
	for _, n := range h.notified {
		if strings.Contains(n, "кодер завершился") {
			found = true
		}
	}
	if !found {
		t.Fatalf("строка 7: уведомления=%q, хочу «кодер завершился»", h.notified)
	}
	// Повторный возврат: сессия уже HOLD(AGENT_EXITED) — no-op.
	h.sch.NodeReturn("node1")
	if r := h.session("s1"); r.HoldReason != model.HoldAgentExited {
		t.Fatalf("повторный возврат: hold=%q, хочу AGENT_EXITED", r.HoldReason)
	}
}

// «resume_text отправляется не более одного раза на один обрыв»: счётчик
// node_lost_resume_sent выставляется при ResSent на resume-записи, живёт в
// БД (переживает рестарт), сбрасывается подтверждением старта и новым
// обрывом.
func TestNodeReturnResumeTextOnce(t *testing.T) {
	h := outageRunning(t, "s1")
	h.setPane("s1", "node1", model.PaneIdle, 1, false)
	h.sch.NodeReturn("node1")
	r := h.session("s1")
	if r.State != model.SessionQueued || r.NodeLostResumeSent {
		t.Fatalf("предпосылка: state=%s sent=%v, хочу QUEUED/false", r.State, r.NodeLostResumeSent)
	}
	e, ok := h.queueEntry("s1")
	if !ok || e.Mode != model.QueueModeResume {
		t.Fatalf("предпосылка: запись=%+v (ok=%v), хочу resume", e, ok)
	}
	// Выдача: RESUME-запись → grant со счётчиком false (resume_text слан).
	h.advance(3 * time.Second)
	h.tick()
	if l, ok := h.leaseOf("s1"); !ok || l.State != model.LeasePending {
		t.Fatalf("выдача: аренда=%+v (ok=%v), хочу PENDING", l, ok)
	}
	h.sch.InjectReply("s1", proto.Msg{Result: proto.ResSent}, nil)
	if !h.session("s1").NodeLostResumeSent {
		t.Fatal("ResSent на resume-записи: счётчик не выставлен")
	}
	// Счётчик — в БД: переживает рестарт координатора.
	st2, err := store.Open(h.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := st2.GetSession("s1")
	if err != nil || !r2.NodeLostResumeSent {
		t.Fatalf("после рестарта: sent=%v (err=%v), хочу true", r2.NodeLostResumeSent, err)
	}
	_ = st2.Close()
	// Подтверждение старта (панель BUSY) — обрыв «закрыт»: сброс счётчика.
	h.setPane("s1", "node1", model.PaneBusy, 2, false)
	h.advance(time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionRunning {
		t.Fatalf("подтверждение: state=%s, хочу RUNNING", st)
	}
	if h.session("s1").NodeLostResumeSent {
		t.Fatal("подтверждение старта: счётчик не сброшен")
	}
	// Новый обрыв — новый счётчик (tickNodeLost сбрасывает).
	if err := h.st.SetSessionNodeLostResumeSent("s1", true); err != nil {
		t.Fatal(err)
	}
	h.sch.NodeLost("node1")
	h.advance(120 * time.Second)
	h.tick()
	r = h.session("s1")
	if r.State != model.SessionHold || r.HoldReason != model.HoldNodeLost ||
		r.NodeLostResumeSent {
		t.Fatalf("новый обрыв: state=%s hold=%q sent=%v, хочу HOLD/NODE_LOST/false",
			r.State, r.HoldReason, r.NodeLostResumeSent)
	}
}
