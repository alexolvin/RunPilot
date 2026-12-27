package scheduler

// ТЗ v0.3.71 (Т9, этап 4): выход из HOLD(PANE_UNKNOWN).
//
//	4.1 «снимок не получен» (captureFailed) не ведёт в HOLD(PANE_UNKNOWN):
//	    состояние ждёт следующего снимка.
//	4.2 HOLD(PANE_UNKNOWN) снимается сам, когда панель РАСПОЗНАНА
//	    (снимок получен, состояние ≠ UNKNOWN, без признака) и стабильна
//	    turn.done_stable_sec; дальше — таблица 1.3 ТЗ v0.3.68 для RUNNING
//	    (ход к этому моменту открыт).
//	4.3 обрыв узла поверх HOLD(PANE_UNKNOWN) HOLD не меняет; после
//	    возврата узла условие 4.2 проверяется заново по свежим снимкам.
//	4.4 паузу владельца и другие причины HOLD не трогать: выдачу при
//	    паузе блокирует tickGrant, а не снятие.

import (
	"testing"
	"time"

	"runpilot/internal/model"
)

// paneUnknownHold — предпосылка: RUNNING-сессия с активной арендой и
// открытым ходом; панель UNKNOWN (экран не распознан) дольше
// unknown_max_sec → HOLD(PANE_UNKNOWN), аренда снята, ход открыт.
func paneUnknownHold(t *testing.T, h *harn, sid, host string) {
	t.Helper()
	runningWithLease(t, h, sid, host, "s")
	h.setPane(sid, host, model.PaneUnknown, 1, false)
	h.advance(time.Duration(h.cfg.Turn.UnknownMaxSec)*time.Second + time.Second)
	h.tick()
	r := h.session(sid)
	if r.State != model.SessionHold || r.HoldReason != model.HoldPaneUnknown {
		t.Fatalf("предпосылка: state=%s hold=%q, хочу HOLD(PANE_UNKNOWN)",
			r.State, r.HoldReason)
	}
	if _, ok := h.leaseOf(sid); ok {
		t.Fatal("предпосылка: аренда не снята (PANE_UNKNOWN)")
	}
	if _, err := h.st.OpenTurn(sid); err != nil {
		t.Fatalf("предпосылка: ход должен остаться открытым: %v", err)
	}
}

// Т9(a) / 4.2: панель РАСПОЗНАНА и стабильна done_stable_sec →
// HOLD(PANE_UNKNOWN) снимается сам. Ход открыт и не завершён →
// QUEUED в режиме resume (таблица 1.3, строка 4): кодер продолжит сам —
// следующий тик выдаёт слот.
func TestPaneUnknownReleaseRecognized(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	paneUnknownHold(t, h, "s1", "host")

	// Панель распознана: снимок получен, состояние ≠ UNKNOWN.
	h.setPane("s1", "host", model.PaneIdle, 2, false)

	// Ещё не стабильно (меньше done_stable_sec) — HOLD держится.
	h.advance(time.Duration(h.cfg.Turn.DoneStableSec)*time.Second - time.Second)
	h.tick()
	r := h.session("s1")
	if r.State != model.SessionHold || r.HoldReason != model.HoldPaneUnknown {
		t.Fatalf("до done_stable_sec: state=%s hold=%q, хочу HOLD(PANE_UNKNOWN)",
			r.State, r.HoldReason)
	}

	// Стабильно done_stable_sec → снятие само (4.2).
	h.advance(2 * time.Second)
	h.tick()
	r = h.session("s1")
	if r.State != model.SessionQueued || r.HoldReason != "" {
		t.Fatalf("после стабильности: state=%s hold=%q, хочу QUEUED/'' (4.2)",
			r.State, r.HoldReason)
	}
	e, ok := h.queueEntry("s1")
	if !ok || e.Mode != model.QueueModeResume {
		t.Fatalf("запись очереди: %+v (ok=%v), хочу resume (строка 4 таблицы 1.3)", e, ok)
	}
	// Ход к этому моменту открыт (снятие его не закрывает).
	if _, err := h.st.OpenTurn("s1"); err != nil {
		t.Fatalf("ход должен остаться открытым: %v", err)
	}

	// Кодер продолжит сам: следующий тик выдаёт слот по RESUME-записи.
	h.advance(3 * time.Second)
	h.tick()
	if l, ok := h.leaseOf("s1"); !ok {
		t.Fatalf("продолжение: аренды нет (reason=%q)", h.queueReason("s1"))
	} else if l.State != model.LeasePending && l.State != model.LeaseActive {
		t.Fatalf("продолжение: аренда=%s, хочу PENDING/ACTIVE", l.State)
	}
}

