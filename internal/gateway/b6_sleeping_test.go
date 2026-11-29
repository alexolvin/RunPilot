package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/testutil/fakellm"
)

// TestB6Sleeping — v0.3.0 B6: SLEEPING, пробуждение (wake_url), обход,
// внешний абонент занимает слот. Сырые события.
func TestB6Sleeping(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	t.Setenv("RUNPILOT_TEST_KEY", "secret-key")

	// Сервер "sleep" — спящий, с wake_url.
	wakeCalls := 0
	wakeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wakeCalls++
		w.WriteHeader(http.StatusOK)
	}))
	defer wakeSrv.Close()

	sleepCfg := srvCfg("sleep", 10, 1, a.URL, "RUNPILOT_TEST_KEY")
	sleepCfg.WakeURL = wakeSrv.URL

	// "up" — свободен, но его слот займёт внешний абонент.
	upCfg := srvCfg("up", 20, 1, a.URL, "RUNPILOT_TEST_KEY")

	st, gw, ts := testEnv(t, []config.Server{upCfg, sleepCfg})

	// "sleep" → SLEEPING.
	gw.servers.SetState("sleep", model.ServerSleeping)

	// Внешний абонент занимает слот "up".
	extLease := model.Lease{SID: "external-001", Server: "up", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginImplicit,
		GrantedAt: time.Now().UTC()}
	if _, err := st.LeaseCreateIfAbsent(extLease, 1, true); err != nil {
		t.Fatalf("внешняя аренда: %v", err)
	}
	t.Logf("B6 [external] сервер up занят внешним абонентом (leased=1)")

	// Сессия IDLE: все подходящие серверы спят/заняты → удержание.
	sid1 := mkSession(t, st, model.SessionIdle)

	body := chatBody("runpilot", "")
	resp := postOpen(t, ts.URL+"/s/"+sid1+"/v1/chat/completions", body)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	t.Logf("B6 [status] %d body=%s", resp.StatusCode, string(raw))

	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("ожидаем 503 (hold timeout), получили %d", resp.StatusCode)
	}

	// wake_url вызван.
	if wakeCalls == 0 {
		t.Errorf("wake_url не был вызван (wakeCalls=0)")
	}
	t.Logf("B6 [wake] wake_url вызван %d раз", wakeCalls)

	// События: SLEEPING_WAIT.
	maxID, _ := st.EventMaxID()
	events, _ := st.EventList(maxID-50, 50)
	var sleepingWait int
	for _, e := range events {
		t.Logf("B6 EV kind=%s sid=%s server=%s payload=%s",
			e.Kind, e.SID, e.Server, string(e.Payload))
		if e.Kind == model.KindHold {
			var p map[string]any
			_ = json.Unmarshal(e.Payload, &p)
			if r, _ := p["reason"].(string); r == "SLEEPING_WAIT" {
				sleepingWait++
				t.Logf("B6 [SLEEPING_WAIT] server=%s", e.Server)
			}
		}
	}
	if sleepingWait == 0 {
		t.Errorf("нет события SLEEPING_WAIT")
	}

	// Итог.
	t.Logf("B6 PASS: SLEEPING + wake_url(%d) + SLEEPING_WAIT(%d) + внешний слот",
		wakeCalls, sleepingWait)
}

