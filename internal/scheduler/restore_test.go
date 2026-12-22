package scheduler

// v0.3.68 (ТЗ 1.8): RestoreSession — состояние после «Восстановить» по
// таблице 1.3 (NodeLostPrevState — состояние до обрыва). Вызывается
// координатором после успешного KindRestore и привязки панели. GONE —
// терминальное состояние автомата: переходы выполняются напрямую
// (SetSessionState), ветка «кодера нет» (agentExit → HOLD(AGENT_EXITED))
// сюда не применяется — узел уже подтвердил панель.

import (
	"testing"
	"time"

	"runpilot/internal/model"
)

// Строка 1: IDLE → IDLE (панель любая); прежнее состояние очищается.
func TestRestoreIdle(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "node1", model.SessionGone, model.ClassNormal, model.NoConstraint)
	if err := h.st.SetSessionNodeLostPrev("s1", string(model.SessionIdle)); err != nil {
		t.Fatal(err)
	}
	h.sch.RestoreSession(h.session("s1"), h.clk.Now())
	r := h.session("s1")
	if r.State != model.SessionIdle || r.HoldReason != "" || r.NodeLostPrevState != "" {
		t.Fatalf("строка 1: state=%s hold=%q prev=%q, хочу IDLE/''/''",
			r.State, r.HoldReason, r.NodeLostPrevState)
	}
}

// Строка 2: QUEUED → QUEUED с прежними местом и приоритетом — запись
// очереди не пересоздаётся (enqueued_at, класс, приоритет, режим прежние).
func TestRestoreQueuedKeepsRank(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "node1", model.SessionGone, model.ClassHigh, model.NoConstraint)
	if err := h.st.SetSessionNodeLostPrev("s1", string(model.SessionQueued)); err != nil {
		t.Fatal(err)
	}
	old := h.clk.Now().Add(-30 * time.Minute)
	if err := h.st.QueueUpsert(model.QueueEntry{SID: "s1", Class: model.ClassHigh,
		Priority: 7, EnqueuedAt: old, NotBefore: old,
		Constraint: model.NoConstraint, Mode: model.QueueModeSubmit}); err != nil {
		t.Fatal(err)
	}
	h.sch.RestoreSession(h.session("s1"), h.clk.Now())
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

// Строка 3: RUNNING/DETACHED; ход успел завершиться (последний запрос 2xx
// раньше момента восстановления) → IDLE, ход закрыт как OK.
func TestRestoreTurnFinishedOK(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "node1", model.SessionGone, model.ClassNormal, model.NoConstraint)
	if _, err := h.st.TurnStart("s1", h.clk.Now()); err != nil {
		t.Fatal(err)
	}
	if err := h.st.RequestRecord(model.Request{SID: "s1", Server: "s",
		Path: "/v1/chat/completions", Status: 200,
		TStart: h.clk.Now().Add(-10 * time.Second), TEnd: h.clk.Now().Add(-5 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	// RequestRecord — асинхронная запись (QueueWrite); следующий DoWrite
	// синхронно дренирует очередь писателя (единственный писатель — FIFO),
	// иначе turnFinishedOK внутри RestoreSession может не увидеть запрос.
	if err := h.st.SetSessionNodeLostPrev("s1", string(model.SessionRunning)); err != nil {
		t.Fatal(err)
	}
	h.setPane("s1", "node1", model.PaneIdle, 1, false)
	h.sch.RestoreSession(h.session("s1"), h.clk.Now())
	r := h.session("s1")
	if r.State != model.SessionIdle || r.HoldReason != "" || r.NodeLostPrevState != "" {
		t.Fatalf("строка 3: state=%s hold=%q prev=%q, хочу IDLE/''/''",
			r.State, r.HoldReason, r.NodeLostPrevState)
	}
	if oc, ok := h.turnOutcome(t, "s1"); !ok || oc != model.TurnOK {
		t.Fatalf("строка 3: исход хода=%q (найдено=%v), хочу OK", oc, ok)
	}
}

// Строка 4: RUNNING/DETACHED; ход не завершён → QUEUED в режиме resume
// (после выдачи аренды кодер продолжает сам); запись — класс и приоритет
// сессии.
func TestRestoreTurnNotFinished(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "node1", model.SessionGone, model.ClassNormal, model.NoConstraint)
	if err := h.st.SetSessionNodeLostPrev("s1", string(model.SessionRunning)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.TurnStart("s1", h.clk.Now()); err != nil {
		t.Fatal(err)
	}
	h.setPane("s1", "node1", model.PaneIdle, 1, false)
	h.sch.RestoreSession(h.session("s1"), h.clk.Now())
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

// Строка 5: кодер занят (панель BUSY) → QUEUED; удержанный запрос получит
// аренду held-веткой grant (resume_text не отправляется).
func TestRestoreBusy(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "node1", model.SessionGone, model.ClassNormal, model.NoConstraint)
	if err := h.st.SetSessionNodeLostPrev("s1", string(model.SessionRunning)); err != nil {
		t.Fatal(err)
	}
	h.setPane("s1", "node1", model.PaneBusy, 1, false)
	h.sch.RestoreSession(h.session("s1"), h.clk.Now())
	r := h.session("s1")
	if r.State != model.SessionQueued || r.HoldReason != "" || r.NodeLostPrevState != "" {
		t.Fatalf("строка 5: state=%s hold=%q prev=%q, хочу QUEUED/''/''",
			r.State, r.HoldReason, r.NodeLostPrevState)
	}
	e, ok := h.queueEntry("s1")
	if !ok || e.Mode != model.QueueModeResume {
		t.Fatalf("строка 5: запись=%+v (ok=%v), хочу resume", e, ok)
	}
}

// Строка 6: панель ждёт подтверждения (PROMPT) → HOLD(APPROVAL_TIMEOUT) +
// запись resume; ре-выдача — по действующим правилам (панель уйдёт из
// PROMPT).
func TestRestoreApprovalTimeout(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "node1", model.SessionGone, model.ClassNormal, model.NoConstraint)
	if err := h.st.SetSessionNodeLostPrev("s1", string(model.SessionRunning)); err != nil {
		t.Fatal(err)
	}
	h.setPane("s1", "node1", model.PanePrompt, 1, false)
	h.sch.RestoreSession(h.session("s1"), h.clk.Now())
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
}

// Прежнее состояние неизвестно («» — сессии до учёта node_lost_prev_state):
// консервативно по панели — кодер в простое, ход не завершён → QUEUED
// resume (как строка 4).
func TestRestorePrevUnknown(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "node1", model.SessionGone, model.ClassNormal, model.NoConstraint)
	// NodeLostPrevState не задан («»).
	h.setPane("s1", "node1", model.PaneIdle, 1, false)
	h.sch.RestoreSession(h.session("s1"), h.clk.Now())
	r := h.session("s1")
	if r.State != model.SessionQueued || r.HoldReason != "" {
		t.Fatalf("прежнее неизвестно: state=%s hold=%q, хочу QUEUED/''",
			r.State, r.HoldReason)
	}
	e, ok := h.queueEntry("s1")
	if !ok || e.Mode != model.QueueModeResume {
		t.Fatalf("прежнее неизвестно: запись=%+v (ok=%v), хочу resume", e, ok)
	}
}