// Т9(b) / 4.1: «снимок не получен» (captureFailed) НЕ ведёт в
// HOLD(PANE_UNKNOWN): состояние ждёт следующего снимка — сессия RUNNING,
// аренда ACTIVE, ход открыт дольше unknown_max_sec. Когда приходит
// снимок БЕЗ признака (экран не распознан) — HOLD(PANE_UNKNOWN) ставится
// штатно (отличие 4.1 от прежнего поведения).
func TestCaptureFailedDoesNotHoldPaneUnknown(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	runningWithLease(t, h, "s1", "host", "s")

	// Снимок не получен: capture-pane не удался (признак на снимке).
	h.sch.PaneUpdate(model.PaneKeyOf("host", "p-s1"), "s1",
		model.PaneUnknown, 0, h.clk.Now(), "", true)
	h.advance(time.Duration(h.cfg.Turn.UnknownMaxSec)*time.Second + time.Second)
	h.tick()
	r := h.session("s1")
	if r.State != model.SessionRunning {
		t.Fatalf("state=%s hold=%q, хочу RUNNING — «снимок не получен» не ведёт в HOLD(PANE_UNKNOWN) (4.1)",
			r.State, r.HoldReason)
	}
	if l, ok := h.leaseOf("s1"); !ok || l.State != model.LeaseActive {
		t.Fatalf("аренда: %+v (ok=%v), хочу ACTIVE — ждём следующий снимок", l, ok)
	}
	if _, err := h.st.OpenTurn("s1"); err != nil {
		t.Fatalf("ход должен остаться открытым: %v", err)
	}

	// Снимок получен, экран не распознан (признака нет) → после
	// unknown_max HOLD(PANE_UNKNOWN) — штатный переход.
	h.sch.PaneUpdate(model.PaneKeyOf("host", "p-s1"), "s1",
		model.PaneUnknown, 0, h.clk.Now(), "", false)
	h.advance(time.Duration(h.cfg.Turn.UnknownMaxSec)*time.Second + time.Second)
	h.tick()
	r = h.session("s1")
	if r.State != model.SessionHold || r.HoldReason != model.HoldPaneUnknown {
		t.Fatalf("снимок без признака: state=%s hold=%q, хочу HOLD(PANE_UNKNOWN)",
			r.State, r.HoldReason)
	}
}

// Т9(c) / 4.3: обрыв узла поверх HOLD(PANE_UNKNOWN) — HOLD не меняется
// (tickNodeLost сессии в HOLD не трогает): причина остаётся PANE_UNKNOWN,
// не NODE_LOST, NodeLostPrevState не выставляется. После возврата узла
// и распознанного стабильного снимка действует 4.2 — HOLD снимается сам.
func TestPaneUnknownSurvivesNodeLost(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	paneUnknownHold(t, h, "s1", "node1")

	h.sch.NodeLost("node1")
	h.advance(time.Duration(h.cfg.Turn.NodeLostReleaseSec)*time.Second + time.Second)
	h.tick()
	r := h.session("s1")
	if r.State != model.SessionHold || r.HoldReason != model.HoldPaneUnknown {
		t.Fatalf("обрыв узла: state=%s hold=%q, хочу HOLD(PANE_UNKNOWN) — 4.3",
			r.State, r.HoldReason)
	}
	if r.NodeLostPrevState != "" {
		t.Errorf("NodeLostPrevState = %q, хочу пусто (tickNodeLost HOLD не трогает)",
			r.NodeLostPrevState)
	}

	// Возврат узла + распознанный стабильный снимок → 4.2 снимает HOLD сам.
	h.sch.NodeSeen("node1")
	h.setPane("s1", "node1", model.PaneIdle, 2, false)
	h.advance(time.Duration(h.cfg.Turn.DoneStableSec)*time.Second + time.Second)
	h.tick()
	r = h.session("s1")
	if r.State != model.SessionQueued || r.HoldReason != "" {
		t.Fatalf("после возврата узла: state=%s hold=%q, хочу QUEUED/'' — 4.2",
			r.State, r.HoldReason)
	}
}

