package api

// vllm_control (фаза 1 объединения RunPilot и скрипта vllm, владелец
// 2026-12-14): маршрутизация команд узлу сервера + guard активных ходов
// (start/stop при активных ходах — 409 SERVER_BUSY, autostop разрешён).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/scheduler"
	"runpilot/internal/store"

	"github.com/gorilla/websocket"
)

// fakeVllmNode — узел на WS: пишет команды vllm_control в got, отвечает
// VLLM_OK с профилями (паттерн dialFakeGPUNode). fail — ответить
// VLLM_FAILED (фаза 4: тест восстановления drain при отказе узла).
type fakeVllmNode struct {
	conn *websocket.Conn
	got  chan proto.Msg
	fail bool
}

func dialFakeVllmNode(t *testing.T, ts *httptest.Server) *fakeVllmNode {
	t.Helper()
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	f := &fakeVllmNode{conn: conn, got: make(chan proto.Msg, 8)}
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
			if m.Type != proto.KindVllmControl {
				continue
			}
			f.got <- m
			reply := proto.New(proto.KindReply)
			reply.CmdID, reply.Result = m.CmdID, proto.ResVllmOK
			if f.fail {
				reply.Result = proto.ResVllmFailed
				reply.Detail = "команда отклонена узлом"
			}
			reply.VllmProfiles = []string{"p1", "p2"}
			reply.VllmActive = "p1"
			reply.VllmStatus = "active model: model"
			// Фаза 2: дисплей autostop (минуты + сервис) — в каждом ответе.
			reply.VllmAutostopMinutes = 30
			reply.VllmAutostopService = "active"
			// Предложение C: телеметрия — unix-время последнего запроса.
			reply.VllmLastRequestTs = 1765786550
			if err := conn.WriteJSON(reply); err != nil {
				return
			}
		}
	}()
	return f
}

// wait — дождаться следующей команды vllm_control узла.
func (f *fakeVllmNode) wait(t *testing.T) proto.Msg {
	t.Helper()
	select {
	case m := <-f.got:
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("vllm_control не пришёл узлу")
		return proto.Msg{}
	}
}

// createVllmServer — сервер в БД + телеметрия GPU на узел h1 + узел на WS.
func createVllmServer(t *testing.T) (*httptest.Server, *fakeVllmNode) {
	t.Helper()
	ts, _, hub := testServer(t)
	hub.SetGPU("srv-vl", "h1", []proto.GPUCard{{Index: 0, PowerW: 10}})
	f := dialFakeVllmNode(t, ts)
	code, m := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers", map[string]any{
		"Name": "srv-vl",
		"Upstreams": map[string]any{
			"OpenAI": map[string]any{"URL": "http://10.9.9.9:8004"},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("POST /servers = %d %v, хочу 201", code, m)
	}
	return ts, f
}

// GET /servers/{name}/vllm — статус: действие status дошло до узла,
// профили/активный/вывод — в ответе.
func TestServerVllmStatusRoutedToNode(t *testing.T) {
	ts, f := createVllmServer(t)
	var out map[string]any
	getJSON(t, ts.URL+"/api/v1/servers/srv-vl/vllm", &out)
	if m := f.wait(t); m.VllmAction != "status" {
		t.Fatalf("действие узлу = %q, хочу status", m.VllmAction)
	}
	if out["active"] != "p1" {
		t.Errorf("active = %v, хочу p1", out["active"])
	}
	profiles, _ := out["profiles"].([]any)
	if len(profiles) != 2 {
		t.Errorf("profiles = %v, хочу 2 имени", out["profiles"])
	}
	if out["status"] != "active model: model" {
		t.Errorf("status = %v", out["status"])
	}
}

