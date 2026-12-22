package scheduler

// Таблица dispatch (раздел 8 ТЗ) и правило UNKNOWN-панели:
// ход не закрывается, пока панель UNKNOWN; после unknown_max_sec —
// аренда снята, сессия HOLD(PANE_UNKNOWN), строка turn остаётся открытой.

import (
	"errors"
	"strings"
	"testing"
	"time"

	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/store"
)

// grantPending — сессия выдана: аренда PENDING, сессия DISPATCHING.
func (h *harn) grantPending(sid string) {
	h.t.Helper()
	h.addSession(sid, sid, "host", model.SessionQueued, model.ClassNormal, model.NoConstraint)
	h.idlePane(sid, "host")
	h.enqueue(sid, model.ClassNormal, model.NoConstraint, model.QueueModeSubmit)
	h.advance(3 * time.Second)
	h.tick()
	if l, ok := h.leaseOf(sid); !ok || l.State != model.LeasePending {
		h.t.Fatalf("grantPending %s: аренды PENDING нет (reason=%q)", sid, h.queueReason(sid))
	}
}

// Нет ответа узла на dispatch: аренда снята, запись возвращена с прежним
// рангом, сессия QUEUED, attempts без изменения.
func TestDispatchNoReply(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.grantPending("s1")
	h.sch.InjectReply("s1", proto.Msg{}, errors.New("нет ответа узла"))
	if _, ok := h.leaseOf("s1"); ok {
		t.Fatalf("нет ответа: аренда не снята")
	}
	if st := h.sessionState("s1"); st != model.SessionQueued {
		t.Fatalf("нет ответа: state=%s, хочу QUEUED", st)
	}
	if _, ok := h.queueEntry("s1"); !ok {
		t.Fatalf("нет ответа: запись не возвращена в очередь")
	}
	if a := h.session("s1").Attempts; a != 0 {
		t.Fatalf("нет ответа: attempts=%d, хочу 0", a)
	}
}

// PANE_CHANGED: аренда снята, запись в очередь с прежним рангом,
// attempts без изменения.
func TestDispatchPaneChanged(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.grantPending("s1")
	h.sch.InjectReply("s1", proto.Msg{Result: proto.ResPaneChanged}, nil)
	if _, ok := h.leaseOf("s1"); ok {
		t.Fatalf("PANE_CHANGED: аренда не снята")
	}
	if st := h.sessionState("s1"); st != model.SessionQueued {
		t.Fatalf("PANE_CHANGED: state=%s, хочу QUEUED", st)
	}
	if a := h.session("s1").Attempts; a != 0 {
		t.Fatalf("PANE_CHANGED: attempts=%d, хочу 0", a)
	}
}

// EMPTY_INPUT: аренда снята, HOLD(EMPTY_INPUT).
func TestDispatchEmptyInput(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.grantPending("s1")
	h.sch.InjectReply("s1", proto.Msg{Result: proto.ResEmptyInput}, nil)
	if _, ok := h.leaseOf("s1"); ok {
		t.Fatalf("EMPTY_INPUT: аренда не снята")
	}
	if st := h.sessionState("s1"); st != model.SessionHold {
		t.Fatalf("EMPTY_INPUT: state=%s, хочу HOLD", st)
	}
	if hr := h.session("s1").HoldReason; hr != model.HoldEmptyInput {
		t.Fatalf("EMPTY_INPUT: hold_reason=%s, хочу EMPTY_INPUT", hr)
	}
}

