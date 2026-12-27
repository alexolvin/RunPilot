package api

// Ограничение мощности GPU (v0.3.30): nvidia-smi запускается на узле с
// картами, а не на координаторе (до v0.3.30 команда выполнялась локально на
// координаторе, где nvidia-smi и карты отсутствуют — ограничение не
// применялось). Здесь: маршрутизация команды узлу через hub + выбор
// узла-исполнителя по gpu_server (ТЗ v0.3.71 2.1, gpuExecNode).

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"runpilot/internal/proto"

	"github.com/gorilla/websocket"
)

// fakeGPUNode — узел на WS: пишет команды gpu_power_limit в got, отвечает
// GPU_POWER_SET (паттерн TestHubDispatchRoundTrip).
type fakeGPUNode struct {
	conn *websocket.Conn
	got  chan proto.Msg
}

// dialFakeGPUNode — узел на WS с gpu_server=gpuServer: пишет команды
// gpu_power_limit в got, отвечает GPU_POWER_SET (паттерн
// TestHubDispatchRoundTrip).
func dialFakeGPUNode(t *testing.T, ts *httptest.Server, gpuServer string) *fakeGPUNode {
	t.Helper()
	return dialFakeGPUNodeAs(t, ts, "h1", "127.0.0.1", gpuServer)
}

// dialFakeGPUNodeAs — узел на WS с указанными host, HostIP и gpu_server
// (hello). gpuServer "" — узел gpu_server не объявляет.
func dialFakeGPUNodeAs(t *testing.T, ts *httptest.Server, host, hostIP, gpuServer string) *fakeGPUNode {
	t.Helper()
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	f := &fakeGPUNode{conn: conn, got: make(chan proto.Msg, 8)}
	hello := proto.New(proto.KindHello)
	hello.Host, hello.HostIP = host, hostIP
	hello.GpuServer = gpuServer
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
// ограничением: команда уходит узлу-исполнителю (gpu_server = имя сервера,
// ТЗ v0.3.71 2.1), watts = значение из запроса; PATCH 0 — сброс (watts=0).
func TestServerGpuPowerLimitRoutedToNode(t *testing.T) {
	ts, _, _ := testServer(t)
	f := dialFakeGPUNode(t, ts, "srv-pw")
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

// ТЗ v0.3.71 Т7: выбор исполнителя (gpuExecNode — единый выбор
// applyGpuPowerLimit и dispatchVllm): ни одного узла, один, два; узел с
// тем же IP без gpu_server не выбирается; при дублях команда не
// отправляется, ошибка называет причину и оба узла (порядок — сортировка
// по ID).
func TestT7GpuExecutorSelection(t *testing.T) {
	// a: узел один с gpu_server — команда уходит именно ему.
	{
		ts, _, _ := testServer(t)
		f := dialFakeGPUNode(t, ts, "srv-a")
		// Регистрация узла асинхронна: ждём её до POST — иначе
		// applyGpuPowerLimit выполнится до попадания узла в реестр
		// и команда потеряется (повторного применения в тесте нет:
		// ReapplyGpuPower срабатывает на первом KindPanes, а фейковый
		// узел шлёт только hello).
		waitGPUServers(t, ts, 1)
		code, _ := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers", map[string]any{
			"Name":               "srv-a",
			"Upstreams":          map[string]any{"OpenAI": map[string]any{"URL": "http://10.9.9.9:8004"}},
			"GpuPowerLimitWatts": 300,
		})
		if code != http.StatusCreated {
			t.Fatalf("a: POST = %d, хочу 201", code)
		}
		if m := f.waitPower(t); m.GPUPowerWatts != 300 {
			t.Fatalf("a: watts = %d, хочу 300", m.GPUPowerWatts)
		}
	}
	// b: узел с тем же IP, что и хост апстрима, но без gpu_server —
	// НЕ выбирается (gpuNodeFor v0.3.30 выбирал его по HostIP):
	// сервер сохраняется, команда никуда не уходит.
	{
		ts, _, _ := testServer(t)
		f := dialFakeGPUNodeAs(t, ts, "h1", "10.9.9.9", "")
		code, _ := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers", map[string]any{
			"Name":               "srv-b",
			"Upstreams":          map[string]any{"OpenAI": map[string]any{"URL": "http://10.9.9.9:8004"}},
			"GpuPowerLimitWatts": 300,
		})
		if code != http.StatusCreated {
			t.Fatalf("b: POST = %d, хочу 201 (сервер сохраняется)", code)
		}
		select {
		case m := <-f.got:
			t.Fatalf("b: узел без gpu_server получил команду %v (watts=%d)", m.Type, m.GPUPowerWatts)
		case <-time.After(300 * time.Millisecond):
		}
	}
	// c: ни одного узла — сервер сохраняется (WARN), ошибки нет.
	{
		ts, _, _ := testServer(t)
		code, _ := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers", map[string]any{
			"Name":               "srv-c",
			"Upstreams":          map[string]any{"OpenAI": map[string]any{"URL": "http://10.9.9.9:8004"}},
			"GpuPowerLimitWatts": 300,
		})
		if code != http.StatusCreated {
			t.Fatalf("c: POST = %d, хочу 201", code)
		}
	}
	// d: два узла с одним gpu_server — команда не отправляется ни одному;
	// ошибка (dispatchVllm через POST /vllm) называет причину и оба узла,
	// порядок — сортировка по ID (детерминизм).
	{
		ts, _, _ := testServer(t)
		f2 := dialFakeVllmNodeAs(t, ts, "h2", "srv-d")
		f1 := dialFakeVllmNodeAs(t, ts, "h1", "srv-d")
		waitGPUServers(t, ts, 2)
		if code, _ := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers", map[string]any{
			"Name": "srv-d",
		}); code != http.StatusCreated {
			t.Fatalf("d: POST = %d, хочу 201", code)
		}
		code, m := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers/srv-d/vllm",
			map[string]any{"action": "stop"})
		if code != http.StatusBadGateway || m["code"] != "NODE_UNREACHABLE" {
			t.Fatalf("d: %d %v, хочу 502 NODE_UNREACHABLE", code, m)
		}
		if !strings.Contains(m["detail"], "h1") || !strings.Contains(m["detail"], "h2") {
			t.Fatalf("d: detail = %q, хочу упоминание обоих узлов", m["detail"])
		}
		if strings.Index(m["detail"], "h1") > strings.Index(m["detail"], "h2") {
			t.Fatalf("d: порядок узлов в ошибке недетерминирован: %q", m["detail"])
		}
		for _, f := range []*fakeVllmNode{f1, f2} {
			select {
			case got := <-f.got:
				t.Fatalf("d: узел получил команду при дублях: %v", got.Type)
			case <-time.After(300 * time.Millisecond):
			}
		}
	}
}