package api

// Ограничение мощности GPU (v0.3.30): nvidia-smi запускается на узле с
// картами, а не на координаторе (до v0.3.30 команда выполнялась локально на
// координаторе, где nvidia-smi и карты отсутствуют — ограничение не
// применялось). Здесь: маршрутизация команды узлу через hub + разрешение
// узла (телеметрия → HostIP апстрима).

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/proto"
	"runpilot/internal/store"

	"github.com/gorilla/websocket"
)

// fakeGPUNode — узел на WS: пишет команды gpu_power_limit в got, отвечает
// GPU_POWER_SET (паттерн TestHubDispatchRoundTrip).
type fakeGPUNode struct {
	conn *websocket.Conn
	got  chan proto.Msg
}

func dialFakeGPUNode(t *testing.T, ts *httptest.Server) *fakeGPUNode {
	t.Helper()
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	f := &fakeGPUNode{conn: conn, got: make(chan proto.Msg, 8)}
	hello := proto.New(proto.KindHello)
	hello.Host, hello.HostIP = "h1", "127.0.0.1"
	if err := conn.WriteJSON(hello); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			var m proto.Msg
			if err := conn.ReadJSON(&m); err != nil {
				return
			}
			if m.Type != proto.KindGPUPowerLimit {
				continue
			}
			f.got <- m
			reply := proto.New(proto.KindReply)
			reply.CmdID, reply.Result = m.CmdID, proto.ResGPUPowerSet
			if err := conn.WriteJSON(reply); err != nil {
				return
			}
		}
	}()
	return f
}

// waitPower — дождаться следующей команды gpu_power_limit узла.
func (f *fakeGPUNode) waitPower(t *testing.T) proto.Msg {
	t.Helper()
	select {
	case m := <-f.got:
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("gpu_power_limit не пришёл узлу")
		return proto.Msg{}
	}
}

// TestServerGpuPowerLimitRoutedToNode — создание и PATCH сервера с
// ограничением: команда уходит узлу с картами (телеметрия SetGPU),
// watts = значение из запроса; PATCH 0 — сброс (watts=0).
func TestServerGpuPowerLimitRoutedToNode(t *testing.T) {
	ts, _, hub := testServer(t)
	hub.SetGPU("srv-pw", "h1", []proto.GPUCard{{Index: 0, PowerW: 10}})
	f := dialFakeGPUNode(t, ts)
	code, _ := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers", map[string]any{
		"Name": "srv-pw",
		"Upstreams": map[string]any{
			"OpenAI": map[string]any{"URL": "http://10.9.9.9:8004"},
		},
		"GpuPowerLimitWatts": 300,
	})
	if code != http.StatusCreated {
		t.Fatalf("POST = %d, хочу 201", code)
	}
	if m := f.waitPower(t); m.GPUPowerWatts != 300 {
		t.Fatalf("watts = %d, хочу 300", m.GPUPowerWatts)
	}
	code, _ = doJSON(t, http.MethodPatch, ts.URL+"/api/v1/servers/srv-pw",
		map[string]any{"gpu_power_limit_watts": 0})
	if code != http.StatusOK {
		t.Fatalf("PATCH = %d, хочу 200", code)
	}
	if m := f.waitPower(t); m.GPUPowerWatts != 0 {
		t.Fatalf("после PATCH watts = %d, хочу 0 (сброс)", m.GPUPowerWatts)
	}
	// PATCH с тем же значением — повторное применение (идемпотентно):
	// ранее не применённый лимит должен примениться заново без смены числа
	// (владелец 2026-12-11: сохранение того же значения ничего не делало).
	code, _ = doJSON(t, http.MethodPatch, ts.URL+"/api/v1/servers/srv-pw",
		map[string]any{"gpu_power_limit_watts": 0})
	if code != http.StatusOK {
		t.Fatalf("PATCH = %d, хочу 200", code)
	}
	if m := f.waitPower(t); m.GPUPowerWatts != 0 {
		t.Fatalf("watts после PATCH с тем же значением = %d, хочу 0 (повтор)", m.GPUPowerWatts)
	}
}

// TestServerGpuPowerLimitNoNode — узла с картами нет: сервер сохраняется
// (201), команда никуда не уходит (WARN), ошибки нет.
func TestServerGpuPowerLimitNoNode(t *testing.T) {
	ts, _, _ := testServer(t)
	code, _ := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers", map[string]any{
		"Name": "srv-ghost",
		"Upstreams": map[string]any{
			"OpenAI": map[string]any{"URL": "http://10.9.9.9:8004"},
		},
		"GpuPowerLimitWatts": 300,
	})
	if code != http.StatusCreated {
		t.Fatalf("POST = %d, хочу 201", code)
	}
}

// TestGPUNodeFor — разрешение узла: телеметрия (SetGPU) приоритетнее;
// иначе узел с HostIP = хост апстрима сервера; нет узла — false.
func TestGPUNodeFor(t *testing.T) {
	dbDir := t.TempDir()
	st, err := store.Open(filepath.Join(dbDir, "runpilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Defaults()
	hub := NewHub(clock.NewReal())
	srv := NewServer(cfg, st, hub, clock.NewReal(),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	c := config.Server{Name: "srv-x"}
	if _, ok := srv.gpuNodeFor(c); ok {
		t.Fatal("узлов нет — должен быть false")
	}
	hub.Register(&NodeInfo{Host: "h1", HostIP: "10.9.9.9"})
	c.Upstreams.OpenAI.URL = "http://10.9.9.9:8004"
	if id, ok := srv.gpuNodeFor(c); !ok || id != "h1" {
		t.Fatalf("fallback HostIP: %q %v, хочу h1 true", id, ok)
	}
	hub.SetGPU("srv-x", "h2", []proto.GPUCard{{Index: 0, PowerW: 5}})
	if id, ok := srv.gpuNodeFor(c); !ok || id != "h2" {
		t.Fatalf("телеметрия: %q %v, хочу h2 true", id, ok)
	}
}