package scheduler

// v0.3.12 (фрейм сервера): ServersView показывает все сессии сервера,
// вне зависимости от «Слотов» в свойствах редактирования:
//   1) аренды с Slot > настроенных слотов (правка «Слотов» вниз) — строки
//      строятся до максимального номера аренды;
//   2) внешняя нагрузка сверх свободных слотов (прод-сценарий srv-a:
//      слоты:3, аренды:3, ext:1) — дополнительные external-строки после
//      последней.
// Логика планировщика не меняется — только представление. Инвариант аренды
// (lease_invariant_test): busy-строки slots_info = used = LeaseListActive.

import (
	"testing"
	"time"

	"runpilot/internal/model"
)

// slotViewLease — сессия RUNNING + ACTIVE аренда (server, slot) в БД.
func slotViewLease(t *testing.T, h *harn, sid, server string, slot int) {
	t.Helper()
	h.addSession(sid, sid, "host", model.SessionRunning, model.ClassNormal, model.NoConstraint)
	if _, err := h.st.LeaseCreate(model.Lease{
		SID: sid, Server: server, Slot: slot, State: model.LeaseActive,
		Origin: model.LeaseOriginImplicit, Rule: "lru", GrantedAt: h.clk.Now(),
	}); err != nil {
		t.Fatalf("LeaseCreate(%s slot %d): %v", sid, slot, err)
	}
}

// slotsViewRow — строка сервера из ServersView (тест ожидает наличие).
func slotsViewRow(t *testing.T, h *harn, name string) ServerRow {
	t.Helper()
	for _, row := range h.sch.ServersView() {
		if row.Name == name {
			return row
		}
	}
	t.Fatalf("сервер %q нет в ServersView", name)
	return ServerRow{}
}

// TestSlotsViewExternalOverflow — прод-сценарий srv-a: три аренды на трёх
// слотах, затем ext=1 → 4-я строка external сверх настроенных слотов (вся
// внешняя нагрузка видна). Порядок важен: аренды сначала — при подтверждении
// externalWant усёк extCount до 0 (нет свободных слотов), и строка видна
// только по extObs (наблюдаемая нагрузка), а не по резерву extCount.
func TestSlotsViewExternalOverflow(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 3)})
	confirm := time.Duration(h.cfg.Scheduler.ExternalConfirmSec) * time.Second
	slotViewLease(t, h, "L1", "s", 1)
	slotViewLease(t, h, "L2", "s", 2)
	slotViewLease(t, h, "L3", "s", 3)
	h.sch.SetExternal("s", 1)
	h.advance(confirm)
	h.tick()

	row := slotsViewRow(t, h, "s")
	if len(row.SlotInfo) != 4 {
		t.Fatalf("slots_info = %+v, хочу 4 строки (3 аренды + external сверх слотов)", row.SlotInfo)
	}
	if row.SlotInfo[3].Slot != 4 || row.SlotInfo[3].State != "external" {
		t.Fatalf("строка 4 = %+v, хочу external на слоте 4", row.SlotInfo[3])
	}
	if row.Used != 3 {
		t.Fatalf("used = %d, хочу 3 (аренды не зависят от external-строки)", row.Used)
	}
	busy := 0
	for _, sl := range row.SlotInfo {
		switch sl.State {
		case string(model.LeasePending), string(model.LeaseActive), string(model.LeaseRecovering):
			busy++
		}
	}
	if busy != row.Used {
		t.Fatalf("busy-строки = %d, used = %d — инвариант аренды нарушен", busy, row.Used)
	}
}

// TestSlotsViewLeaseBeyondConfigured — правка «Слотов» вниз: аренда на
// слоте 5 при настроенных 3 слотах видна отдельной строкой со сессией.
func TestSlotsViewLeaseBeyondConfigured(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 3)})
	slotViewLease(t, h, "L1", "s", 1)
	slotViewLease(t, h, "L5", "s", 5)

	row := slotsViewRow(t, h, "s")
	if len(row.SlotInfo) != 5 {
		t.Fatalf("slots_info = %+v, хочу 5 строк (до аренды на слоте 5)", row.SlotInfo)
	}
	last := row.SlotInfo[4]
	if last.Slot != 5 || last.State != string(model.LeaseActive) || last.Session != "L5" {
		t.Fatalf("строка 5 = %+v, хочу ACTIVE L5 на слоте 5", last)
	}
	if row.Used != 2 {
		t.Fatalf("used = %d, хочу 2", row.Used)
	}
	busy := 0
	for _, sl := range row.SlotInfo {
		switch sl.State {
		case string(model.LeasePending), string(model.LeaseActive), string(model.LeaseRecovering):
			busy++
		}
	}
	if busy != row.Used {
		t.Fatalf("busy-строки = %d, used = %d — инвариант аренды нарушен", busy, row.Used)
	}
}