// TestB6WakeThenUp — после пробуждения сервер SLEEPING→UP, запрос получает аренду.
func TestB6WakeThenUp(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	t.Setenv("RUNPILOT_TEST_KEY", "secret-key")

	wakeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer wakeSrv.Close()

	cfg := srvCfg("s1", 10, 1, a.URL, "RUNPILOT_TEST_KEY")
	cfg.WakeURL = wakeSrv.URL

	st, gw, _ := testEnv(t, []config.Server{cfg})

	// SLEEPING.
	gw.servers.SetState("s1", model.ServerSleeping)

	// Сессия QUEUED.
	sid1 := mkSession(t, st, model.SessionQueued)

	// Пробуждение: SLEEPING→UP.
	gw.servers.SetState("s1", model.ServerUp)

	// Планировщик выдаёт аренду.
	lease := model.Lease{SID: sid1, Server: "s1", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginDispatch,
		GrantedAt: time.Now().UTC()}
	if _, err := st.LeaseCreateIfAbsent(lease, 1, true); err != nil {
		t.Fatalf("аренда: %v", err)
	}

	// resolvePass видит аренду → проксирует.
	sess, err := st.GetSession(sid1)
	if err != nil {
		t.Fatal(err)
	}
	d, err := gw.resolvePass(t.Context(), sess)
	if err != nil {
		t.Fatalf("resolvePass после пробуждения: %v", err)
	}
	if d.server.Cfg.Name != "s1" {
		t.Fatalf("сервер: %s, хочу s1", d.server.Cfg.Name)
	}
	t.Logf("B6 WAKE→UP PASS: s1 разбужден, аренда sid=%s slot=%d", sid1, d.lease.Slot)
}

// TestB6ExternalOccupiesSlot — внешний абонент занимает слот, RunPilot не
// может получить его.
func TestB6ExternalOccupiesSlot(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	t.Setenv("RUNPILOT_TEST_KEY", "secret-key")

	cfg := srvCfg("s1", 10, 1, a.URL, "RUNPILOT_TEST_KEY")
	// ExternalOccupiesSlot = nil → default true (внешний занимает слот).
	cfg.ExternalOccupiesSlot = nil

	st, gw, _ := testEnv(t, []config.Server{cfg})

	gw.servers.SetState("s1", model.ServerUp)

	// Внешняя аренда.
	extLease := model.Lease{SID: "ext-001", Server: "s1", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginImplicit,
		GrantedAt: time.Now().UTC()}
	if _, err := st.LeaseCreateIfAbsent(extLease, 1, true); err != nil {
		t.Fatalf("внешняя аренда: %v", err)
	}

	// RunPilot не может получить слот.
	sid1 := mkSession(t, st, model.SessionIdle)
	_, srv := gw.grant(model.ClassNormal, model.Constraint{}, nil, sid1, model.LeaseOriginImplicit)
	if srv != nil {
		t.Fatalf("слот занят внешним — grant должен вернуть nil, получил %s", srv.Cfg.Name)
	}
	t.Logf("B6 EXTERNAL PASS: ext-001 занимает слот 1, RunPilot не получает слот")
}

// TestB6BypassSleeping — обход спящего сервера: если есть другой UP-сервер,
// запрос идёт туда, а не ждёт спящий.
func TestB6BypassSleeping(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	t.Setenv("RUNPILOT_TEST_KEY", "secret-key")

	// "sleep" — SLEEPING, "up" — свободен.
	sleepCfg := srvCfg("sleep", 10, 1, a.URL, "RUNPILOT_TEST_KEY")
	upCfg := srvCfg("up", 20, 1, a.URL, "RUNPILOT_TEST_KEY")

	st, gw, ts := testEnv(t, []config.Server{upCfg, sleepCfg})

	gw.servers.SetState("sleep", model.ServerSleeping)
	gw.servers.SetState("up", model.ServerUp)

	// Сессия IDLE → запрос.
	sid1 := mkSession(t, st, model.SessionIdle)
	body := chatBody("runpilot", "")
	resp := postOpen(t, ts.URL+"/s/"+sid1+"/v1/chat/completions", body)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	t.Logf("B6 BYPASS status=%d body=%s", resp.StatusCode, string(raw))

	// "up" свободен → запрос проксирован (200), а не удержан.
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("обход: ожидал 200 (up свободен), получили %d", resp.StatusCode)
	}

	// Аренда выдана на "up", а не на "sleep".
	lease, err := st.LeaseGet(sid1)
	if err != nil {
		t.Fatalf("аренда не найдена: %v", err)
	}
	if lease.Server != "up" {
		t.Fatalf("аренда на %s, хочу up", lease.Server)
	}
	t.Logf("B6 BYPASS PASS: запрос пошёл на up (обход спящего sleep)")
}
