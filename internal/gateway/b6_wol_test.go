package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/testutil/fakellm"
	"runpilot/internal/wol"
)

// TestB6SleepingWoL — v0.3.44: SLEEPING + wake_mac → magic packet
// (wolSend); wake_mac приоритетнее wake_url (URL не вызывается);
// получатель по умолчанию — Broadcast.
func TestB6SleepingWoL(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	t.Setenv("RUNPILOT_TEST_KEY", "secret-key")

	// wake_url не должен вызываться при заданном wake_mac (приоритет).
	wakeCalls := 0
	wakeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wakeCalls++
		w.WriteHeader(http.StatusOK)
	}))
	defer wakeSrv.Close()

	sleepCfg := srvCfg("sleep", 10, 1, a.URL, "RUNPILOT_TEST_KEY")
	sleepCfg.WakeURL = wakeSrv.URL
	sleepCfg.WakeMAC = "d4:5d:64:57:15:10"

	upCfg := srvCfg("up", 20, 1, a.URL, "RUNPILOT_TEST_KEY")

	st, gw, ts := testEnv(t, []config.Server{upCfg, sleepCfg})

	type wolCall struct{ dst, mac string }
	var calls []wolCall
	gw.wolSend = func(dst, mac string) error {
		calls = append(calls, wolCall{dst, mac})
		return nil
	}

	gw.servers.SetState("sleep", model.ServerSleeping)

	// Внешний абонент занимает слот "up" — обход не срабатывает.
	extLease := model.Lease{SID: "external-001", Server: "up", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginImplicit,
		GrantedAt: time.Now().UTC()}
	if _, err := st.LeaseCreateIfAbsent(extLease, 1, true); err != nil {
		t.Fatalf("внешняя аренда: %v", err)
	}

	sid1 := mkSession(t, st, model.SessionIdle)
	body := chatBody("runpilot", "")
	resp := postOpen(t, ts.URL+"/s/"+sid1+"/v1/chat/completions", body)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("ожидаем 503 (hold timeout), получили %d", resp.StatusCode)
	}

	if wakeCalls != 0 {
		t.Errorf("wake_url вызван (%d) при заданном wake_mac — нарушен приоритет", wakeCalls)
	}
	if len(calls) == 0 {
		t.Fatal("wolSend не вызван")
	}
	if calls[0].mac != sleepCfg.WakeMAC {
		t.Errorf("mac = %q, хочу %q", calls[0].mac, sleepCfg.WakeMAC)
	}
	if calls[0].dst != wol.Broadcast {
		t.Errorf("dst = %q, хочу broadcast %q", calls[0].dst, wol.Broadcast)
	}
	t.Logf("B6 WOL PASS: magic packet %s → %s (wake_url не вызван, wake_url=%d)",
		calls[0].mac, calls[0].dst, wakeCalls)
}

// TestB6SleepingWoLDest — wake_dest перекрывает получателя по умолчанию.
func TestB6SleepingWoLDest(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	t.Setenv("RUNPILOT_TEST_KEY", "secret-key")

	cfg := srvCfg("sleep", 10, 1, a.URL, "RUNPILOT_TEST_KEY")
	cfg.WakeMAC = "d4:5d:64:57:15:10"
	cfg.WakeDest = "192.168.0.255"

	st, gw, ts := testEnv(t, []config.Server{cfg})

	var calls []string
	gw.wolSend = func(dst, mac string) error {
		calls = append(calls, dst)
		return nil
	}
	gw.servers.SetState("sleep", model.ServerSleeping)

	sid1 := mkSession(t, st, model.SessionIdle)
	body := chatBody("runpilot", "")
	resp := postOpen(t, ts.URL+"/s/"+sid1+"/v1/chat/completions", body)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("ожидаем 503 (hold timeout), получили %d", resp.StatusCode)
	}

	if len(calls) == 0 {
		t.Fatal("wolSend не вызван")
	}
	if calls[0] != "192.168.0.255" {
		t.Errorf("dst = %q, хочу 192.168.0.255 (wake_dest)", calls[0])
	}
	t.Logf("B6 WOL-DEST PASS: получатель %s (wake_dest)", calls[0])
}
