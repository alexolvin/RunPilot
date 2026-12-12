package api

// «Подключиться снаружи» (v0.3.11): настройки узла (connect_user, tmux_bin) —
// PATCH /api/v1/nodes/<node_id>/connect + merge в /api/v1/state. tmux_bin из
// настроек — override над сообщённым узлом значением (пусто → значение узла);
// connect_user — per-(host, os_user).

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"runpilot/internal/proto"
)

// registerNodeForConnect — fake-узел с ос_user и сообщённым tmux_bin.
func registerNodeForConnect(t *testing.T, hub *Hub, host, osUser, tmuxBin string) {
	t.Helper()
	cap := &proto.Msg{}
	hub.Register(&NodeInfo{
		Host: host, OsUser: osUser, TmuxBin: tmuxBin,
		Conn: &fakeConn{hub: hub, capture: cap, result: "OK"},
	})
	t.Cleanup(func() { hub.Unregister(host + ":" + osUser) })
}

// stateNode — узел по node_id (host:os_user) из /api/v1/state.
func stateNode(t *testing.T, ts *httptest.Server, nodeID string) map[string]any {
	t.Helper()
	resp, err := http.Get(ts.URL + "/api/v1/state")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("state: %d", resp.StatusCode)
	}
	var sv struct {
		Nodes []map[string]any `json:"nodes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&sv); err != nil {
		t.Fatalf("state decode: %v", err)
	}
	for _, n := range sv.Nodes {
		host, _ := n["Host"].(string)
		osUser, _ := n["OsUser"].(string)
		id := host
		if osUser != "" {
			id = host + ":" + osUser
		}
		if id == nodeID {
			return n
		}
	}
	return nil
}

func TestNodeConnectSettingsPatchAndState(t *testing.T) {
	ts, st, hub := testServer(t)
	registerNodeForConnect(t, hub, "gpu-node", "nodeuser", "tmux")

	// До настройки: connect_user пусто, tmux_bin = сообщённое узлом.
	n := stateNode(t, ts, "gpu-node:nodeuser")
	if n == nil {
		t.Fatal("узел не в /state")
	}
	if cu, _ := n["ConnectUser"].(string); cu != "" {
		t.Fatalf("connect_user до настройки = %q, хочу пусто", cu)
	}
	if tb, _ := n["TmuxBin"].(string); tb != "tmux" {
		t.Fatalf("tmux_bin до настройки = %q, хочу tmux (значение узла)", tb)
	}

	// PATCH: connect_user=admin, tmux_bin=override.
	patchURL := ts.URL + "/api/v1/nodes/" + url.PathEscape("gpu-node:nodeuser") + "/connect"
	if status, _ := doJSON(t, http.MethodPatch, patchURL, map[string]any{
		"connect_user": "admin", "tmux_bin": "/usr/local/bin/tmux",
	}); status != http.StatusOK {
		t.Fatalf("PATCH connect = %d, хочу 200", status)
	}
	n = stateNode(t, ts, "gpu-node:nodeuser")
	if n == nil {
		t.Fatal("узел не в /state после PATCH")
	}
	if cu, _ := n["ConnectUser"].(string); cu != "admin" {
		t.Fatalf("connect_user = %q, хочу admin", cu)
	}
	if tb, _ := n["TmuxBin"].(string); tb != "/usr/local/bin/tmux" {
		t.Fatalf("tmux_bin = %q, хочу /usr/local/bin/tmux (override)", tb)
	}
	ns, err := st.GetNodeSettings("gpu-node", "nodeuser")
	if err != nil || ns.ConnectUser != "admin" || ns.TmuxBin != "/usr/local/bin/tmux" {
		t.Fatalf("GetNodeSettings: ns=%+v err=%v", ns, err)
	}

	// Пустой tmux_bin в настройках → /state возвращает сообщённое узлом.
	if status, _ := doJSON(t, http.MethodPatch, patchURL, map[string]any{
		"connect_user": "admin", "tmux_bin": "",
	}); status != http.StatusOK {
		t.Fatalf("PATCH connect (tmux_bin пусто) = %d, хочу 200", status)
	}
	n = stateNode(t, ts, "gpu-node:nodeuser")
	if tb, _ := n["TmuxBin"].(string); tb != "tmux" {
		t.Fatalf("tmux_bin (override снят) = %q, хочу tmux (значение узла)", tb)
	}
	// ConnectUser сохранился (PATCH не стирает другие поля).
	if cu, _ := n["ConnectUser"].(string); cu != "admin" {
		t.Fatalf("connect_user (после 2-го PATCH) = %q, хочу admin", cu)
	}
}