// Фаза 2: GET-ответ содержит дисплей autostop (минуты + сервис узла).
func TestServerVllmStatusAutostopDisplay(t *testing.T) {
	ts, f := createVllmServer(t)
	var out map[string]any
	getJSON(t, ts.URL+"/api/v1/servers/srv-vl/vllm", &out)
	if m := f.wait(t); m.VllmAction != "status" {
		t.Fatalf("действие узлу = %q, хочу status", m.VllmAction)
	}
	if out["autostop_minutes"] != float64(30) {
		t.Errorf("autostop_minutes = %v, хочу 30", out["autostop_minutes"])
	}
	if out["autostop_service"] != "active" {
		t.Errorf("autostop_service = %v, хочу active", out["autostop_service"])
	}
	// Предложение C: телеметрия последнего запроса — unix-время в ответе.
	if out["last_request_ts"] != float64(1765786550) {
		t.Errorf("last_request_ts = %v, хочу 1765786550", out["last_request_ts"])
	}
}

// POST /servers/{name}/vllm start — действие+профиль дошли до узла.
func TestServerVllmControlStartRoutedToNode(t *testing.T) {
	ts, f := createVllmServer(t)
	code, m := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers/srv-vl/vllm",
		map[string]any{"action": "start", "profile": "p2"})
	if code != http.StatusOK {
		t.Fatalf("POST vllm = %d %v, хочу 200", code, m)
	}
	got := f.wait(t)
	if got.VllmAction != "start" || got.VllmProfile != "p2" {
		t.Fatalf("узлу = %+v, хочу start/p2", got)
	}
}

// Балансирующие отказы API: неизвестное действие, start без профиля,
// минуты autostop вне диапазона, несуществующий сервер.
func TestServerVllmControlBadRequests(t *testing.T) {
	ts, _ := createVllmServer(t)
	cases := []struct {
		path string
		body map[string]any
		code string
	}{
		{"/api/v1/servers/srv-vl/vllm", map[string]any{"action": "reload"}, "BAD_ACTION"},
		{"/api/v1/servers/srv-vl/vllm", map[string]any{"action": "start"}, "BAD_PROFILE"},
		{"/api/v1/servers/srv-vl/vllm", map[string]any{"action": "switch"}, "BAD_PROFILE"},
		{"/api/v1/servers/srv-vl/vllm", map[string]any{"action": "autostop", "minutes": 1441}, "BAD_MINUTES"},
		{"/api/v1/servers/srv-vl/vllm", map[string]any{"action": "autostop", "minutes": -1}, "BAD_MINUTES"},
		{"/api/v1/servers/srv-ghost/vllm", map[string]any{"action": "stop"}, "NOT_FOUND"},
	}
	for _, c := range cases {
		code, m := doJSON(t, http.MethodPost, ts.URL+c.path, c.body)
		if code != http.StatusBadRequest && code != http.StatusNotFound {
			t.Fatalf("%v: код = %d %v", c.body, code, m)
		}
		if m["code"] != c.code {
			t.Fatalf("%v: code = %q, хочу %q", c.body, m["code"], c.code)
		}
	}
}

// Guard активных ходов: start при ACTIVE аренде — 409 SERVER_BUSY (до
// диспатча); autostop при активных ходах разрешён (запросы не трогает —
// диспатч уходит, узла нет → 502, а не 409).
func TestServerVllmControlBusyGuard(t *testing.T) {
	dbDir := t.TempDir()
	st, err := store.Open(filepath.Join(dbDir, "runpilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Defaults()
	clk := clock.NewReal()
	srv := NewServer(cfg, st, NewHub(clk), clk,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	sch := scheduler.New(scheduler.Options{
		Cfg: cfg, Store: st, Clk: clk,
		Servers: &apiFakeServers{list: []scheduler.ServerView{{
			Name: "srv-vl", Priority: 1, Slots: 3,
			State: model.ServerUp, OccupiesSlot: true,
		}}},
		Panes: &apiFakePanes{},
		Dispatch: func(context.Context, model.PaneKey, proto.Msg) (proto.Msg, error) {
			return proto.Msg{}, errors.New("dispatch отключён в тесте")
		},
		ResumeText:      "continue",
		NoAsyncDispatch: true,
	})
	srv.SetScheduler(sch)
	if err := st.UpsertServer(config.Server{Name: "srv-vl", Slots: 3}, clk.Now()); err != nil {
		t.Fatal(err)
	}
	addLeasedSession(t, st, "busy-1", "srv-vl", 1, model.SessionRunning)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	code, m := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers/srv-vl/vllm",
		map[string]any{"action": "start", "profile": "p1"})
	if code != http.StatusConflict || m["code"] != "SERVER_BUSY" {
		t.Fatalf("start при активных ходах: %d %v, хочу 409 SERVER_BUSY", code, m)
	}
	code, m = doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers/srv-vl/vllm",
		map[string]any{"action": "stop"})
	if code != http.StatusConflict || m["code"] != "SERVER_BUSY" {
		t.Fatalf("stop при активных ходах: %d %v, хочу 409 SERVER_BUSY", code, m)
	}
	// Фаза 4: switch при активных ходах — тот же guard (drain не выставлен:
	// отказ до диспатча).
	code, m = doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers/srv-vl/vllm",
		map[string]any{"action": "switch", "profile": "p1"})
	if code != http.StatusConflict || m["code"] != "SERVER_BUSY" {
		t.Fatalf("switch при активных ходах: %d %v, хочу 409 SERVER_BUSY", code, m)
	}
	code, _ = doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers/srv-vl/vllm",
		map[string]any{"action": "autostop", "minutes": 30})
	if code != http.StatusBadGateway {
		t.Fatalf("autostop при активных ходах: %d, хочу 502 (guard не сработал, узла нет)", code)
	}
}

