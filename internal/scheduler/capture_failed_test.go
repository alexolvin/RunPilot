package scheduler

// v0.3.6: capture_failed — UNKNOWN-панель в планировщике.
// QUEUED: не выдаётся (reason capture_failed). RUNNING: ход не закрыт,
// аренда не снята (в пределах unknown_max).

import (
	"testing"
	"time"

	"runpilot/internal/model"
)

// TestCaptureFailedSchedulerQueued — сессия QUEUED + панель UNKNOWN →
// не диспетчеризирована, IneligibleReason=capture_failed.
func TestCaptureFailedSchedulerQueued(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "host", model.SessionQueued, model.ClassNormal, model.NoConstraint)
	// Панель UNKNOWN (capture-pane не удаётся).
	h.setPane("s1", "host", model.PaneUnknown, 0, false)
	h.enqueue("s1", model.ClassNormal, model.NoConstraint, model.QueueModeSubmit)
	h.advance(3 * time.Second) // стабильность
	h.tick()
	// Аренды нет — не выдана.
	if _, ok := h.leaseOf("s1"); ok {
		t.Fatal("QUEUED+UNKNOWN: аренда не должна быть выдана")
	}
	// Причина — capture_failed.
	if r := h.queueReason("s1"); r != model.ReasonCaptureFailed {
		t.Fatalf("IneligibleReason = %q, хочу %q", r, model.ReasonCaptureFailed)
	}
}

// TestCaptureFailedSchedulerRunning — сессия RUNNING + панель UNKNOWN
// (в пределах unknown_max): ход не закрыт, аренда ACTIVE, сессия RUNNING.
func TestCaptureFailedSchedulerRunning(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "s1", "host", model.SessionRunning, model.ClassNormal, model.NoConstraint)
	if _, err := h.st.LeaseCreate(model.Lease{SID: "s1", Server: "s", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginImplicit, GrantedAt: h.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.TurnStart("s1", h.clk.Now()); err != nil {
		t.Fatal(err)
	}
	h.setPane("s1", "host", model.PaneUnknown, 0, false)
	// До unknown_max (60 c): ход открыт, аренда ACTIVE, сессия RUNNING.
	h.advance(30 * time.Second)
	h.tick()
	if st := h.sessionState("s1"); st != model.SessionRunning {
		t.Fatalf("RUNNING+UNKNOWN до unknown_max: state=%s, хочу RUNNING", st)
	}
	if l, ok := h.leaseOf("s1"); !ok || l.State != model.LeaseActive {
		t.Fatalf("RUNNING+UNKNOWN до unknown_max: аренда не ACTIVE (ok=%v)", ok)
	}
	// Ход не закрыт: строка turn остаётся открытой (OpenTurn → nil, ход уже открыт).
	if _, err := h.st.OpenTurn("s1"); err != nil {
		t.Fatalf("RUNNING+UNKNOWN: ход должен остаться открытым: %v", err)
	}
}
