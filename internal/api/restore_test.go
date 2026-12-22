package api

// v0.3.68 (ТЗ 1.8): POST /api/v1/sessions/{sid}/restore — координаторная
// часть «Восстановить»: GONE или HOLD(AGENT_EXITED) → KindRestore узлу →
// 200 {sid, pane} (панель привязывается сразу, состояние — таблица 1.3
// через scheduler.RestoreSession); коды 404 NOT_FOUND и 409 PANE_FOREIGN /
// PANE_GONE / NAME_IN_USE / CONTEXT_UNKNOWN; повторный вызов на
// восстановленной сессии — 200 без dispatch.

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/store"
)

// restoreReplyConn — фейковый узел: записывает dispatch и отвечает заданным
// Result/Detail/Chats (как respawnReplyConn, но результат настраиваемый).
type restoreReplyConn struct {
	hub    *Hub
	mu     sync.Mutex
	sent   []proto.Msg
	result string
	detail string
	chats  []proto.ChatRecord
}

func (c *restoreReplyConn) WriteJSON(v any) error {
	m, _ := v.(proto.Msg)
	c.mu.Lock()
	c.sent = append(c.sent, m)
	res, det, ch := c.result, c.detail, c.chats
	c.mu.Unlock()
	if m.CmdID != "" {
		reply := proto.New(proto.KindReply)
		reply.CmdID = m.CmdID
		reply.Result = res
		reply.Detail = det
		reply.Chats = ch
		go c.hub.DeliverReply(reply)
	}
	return nil
}

func (c *restoreReplyConn) WriteControl(int, []byte, time.Time) error { return nil }

func (c *restoreReplyConn) last() (proto.Msg, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.sent) == 0 {
		return proto.Msg{}, false
	}
	return c.sent[len(c.sent)-1], true
}

// restoreSession — сессия на узле big:bot для теста restore.
func restoreSession(t *testing.T, st *store.Store, sid, name string,
	state model.SessionState, hold model.HoldReason, paneID, qsid string) {
	t.Helper()
	rec := store.SessionRecord{
		SID: sid, Name: name, Host: "big", OsUser: "bot", HostIP: "127.0.0.1",
		TmuxSession: name, PaneID: paneID, Profile: "qwen", Kind: "PANE",
		State: state, HoldReason: hold, StateChangedAt: time.Now(),
		QwenSessionID: qsid,
	}
	if err := st.CreateSession(rec); err != nil {
		t.Fatal(err)
	}
}

// postRestore — POST /restore; возвращает статус и decoded тело.
func postRestore(t *testing.T, baseURL, sid string, body any) (int, map[string]any) {
	t.Helper()
	data, _ := json.Marshal(body)
	resp, err := http.Post(baseURL+"/api/v1/sessions/"+sid+"/restore",
		"application/json", strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode тела: %v", err)
	}
	return resp.StatusCode, out
}

// TestRestoreGone — GONE-сессия, узел вернул RESTORED → 200 {sid, pane};
// команда несёт sid/панель/tmux-сессию/uuid разговора сессии (те же sid,
// имя, приоритет и настройки — ТЗ 1.8).
func TestRestoreGone(t *testing.T) {
	ts, st, hub := testServer(t)
	conn := &restoreReplyConn{hub: hub, result: proto.ResRestored, detail: "%9"}
	hub.Register(&NodeInfo{Host: "big", OsUser: "bot", HostIP: "127.0.0.1", Conn: conn})
	restoreSession(t, st, "R1", "OlvinLab", model.SessionGone, "", "%9", "uuid-keep")

	status, body := postRestore(t, ts.URL, "R1", map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("restore GONE: %d %v, хочу 200", status, body)
	}
	if body["sid"] != "R1" || body["pane"] != "%9" {
		t.Fatalf("тело = %v, хочу sid=R1 pane=%%9", body)
	}
	m, ok := conn.last()
	if !ok {
		t.Fatal("узел не получил команду")
	}
	if m.Type != proto.KindRestore {
		t.Fatalf("type=%q, хочу restore", m.Type)
	}
	if m.SID != "R1" || m.PaneID != "%9" || m.TmuxSession != "OlvinLab" ||
		m.QwenSessionID != "uuid-keep" {
		t.Fatalf("команда: sid=%q pane=%q tmux=%q uuid=%q",
			m.SID, m.PaneID, m.TmuxSession, m.QwenSessionID)
	}
}

