package scheduler

// Инвариант v0.3.9: сессия не может быть RUNNING/DISPATCHING без действующей
// аренды (PENDING или ACTIVE). На каждом пути снятия аренды во время хода
// сессия уходит в штатное состояние (DETACHED/QUEUED/HOLD/IDLE) с сохранённым
// запросом (запись очереди для ре-выдачи). Тест — на каждый путь снятия
// (TOOL_TIMEOUT, APPROVAL_TIMEOUT, CRASH, SERVER_DOWN, PANE_UNKNOWN).

import (
	"testing"
	"time"

	"runpilot/internal/model"
)

// assertLeaseInvariant — RUNNING/DISPATCHING только при действующей аренде.
func assertLeaseInvariant(t *testing.T, h *harn, sid string) {
	t.Helper()
	st := h.sessionState(sid)
	if st != model.SessionRunning && st != model.SessionDispatching {
		return // инвариант тривиально сохранён
	}
	l, ok := h.leaseOf(sid)
	if !ok {
		t.Fatalf("инвариант: %s в %s БЕЗ аренды", sid, st)
	}
	if l.State != model.LeasePending && l.State != model.LeaseActive {
		t.Fatalf("инвариант: %s в %s с арендой %s", sid, st, l.State)
	}
}

// assertRevoked — аренда снята, сессия не в RUNNING/DISPATCHING без аренды,
// запись очереди для ре-выдачи на месте (кроме IDLE).
func assertRevoked(t *testing.T, h *harn, sid, wantState string) {
	t.Helper()
	assertLeaseInvariant(t, h, sid)
	if l, ok := h.leaseOf(sid); ok {
		t.Fatalf("аренда не снята: %s (reason=%s)", l.State, l.ReleaseReason)
	}
	st := h.sessionState(sid)
	if wantState != "" && st != model.SessionState(wantState) {
		t.Fatalf("state=%s, хочу %s", st, wantState)
	}
	if st == model.SessionIdle {
		return // IDLE — запроса нет, запись не нужна
	}
	if e, ok := h.queueEntry(sid); !ok {
		t.Fatalf("нет записи очереди для ре-выдачи (state=%s)", st)
	} else if e.Mode != model.QueueModeResume {
		t.Fatalf("mode=%q, хочу resume", e.Mode)
	}
}

