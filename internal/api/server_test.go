package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/store"

	"github.com/gorilla/websocket"
)

// testServer — координатор на tmp-БД без токена.
func testServer(t *testing.T) (*httptest.Server, *store.Store, *Hub) {
	t.Helper()
	dbDir := t.TempDir()
	st, err := store.Open(filepath.Join(dbDir, "runpilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Defaults()
	clk := clock.NewReal()
	hub := NewHub(clk)
	srv := NewServer(cfg, st, hub, clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, st, hub
}

// task 4: client.coordinator (конфиг узла в install.sh / шаблоне) формируется из
// coordinator.bind + api_port (requestBaseNoPath). ТЗ: bind=203.0.113.99 →
// http://203.0.113.99:<api_port>.
func TestRequestBaseNoPathBindAPIPort(t *testing.T) {
	_, st, hub := testServer(t)
	cfg := config.Defaults()
	cfg.Coordinator.Bind = "203.0.113.99"
	cfg.Coordinator.APIPort = 8788
	srv := NewServer(cfg, st, hub, clock.NewReal(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if got := srv.requestBaseNoPath(); got != "http://203.0.113.99:8788" {
		t.Errorf("requestBaseNoPath()=%q, хочу http://203.0.113.99:8788 (bind:api_port)", got)
	}
}

// TestAuthFailLogging — W11 доп-3, п.4: каждый отказ авторизации (401/403)
// логируется одной строкой: адрес клиента, путь, тип токена. Значение токена
// в журнал не пишется.
func TestAuthFailLogging(t *testing.T) {
	t.Setenv("RUNPILOT_TOKEN", "test-operator-token")
	dbDir := t.TempDir()
	st, err := store.Open(filepath.Join(dbDir, "runpilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Defaults()
	clk := clock.NewReal()
	hub := NewHub(clk)
	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, nil))
	srv := NewServer(cfg, st, hub, clk, log)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// Неверный (неизвестный) токен → 401 + лог.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/state", nil)
	req.Header.Set("Authorization", "Bearer wrong-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("статус=%d, хочу 401", resp.StatusCode)
	}
	out := logBuf.String()
	for _, want := range []string{
		"отказ авторизации", "token_type=неизвестный", "path=/api/v1/state",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("лог не содержит %q:\n%s", want, out)
		}
	}
	// Значение токена не в логе.
	if strings.Contains(out, "test-operator-token") {
		t.Errorf("лог содержит значение токена:\n%s", out)
	}

	// Без токена → 401 + token_type=отсутствует.
	logBuf.Reset()
	resp2, err := http.Get(ts.URL + "/api/v1/state")
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("статус без токена=%d, хочу 401", resp2.StatusCode)
	}
	if !strings.Contains(logBuf.String(), "token_type=отсутствует") {
		t.Errorf("лог без токена не содержит token_type=отсутствует:\n%s", logBuf.String())
	}
}

// doJSON — POST/PATCH JSON; возвращает статус и code/detail/sid из тела.
func doJSON(t *testing.T, method, url string, body any) (int, map[string]string) {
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
	var bodyOut struct {
		SID    string `json:"sid"`
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	json.Unmarshal(raw, &bodyOut)
	m := map[string]string{"code": bodyOut.Code, "detail": bodyOut.Detail}
	if bodyOut.SID != "" {
		m["sid"] = bodyOut.SID
	}
	return out.StatusCode, m
}

func TestRunNameInUseLive(t *testing.T) {
	ts, _, _ := testServer(t)
	body := map[string]any{"name": "proj", "host": "h1", "host_ip": "127.0.0.1", "profile": "qwen"}
	status, m := doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	if status != http.StatusCreated {
		t.Fatalf("первый run: %d %v", status, m)
	}
	status, m = doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	if status != http.StatusConflict || m["code"] != "NAME_IN_USE" {
		t.Fatalf("повторный run: %d %v, хочу 409 NAME_IN_USE", status, m)
	}
}

func TestRunNameInUseGoneWithinRetention(t *testing.T) {
	ts, st, _ := testServer(t)
	body := map[string]any{"name": "proj", "host": "h1", "host_ip": "127.0.0.1", "profile": "qwen"}
	status, m := doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	if status != http.StatusCreated {
		t.Fatalf("первый run: %d %v", status, m)
	}
	first := m["sid"]
	// GONE «сейчас» — имя занято до retention.
	if err := st.SetSessionState(first, model.SessionGone, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	status, m = doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	if status != http.StatusConflict || m["code"] != "NAME_IN_USE" {
		t.Fatalf("GONE в retention: %d %v, хочу 409 NAME_IN_USE", status, m)
	}
	if !strings.Contains(m["detail"], first) {
		t.Fatalf("в сообщении должен быть sid старой записи %s: %q", first, m["detail"])
	}
	// GONE старше retention (7 дней по умолчанию) → имя свободно.
	old := time.Now().UTC().AddDate(0, 0, -8)
	if err := st.SetSessionState(first, model.SessionGone, "", old); err != nil {
		t.Fatal(err)
	}
	status, m = doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	if status != http.StatusCreated {
		t.Fatalf("GONE старше retention: %d %v, хочу 201", status, m)
	}
}

func TestRunBadAgent(t *testing.T) {
	ts, _, _ := testServer(t)
	body := map[string]any{"name": "p", "host": "h", "host_ip": "127.0.0.1", "profile": "claude"}
	status, m := doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	if status != http.StatusBadRequest || m["code"] != "BAD_AGENT" {
		t.Fatalf("%d %v, хочу 400 BAD_AGENT", status, m)
	}
}

// wsURL — ws-адрес координатора из http-адреса.
func wsURL(httpURL string) string {
	return "ws" + strings.TrimPrefix(httpURL, "http") + "/api/v1/node"
}

// expectClosed — соединение закрыто с кодом протокольной ошибки.
func expectClosed(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	_, data, err := conn.ReadMessage()
	var cerr *websocket.CloseError
	if errors.As(err, &cerr) {
		if cerr.Code != websocket.CloseProtocolError {
			t.Fatalf("код закрытия = %d, хочу %d", cerr.Code, websocket.CloseProtocolError)
		}
		return
	}
	if err != nil {
		t.Fatalf("ожидал close: %v", err)
	}
	if len(data) >= 2 {
		code := int(data[0])<<8 | int(data[1])
		if code != websocket.CloseProtocolError {
			t.Fatalf("код закрытия = %d, хочу %d", code, websocket.CloseProtocolError)
		}
		return
	}
	t.Fatalf("close без кода: %v", data)
}

// W9 доп-3c: hello-ответ — config с model_alias/gateway_url (эндпоинт
// qwen code); узел по нему приводит ~/.qwen/settings.json в порядок.
func TestNodeHelloSendsConfigWithModelAlias(t *testing.T) {
	ts, _, _ := testServer(t)
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	m := proto.New(proto.KindHello)
	m.Host, m.HostIP = "h1", "127.0.0.1"
	if err := conn.WriteJSON(m); err != nil {
		t.Fatal(err)
	}
	// Первый ответ координатора — config.
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var got proto.Msg
	if err := conn.ReadJSON(&got); err != nil {
		t.Fatalf("ожидал config после hello: %v", err)
	}
	if got.Type != proto.KindConfig {
		t.Fatalf("первый ответ = %s, хочу config", got.Type)
	}
	if got.ModelAlias != "qwen3.6-27b" {
		t.Fatalf("model_alias=%q, хочу qwen3.6-27b", got.ModelAlias)
	}
	if got.GatewayURL == "" {
		t.Fatal("gateway_url пуст, а должен быть из конфига")
	}
}

// TestNodeVersionMismatchNoAutoUpdate — W12 (ТЗ 14: «Автообновления aqm нет»):
// несовпадение версий узла и координатора → авто-self-update НЕТ (только WARN).
// После hello узел получает config + exec_roots, но НЕ update.
func TestNodeVersionMismatchNoAutoUpdate(t *testing.T) {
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
	srv.SetVersion("77e9550")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	m := proto.New(proto.KindHello)
	m.Host, m.HostIP = "h1", "127.0.0.1"
	m.RUNPILOTVersion = "d96bf26" // другая версия → раньше шло авто-self-update
	if err := conn.WriteJSON(m); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var got proto.Msg
	if err := conn.ReadJSON(&got); err != nil {
		t.Fatalf("ожидал config после hello: %v", err)
	}
	if got.Type != proto.KindConfig {
		t.Fatalf("первый ответ = %s, хочу config", got.Type)
	}
	// Авто-self-update НЕТ: среди следующих сообщений нет update.
	_ = conn.SetReadDeadline(time.Now().Add(800 * time.Millisecond))
	for i := 0; i < 5; i++ {
		if err := conn.ReadJSON(&got); err != nil {
			break // timeout — сообщений больше нет
		}
		if got.Type == proto.KindUpdate {
			t.Fatalf("получил update после hello (автообновление!), хочу только WARN")
		}
	}
}

func TestNodeWSUnknownProtoClosed(t *testing.T) {
	ts, _, _ := testServer(t)
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	m := proto.New(proto.KindHello)
	m.Proto = 999
	m.Host, m.HostIP = "h1", "127.0.0.1"
	if err := conn.WriteJSON(m); err != nil {
		t.Fatal(err)
	}
	expectClosed(t, conn)
}

func TestNodeWSHostIPMismatchClosed(t *testing.T) {
	ts, _, _ := testServer(t)
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	m := proto.New(proto.KindHello)
	m.Host, m.HostIP = "h1", "10.9.9.9" // не совпадает с удалённым адресом
	if err := conn.WriteJSON(m); err != nil {
		t.Fatal(err)
	}
	expectClosed(t, conn)
}

func TestNodePaneFlow(t *testing.T) {
	ts, _, hub := testServer(t)
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	m := proto.New(proto.KindHello)
	m.Host, m.HostIP, m.RUNPILOTVersion = "h1", "127.0.0.1", "0.2.0"
	if err := conn.WriteJSON(m); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, ok := hub.Node("h1"); !ok {
		t.Fatal("узел не зарегистрирован после hello")
	}

	// pane → hub с received_at координатора.
	before := time.Now()
	pm := proto.PaneOf(proto.Pane{PaneID: "%42", SID: "S1", State: "IDLE", Hash: 7})
	if err := conn.WriteJSON(pm); err != nil {
		t.Fatal(err)
	}
	var info *PaneInfo
	ok := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if info, ok = hub.Pane(model.PaneKeyOf("h1", "%42")); ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !ok {
		t.Fatal("pane не пришёл в hub")
	}
	if info.ReceivedAt.Before(before.Add(-time.Second)) || info.ReceivedAt.After(time.Now().Add(time.Second)) {
		t.Fatalf("received_at = %s вне разумного окна", info.ReceivedAt)
	}

	// state содержит снимок.
	resp, err := http.Get(ts.URL + "/api/v1/state")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st State
	json.NewDecoder(resp.Body).Decode(&st)
	if len(st.Panes) != 1 || st.Panes[0].Pane.PaneID != "%42" {
		t.Fatalf("state.panes = %+v", st.Panes)
	}
}

// TestHubDispatchRoundTrip — координатор → узел (WS) → reply, полный путь:
// /api/v1/internal/dispatch → hub.Dispatch → WS → reply → ответ HTTP.
func TestHubDispatchRoundTrip(t *testing.T) {
	ts, _, hub := testServer(t)
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	hello := proto.New(proto.KindHello)
	hello.Host, hello.HostIP = "h1", "127.0.0.1"
	if err := conn.WriteJSON(hello); err != nil {
		t.Fatal(err)
	}
	pane := proto.PaneOf(proto.Pane{PaneID: "%7", SID: "S7", State: "IDLE", Hash: 1})
	if err := conn.WriteJSON(pane); err != nil {
		t.Fatal(err)
	}

	// Фейковый узел: dispatch → reply SENT.
	go func() {
		for {
			var m proto.Msg
			if err := conn.ReadJSON(&m); err != nil {
				return
			}
			if m.Type != proto.KindDispatch {
				continue
			}
			reply := proto.New(proto.KindReply)
			reply.CmdID, reply.Result = m.CmdID, "SENT"
			if err := conn.WriteJSON(reply); err != nil {
				return
			}
		}
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := hub.PaneBySID("S7"); ok {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	body := map[string]any{"sid": "S7", "mode": "submit"}
	data, _ := json.Marshal(body)
	resp, err := http.Post(ts.URL+"/api/v1/internal/dispatch",
		"application/json", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("dispatch: %d %s", resp.StatusCode, raw)
	}
	var out struct {
		Result string `json:"result"`
		Detail string `json:"detail"`
		RTTMS  int64  `json:"rtt_ms"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	if out.Result != "SENT" {
		t.Fatalf("result = %s, хочу SENT", out.Result)
	}
	if out.RTTMS < 0 || out.RTTMS > 5000 {
		t.Fatalf("rtt_ms = %d, вне разумного", out.RTTMS)
	}
}

// test=true и каталог вне /mdisk/myhub/test → 400 DIR_FORBIDDEN (run).
func TestRunTestDirForbidden(t *testing.T) {
	ts, st, hub := testServer(t)
	hub.Register(&NodeInfo{Host: "h1", OsUser: "osuser", TestDirs: []string{"/mdisk/myhub/test"}})
	// test=true, dir вне /mdisk/myhub/test → 400.
	body := map[string]any{"name": "test-run", "host": "h1:osuser", "host_ip": "127.0.0.1", "profile": "qwen", "test": true, "dir": "/mdisk/myhub/RunPilot"}
	status, m := doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	if status != http.StatusBadRequest || m["code"] != "DIR_FORBIDDEN" {
		t.Fatalf("run test=true dir=/mdisk/myhub/RunPilot = %d %v, хочу 400 DIR_FORBIDDEN", status, m)
	}
	// Сессия не должна быть создана.
	if live, err := st.FindLiveByName("test-run"); err == nil && live.SID != "" {
		t.Error("test-run: сессия не должна быть создана")
	}
	// test=true, dir=/mdisk/myhub/test → 201.
	body = map[string]any{"name": "test-run-ok", "host": "h1:osuser", "host_ip": "127.0.0.1", "profile": "qwen", "test": true, "dir": "/mdisk/myhub/test"}
	status, _ = doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	if status != http.StatusCreated {
		t.Fatalf("run test=true dir=/mdisk/myhub/test = %d, хочу 201", status)
	}
	// test=false, dir=/mdisk/myhub/RunPilot → 201 (обычная сессия).
	body = map[string]any{"name": "normal-run", "host": "h1:osuser", "host_ip": "127.0.0.1", "profile": "qwen", "dir": "/mdisk/myhub/RunPilot"}
	status, _ = doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	if status != http.StatusCreated {
		t.Fatalf("run test=false dir=/mdisk/myhub/RunPilot = %d, хочу 201", status)
	}
}

// Пустой Dir у тестовой сессии (run) → 400 DIR_REQUIRED.
func TestRunTestSessionEmptyDir(t *testing.T) {
	ts, _, hub := testServer(t)
	hub.Register(&NodeInfo{Host: "h1", OsUser: "osuser", TestDirs: []string{"/mdisk/myhub/test"}})
	// test=true, dir="" → 400 DIR_REQUIRED.
	body := map[string]any{"name": "test-empty", "host": "h1:osuser", "host_ip": "127.0.0.1", "profile": "qwen", "test": true, "dir": ""}
	status, m := doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	if status != http.StatusBadRequest || m["code"] != "DIR_REQUIRED" {
		t.Fatalf("run test=true dir='': %d %v, хочу 400 DIR_REQUIRED", status, m)
	}
	// Тестовое имя (pref "a4-"), dir="" → 400 DIR_REQUIRED.
	body = map[string]any{"name": "a4-empty", "host": "h1:osuser", "host_ip": "127.0.0.1", "profile": "qwen", "dir": ""}
	status, m = doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	if status != http.StatusBadRequest || m["code"] != "DIR_REQUIRED" {
		t.Fatalf("run name=a4-* dir='': %d %v, хочу 400 DIR_REQUIRED", status, m)
	}
}

// Тестовое имя без test=true (run) → проверка каталога как тестовая.
func TestRunTestNameWithoutFlag(t *testing.T) {
	ts, st, hub := testServer(t)
	hub.Register(&NodeInfo{Host: "h1", OsUser: "osuser", TestDirs: []string{"/mdisk/myhub/test"}})
	// name="test-noflag" (pref "test-"), test=false, dir вне TestDirs → 400 DIR_FORBIDDEN.
	body := map[string]any{"name": "test-noflag", "host": "h1:osuser", "host_ip": "127.0.0.1", "profile": "qwen", "dir": "/mdisk/myhub/RunPilot"}
	status, m := doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	if status != http.StatusBadRequest || m["code"] != "DIR_FORBIDDEN" {
		t.Fatalf("run name=test-* dir=вне: %d %v, хочу 400 DIR_FORBIDDEN", status, m)
	}
	if live, err := st.FindLiveByName("test-noflag"); err == nil && live.SID != "" {
		t.Error("test-noflag: сессия не должна быть создана")
	}
}

// Неподключённый узел (run) → 503 NO_NODE.
func TestRunNonExistentNode(t *testing.T) {
	ts, _, _ := testServer(t)
	body := map[string]any{"name": "test-nx", "host": "ghost:osuser", "host_ip": "127.0.0.1", "profile": "qwen", "test": true, "dir": "/mdisk/myhub/test"}
	status, m := doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	if status != http.StatusServiceUnavailable || m["code"] != "NO_NODE" {
		t.Fatalf("run host=ghost:osuser: %d %v, хочу 503 NO_NODE", status, m)
	}
}

// v0.3.61: пустой сегмент пути (клиент не передал параметр) — 400 с путём
// в detail. До этого ServeMux канонизировал «//» в «/» и запрос попадал на
// соседний маршрут (GET /api/v1/sessions/peek → PATCH|DELETE /sessions/{t})
// — внешний клиент моста видел 405 Method Not Allowed без причины.
func TestEmptyPathSegmentGivesReason(t *testing.T) {
	ts, _, _ := testServer(t)

	// http.Get следует за редиректами: до правки здесь был 307 → 405.
	resp, err := http.Get(ts.URL + "/api/v1/sessions//peek?n=15")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("код = %d, хочу 400", resp.StatusCode)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["code"] != "BAD_REQUEST" ||
		!strings.Contains(body["detail"], "/api/v1/sessions//peek") {
		t.Fatalf("тело = %v, хочу BAD_REQUEST с исходным путём в detail", body)
	}

	// Одинарный слэш — поведение не изменилось: GET на /sessions/{t} не
	// зарегистрирован (маршрут только PATCH|DELETE) → 405.
	resp2, err := http.Get(ts.URL + "/api/v1/sessions/peek")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("код = %d, хочу 405 (маршрут {t} без GET)", resp2.StatusCode)
	}
}