// TestRestoreAgentExited — сессия HOLD(AGENT_EXITED) (кодер сессии вышел)
// тоже восстанавливается той же операцией.
func TestRestoreAgentExited(t *testing.T) {
	ts, st, hub := testServer(t)
	conn := &restoreReplyConn{hub: hub, result: proto.ResRestored, detail: "%10"}
	hub.Register(&NodeInfo{Host: "big", OsUser: "bot", HostIP: "127.0.0.1", Conn: conn})
	restoreSession(t, st, "R2", "BotBoss-E", model.SessionHold, model.HoldAgentExited, "%10", "uuid-e")

	status, _ := postRestore(t, ts.URL, "R2", map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("restore HOLD(AGENT_EXITED): %d, хочу 200", status)
	}
	m, ok := conn.last()
	if !ok || m.SID != "R2" {
		t.Fatalf("узел не получил restore для R2: %+v", m)
	}
}

// TestRestoreNoop — повторный вызов на восстановленной сессии (не GONE и
// не HOLD(AGENT_EXITED)) → 200 без dispatch и без изменений.
func TestRestoreNoop(t *testing.T) {
	ts, st, hub := testServer(t)
	conn := &restoreReplyConn{hub: hub, result: proto.ResRestored, detail: "%11"}
	hub.Register(&NodeInfo{Host: "big", OsUser: "bot", HostIP: "127.0.0.1", Conn: conn})
	restoreSession(t, st, "R3", "C", model.SessionIdle, "", "%11", "")

	status, body := postRestore(t, ts.URL, "R3", map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("повторный restore: %d, хочу 200", status)
	}
	if len(conn.sent) != 0 {
		t.Fatalf("узел получил %d команд, хочу 0 (no-op)", len(conn.sent))
	}
	if body["sid"] != "R3" {
		t.Fatalf("тело = %v, хочу sid=R3", body)
	}
}

// TestRestoreNotFound — сессии нет → 404 NOT_FOUND.
func TestRestoreNotFound(t *testing.T) {
	ts, _, _ := testServer(t)
	status, body := postRestore(t, ts.URL, "NOPE", map[string]any{})
	if status != http.StatusNotFound || body["code"] != "NOT_FOUND" {
		t.Fatalf("restore неизвестной сессии: %d %v, хочу 404 NOT_FOUND", status, body)
	}
}

// TestRestorePaneForeign — кодер жив с чужим sid → 409 PANE_FOREIGN
// (detail — текущий адрес шлюза кодера).
func TestRestorePaneForeign(t *testing.T) {
	ts, st, hub := testServer(t)
	conn := &restoreReplyConn{hub: hub, result: proto.ResPaneForeign,
		detail: "http://127.0.0.1:8787/s/OTHER/v1"}
	hub.Register(&NodeInfo{Host: "big", OsUser: "bot", HostIP: "127.0.0.1", Conn: conn})
	restoreSession(t, st, "R4", "PartyPad", model.SessionGone, "", "%12", "uuid-p")

	status, body := postRestore(t, ts.URL, "R4", map[string]any{})
	if status != http.StatusConflict || body["code"] != "PANE_FOREIGN" {
		t.Fatalf("restore PANE_FOREIGN: %d %v, хочу 409 PANE_FOREIGN", status, body)
	}
}

// TestRestorePaneGone — панели нет → 409 PANE_GONE.
func TestRestorePaneGone(t *testing.T) {
	ts, st, hub := testServer(t)
	conn := &restoreReplyConn{hub: hub, result: proto.ResPaneGone}
	hub.Register(&NodeInfo{Host: "big", OsUser: "bot", HostIP: "127.0.0.1", Conn: conn})
	restoreSession(t, st, "R5", "D", model.SessionGone, "", "%13", "uuid-d")

	status, body := postRestore(t, ts.URL, "R5", map[string]any{})
	if status != http.StatusConflict || body["code"] != "PANE_GONE" {
		t.Fatalf("restore PANE_GONE: %d %v, хочу 409 PANE_GONE", status, body)
	}
}

// TestRestoreNameInUse — имя занято другой живой сессией → 409 NAME_IN_USE
// (GONE-дублики имени не мешают).
func TestRestoreNameInUse(t *testing.T) {
	ts, st, hub := testServer(t)
	conn := &restoreReplyConn{hub: hub, result: proto.ResRestored, detail: "%15"}
	hub.Register(&NodeInfo{Host: "big", OsUser: "bot", HostIP: "127.0.0.1", Conn: conn})
	restoreSession(t, st, "R6L", "dup", model.SessionIdle, "", "%14", "")
	restoreSession(t, st, "R6G", "dup", model.SessionGone, "", "%15", "")

	status, body := postRestore(t, ts.URL, "R6G", map[string]any{})
	if status != http.StatusConflict || body["code"] != "NAME_IN_USE" {
		t.Fatalf("restore имени занятого: %d %v, хочу 409 NAME_IN_USE", status, body)
	}
	if len(conn.sent) != 0 {
		t.Fatalf("узел получил %d команд, хочу 0 (имя занято — до узла не доходим)", len(conn.sent))
	}
}

