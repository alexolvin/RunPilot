package scheduler

import (
	"testing"
	"time"

	"runpilot/internal/model"
)

// v0.3.0 этап 3: external_occupies_slot=false — внешняя нагрузка показывается
// (extCount не используется для выдачи), но слоты НЕ выводит в EXTERNAL:
// все слоты доступны RunPilot. По умолчанию (true, см. srv) — выводит.
func TestExternalNoOccupiesSlot(t *testing.T) {
	v := srv("s", 10, 2)
	v.OccupiesSlot = false
	h := newHarn(t, []ServerView{v})
	confirm := time.Duration(h.cfg.Scheduler.ExternalConfirmSec) * time.Second

	// ext=1 подтверждённый интервалом — но слоты не уходят в EXTERNAL.
	h.sch.SetExternal("s", 1)
	h.advance(confirm)
	h.tick()
	if n := h.sch.externalSlots("s"); n != 0 {
		t.Fatalf("OccupiesSlot=false: EXTERNAL=%d, ждём 0 (слоты не занимают)", n)
	}
	// Оба слота свободны: две записи обе выданы (нет reason external).
	for _, sid := range []string{"E1", "E2"} {
		h.addSession(sid, sid, "host", model.SessionQueued, model.ClassNormal, model.NoConstraint)
		h.idlePane(sid, "host")
		h.enqueue(sid, model.ClassNormal, model.NoConstraint, model.QueueModeSubmit)
	}
	h.advance(3 * time.Second)
	h.tick()
	if _, ok := h.leaseOf("E1"); !ok {
		t.Fatalf("OccupiesSlot=false: E1 не выдана (reason=%q)", h.queueReason("E1"))
	}
	if _, ok := h.leaseOf("E2"); !ok {
		t.Fatalf("OccupiesSlot=false: E2 не выдана (reason=%q)", h.queueReason("E2"))
	}
}

// Контроль: дефолт (OccupiesSlot=true) по-прежнему выводит слоты в EXTERNAL.
func TestExternalOccupiesSlotDefaultTrue(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	confirm := time.Duration(h.cfg.Scheduler.ExternalConfirmSec) * time.Second
	h.sch.SetExternal("s", 1)
	h.advance(confirm)
	h.tick()
	if n := h.sch.externalSlots("s"); n != 1 {
		t.Fatalf("default: EXTERNAL=%d, ждём 1", n)
	}
}
