package api

// v0.3.9 (п.4.2/4.3): «Слоты» сервера — значение сохраняется через API,
// переживает перезагрузку страницы и рестарт координатора (источник — БД,
// не YAML). Тест: PATCH → GET → «рестарт» (новый процесс поверх той же БД)
// → GET.

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/store"
)

// openStoreAt — store на том же пути (симуляция рестарта процесса).
func slotsRestart(t *testing.T, dbDir string) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(dbDir, "runpilot.db"))
	if err != nil {
		t.Fatalf("restart store: %v", err)
	}
	return st
}

// getServerSlots — GET /api/v1/servers/{name} → Slots.
func getServerSlots(t *testing.T, ts *httptest.Server, name string) int {
	t.Helper()
	resp, err := http.Get(ts.URL + "/api/v1/servers/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET = %d (тело %s)", resp.StatusCode, raw)
	}
	var c struct {
		Slots int `json:"slots"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("GET тело: %v (%s)", err, raw)
	}
	return c.Slots
}

func TestServerSlotsPersistAcrossRestart(t *testing.T) {
	dbDir := t.TempDir()
	st, err := store.Open(filepath.Join(dbDir, "runpilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	clk := clock.NewReal()
	hub := NewHub(clk)
	srv := NewServer(cfg, st, hub, clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { _ = st.Close() })

	// Создание с 1 слотом.
	code, _ := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers", map[string]any{
		"name": "srv-slots", "slots": 1,
	})
	if code != http.StatusCreated {
		t.Fatalf("POST = %d, хочу 201", code)
	}
	if got := getServerSlots(t, ts, "srv-slots"); got != 1 {
		t.Fatalf("после создания Slots = %d, хочу 1", got)
	}

	// PATCH → 2 слота (сохранение через API).
	code, _ = doJSON(t, http.MethodPatch, ts.URL+"/api/v1/servers/srv-slots",
		map[string]any{"slots": 2})
	if code != http.StatusOK {
		t.Fatalf("PATCH = %d, хочу 200", code)
	}
	// GET: значение сохранено (переживает перезагрузку страницы — тот же GET).
	if got := getServerSlots(t, ts, "srv-slots"); got != 2 {
		t.Fatalf("после PATCH Slots = %d, хочу 2", got)
	}
	// В БД 2.
	if c, err := st.GetServer("srv-slots"); err != nil || c.Slots != 2 {
		t.Fatalf("в БД Slots = %+v %v, хочу 2", c.Slots, err)
	}

	// «Рестарт координатора»: новый процесс поверх той же БД. Серверы
	// читаются из таблицы server (serve.go: ListServers → cfg.Servers).
	st.Close()
	st2 := slotsRestart(t, dbDir)
	defer st2.Close()
	if err := st2.LoadWorkingInto(cfg); err != nil {
		t.Fatal(err)
	}
	if servers, err := st2.ListServers(); err == nil && len(servers) > 0 {
		cfg.Servers = servers
	}
	srv2 := NewServer(cfg, st2, NewHub(clk), clk,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts2 := httptest.NewServer(srv2.Handler())
	defer ts2.Close()
	if got := getServerSlots(t, ts2, "srv-slots"); got != 2 {
		t.Fatalf("после рестарта Slots = %d, хочу 2 (не сохранилось)", got)
	}
}