// Т9(d) / 4.4: паузу владельца и другие причины HOLD этап 4 не трогает.
// Фильтр снятия — только HOLD(PANE_UNKNOWN): сессия HOLD(OPERATOR) с
// распознанным стабильным снимком остаётся на месте; сессия, снятая с
// парковки, при паузе владельца не выдаётся (причина pause — выдачу
// блокирует tickGrant, снятие от паузы не зависит).
func TestPaneUnknownReleaseOwnerPauseUntouched(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	// Пауза владельца (runpilot pause).
	h.sch.Pause(true)

	// A: HOLD(PANE_UNKNOWN) + распознанный стабильный снимок → снимается
	// сам (4.2), но при паузе не выдаётся.
	paneUnknownHold(t, h, "sA", "node1")
	h.setPane("sA", "node1", model.PaneIdle, 2, false)
	h.advance(time.Duration(h.cfg.Turn.DoneStableSec)*time.Second + time.Second)
	h.tick()
	r := h.session("sA")
	if r.State != model.SessionQueued || r.HoldReason != "" {
		t.Fatalf("A: state=%s hold=%q, хочу QUEUED/'' — снятие не зависит от паузы",
			r.State, r.HoldReason)
	}
	h.advance(3 * time.Second)
	h.tick()
	if l, ok := h.leaseOf("sA"); ok {
		t.Fatalf("A: аренда выдана при паузе: %+v", l)
	}
	if got := h.queueReason("sA"); got != model.ReasonPause {
		t.Errorf("A: reason=%q, хочу pause — выдачу блокирует пауза", got)
	}

	// B: HOLD(OPERATOR) — другая причина HOLD: снятие её не трогает,
	// даже с распознанным стабильным снимком.
	h.addSession("sB", "sB", "node1", model.SessionIdle, model.ClassNormal, model.NoConstraint)
	if err := h.st.SetSessionState("sB", model.SessionHold, model.HoldOperator, h.clk.Now()); err != nil {
		t.Fatal(err)
	}
	h.setPane("sB", "node1", model.PaneIdle, 1, false)
	h.advance(time.Duration(h.cfg.Turn.DoneStableSec)*time.Second + time.Second)
	h.tick()
	r = h.session("sB")
	if r.State != model.SessionHold || r.HoldReason != model.HoldOperator {
		t.Fatalf("B: state=%s hold=%q, хочу HOLD(OPERATOR) — другие причины не трогаем (4.4)",
			r.State, r.HoldReason)
	}

	// Пауза владельца не снята.
	if m := h.sch.Mode(); m != string(model.ModePaused) {
		t.Errorf("режим = %q, хочу PAUSED — пауза владельца не снята (4.4)", m)
	}
}

// Задача Б: маркер @runpilot_exit на нераспознанном экране —
// tickPaneUnknownRelease переквалифицирует HOLD(PANE_UNKNOWN) в
// HOLD(AGENT_EXITED), не дожидаясь распознанного снимка (экран остаётся
// UNKNOWN); ход закрывается как LOST.
func TestPaneUnknownAgentExitHook(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	paneUnknownHold(t, h, "s1", "host")

	h.sch.PaneUpdate(model.PaneKeyOf("host", "p-s1"), "s1",
		model.PaneUnknown, 0, h.clk.Now(), "137", false)
	h.flushWrites(t)
	h.tick()
	r := h.session("s1")
	if r.State != model.SessionHold || r.HoldReason != model.HoldAgentExited {
		t.Fatalf("state=%s hold=%q, хочу HOLD(AGENT_EXITED)", r.State, r.HoldReason)
	}
	if oc, ok := h.turnOutcome(t, "s1"); !ok || oc != model.TurnLost {
		t.Fatalf("исход хода=%q (найдено=%v), хочу LOST", oc, ok)
	}
}