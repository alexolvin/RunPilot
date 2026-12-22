package api

// 8.3 X1 / 5.4: pane_gone дельта, сверка с БД (потерянные сессии),
// DELETE GONE-сессий и adopt открытых tmux-панелей.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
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

// unmanagedTestServer — координатор с планировщиком (нужен для GONE-переходов).
func unmanagedTestServer(t *testing.T) (*httptest.Server, *store.Store, *Server, *Hub) {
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
	sch := scheduler.New(scheduler.Options{
		Cfg: cfg, Store: st, Clk: clk,
		Servers: &apiFakeServers{}, Panes: &apiFakePanes{},
		Dispatch: func(context.Context, model.PaneKey, proto.Msg) (proto.Msg, error) {
			return proto.Msg{}, errors.New("off")
		},
		ResumeText: "continue", NoAsyncDispatch: true,
	})
	srv.SetScheduler(sch)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, st, srv, hub
}

// waitForState — ожидание состояния сессии в БД.
func waitForState(t *testing.T, st *store.Store, sid string, want model.SessionState) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rec, err := st.GetSession(sid)
		if err == nil && rec.State == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	rec, _ := st.GetSession(sid)
	t.Fatalf("сессия %s: state=%v, хочу %v", sid, rec.State, want)
}

func seedSession(t *testing.T, st *store.Store, sid, name, host string, state model.SessionState) {
	t.Helper()
	now := time.Now().UTC()
	if err := st.CreateSession(store.SessionRecord{
		SID: sid, Name: name, Host: host, HostIP: "127.0.0.1",
		Profile: "qwen", State: state, StateChangedAt: now,
		Class: model.ClassNormal, ConstraintKind: model.ConstraintNone,
		CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

// TestOnPaneGone — дельта узла: снимок снят, сессия → GONE.
func TestOnPaneGone(t *testing.T) {
	_, st, srv, hub := unmanagedTestServer(t)
	seedSession(t, st, "SG1", "gone1", "h1", model.SessionIdle)
	hub.SetPane("h1", proto.Pane{PaneID: "%42", SID: "SG1", State: "IDLE"})
	srv.onPaneGone("h1", "%42", "")
	if _, ok := hub.Pane(model.PaneKeyOf("h1", "%42")); ok {
		t.Fatal("снимок панели остался после pane_gone")
	}
	waitForState(t, st, "SG1", model.SessionGone)
}

// TestApplyPanesReconciliation — «потерянная сессия» (ocNextLife): координатор
// перезапустился, полный список пришёл без панели, hub её не знал — БД-сверка
// ведёт запись в GONE.
func TestApplyPanesReconciliation(t *testing.T) {
	_, st, srv, _ := unmanagedTestServer(t)
	seedSession(t, st, "LOST", "lost", "h1", model.SessionIdle)
	// Полный список узла: панель сессии отсутствует (hub пуст).
	srv.applyPanes("h1", nil, map[string]string{"": proto.SocketScanOK})
	waitForState(t, st, "LOST", model.SessionGone)
}

// TestApplyPanesOldNodeNoGone — узел старой версии (SocketScans нет, nil):
// сверка сессию не завершает (v0.3.68, ТЗ 1.6).
func TestApplyPanesOldNodeNoGone(t *testing.T) {
	_, st, srv, _ := unmanagedTestServer(t)
	seedSession(t, st, "OLD", "old", "h1", model.SessionIdle)
	srv.applyPanes("h1", nil, nil)
	rec, err := st.GetSession("OLD")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != model.SessionIdle {
		t.Fatalf("state=%v, хочу IDLE (узел старой версии — статусов сокета нет)", rec.State)
	}
}

// TestApplyPanesErrorSocketKeeps — сокет в состоянии «ошибка»: панель
// сохранена, сессия не GONE (v0.3.68, ТЗ 1.6).
func TestApplyPanesErrorSocketKeeps(t *testing.T) {
	_, st, srv, hub := unmanagedTestServer(t)
	seedSession(t, st, "ES1", "es1", "h1", model.SessionIdle)
	hub.SetPane("h1", proto.Pane{PaneID: "%60", SID: "ES1", State: "IDLE", Socket: "rp-x"})
	srv.applyPanes("h1", nil, map[string]string{"rp-x": proto.SocketScanError})
	rec, err := st.GetSession("ES1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State == model.SessionGone {
		t.Fatal("сессия GONE при сокете в «ошибке» — панель должна сохраниться")
	}
}

// TestApplyPanesNoServerGoesGone — сокет в состоянии «сервера нет»: панели
// гибнут вместе с сервером → сессия GONE (v0.3.68, ТЗ 1.6).
func TestApplyPanesNoServerGoesGone(t *testing.T) {
	_, st, srv, hub := unmanagedTestServer(t)
	seedSession(t, st, "NS1", "ns1", "h1", model.SessionIdle)
	hub.SetPane("h1", proto.Pane{PaneID: "%61", SID: "NS1", State: "IDLE", Socket: "rp-x"})
	srv.applyPanes("h1", nil, map[string]string{"rp-x": proto.SocketScanNoServer})
	waitForState(t, st, "NS1", model.SessionGone)
}

// TestApplyPanesKeepsLive — панель есть в полном списке → сессия не тронута.
func TestApplyPanesKeepsLive(t *testing.T) {
	_, st, srv, _ := unmanagedTestServer(t)
	seedSession(t, st, "LIVE", "live", "h1", model.SessionIdle)
	srv.applyPanes("h1", []proto.Pane{{PaneID: "%50", SID: "LIVE", State: "IDLE"}}, map[string]string{"": proto.SocketScanOK})
	rec, err := st.GetSession("LIVE")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != model.SessionIdle {
		t.Fatalf("state=%v, хочу IDLE (панель в списке)", rec.State)
	}
}

// TestSessionDelete — DELETE только для GONE.
func TestSessionDelete(t *testing.T) {
	ts, st, _, _ := unmanagedTestServer(t)
	seedSession(t, st, "DL1", "del1", "h1", model.SessionIdle)
	// Не-GONE → 409.
	status, m := doJSON(t, "DELETE", ts.URL+"/api/v1/sessions/DL1", nil)
	if status != http.StatusConflict || m["code"] != "NOT_GONE" {
		t.Fatalf("не-GONE: %d %v, хочу 409 NOT_GONE", status, m)
	}
	_ = st.SetSessionState("DL1", model.SessionGone, "", time.Now().UTC())
	status, _ = doJSON(t, "DELETE", ts.URL+"/api/v1/sessions/DL1", nil)
	if status != http.StatusOK {
		t.Fatalf("GONE: %d, хочу 200", status)
	}
	if _, err := st.GetSession("DL1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("запись осталась: %v", err)
	}
	// Повторный DELETE → 404.
	status, _ = doJSON(t, "DELETE", ts.URL+"/api/v1/sessions/DL1", nil)
	if status != http.StatusNotFound {
		t.Fatalf("повтор: %d, хочу 404", status)
	}
}

// waitNode — дождаться регистрации узла в hub (hello асинхронно).
func waitNode(t *testing.T, hub *Hub, host string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := hub.Node(host); ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("узел %s не зарегистрирован", host)
}

// fakeNodeAdopt — WS-узел, отвечающий на команды (KindAdopt → result).
func fakeNodeAdopt(t *testing.T, ts *httptest.Server, host, result string) {
	t.Helper()
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	hello := proto.New(proto.KindHello)
	hello.Host, hello.HostIP = host, "127.0.0.1"
	if err := conn.WriteJSON(hello); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			var m proto.Msg
			if err := conn.ReadJSON(&m); err != nil {
				return
			}
			if m.Type != proto.KindAdopt {
				continue
			}
			reply := proto.New(proto.KindReply)
			reply.CmdID, reply.Result = m.CmdID, result
			if err := conn.WriteJSON(reply); err != nil {
				return
			}
		}
	}()
}

// TestAdoptEndpoint — adopt UNMANAGED-панели: сессия создана, 200 + sid.
func TestAdoptEndpoint(t *testing.T) {
	ts, st, _, hub := unmanagedTestServer(t)
	fakeNodeAdopt(t, ts, "h1", proto.ResAdopted)
	waitNode(t, hub, "h1")
	hub.SetUnmanaged("h1", []proto.UnmanagedPane{
		{PaneID: "%30", Session: "manproj", Dir: "~/proj", Socket: "default"},
	})
	body := bytes.NewReader(nil)
	req, err := http.NewRequest(http.MethodPost,
		ts.URL+"/api/v1/unmanaged/h1/"+url.PathEscape("%30")+"/adopt", body)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("adopt: %d %s", resp.StatusCode, raw)
	}
	var out struct {
		SID  string `json:"sid"`
		Name string `json:"name"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	if out.SID == "" || out.Name != "manproj" {
		t.Fatalf("ответ: %+v (name должен быть manproj)", out)
	}
	rec, err := st.GetSession(out.SID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != model.SessionIdle || rec.Host != "h1" || rec.Name != "manproj" {
		t.Fatalf("запись: %+v", rec)
	}
}

// TestAdoptEndpointNotIdle — кодер в панели не в простое → 409 NOT_IDLE.
func TestAdoptEndpointNotIdle(t *testing.T) {
	ts, _, _, hub := unmanagedTestServer(t)
	fakeNodeAdopt(t, ts, "h1", proto.ResNotIdle)
	waitNode(t, hub, "h1")
	hub.SetUnmanaged("h1", []proto.UnmanagedPane{{PaneID: "%30", Session: "m"}})
	resp, err := http.Post(ts.URL+"/api/v1/unmanaged/h1/"+url.PathEscape("%30")+"/adopt",
		"application/json", bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("NOT_IDLE: %d %s, хочу 409", resp.StatusCode, raw)
	}
}

// TestAdoptEndpointUnknownPane — панели нет в живом списке → 404.
func TestAdoptEndpointUnknownPane(t *testing.T) {
	ts, _, _, hub := unmanagedTestServer(t)
	fakeNodeAdopt(t, ts, "h1", proto.ResAdopted)
	waitNode(t, hub, "h1")
	resp, err := http.Post(ts.URL+"/api/v1/unmanaged/h1/"+url.PathEscape("%99")+"/adopt",
		"application/json", bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("неизвестная панель: %d, хочу 404", resp.StatusCode)
	}
}

// capNode — WS-узел с настраиваемыми ответами (v0.3.68, ТЗ 1.9):
// KindAdopt → adoptResult (+ записи разговоров), KindRestore → restoreResult
// (Detail = "%40"). Команды узел пишет в каналы (buffered — тест читает
// после HTTP-ответа).
type capNode struct {
	adopted  chan proto.Msg
	restored chan proto.Msg
}

func newCapNode(t *testing.T, ts *httptest.Server, host, adoptResult, restoreResult string) *capNode {
	t.Helper()
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	hello := proto.New(proto.KindHello)
	hello.Host, hello.HostIP = host, "127.0.0.1"
	if err := conn.WriteJSON(hello); err != nil {
		t.Fatal(err)
	}
	c := &capNode{
		adopted:  make(chan proto.Msg, 4),
		restored: make(chan proto.Msg, 4),
	}
	go func() {
		for {
			var m proto.Msg
			if err := conn.ReadJSON(&m); err != nil {
				return
			}
			switch m.Type {
			case proto.KindAdopt:
				c.adopted <- m
				reply := proto.New(proto.KindReply)
				reply.CmdID, reply.Result = m.CmdID, adoptResult
				reply.Chats = []proto.ChatRecord{{File: "new.jsonl", Size: 20}}
				if err := conn.WriteJSON(reply); err != nil {
					return
				}
			case proto.KindRestore:
				c.restored <- m
				reply := proto.New(proto.KindReply)
				reply.CmdID, reply.Result = m.CmdID, restoreResult
				reply.Detail = "%40"
				if err := conn.WriteJSON(reply); err != nil {
					return
				}
			}
		}
	}()
	return c
}

// TestAdoptEndpointResumeID — v0.3.68 (ТЗ 1.9, дефект 1): «Сохранить
// контекст» (дефолт, пустое тело) — идентификатор берётся из аргументов
// кодера (ResumeID снимка) → узел получает QwenSessionID = resume_id;
// запись сессии — с pane_id, tmux_session и qwen_session_id.
func TestAdoptEndpointResumeID(t *testing.T) {
	ts, st, _, hub := unmanagedTestServer(t)
	cn := newCapNode(t, ts, "h1", proto.ResAdopted, "")
	waitNode(t, hub, "h1")
	hub.SetUnmanaged("h1", []proto.UnmanagedPane{
		{PaneID: "%30", Session: "manproj", Dir: "~/proj", ResumeID: "uuid-ctx"},
	})
	status, m := doJSONFull(t, http.MethodPost,
		ts.URL+"/api/v1/unmanaged/h1/"+url.PathEscape("%30")+"/adopt", nil)
	if status != http.StatusOK {
		t.Fatalf("adopt: %d %v, хочу 200", status, m)
	}
	select {
	case am := <-cn.adopted:
		if am.QwenSessionID != "uuid-ctx" {
			t.Fatalf("узел получил QwenSessionID = %q, хочу uuid-ctx (resume_id)", am.QwenSessionID)
		}
		if am.Fresh {
			t.Fatal("узел получил Fresh — «Сохранить контекст» не fresh")
		}
	default:
		t.Fatal("узел не получил команду adopt")
	}
	rec, err := st.GetSession(m["sid"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if rec.QwenSessionID != "uuid-ctx" || rec.PaneID != "%30" || rec.TmuxSession != "manproj" {
		t.Fatalf("запись: %+v, хочу qwen_session_id=uuid-ctx pane_id=%%30 tmux_session=manproj", rec)
	}
}

// TestAdoptEndpointFresh — v0.3.68 (ТЗ 1.9, дефект 1): «Начать заново»
// (fresh=true) — идентификатор НЕ берётся из аргументов кодера: узел
// получает пустой QwenSessionID (respawn без --resume).
func TestAdoptEndpointFresh(t *testing.T) {
	ts, _, _, hub := unmanagedTestServer(t)
	cn := newCapNode(t, ts, "h1", proto.ResAdopted, "")
	waitNode(t, hub, "h1")
	hub.SetUnmanaged("h1", []proto.UnmanagedPane{
		{PaneID: "%30", Session: "manproj", Dir: "~/proj", ResumeID: "uuid-ctx"},
	})
	status, _ := doJSONFull(t, http.MethodPost,
		ts.URL+"/api/v1/unmanaged/h1/"+url.PathEscape("%30")+"/adopt",
		map[string]any{"fresh": true})
	if status != http.StatusOK {
		t.Fatalf("adopt: %d, хочу 200", status)
	}
	select {
	case am := <-cn.adopted:
		if am.QwenSessionID != "" {
			t.Fatalf("узел получил QwenSessionID = %q — «Начать заново» без идентификатора", am.QwenSessionID)
		}
		if !am.Fresh {
			t.Fatal("узел не получил Fresh")
		}
	default:
		t.Fatal("узел не получил команду adopt")
	}
}

// TestAdoptEndpointContextUnknown — v0.3.68 (ТЗ 1.9, дефект 1):
// идентификатора нет → 409 CONTEXT_UNKNOWN + записи разговоров каталога
// (выбор владельца; та же ветка, что restore, ТЗ 1.8).
func TestAdoptEndpointContextUnknown(t *testing.T) {
	ts, _, _, hub := unmanagedTestServer(t)
	newCapNode(t, ts, "h1", proto.ResContextUnknown, "")
	waitNode(t, hub, "h1")
	hub.SetUnmanaged("h1", []proto.UnmanagedPane{
		{PaneID: "%30", Session: "manproj", Dir: "~/proj"},
	})
	status, m := doJSONFull(t, http.MethodPost,
		ts.URL+"/api/v1/unmanaged/h1/"+url.PathEscape("%30")+"/adopt", nil)
	if status != http.StatusConflict || m["code"] != "CONTEXT_UNKNOWN" {
		t.Fatalf("adopt: %d %v, хочу 409 CONTEXT_UNKNOWN", status, m)
	}
	chats, _ := m["chats"].([]any)
	if len(chats) != 1 {
		t.Fatalf("chats = %v, хочу 1 запись разговора", m["chats"])
	}
	first, _ := chats[0].(map[string]any)
	if first["file"] != "new.jsonl" {
		t.Fatalf("chats[0] = %v, хочу new.jsonl", first)
	}
}

// TestAdoptEndpointRestoreViaGatewaySID — v0.3.68 (ТЗ 1.9, дефект 3): sid
// в адресе шлюза кодера принадлежит GONE-сессии → кнопка выполняет
// «Восстановить» (1.8) вместо adopt: узел получает KindRestore, ответ —
// restored:true, новая сессия не создаётся.
func TestAdoptEndpointRestoreViaGatewaySID(t *testing.T) {
	ts, st, _, hub := unmanagedTestServer(t)
	cn := newCapNode(t, ts, "h1", proto.ResAdopted, proto.ResRespawned)
	waitNode(t, hub, "h1")
	seedSession(t, st, "SG1", "manproj", "h1", model.SessionGone)
	if err := st.UpdateSessionPane("SG1", "manproj", "%40", "", 0); err != nil {
		t.Fatal(err)
	}
	hub.SetUnmanaged("h1", []proto.UnmanagedPane{
		{PaneID: "%30", Session: "manproj", Dir: "~/proj", GatewaySID: "SG1"},
	})
	status, m := doJSONFull(t, http.MethodPost,
		ts.URL+"/api/v1/unmanaged/h1/"+url.PathEscape("%30")+"/adopt", nil)
	if status != http.StatusOK {
		t.Fatalf("adopt: %d %v, хочу 200", status, m)
	}
	if m["restored"] != true || m["sid"] != "SG1" {
		t.Fatalf("ответ: %v, хочу restored=true sid=SG1", m)
	}
	select {
	case rm := <-cn.restored:
		if rm.SID != "SG1" {
			t.Fatalf("узел получил restore SID = %q, хочу SG1", rm.SID)
		}
	default:
		t.Fatal("узел не получил команду restore")
	}
	select {
	case am := <-cn.adopted:
		t.Fatalf("выполнен adopt (%+v) — нужен restore вместо adopt", am)
	default:
	}
}

// TestAdoptEndpointFields — v0.3.68 (ТЗ 1.9, дефект 2): запись сессии
// заполняет все поля — host/os_user (сплит идентичности «host:os_user»),
// pane_id, tmux_session, qwen_session_id.
func TestAdoptEndpointFields(t *testing.T) {
	ts, st, _, hub := unmanagedTestServer(t)
	cn := newCapNode(t, ts, "h1:bot", proto.ResAdopted, "")
	waitNode(t, hub, "h1:bot")
	hub.SetUnmanaged("h1:bot", []proto.UnmanagedPane{
		{PaneID: "%30", Session: "manproj", Dir: "~/proj", ResumeID: "uuid-ctx"},
	})
	status, m := doJSONFull(t, http.MethodPost,
		ts.URL+"/api/v1/unmanaged/h1:bot/"+url.PathEscape("%30")+"/adopt", nil)
	if status != http.StatusOK {
		t.Fatalf("adopt: %d %v, хочу 200", status, m)
	}
	rec, err := st.GetSession(m["sid"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if rec.Host != "h1" || rec.OsUser != "bot" {
		t.Fatalf("host/os_user = %q/%q, хочу h1/bot (сплит «h1:bot»)", rec.Host, rec.OsUser)
	}
	if rec.PaneID != "%30" || rec.TmuxSession != "manproj" || rec.QwenSessionID != "uuid-ctx" {
		t.Fatalf("запись: %+v, хочу pane_id=%%30 tmux_session=manproj qwen_session_id=uuid-ctx", rec)
	}
	if len(cn.adopted) != 1 {
		t.Fatal("узел не получил команду adopt")
	}
}

// TestCmdCloseLostSession — «Закрыть» для потерянной сессии (панели в hub
// нет) → GONE без операции узла.
func TestCmdCloseLostSession(t *testing.T) {
	_, st, srv, _ := unmanagedTestServer(t)
	seedSession(t, st, "CL1", "close1", "h1", model.SessionIdle)
	out, err := srv.newExecutor().Close(context.Background(), "CL1")
	if err != nil {
		t.Fatal(err)
	}
	if out.Code != "OK" {
		t.Fatalf("Close: %+v", out)
	}
	waitForState(t, st, "CL1", model.SessionGone)
}

// TestCmdCloseOwned — «Закрыть» owned-сессию: kill_session на узле → GONE.
func TestCmdCloseOwned(t *testing.T) {
	ts, st, srv, hub := unmanagedTestServer(t)
	// Узел отвечает KILLED на любую панельную команду.
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	hello := proto.New(proto.KindHello)
	hello.Host, hello.HostIP = "h1", "127.0.0.1"
	if err := conn.WriteJSON(hello); err != nil {
		t.Fatal(err)
	}
	seedSession(t, st, "CL2", "close2", "h1", model.SessionIdle)
	hub.SetPane("h1", proto.Pane{PaneID: "%60", SID: "CL2", State: "IDLE"})
	go func() {
		for {
			var m proto.Msg
			if err := conn.ReadJSON(&m); err != nil {
				return
			}
			if m.Type != proto.KindKillSession {
				continue
			}
			reply := proto.New(proto.KindReply)
			reply.CmdID, reply.Result = m.CmdID, proto.ResKilled
			if err := conn.WriteJSON(reply); err != nil {
				return
			}
		}
	}()
	out, err := srv.newExecutor().Close(context.Background(), "CL2")
	if err != nil {
		t.Fatal(err)
	}
	if out.Code != "OK" {
		t.Fatalf("Close: %+v", out)
	}
	waitForState(t, st, "CL2", model.SessionGone)
	if _, ok := hub.PaneBySID("CL2"); ok {
		t.Fatal("снимок панели остался после close")
	}
}

// TestUnmanagedInState — /state несёт секцию unmanaged.
func TestUnmanagedInState(t *testing.T) {
	ts, _, _, hub := unmanagedTestServer(t)
	hub.SetUnmanaged("h1", []proto.UnmanagedPane{{PaneID: "%30", Session: "m"}})
	resp, err := http.Get(ts.URL + "/api/v1/state")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st StateView
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if len(st.Unmanaged) != 1 || st.Unmanaged[0].PaneID != "%30" ||
		st.Unmanaged[0].Host != "h1" {
		t.Fatalf("state.unmanaged = %+v", st.Unmanaged)
	}
}

// fakeNodeKillCoder — WS-узел, отвечающий на KindKillCoderPane → result.
func fakeNodeKillCoder(t *testing.T, ts *httptest.Server, host, result string) {
	t.Helper()
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	hello := proto.New(proto.KindHello)
	hello.Host, hello.HostIP = host, "127.0.0.1"
	if err := conn.WriteJSON(hello); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			var m proto.Msg
			if err := conn.ReadJSON(&m); err != nil {
				return
			}
			if m.Type != proto.KindKillCoderPane {
				continue
			}
			reply := proto.New(proto.KindReply)
			reply.CmdID, reply.Result = m.CmdID, result
			if err := conn.WriteJSON(reply); err != nil {
				return
			}
		}
	}()
}

// TestUnmanagedHideUnhide — «Скрыть»/«Показать»: ignore-правило node+session
// (v0.3.8) + флаг ignored в /state.
func TestUnmanagedHideUnhide(t *testing.T) {
	ts, st, _, hub := unmanagedTestServer(t)
	hub.SetUnmanaged("h1:os", []proto.UnmanagedPane{{PaneID: "%30", Session: "my session"}})
	hide, _ := json.Marshal(map[string]string{"host": "h1:os", "session": "my session"})
	resp, err := http.Post(ts.URL+"/api/v1/unmanaged/hide", "application/json", bytes.NewReader(hide))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("hide: %d", resp.StatusCode)
	}
	if !st.IgnoreMatchSession("h1:os", "my session") {
		t.Fatal("правило node+session не создано")
	}
	// /state помечает панель как скрытую.
	resp2, err := http.Get(ts.URL + "/api/v1/state")
	if err != nil {
		t.Fatal(err)
	}
	var sv StateView
	json.NewDecoder(resp2.Body).Decode(&sv)
	resp2.Body.Close()
	if len(sv.Unmanaged) != 1 || !sv.Unmanaged[0].Ignored {
		t.Fatalf("ignored в /state: %+v", sv.Unmanaged)
	}
	// «Показать» — снять правило.
	unhide, _ := json.Marshal(map[string]string{"host": "h1:os", "session": "my session"})
	resp3, err := http.Post(ts.URL+"/api/v1/unmanaged/unhide", "application/json", bytes.NewReader(unhide))
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("unhide: %d", resp3.StatusCode)
	}
	if st.IgnoreMatchSession("h1:os", "my session") {
		t.Fatal("правило не снято после unhide")
	}
}

// dialFakeNode — WS-узел, зарегистрированный hello-ом; responder вызывается
// на каждое входящее сообщение (capture/ответ — на усмотрение теста).
func dialFakeNode(t *testing.T, ts *httptest.Server, host string, responder func(proto.Msg) proto.Msg) *websocket.Conn {
	t.Helper()
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	hello := proto.New(proto.KindHello)
	hello.Host, hello.HostIP = host, "127.0.0.1"
	if err := conn.WriteJSON(hello); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			var m proto.Msg
			if err := conn.ReadJSON(&m); err != nil {
				return
			}
			reply := responder(m)
			if reply.CmdID == "" {
				continue
			}
			reply.Type = proto.KindReply
			if err := conn.WriteJSON(reply); err != nil {
				return
			}
		}
	}()
	return conn
}

// TestTmuxKillEndpoint — v0.3.65: «Завершить tmux-сессию на узле»
// (POST /api/v1/tmux/kill). Имя занято tmux-сессией без кодера (контекста у
// диалога нет) — координатор шлёт kill_session БЕЗ pane_id (по имени), узел
// отвечает KILLED → 200 {result:"KILLED"}.
func TestTmuxKillEndpoint(t *testing.T) {
	ts, _, _, hub := unmanagedTestServer(t)
	gotKill := make(chan proto.Msg, 4)
	dialFakeNode(t, ts, "h1", func(m proto.Msg) proto.Msg {
		if m.Type != proto.KindKillSession {
			return proto.Msg{}
		}
		gotKill <- m
		reply := proto.New(proto.KindReply)
		reply.CmdID, reply.Result, reply.Detail = m.CmdID, proto.ResKilled, m.TmuxSession
		return reply
	})
	waitNode(t, hub, "h1")
	body, _ := json.Marshal(map[string]string{"host": "h1", "name": "OlvinLab"})
	resp, err := http.Post(ts.URL+"/api/v1/tmux/kill", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Result string `json:"result"`
		Detail string `json:"detail"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || out.Result != "KILLED" || out.Detail != "OlvinLab" {
		t.Fatalf("tmux/kill: %d %+v, хочу 200 {KILLED, OlvinLab}", resp.StatusCode, out)
	}
	select {
	case km := <-gotKill:
		if km.PaneID != "" {
			t.Errorf("kill_session ушёл с pane_id=%q — нужен kill по имени tmux-сессии", km.PaneID)
		}
		if km.TmuxSession != "OlvinLab" {
			t.Errorf("kill_session TmuxSession=%q, хочу OlvinLab", km.TmuxSession)
		}
	default:
		t.Fatal("узел не получил KindKillSession")
	}
}

// TestTmuxKillNoNode — узел не подключён → 503 NODE.
func TestTmuxKillNoNode(t *testing.T) {
	ts, _, _, _ := unmanagedTestServer(t)
	status, m := doJSON(t, "POST", ts.URL+"/api/v1/tmux/kill",
		map[string]string{"host": "ghost", "name": "X"})
	if status != http.StatusServiceUnavailable || m["code"] != "NODE" {
		t.Fatalf("tmux/kill ghost: %d %v, хочу 503 NODE", status, m)
	}
}

// TestTmuxKillBadRequest — host/name обязательны → 400 BAD_REQUEST.
func TestTmuxKillBadRequest(t *testing.T) {
	ts, _, _, _ := unmanagedTestServer(t)
	status, m := doJSON(t, "POST", ts.URL+"/api/v1/tmux/kill", map[string]string{"host": "h1"})
	if status != http.StatusBadRequest || m["code"] != "BAD_REQUEST" {
		t.Fatalf("tmux/kill без name: %d %v, хочу 400 BAD_REQUEST", status, m)
	}
}

// TestReleaseOrphanPanes — v0.3.65: сессия GONE (node_lost по таймауту узла),
// а tmux-панель выжила и всё ещё помечена @runpilot_sid → координатор снимает
// метку (release_pane). Иначе панель-сирота невидима и в управляемых (сессия
// GONE), и в «Вне runpilot» (метка есть), и блокирует одноимённый спавн.
// Панель с живой сессией не тронута; панель с удалённой retention-записью —
// тоже сирота. v0.3.68 (ТЗ 1.7): метка снимается, только если сессию закрыл
// ВЛАДЕЛЕЦ (gone_reason=OWNER) или запись удалена (retention); GONE по
// другой причине (панель пропала) с живой панелью — метка остаётся:
// сессия возвращается операцией «Восстановить» (ТЗ 1.8).
func TestReleaseOrphanPanes(t *testing.T) {
	ts, st, srv, hub := unmanagedTestServer(t)
	gotRelease := make(chan string, 8)
	dialFakeNode(t, ts, "h1", func(m proto.Msg) proto.Msg {
		if m.Type != proto.KindReleasePane {
			return proto.Msg{}
		}
		gotRelease <- m.PaneID
		reply := proto.New(proto.KindReply)
		reply.CmdID, reply.Result = m.CmdID, proto.ResSent
		return reply
	})
	waitNode(t, hub, "h1")
	seedSession(t, st, "GONE1", "orphan", "h1", model.SessionIdle)
	if err := st.SetSessionState("GONE1", model.SessionGone, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	// ТЗ 1.7: сессию закрыл владелец — метка снимается.
	if err := st.SetSessionGoneReason("GONE1", string(model.GoneOwner)); err != nil {
		t.Fatal(err)
	}
	// ТЗ 1.7: GONE по другой причине (панель пропала) — метка остаётся (1.8).
	seedSession(t, st, "GONE2", "other", "h1", model.SessionIdle)
	if err := st.SetSessionState("GONE2", model.SessionGone, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSessionGoneReason("GONE2", string(model.GonePaneGone)); err != nil {
		t.Fatal(err)
	}
	seedSession(t, st, "LIVE1", "live", "h1", model.SessionIdle)
	srv.applyPanes("h1", []proto.Pane{
		{PaneID: "%7", SID: "GONE1", State: "UNKNOWN"},
		{PaneID: "%8", SID: "LIVE1", State: "IDLE"},
		{PaneID: "%9", SID: "DELETED", State: "UNKNOWN"}, // запись удалена retention
		{PaneID: "%10", SID: "GONE2", State: "UNKNOWN"},  // GONE не владельцем (ТЗ 1.7)
	}, map[string]string{"": proto.SocketScanOK})
	// Сироты %7 (владелец закрыл) и %9 (запись удалена) → release_pane
	// (порядок — по списку панелей); %8 (живая) и %10 (GONE не владельцем) — нет.
	for _, want := range []string{"%7", "%9"} {
		select {
		case got := <-gotRelease:
			if got != want {
				t.Fatalf("release_pane ушёл на %q, хочу %q", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("release_pane для %q не пришёл узлу", want)
		}
	}
	select {
	case got := <-gotRelease:
		t.Fatalf("лишний release_pane: %q (живая сессия не сирота)", got)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestCmdCloseGoneSurvivedPane — v0.3.65: «Закрыть» GONE-сессию (node_lost) с
// выжившей панелью — панель убита (до правки CmdClose выходил рано и панель
// оставалась сиротой, блокируя одноимённый спавн).
func TestCmdCloseGoneSurvivedPane(t *testing.T) {
	ts, st, srv, hub := unmanagedTestServer(t)
	killed := make(chan proto.Msg, 4)
	dialFakeNode(t, ts, "h1", func(m proto.Msg) proto.Msg {
		if m.Type != proto.KindKillSession {
			return proto.Msg{}
		}
		killed <- m
		reply := proto.New(proto.KindReply)
		reply.CmdID, reply.Result, reply.Detail = m.CmdID, proto.ResKilled, m.PaneID
		return reply
	})
	waitNode(t, hub, "h1")
	seedSession(t, st, "CL3", "close3", "h1", model.SessionIdle)
	if err := st.SetSessionState("CL3", model.SessionGone, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	hub.SetPane("h1", proto.Pane{PaneID: "%70", SID: "CL3", State: "UNKNOWN"})
	out, err := srv.newExecutor().Close(context.Background(), "CL3")
	if err != nil {
		t.Fatal(err)
	}
	if out.Code != "OK" {
		t.Fatalf("Close GONE с панелью: %+v, хочу OK", out)
	}
	select {
	case km := <-killed:
		if km.PaneID != "%70" || km.SID != "CL3" {
			t.Errorf("kill_session: pane=%q sid=%q, хочу %%70/CL3", km.PaneID, km.SID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("узел не получил kill_session для GONE-сессии с панелью")
	}
	if _, ok := hub.PaneBySID("CL3"); ok {
		t.Fatal("снимок панели остался после close")
	}
	// v0.3.68 (ТЗ 1.7): владельца панель закрыла — причина OWNER (метка
	// сироты снимается releaseOrphanPanes).
	if rec, err := st.GetSession("CL3"); err != nil || rec.GoneReason != string(model.GoneOwner) {
		t.Fatalf("gone_reason = %q, %v; хочу OWNER", rec.GoneReason, err)
	}
}

// TestUnmanagedKill — «Завершить»: узел шлёт KindKillCoderPane → KILLED.
func TestUnmanagedKill(t *testing.T) {
	ts, _, _, hub := unmanagedTestServer(t)
	fakeNodeKillCoder(t, ts, "h1", proto.ResKilled)
	waitNode(t, hub, "h1")
	body, _ := json.Marshal(map[string]string{"host": "h1", "pane_id": "%30"})
	resp, err := http.Post(ts.URL+"/api/v1/unmanaged/kill", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("kill: %d %s", resp.StatusCode, raw)
	}
	var out struct {
		Result string `json:"result"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	if out.Result != "KILLED" {
		t.Fatalf("kill result = %q, хочу KILLED", out.Result)
	}
}