// путь 1: TOOL_TIMEOUT — BUSY без запросов после завершённого запроса хода.
func TestInvariantToolTimeout(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	runningWithLease(t, h, "s1", "host", "s")
	h.sch.RequestTick("s1", true)
	now := h.clk.Now()
	if err := h.st.RequestRecord(model.Request{
		SID: "s1", Server: "s", Path: "v1/chat/completions", Status: 200,
		TStart: now, TEnd: now.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	h.flush() // асинхронная запись запроса закоммичена (аренда requests=1)
	h.sch.RequestTick("s1", false)
	h.setPane("s1", "host", model.PaneBusy, 1, false)
	h.advance(time.Duration(h.cfg.Turn.ToolHoldMaxSec)*time.Second + time.Second)
	h.tick()
	assertRevoked(t, h, "s1", string(model.SessionDetached))
}

// путь 2: APPROVAL_TIMEOUT — PROMPT дольше approval_hold_max_sec.
func TestInvariantApprovalTimeout(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	runningWithLease(t, h, "s1", "host", "s")
	h.setPane("s1", "host", model.PanePrompt, 1, false)
	h.advance(time.Duration(h.cfg.Turn.ApprovalHoldMaxSec)*time.Second + time.Second)
	h.tick()
	assertRevoked(t, h, "s1", string(model.SessionHold))
	if hr := h.session("s1").HoldReason; hr != model.HoldApprovalTimeout {
		t.Fatalf("hold_reason=%s, хочу APPROVAL_TIMEOUT", hr)
	}
}

// путь 3: CRASH — аварийный простой координатора (RecoverFromCrash).
func TestInvariantCrash(t *testing.T) {
	h := crashRunning(t, "s1")
	hb := time.Duration(h.cfg.Coordinator.HeartbeatSec) * time.Second
	if hb <= 0 {
		hb = 5 * time.Second
	}
	if err := h.st.SetLastAliveAt(h.clk.Now().Add(-hb - 2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.sch.RecoverFromCrash(); err != nil {
		t.Fatal(err)
	}
	assertRevoked(t, h, "s1", string(model.SessionQueued))
}

// путь 4: SERVER_DOWN — сервер DOWN, аренда RUNNING-сессии снята.
func TestInvariantServerDown(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	runningWithLease(t, h, "s1", "host", "s")
	h.setPane("s1", "host", model.PaneBusy, 1, false)
	h.sch.ServerState("s", model.ServerDown)
	assertRevoked(t, h, "s1", string(model.SessionDetached))
}

// путь 4b: OVERLOADED (v0.3.59) — сервер живой, только отстаёт: аренда
// RUNNING-сессии НЕ снимается (ход доделывается), свободные слоты видны
// планировщику (новая выдача возможна).
func TestInvariantServerOverloaded(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 2)})
	runningWithLease(t, h, "s1", "host", "s")
	h.setPane("s1", "host", model.PaneBusy, 1, false)
	h.sch.ServerState("s", model.ServerOverloaded)
	h.srv.set("s", model.ServerOverloaded)
	assertLeaseInvariant(t, h, "s1")
	if _, ok := h.leaseOf("s1"); !ok {
		t.Fatal("аренда снята при OVERLOADED (ход должен доделываться)")
	}
	if st := h.sessionState("s1"); st != model.SessionRunning && st != model.SessionDispatching {
		t.Fatalf("state=%s при OVERLOADED, хочу работу не снятой", st)
	}
	if n := len(h.sch.freeSlots(h.clk.Now())); n != 1 {
		t.Fatalf("freeSlots = %d, хочу 1 (свободный слот перегруженного сервера)", n)
	}
}

// путь 5: PANE_UNKNOWN — панель UNKNOWN дольше unknown_max_sec.
// HOLD(PANE_UNKNOWN) — штатный переход: ход НЕ закрывается (строка turn
// открыта), ре-выдача не ставится — оператор решает (unhold/перезапуск).
func TestInvariantPaneUnknown(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	runningWithLease(t, h, "s1", "host", "s")
	h.setPane("s1", "host", model.PaneUnknown, 1, false)
	h.advance(time.Duration(h.cfg.Turn.UnknownMaxSec)*time.Second + time.Second)
	h.tick()
	assertLeaseInvariant(t, h, "s1")
	if _, ok := h.leaseOf("s1"); ok {
		t.Fatal("аренда не снята (PANE_UNKNOWN)")
	}
	if st := h.sessionState("s1"); st != model.SessionHold {
		t.Fatalf("state=%s, хочу HOLD", st)
	}
	if hr := h.session("s1").HoldReason; hr != model.HoldPaneUnknown {
		t.Fatalf("hold_reason=%s, хочу PANE_UNKNOWN", hr)
	}
}

// Re-выдача снятой в ходе аренды: DETACHED + RESUME-запись, панель ушла в
// IDLE → планировщик выдаёт слот, сессия DISPATCHING (не «висит в без слота
// при живой аренде»).
func TestInvariantRegrantDetached(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	runningWithLease(t, h, "s1", "host", "s")
	// Снятие аренды TOOL_TIMEOUT: BUSY без запросов... нужен завершённый
	// запрос, иначе отсчёт не идёт (v0.3.9).
	h.sch.RequestTick("s1", true)
	now := h.clk.Now()
	if err := h.st.RequestRecord(model.Request{
		SID: "s1", Server: "s", Path: "v1/chat/completions", Status: 200,
		TStart: now, TEnd: now.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	h.flush() // асинхронная запись запроса закоммичена (аренда requests=1)
	h.sch.RequestTick("s1", false)
	h.setPane("s1", "host", model.PaneBusy, 1, false)
	h.advance(time.Duration(h.cfg.Turn.ToolHoldMaxSec)*time.Second + time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionDetached {
		t.Fatalf("предпосылка: state=%s, хочу DETACHED", st)
	}
	// Панель вернулась в IDLE (оператор перезапустил кодер) — ре-выдача.
	h.idlePane("s1", "host")
	h.advance(3 * time.Second) // стабильность панели
	h.tick()
	assertLeaseInvariant(t, h, "s1")
	if st := h.sessionState("s1"); st != model.SessionDispatching {
		t.Fatalf("после ре-выдачи: state=%s, хочу DISPATCHING", st)
	}
	l, ok := h.leaseOf("s1")
	if !ok {
		t.Fatal("после ре-выдачи: аренды нет")
	}
	if l.State != model.LeasePending {
		t.Fatalf("аренда %s, хочу PENDING (до подтверждения старта)", l.State)
	}
}
