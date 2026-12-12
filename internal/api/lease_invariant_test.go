package api

// v0.3.12 п.7.6: тест-инвариант — число занятых слотов на карточках серверов
// = число строк в «В работе» = число ACTIVE аренд. Все три величины строятся
// из одного источника — действующих аренд (store.LeaseListActive):
//   - карточки (GET /api/v1/servers → scheduler.ServersView): row.Used и
//     занятые слоты slots_info;
//   - «В работе» (GET /api/v1/state): сессии RUNNING/DISPATCHING с сервером
//     аренды (sv.Server непустой — заполняется из leaseBySID);
//   - поле active_leases в /state.
// Растущая/убывающая проверка: снятие аренды уменьшает все три сразу.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/scheduler"
	"runpilot/internal/sid"
	"runpilot/internal/store"
)

// leaseInvariantServer — координатор с планировщиком и серверами со слотами:
// /api/v1/servers и /state.servers строятся через ServersView (тот же источник,
// что и карточки веба). Тик планировщика не запускается (Start не вызывается) —
// ServersView синхронна и читает только БД + список серверов.
func leaseInvariantServer(t *testing.T, servers []scheduler.ServerView) (*httptest.Server, *store.Store) {
	t.Helper()
	dbDir := t.TempDir()
	st, err := store.Open(filepath.Join(dbDir, "runpilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Defaults()
	clk := clock.NewReal()
	srv := NewServer(cfg, st, NewHub(clk), clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	sch := scheduler.New(scheduler.Options{
		Cfg: cfg, Store: st, Clk: clk,
		Servers: &apiFakeServers{list: servers}, Panes: &apiFakePanes{},
		Dispatch: func(context.Context, model.PaneKey, proto.Msg) (proto.Msg, error) {
			return proto.Msg{}, errors.New("dispatch отключён в тесте")
		},
		ResumeText:      "continue",
		NoAsyncDispatch: true,
	})
	srv.SetScheduler(sch)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, st
}

// getJSON — GET с JSON-декодированием тела (200 обязательно).
func getJSON(t *testing.T, url string, out any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET %s = %d (тело %s)", url, resp.StatusCode, raw)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("GET %s: тело: %v", url, err)
	}
}

// addLeasedSession — сессия + ACTIVE аренда (server, slot) одним источником.
func addLeasedSession(t *testing.T, st *store.Store, name, server string, slot int, state model.SessionState) string {
	t.Helper()
	s, err := sid.New()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateSession(store.SessionRecord{
		SID: s, Name: name, Host: "h1", HostIP: "127.0.0.1",
		Profile: "qwen", State: state, StateChangedAt: now,
		Class: model.ClassNormal, ConstraintKind: model.ConstraintNone, CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.LeaseCreate(model.Lease{
		SID: s, Server: server, Slot: slot, State: model.LeaseActive,
		Origin: model.LeaseOriginImplicit, Rule: "lru", GrantedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

// checkLeaseInvariant — все три счётчика равны want:
//   1) LeaseListActive (БД);
//   2) /state: active_leases + строки «В работе» (RUNNING/DISPATCHING с
//      сервером аренды) — канонический фильтр веба (queue.js running);
//   3) /api/v1/servers: Σ used + занятые слоты slots_info.
// Дополнительно: сессии RUNNING/DISPATCHING без аренды — красная строка
// «нет слота» (п.7.3), они НЕ попадают в «В работе».
func checkLeaseInvariant(t *testing.T, ts *httptest.Server, st *store.Store, want int) {
	t.Helper()
	// 1) Источник: ACTIVE аренды в БД.
	leases, err := st.LeaseListActive()
	if err != nil {
		t.Fatal(err)
	}
	if len(leases) != want {
		t.Fatalf("LeaseListActive = %d, хочу %d", len(leases), want)
	}

	// 2) /state: active_leases + «В работе».
	var sv StateView
	getJSON(t, ts.URL+"/api/v1/state", &sv)
	if sv.ActiveLeases != want {
		t.Errorf("/state active_leases = %d, хочу %d", sv.ActiveLeases, want)
	}
	work, noSlot := 0, 0
	for _, s := range sv.Sessions {
		working := s.State == model.SessionRunning || s.State == model.SessionDispatching
		if !working {
			continue
		}
		if s.Server != "" {
			work++
		} else {
			noSlot++ // красная строка «нет слота — сторож проверяет»
		}
	}
	if work != want {
		t.Errorf("строк «В работе» (сессии с сервером аренды) = %d, хочу %d", work, want)
	}

	// 3) Карточки: Σ used + занятые слоты slots_info.
	var rows []scheduler.ServerRow
	getJSON(t, ts.URL+"/api/v1/servers", &rows)
	used, busy := 0, 0
	for _, r := range rows {
		used += r.Used
		for _, sl := range r.SlotInfo {
			// Занятый слот = аренда в LeaseListActive (PENDING/ACTIVE/RECOVERING).
			switch sl.State {
			case string(model.LeasePending), string(model.LeaseActive), string(model.LeaseRecovering):
				busy++
			}
		}
	}
	if used != want {
		t.Errorf("Σ занятых слотов на карточках (used) = %d, хочу %d", used, want)
	}
	if busy != want {
		t.Errorf("занятых слотов slots_info = %d, хочу %d", busy, want)
	}
	t.Logf("инвариант ok: аренды=%d, «В работе»=%d, used=%d, slots_info=%d, «нет слота»=%d",
		want, work, used, busy, noSlot)
}

// TestLeaseInvariantCardsVsWork — карточки = «В работе» = ACTIVE аренды,
// в т.ч. после снятия аренды (счётчики убывают синхронно).
func TestLeaseInvariantCardsVsWork(t *testing.T) {
	servers := []scheduler.ServerView{{
		Name: "srvA", Priority: 1, Slots: 3,
		State: model.ServerUp, OccupiesSlot: true,
	}}
	ts, st := leaseInvariantServer(t, servers)

	// Пустой стенд: все три счётчика нулевые.
	checkLeaseInvariant(t, ts, st, 0)

	// Две сессии с ACTIVE арендуами (слоты 1 и 2) + одна RUNNING без аренды
	// (красная строка «нет слота», в «В работе» не входит).
	s1 := addLeasedSession(t, st, "lease-inv-1", "srvA", 1, model.SessionRunning)
	s2 := addLeasedSession(t, st, "lease-inv-2", "srvA", 2, model.SessionRunning)
	if err := st.CreateSession(store.SessionRecord{
		SID: "no-slot-1", Name: "no-slot-1", Host: "h1", HostIP: "127.0.0.1",
		Profile: "qwen", State: model.SessionRunning, StateChangedAt: time.Now().UTC(),
		Class: model.ClassNormal, ConstraintKind: model.ConstraintNone,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	checkLeaseInvariant(t, ts, st, 2)

	// Снятие одной аренды → все три счётчика уменьшаются до 1.
	if err := st.LeaseRelease(s1, model.ReleaseOperator, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	checkLeaseInvariant(t, ts, st, 1)

	// Снятие второй → нулевой инвариант.
	if err := st.LeaseRelease(s2, model.ReleaseOperator, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	checkLeaseInvariant(t, ts, st, 0)
}