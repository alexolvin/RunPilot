package api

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

// respawnReplyConn — как autoReplyConn, но отвечает ResRespawned (как реальный
// узел после respawn-pane).
type respawnReplyConn struct {
	hub  *Hub
	mu   sync.Mutex
	sent []proto.Msg
}

func (c *respawnReplyConn) WriteJSON(v any) error {
	m, _ := v.(proto.Msg)
	c.mu.Lock()
	c.sent = append(c.sent, m)
	c.mu.Unlock()
	if m.CmdID != "" {
		reply := proto.New(proto.KindReply)
		reply.CmdID = m.CmdID
		reply.Result = proto.ResRespawned
		reply.Detail = m.PaneID
		go c.hub.DeliverReply(reply)
	}
	return nil
}

func (c *respawnReplyConn) WriteControl(int, []byte, time.Time) error { return nil }

func (c *respawnReplyConn) last() (proto.Msg, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.sent) == 0 {
		return proto.Msg{}, false
	}
	return c.sent[len(c.sent)-1], true
}

// TestRestartNodeIDWithOsUser — v0.3.8: dispatch должен использовать
// host:os_user, а не только host. fresh=false + QwenSessionID → --resume.
func TestRestartNodeIDWithOsUser(t *testing.T) {
	ts, st, hub := testServer(t)
	conn := &respawnReplyConn{hub: hub}
	hub.Register(&NodeInfo{Host: "big", OsUser: "bot", HostIP: "127.0.0.1", Conn: conn})

	rec := store.SessionRecord{
		SID:            "TEST1",
		Name:           "restart-test",
		Host:           "big",
		OsUser:         "bot",
		TmuxSession:    "restart-test",
		PaneID:         "%0",
		Profile:        "qwen",
		Kind:           "PANE",
		State:          model.SessionIdle,
		StateChangedAt: time.Now(),
		QwenSessionID:  "aaaa-bbbb-cccc-dddd",
	}
	if err := st.CreateSession(rec); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(map[string]bool{"fresh": false})
	resp, err := http.Post(ts.URL+"/api/v1/sessions/TEST1/restart",
		"application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restart fresh=false: %d, хочу 200", resp.StatusCode)
	}

	m, ok := conn.last()
	if !ok {
		t.Fatal("узел не получил команду (nodeID bug?)")
	}
	if m.Type != proto.KindRespawn {
		t.Fatalf("type=%q, хочу respawn", m.Type)
	}
	if m.QwenSessionID != "aaaa-bbbb-cccc-dddd" {
		t.Errorf("QwenSessionID=%q, хочу aaaa-bbbb-cccc-dddd", m.QwenSessionID)
	}
}

// TestRestartFresh — fresh=true → без --resume и без --continue.
func TestRestartFresh(t *testing.T) {
	ts, st, hub := testServer(t)
	conn := &respawnReplyConn{hub: hub}
	hub.Register(&NodeInfo{Host: "big", OsUser: "bot", HostIP: "127.0.0.1", Conn: conn})

	rec := store.SessionRecord{
		SID:            "TEST2",
		Name:           "restart-fresh",
		Host:           "big",
		OsUser:         "bot",
		TmuxSession:    "restart-fresh",
		PaneID:         "%1",
		Profile:        "qwen",
		Kind:           "PANE",
		State:          model.SessionIdle,
		StateChangedAt: time.Now(),
		QwenSessionID:  "1111-2222-3333-4444",
	}
	if err := st.CreateSession(rec); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(map[string]bool{"fresh": true})
	resp, err := http.Post(ts.URL+"/api/v1/sessions/TEST2/restart",
		"application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restart fresh=true: %d, хочу 200", resp.StatusCode)
	}

	m, ok := conn.last()
	if !ok {
		t.Fatal("узел не получил команду")
	}
	if m.QwenSessionID != "" {
		t.Errorf("fresh=true: QwenSessionID=%q, хочу пусто", m.QwenSessionID)
	}
	if len(m.Args) > 0 {
		t.Errorf("fresh=true: Args=%v, хочу пусто", m.Args)
	}
}

// TestRestartLegacyContinue — fresh=false, нет QwenSessionID → --continue.
func TestRestartLegacyContinue(t *testing.T) {
	ts, st, hub := testServer(t)
	conn := &respawnReplyConn{hub: hub}
	hub.Register(&NodeInfo{Host: "big", OsUser: "", HostIP: "127.0.0.1", Conn: conn})

	rec := store.SessionRecord{
		SID:            "TEST3",
		Name:           "restart-legacy",
		Host:           "big",
		TmuxSession:    "restart-legacy",
		PaneID:         "%2",
		Profile:        "qwen",
		Kind:           "PANE",
		State:          model.SessionIdle,
		StateChangedAt: time.Now(),
	}
	if err := st.CreateSession(rec); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(map[string]bool{"fresh": false})
	resp, err := http.Post(ts.URL+"/api/v1/sessions/TEST3/restart",
		"application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restart legacy: %d, хочу 200", resp.StatusCode)
	}

	m, ok := conn.last()
	if !ok {
		t.Fatal("узел не получил команду")
	}
	if m.QwenSessionID != "" {
		t.Errorf("legacy: QwenSessionID=%q, хочу пусто", m.QwenSessionID)
	}
	if len(m.Args) != 1 || m.Args[0] != "--continue" {
		t.Errorf("legacy: Args=%v, хочу [--continue]", m.Args)
	}
}
