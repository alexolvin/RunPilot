package gateway

// v0.3.12: выборка слота неявной выдачи — первый непокрытый действующими
// арендами слот 1..Slots, а не «число аренд + 1». Prod-находка 2026-12-05
// (docs/evidence/v0.3.12/7.6-prod-finding.md): дубль-аренда srv-a слот 2
// (PartyPad + BotBoss-B) — старая формула предполагала последовательное
// занятие слотов; при «слот 2 занят, слот 1 свободен» выдавала слот 2.

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/store"
	"runpilot/internal/testutil/fakellm"
)

// TestImplicitGrantFirstFreeSlot — кодерный путь (правило 3 resolvePass):
// непоследовательное занятие, занятые 1+2, RECOVERING на слоте.
func TestImplicitGrantFirstFreeSlot(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	t.Setenv("RUNPILOT_TEST_KEY", "k")
	st, _, ts := testEnv(t, []config.Server{srvCfg("a", 10, 3, a.URL, "RUNPILOT_TEST_KEY")})

	// Слот 2 занят, слот 1 свободен — выдача обязана взять слот 1
	// («число аренд + 1» вернул бы 2 — дубль-аренда).
	h1 := mkSession(t, st, model.SessionIdle)
	if _, err := st.LeaseCreate(model.Lease{
		SID: h1, Server: "a", Slot: 2, State: model.LeaseActive,
		Origin: model.LeaseOriginImplicit, GrantedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	s1 := mkSession(t, st, model.SessionIdle)
	resp, _ := postJSON(t, ts.URL+"/s/"+s1+"/v1/chat/completions", chatBody("runpilot", ""))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("захват: %d", resp.StatusCode)
	}
	l1, err := st.LeaseGet(s1)
	if err != nil {
		t.Fatal(err)
	}
	if l1.Slot != 1 {
		t.Fatalf("непоследовательное занятие: слот %d, хочу 1 (слот 2 занят; «число+1» дал бы 2 — дубль)", l1.Slot)
	}

	// Слоты 1 и 2 заняты → слот 3.
	s2 := mkSession(t, st, model.SessionIdle)
	resp, _ = postJSON(t, ts.URL+"/s/"+s2+"/v1/chat/completions", chatBody("runpilot", ""))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("захват 2: %d", resp.StatusCode)
	}
	l2, err := st.LeaseGet(s2)
	if err != nil {
		t.Fatal(err)
	}
	if l2.Slot != 3 {
		t.Fatalf("слоты 1+2 заняты: слот %d, хочу 3", l2.Slot)
	}

	// RECOVERING тоже занимает слот (набор состояний проверки ёмкости):
	// снять s1/s2, RECOVERING-аренда на слот 1 → следующая выдача на слот 3
	// (старая формула: счётчик PENDING/ACTIVE = 1 → слот 2 — занят).
	_ = st.LeaseRelease(s1, "TURN_DONE", time.Now().UTC())
	_ = st.LeaseRelease(s2, "TURN_DONE", time.Now().UTC())
	h2 := mkSession(t, st, model.SessionIdle)
	if _, err := st.LeaseCreate(model.Lease{
		SID: h2, Server: "a", Slot: 1, State: model.LeaseRecovering,
		Origin: model.LeaseOriginImplicit, GrantedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	s3 := mkSession(t, st, model.SessionIdle)
	resp, _ = postJSON(t, ts.URL+"/s/"+s3+"/v1/chat/completions", chatBody("runpilot", ""))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("захват 3: %d", resp.StatusCode)
	}
	l3, err := st.LeaseGet(s3)
	if err != nil {
		t.Fatal(err)
	}
	if l3.Slot != 3 {
		t.Fatalf("RECOVERING на слоте 1: слот %d, хочу 3 (старая формула: счётчик=1 → слот 2)", l3.Slot)
	}
}

// TestAPIGrantFirstFreeSlot — путь API-клиента (grantAPI): та же формула,
// что и в кодерной ветке (общий firstFreeSlot).
func TestAPIGrantFirstFreeSlot(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	t.Setenv("RUNPILOT_TEST_KEY", "k")
	st, _, ts := testEnv(t, []config.Server{srvCfg("a", 10, 3, a.URL, "RUNPILOT_TEST_KEY")})

	// Слот 2 занят — выдача API-клиенту обязана взять слот 1.
	h := mkSession(t, st, model.SessionIdle)
	if _, err := st.LeaseCreate(model.Lease{
		SID: h, Server: "a", Slot: 2, State: model.LeaseActive,
		Origin: model.LeaseOriginImplicit, GrantedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	key, err := st.CreateApiClient(store.ApiClient{
		Name: "slotpicker", Enabled: true, MaxHoldSec: 1, StickyIdleSec: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"any","max_tokens":10}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("API-захват: %d: %s", resp.StatusCode, raw)
	}
	l, err := st.LeaseGet(store.APISessionSID("slotpicker"))
	if err != nil {
		t.Fatal(err)
	}
	if l.Slot != 1 {
		t.Fatalf("API-захват: слот %d, хочу 1 (слот 2 занят; старая формула — 2)", l.Slot)
	}
}

// TestAPIGrantOverbookLeastLoaded — владелец 2026-12-23: realtime
// API-клиент выдаётся при заполненных слотах — на сервер с меньшей
// нагрузкой (b: 1 аренда против a: 2), слот сверх всех занятых; batch-
// клиент при полных серверах по-прежнему уходит в удержание (503) —
// сверх слотов ему не выдаётся.
func TestAPIGrantOverbookLeastLoaded(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	t.Setenv("RUNPILOT_TEST_KEY", "k")
	st, _, ts := testEnv(t, []config.Server{
		srvCfg("a", 10, 1, a.URL, "RUNPILOT_TEST_KEY"),
		srvCfg("b", 5, 1, a.URL, "RUNPILOT_TEST_KEY"),
	})

	// Сервер a: 2 аренды (нагрузка 2; оба слота заняты — второй сверх
	// настроенных); сервер b: 1 аренда (нагрузка 1, слот 1 занят).
	// Оба сервера полны — свободных слотов нет.
	for _, f := range []struct {
		server string
		slot   int
	}{{"a", 1}, {"a", 2}, {"b", 1}} {
		s := mkSession(t, st, model.SessionRunning)
		if _, err := st.LeaseCreate(model.Lease{
			SID: s, Server: f.server, Slot: f.slot, State: model.LeaseActive,
			Origin: model.LeaseOriginImplicit, GrantedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	post := func(name string, class model.QueueClass) *http.Response {
		key, err := st.CreateApiClient(store.ApiClient{
			Name: name, Enabled: true, Class: class, MaxHoldSec: 1, StickyIdleSec: 20,
		})
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions",
			strings.NewReader(`{"model":"any","max_tokens":10}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Realtime — сразу, на меньшей нагрузке (b), слот сверх занятых (2).
	resp := post("rt-overbook", model.ClassRealtime)
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		t.Fatalf("realtime API: %d: %s", resp.StatusCode, raw)
	}
	resp.Body.Close()
	l, err := st.LeaseGet(store.APISessionSID("rt-overbook"))
	if err != nil {
		t.Fatal(err)
	}
	if l.Server != "b" || l.Slot != 2 {
		t.Fatalf("сервер=%s слот=%d — хочу b/2 (меньшая нагрузка; сверх занятых)", l.Server, l.Slot)
	}

	// Batch — сервера полны: удержание истекло (503), сверх слотов не
	// выдаётся (прежнее поведение).
	resp = post("bg-hold", model.ClassBatch)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("batch API: %d — хочу 503 (удержание, свободных слотов нет)", resp.StatusCode)
	}
}