// doJSONFull — POST JSON; статус и полное тело (map[string]any): doJSON
// достаёт только code/detail/sid, а switch-тестам нужно поле drained.
func doJSONFull(t *testing.T, method, url string, body any) (int, map[string]any) {
	t.Helper()
	data, _ := json.Marshal(body)
	resp, err := http.NewRequest(method, url, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	out, err := http.DefaultClient.Do(resp)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Body.Close()
	raw, _ := io.ReadAll(out.Body)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("тело не JSON: %v", err)
	}
	return out.StatusCode, m
}

// apiFakeVllmReg — serverReg для тестов switch (фаза 4): состояние
// реестра и готовность гейта. health — atomic: читается горупиной
// watchSwitchReady параллельно с тестом.
type apiFakeVllmReg struct {
	state  model.ServerState
	health atomic.Bool
}

func (f *apiFakeVllmReg) AddOrUpdate(config.Server) error  { return nil }
func (f *apiFakeVllmReg) Remove(string)                    {}
func (f *apiFakeVllmReg) StateOf(string) model.ServerState { return f.state }
func (f *apiFakeVllmReg) HealthOK(string, context.Context) bool {
	return f.health.Load()
}

// vllmSwitchEnv — координатор + узел на WS + сервер в БД с телеметрией GPU
// и journal drain'ов (serverReg + serverDrain подставлены). Темпы
// наблюдения готовности — константы (5 с): тесты ждут реальный тик.
func vllmSwitchEnv(t *testing.T) (*httptest.Server, *fakeVllmNode, *apiFakeVllmReg, chan bool) {
	t.Helper()
	dbDir := t.TempDir()
	st, err := store.Open(filepath.Join(dbDir, "runpilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	clk := clock.NewReal()
	hub := NewHub(clk)
	srv := NewServer(config.Defaults(), st, hub, clk,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	hub.SetGPU("srv-vl", "h1", []proto.GPUCard{{Index: 0, PowerW: 10}})
	f := dialFakeVllmNode(t, ts)
	if err := st.UpsertServer(config.Server{
		Name:      "srv-vl",
		Slots:     3,
		Upstreams: config.Upstreams{OpenAI: config.UpstreamOpenAI{URL: "http://10.9.9.9:8004"}},
	}, clk.Now()); err != nil {
		t.Fatal(err)
	}
	reg := &apiFakeVllmReg{state: model.ServerUp}
	srv.SetServerReg(reg)
	drainCh := make(chan bool, 8)
	srv.SetServerDrain(func(_ string, on bool) error {
		drainCh <- on
		return nil
	})
	return ts, f, reg, drainCh
}

// Фаза 4: switch — drain on до диспатча, узлу уходит start с профилем,
// после готовности гейта (health) drain снят watchSwitchReady.
func TestServerVllmSwitchDrainThenSwitch(t *testing.T) {
	ts, f, reg, drainCh := vllmSwitchEnv(t)
	code, m := doJSONFull(t, http.MethodPost, ts.URL+"/api/v1/servers/srv-vl/vllm",
		map[string]any{"action": "switch", "profile": "p2"})
	if code != http.StatusOK {
		t.Fatalf("POST vllm switch = %d %v, хочу 200", code, m)
	}
	if m["drained"] != true || m["action"] != "switch" {
		t.Fatalf("ответ = %v, хочу action=switch drained=true", m)
	}
	if got := f.wait(t); got.VllmAction != "start" || got.VllmProfile != "p2" {
		t.Fatalf("узлу = %+v, хочу start/p2", got)
	}
	select {
	case on := <-drainCh:
		if !on {
			t.Fatal("первый журнал drain = false, хочу true (drain до диспатча)")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("drain on не выставлен")
	}
	reg.health.Store(true)
	select {
	case on := <-drainCh:
		if on {
			t.Fatal("второй журнал drain = true, хочу false (drain снят после готовности)")
		}
	case <-time.After(2 * vllmSwitchPollInterval + time.Second):
		t.Fatal("drain не снят после готовности гейта")
	}
}

// Фаза 4: отказ узла при switch — 502 VLLM_FAILED и восстановленный drain
// (сервер возвращается в выдачу: модель не перезагружалась).
func TestServerVllmSwitchNodeFailRestoresDrain(t *testing.T) {
	ts, f, _, drainCh := vllmSwitchEnv(t)
	f.fail = true
	code, m := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers/srv-vl/vllm",
		map[string]any{"action": "switch", "profile": "p2"})
	if code != http.StatusBadGateway || m["code"] != "VLLM_FAILED" {
		t.Fatalf("switch при отказе узла: %d %v, хочу 502 VLLM_FAILED", code, m)
	}
	var journal []bool
	deadline := time.Now().Add(2 * time.Second)
	for len(journal) < 2 && time.Now().Before(deadline) {
		select {
		case on := <-drainCh:
			journal = append(journal, on)
		case <-time.After(50 * time.Millisecond):
		}
	}
	if len(journal) != 2 || journal[0] != true || journal[1] != false {
		t.Fatalf("журнал drain = %v, хочу [true false] (выставлен и восстановлен)", journal)
	}
}

// Фаза 4: сервер уже в DRAINING (оператор) — switch не трогает его drain:
// ни drain on, ни последующий drain off (наблюдение готовности не запускается).
func TestServerVllmSwitchAlreadyDraining(t *testing.T) {
	ts, f, reg, drainCh := vllmSwitchEnv(t)
	reg.state = model.ServerDraining
	reg.health.Store(true)
	code, m := doJSONFull(t, http.MethodPost, ts.URL+"/api/v1/servers/srv-vl/vllm",
		map[string]any{"action": "switch", "profile": "p2"})
	if code != http.StatusOK {
		t.Fatalf("POST vllm switch = %d %v, хочу 200", code, m)
	}
	if m["drained"] != false {
		t.Fatalf("drained = %v, хочу false (чужой drain не снимается)", m["drained"])
	}
	if got := f.wait(t); got.VllmAction != "start" {
		t.Fatalf("узлу = %+v, хочу start", got)
	}
	select {
	case on := <-drainCh:
		t.Fatalf("журнал drain = %v, хочу пусто (drain оператора не тронут)", on)
	case <-time.After(300 * time.Millisecond):
	}
}

// Узла с сервером нет — 502 NODE_UNREACHABLE (сервер при этом существует).
func TestServerVllmNoNode(t *testing.T) {
	ts, _, _ := testServer(t)
	code, _ := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers", map[string]any{
		"Name": "srv-ghost",
		"Upstreams": map[string]any{
			"OpenAI": map[string]any{"URL": "http://10.9.9.9:8004"},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("POST /servers = %d, хочу 201", code)
	}
	code, m := doJSON(t, http.MethodPost, ts.URL+"/api/v1/servers/srv-ghost/vllm",
		map[string]any{"action": "stop"})
	if code != http.StatusBadGateway || m["code"] != "NODE_UNREACHABLE" {
		t.Fatalf("без узла: %d %v, хочу 502 NODE_UNREACHABLE", code, m)
	}
}