// TestRestoreContextUnknown — кодера нет, qwen_session_id пуст → 409
// CONTEXT_UNKNOWN + список записей разговоров каталога (файл, время,
// размер) — для выбора владельцем.
func TestRestoreContextUnknown(t *testing.T) {
	ts, st, hub := testServer(t)
	conn := &restoreReplyConn{hub: hub, result: proto.ResContextUnknown,
		chats: []proto.ChatRecord{
			{File: "new.jsonl", MTime: 1766000000, Size: 20},
			{File: "old.jsonl", MTime: 1765996400, Size: 10},
		}}
	hub.Register(&NodeInfo{Host: "big", OsUser: "bot", HostIP: "127.0.0.1", Conn: conn})
	restoreSession(t, st, "R7", "F", model.SessionGone, "", "%16", "")

	status, body := postRestore(t, ts.URL, "R7", map[string]any{})
	if status != http.StatusConflict || body["code"] != "CONTEXT_UNKNOWN" {
		t.Fatalf("restore CONTEXT_UNKNOWN: %d %v, хочу 409 CONTEXT_UNKNOWN", status, body)
	}
	chats, ok := body["chats"].([]any)
	if !ok || len(chats) != 2 {
		t.Fatalf("chats = %v, хочу 2 записи", body["chats"])
	}
	first, _ := chats[0].(map[string]any)
	if first["file"] != "new.jsonl" {
		t.Fatalf("первая запись = %v, хочу new.jsonl", first)
	}
	if m, ok := conn.last(); !ok || m.QwenSessionID != "" {
		t.Fatalf("команда без выбора: uuid=%q, хочу пусто", m.QwenSessionID)
	}
}

// TestRestoreContextUnknownPick — выбранная запись разговора передаётся
// параметром {qwen_session_id}: команда несёт её, а после успеха uuid
// сохраняется в сессии (дальнейшие восстановления — --resume <uuid>).
func TestRestoreContextUnknownPick(t *testing.T) {
	ts, st, hub := testServer(t)
	conn := &restoreReplyConn{hub: hub, result: proto.ResRestored, detail: "%17"}
	hub.Register(&NodeInfo{Host: "big", OsUser: "bot", HostIP: "127.0.0.1", Conn: conn})
	restoreSession(t, st, "R8", "BotBoss-B", model.SessionGone, "", "%17", "")

	status, _ := postRestore(t, ts.URL, "R8", map[string]any{"qwen_session_id": "uuid-pick"})
	if status != http.StatusOK {
		t.Fatalf("restore с выбором: %d, хочу 200", status)
	}
	m, ok := conn.last()
	if !ok || m.QwenSessionID != "uuid-pick" {
		t.Fatalf("команда: uuid=%q, хочу uuid-pick", m.QwenSessionID)
	}
	r, err := st.GetSession("R8")
	if err != nil || r.QwenSessionID != "uuid-pick" {
		t.Fatalf("сессия: uuid=%q (err=%v), хочу uuid-pick", r.QwenSessionID, err)
	}
}

// TestRestorePaneAttach — у сессии PaneID пуст (все GONE-сессии прода):
// панель находится по имени tmux-сессии, и координатор привязывает найденную
// панель (Detail ответа узла) к сессии сразу.
func TestRestorePaneAttach(t *testing.T) {
	ts, st, hub := testServer(t)
	conn := &restoreReplyConn{hub: hub, result: proto.ResRespawned, detail: "%7"}
	hub.Register(&NodeInfo{Host: "big", OsUser: "bot", HostIP: "127.0.0.1", Conn: conn})
	restoreSession(t, st, "R9", "OlvinLab", model.SessionGone, "", "", "uuid-a")

	status, body := postRestore(t, ts.URL, "R9", map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("restore без pane_id: %d, хочу 200", status)
	}
	if body["pane"] != "%7" {
		t.Fatalf("тело = %v, хочу pane=%%7", body)
	}
	m, ok := conn.last()
	if !ok || m.PaneID != "" || m.TmuxSession != "OlvinLab" {
		t.Fatalf("команда: pane=%q tmux=%q, хочу пусто/OlvinLab", m.PaneID, m.TmuxSession)
	}
	r, err := st.GetSession("R9")
	if err != nil || r.PaneID != "%7" {
		t.Fatalf("сессия: pane_id=%q (err=%v), хочу %%7", r.PaneID, err)
	}
}