// SENT без подтверждения за start_confirm_sec → HOLD(START_NOT_CONFIRMED).
func TestStartNotConfirmed(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.grantPending("s1")
	h.sch.InjectReply("s1", proto.Msg{Result: proto.ResSent}, nil)
	confirm := time.Duration(h.cfg.Dispatch.StartConfirmSec) * time.Second
	// До дедлайна: всё ещё DISPATCHING.
	h.advance(confirm - time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionDispatching {
		t.Fatalf("до дедлайна: state=%s, хочу DISPATCHING", st)
	}
	// После дедлайна: HOLD(START_NOT_CONFIRMED).
	h.advance(2 * time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionHold {
		t.Fatalf("после дедлайна: state=%s, хочу HOLD", st)
	}
	if hr := h.session("s1").HoldReason; hr != model.HoldStartNotConfirmed {
		t.Fatalf("после дедлайна: hold_reason=%s, хочу START_NOT_CONFIRMED", hr)
	}
}

// ALREADY_BUSY: старт подтверждён (клавиши не отправлялись) → RUNNING.
func TestDispatchAlreadyBusy(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.grantPending("s1")
	h.sch.InjectReply("s1", proto.Msg{Result: proto.ResAlreadyBusy}, nil)
	if st := h.sessionState("s1"); st != model.SessionRunning {
		t.Fatalf("ALREADY_BUSY: state=%s, хочу RUNNING", st)
	}
	if l, ok := h.leaseOf("s1"); !ok || l.State != model.LeaseActive {
		t.Fatalf("ALREADY_BUSY: аренда должна стать ACTIVE")
	}
}

// UNKNOWN-панель: ход не закрывается, пока панель UNKNOWN; после
// unknown_max_sec аренда снята, сессия HOLD(PANE_UNKNOWN), turn открыт.
func TestUnknownPane(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "host", model.SessionRunning, model.ClassNormal, model.NoConstraint)
	if _, err := h.st.LeaseCreate(model.Lease{SID: "s1", Server: "s", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginImplicit, GrantedAt: h.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.TurnStart("s1", h.clk.Now()); err != nil {
		t.Fatal(err)
	}
	h.setPane("s1", "host", model.PaneUnknown, 1, false)
	// До unknown_max: ход открыт, сессия RUNNING.
	h.advance(30 * time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionRunning {
		t.Fatalf("до unknown_max: state=%s, хочу RUNNING", st)
	}
	// После unknown_max (60с): HOLD(PANE_UNKNOWN), аренда снята.
	h.advance(30 * time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionHold {
		t.Fatalf("после unknown_max: state=%s, хочу HOLD", st)
	}
	if hr := h.session("s1").HoldReason; hr != model.HoldPaneUnknown {
		t.Fatalf("после unknown_max: hold_reason=%s, хочу PANE_UNKNOWN", hr)
	}
	if _, ok := h.leaseOf("s1"); ok {
		t.Fatalf("PANE_UNKNOWN: аренда не снята")
	}
	// Ход НЕ закрыт: строка turn остаётся открытой.
	if _, err := h.st.OpenTurn("s1"); err != nil {
		t.Fatalf("ход должен остаться открытым: %v", err)
	}
}

// NODE_LOST: узел без трафика node_lost_release_sec → аренда RUNNING-сессии
// снята, сессия HOLD(NODE_LOST).
func TestNodeLost(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "node1", model.SessionRunning, model.ClassNormal, model.NoConstraint)
	if _, err := h.st.LeaseCreate(model.Lease{SID: "s1", Server: "s", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginImplicit, GrantedAt: h.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.TurnStart("s1", h.clk.Now()); err != nil {
		t.Fatal(err)
	}
	// BUSY-панель: завершение хода и TOOL_TIMEOUT (900с) не сработают до
	// node_lost_release (120с).
	h.setPane("s1", "node1", model.PaneBusy, 1, false)
	h.sch.NodeLost("node1")
	h.advance(60 * time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionRunning {
		t.Fatalf("до node_lost_release: state=%s, хочу RUNNING", st)
	}
	h.advance(60 * time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionHold {
		t.Fatalf("после node_lost_release: state=%s, хочу HOLD", st)
	}
	if hr := h.session("s1").HoldReason; hr != model.HoldNodeLost {
		t.Fatalf("hold_reason=%s, хочу NODE_LOST", hr)
	}
	if _, ok := h.leaseOf("s1"); ok {
		t.Fatalf("NODE_LOST: аренда не снята")
	}
}

// NODE_LOST: IDLE-сессия (не только RUNNING) → HOLD(NODE_LOST) при потере узла.
func TestNodeLostIdleSession(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "node1", model.SessionIdle, model.ClassNormal, model.NoConstraint)
	h.idlePane("s1", "node1")
	h.sch.NodeLost("node1")
	// До node_lost_release: всё ещё IDLE.
	h.advance(60 * time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionIdle {
		t.Fatalf("до node_lost_release: state=%s, хочу IDLE", st)
	}
	// После node_lost_release: HOLD(NODE_LOST).
	h.advance(60 * time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionHold {
		t.Fatalf("после node_lost_release: state=%s, хочу HOLD", st)
	}
	if hr := h.session("s1").HoldReason; hr != model.HoldNodeLost {
		t.Fatalf("hold_reason=%s, хочу NODE_LOST", hr)
	}
}

// v0.3.68 (1.1): стадия GONE по таймауту узла удалена — сессия остаётся в
// HOLD(NODE_LOST) сколь угодно долго; GONE только от успешного сканирования
// сокета без панели или от закрытия владельцем.
func TestNodeLostNoGone(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "node1", model.SessionRunning, model.ClassNormal, model.NoConstraint)
	if _, err := h.st.LeaseCreate(model.Lease{SID: "s1", Server: "s", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginImplicit, GrantedAt: h.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	h.setPane("s1", "node1", model.PaneBusy, 1, false)
	h.sch.NodeLost("node1")
	// На node_lost_release: HOLD(NODE_LOST), аренда RUNNING снята.
	h.advance(120 * time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionHold {
		t.Fatalf("на node_lost_release: state=%s, хочу HOLD", st)
	}
	if _, ok := h.leaseOf("s1"); ok {
		t.Fatalf("NODE_LOST: аренда не снята")
	}
	// Час отсутствия — дольше старого node_lost_gone_sec (600): ни GONE,
	// ни повторных изменений состояния и hold_reason.
	h.advance(3600 * time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionHold {
		t.Fatalf("после часа отсутствия: state=%s, хочу HOLD (стадия GONE удалена)", st)
	}
	if hr := h.session("s1").HoldReason; hr != model.HoldNodeLost {
		t.Fatalf("hold_reason=%s, хочу NODE_LOST", hr)
	}
}

// --- v0.3.68 (ТЗ 1.2): потеря узла ---------------------------------------

// ТЗ 1.2: аренды снимаются и у RUNNING, и у DISPATCHING. Прежнее состояние
// (DISPATCHING) пишется в node_lost_prev_state.
func TestNodeLostDispatchingLease(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.grantPending("s1") // узел "host": DISPATCHING + аренда PENDING
	h.sch.NodeLost("host")
	h.advance(120 * time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionHold {
		t.Fatalf("state=%s, хочу HOLD", st)
	}
	if hr := h.session("s1").HoldReason; hr != model.HoldNodeLost {
		t.Fatalf("hold_reason=%s, хочу NODE_LOST", hr)
	}
	if _, ok := h.leaseOf("s1"); ok {
		t.Fatalf("NODE_LOST: аренда DISPATCHING не снята")
	}
	if ps := h.session("s1").NodeLostPrevState; ps != string(model.SessionDispatching) {
		t.Fatalf("node_lost_prev_state=%q, хочу DISPATCHING", ps)
	}
}

// ТЗ 1.2: прежнее состояние каждой сессии — в БД и переживает рестарт
// координатора; attempts не растёт; enqueued_at записи очереди прежний.
func TestNodeLostPrevStatePersist(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 3)})
	// RUNNING: аренда ACTIVE + ход + BUSY-панель (ход не завершится).
	h.addSession("s-run", "RunOne", "node1", model.SessionRunning, model.ClassNormal, model.NoConstraint)
	if _, err := h.st.LeaseCreate(model.Lease{SID: "s-run", Server: "s", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginImplicit, GrantedAt: h.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.TurnStart("s-run", h.clk.Now()); err != nil {
		t.Fatal(err)
	}
	h.setPane("s-run", "node1", model.PaneBusy, 1, false)
	if err := h.st.SetSessionAttempts("s-run", 3); err != nil {
		t.Fatal(err)
	}
	// QUEUED: запись очереди с прежним enqueued_at (панели нет — выдача
	// невозможна, сессия ждёт только смены состояния).
	h.addSession("s-queue", "QueueOne", "node1", model.SessionQueued, model.ClassNormal, model.NoConstraint)
	h.enqueueAt("s-queue", model.ClassNormal, model.NoConstraint, model.QueueModeSubmit, false, h.clk.Now())
	// IDLE: сессия без панели и очереди.
	h.addSession("s-idle", "IdleOne", "node1", model.SessionIdle, model.ClassNormal, model.NoConstraint)

	h.sch.NodeLost("node1")
	h.advance(120 * time.Second)
	h.tick()

	wants := map[string]string{
		"s-run":   string(model.SessionRunning),
		"s-queue": string(model.SessionQueued),
		"s-idle":  string(model.SessionIdle),
	}
	for sid, want := range wants {
		r := h.session(sid)
		if r.State != model.SessionHold || r.HoldReason != model.HoldNodeLost {
			t.Fatalf("%s: state=%s hold=%s, хочу HOLD(NODE_LOST)", sid, r.State, r.HoldReason)
		}
		if r.NodeLostPrevState != want {
			t.Fatalf("%s: node_lost_prev_state=%q, хочу %q", sid, r.NodeLostPrevState, want)
		}
	}
	// attempts не растёт (счётчик растёт только в LOST/auto-requeue).
	if a := h.session("s-run").Attempts; a != 3 {
		t.Fatalf("attempts=%d, хочу 3 (не растёт)", a)
	}
	// enqueued_at записи очереди прежний (запись не пересоздавалась).
	e, ok := h.queueEntry("s-queue")
	if !ok {
		t.Fatalf("запись очереди потеряна")
	}
	if !e.EnqueuedAt.Equal(h.clk.Now().Add(-120 * time.Second)) {
		t.Fatalf("enqueued_at=%s, хочу прежний %s", e.EnqueuedAt, h.clk.Now().Add(-120*time.Second))
	}

	// Рестарт координатора: новый Store на том же файле — HOLD(NODE_LOST)
	// и прежнее состояние на месте (RecoverFromCrash трогает только
	// ACTIVE-аренды; см. также Т2).
	st2, err := store.Open(h.dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = st2.Close() }()
	for sid, want := range wants {
		r, err := st2.GetSession(sid)
		if err != nil {
			t.Fatalf("%s после рестарта: %v", sid, err)
		}
		if r.State != model.SessionHold || r.HoldReason != model.HoldNodeLost ||
			r.NodeLostPrevState != want {
			t.Fatalf("%s после рестарта: state=%s hold=%s prev=%q, хочу HOLD(NODE_LOST)/%q",
				sid, r.State, r.HoldReason, r.NodeLostPrevState, want)
		}
	}
}

// ТЗ 1.2: сессии, которые уже были в HOLD по другой причине, не меняются;
// остальные узла — переходят в HOLD(NODE_LOST).
func TestNodeLostHoldOtherReasonUnchanged(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	// Сессия уже в HOLD(APPROVAL_TIMEOUT) до обрыва узла.
	h.addSession("s1", "HoldOne", "node1", model.SessionHold, model.ClassNormal, model.NoConstraint)
	if err := h.st.SetSessionState("s1", model.SessionHold, model.HoldApprovalTimeout, h.clk.Now()); err != nil {
		t.Fatal(err)
	}
	// Контрольная сессия QUEUED — она уходит в HOLD(NODE_LOST).
	h.addSession("s2", "QueueOne", "node1", model.SessionQueued, model.ClassNormal, model.NoConstraint)
	h.enqueue("s2", model.ClassNormal, model.NoConstraint, model.QueueModeSubmit)

	h.sch.NodeLost("node1")
	h.advance(120 * time.Second)
	h.tick()

	r1 := h.session("s1")
	if r1.State != model.SessionHold || r1.HoldReason != model.HoldApprovalTimeout {
		t.Fatalf("s1: state=%s hold=%s, хочу HOLD(APPROVAL_TIMEOUT) без изменений", r1.State, r1.HoldReason)
	}
	if r1.NodeLostPrevState != "" {
		t.Fatalf("s1: node_lost_prev_state=%q, хочу пустой (сессия не теряла узел)", r1.NodeLostPrevState)
	}
	r2 := h.session("s2")
	if r2.State != model.SessionHold || r2.HoldReason != model.HoldNodeLost {
		t.Fatalf("s2: state=%s hold=%s, хочу HOLD(NODE_LOST)", r2.State, r2.HoldReason)
	}
	if r2.NodeLostPrevState != string(model.SessionQueued) {
		t.Fatalf("s2: node_lost_prev_state=%q, хочу QUEUED", r2.NodeLostPrevState)
	}
}

// ТЗ 1.2: уведомление ОДНО на узел со списком имён, а не по одному на
// сессию; повторный тик уведомление не дублирует.
func TestNodeLostNotifyOnePerNode(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 2)})
	h.addSession("s1", "OlvinLab", "node1", model.SessionIdle, model.ClassNormal, model.NoConstraint)
	h.addSession("s2", "PartyPad", "node1", model.SessionIdle, model.ClassNormal, model.NoConstraint)
	h.addSession("s3", "BotBoss-A", "node2", model.SessionIdle, model.ClassNormal, model.NoConstraint)

	h.sch.NodeLost("node1")
	h.sch.NodeLost("node2")
	h.advance(120 * time.Second)
	h.tick()

	if len(h.notified) != 2 {
		t.Fatalf("уведомлений=%d (%q), хочу 2 — по одному на узел", len(h.notified), h.notified)
	}
	var line1, line2 string
	for _, n := range h.notified {
		switch {
		case strings.Contains(n, "node1"):
			line1 = n
		case strings.Contains(n, "node2"):
			line2 = n
		}
	}
	if !strings.Contains(line1, "OlvinLab") || !strings.Contains(line1, "PartyPad") {
		t.Fatalf("уведомление node1 без списка имён: %q", line1)
	}
	if !strings.Contains(line2, "BotBoss-A") {
		t.Fatalf("уведомление node2 без имени сессии: %q", line2)
	}
	// Повторный тик: сессии уже в HOLD — уведомление не дублируется.
	h.tick()
	if len(h.notified) != 2 {
		t.Fatalf("после повтора уведомлений=%d (%q), хочу 2", len(h.notified), h.notified)
	}
}
