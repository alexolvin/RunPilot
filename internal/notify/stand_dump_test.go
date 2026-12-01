//go:build stand

// v0.3.10 (п.1) — evidence: рендер всех 11 видов на данных БОЕВОГО стенда.
//
// Запуск:
//   RP_STAND_DB=~/.local/share/runpilot/runpilot.db \
//   go test -tags stand -run TestStandDumpTemplates -v ./internal/notify/
//
// БД открывается с КОПИИ (боевой coordinator не блокируется), рендер —
// тот же renderer, что и в проде (templates.go).

package notify

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runpilot/internal/model"
	"runpilot/internal/store"
)

func TestStandDumpTemplates(t *testing.T) {
	src := os.Getenv("RP_STAND_DB")
	if src == "" {
		t.Fatal("нужен RP_STAND_DB (путь к runpilot.db)")
	}
	dir := t.TempDir()
	dbCopy := filepath.Join(dir, "stand.db")
	if err := copyFile(src, dbCopy); err != nil {
		t.Fatalf("копия БД: %v", err)
	}
	// WAL: копируем -wal/-shm рядом, если есть (актуальные данные).
	for _, suf := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(src + suf); err == nil {
			_ = copyFile(src+suf, dbCopy+suf)
		}
	}
	st, err := store.Open(dbCopy)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// Реальная сессия (первая PANE с именем) + реальные серверы/узлы.
	sess, err := st.ListSessions(false)
	if err != nil {
		t.Fatal(err)
	}
	var sid, sname, snode string
	for _, rec := range sess {
		if rec.Name != "" && rec.SID != "" {
			sid, sname = rec.SID, rec.Name
			snode = rec.NodeID()
			if sname == "" {
				sname = sid
			}
			break
		}
	}
	if sid == "" {
		t.Fatal("в БД нет ни одной сессии с именем")
	}
	servers, _ := st.ListServers()
	var server1, server2 string
	if len(servers) > 0 {
		server1 = servers[0].Name
	}
	if len(servers) > 1 {
		server2 = servers[1].Name
	}
	if server1 == "" {
		server1 = "3p14"
	}
	if server2 == "" {
		server2 = "vzu5"
	}
	node := snode
	if node == "" {
		node = "vzu5-big:admin"
	}

	r := &renderer{st: st, publicURL: "https://vzu5-wall.tail46a65f.ts.net"}
	fmt.Printf("данные стенда: сессия %s (%s, узел %s); серверы: %s, %s\n\n",
		sname, sid, node, server1, server2)

	cases := []struct {
		kind string
		c    *msgCtx
	}{
		{"PROMPT", &msgCtx{kind: "PROMPT", sid: sid}},
		{"QUEUE_WAIT", &msgCtx{kind: "QUEUE_WAIT", sid: sid, age: 11 * time.Minute}},
		{"NODE_OFFLINE", &msgCtx{kind: "NODE_OFFLINE", node: node}},
		{"SERVER_DOWN", &msgCtx{kind: "SERVER_DOWN", server: server1}},
		{"SLEEPING_WAIT", &msgCtx{kind: "SLEEPING_WAIT", sid: sid, server: server2}},
		{"EXTERNAL_HOLD", &msgCtx{kind: "EXTERNAL_HOLD", node: node, detail: "claude", age: 15 * time.Minute}},
		{"UPDATE_REFUSED", &msgCtx{kind: "UPDATE_REFUSED", node: node}},
		{"CRIT", &msgCtx{kind: "CRIT", sid: sid, detail: "oom-killer"}},
		{"STALE_SNAPSHOT", &msgCtx{kind: "STALE_SNAPSHOT", sid: sid, node: node, waited: 90}},
		{"CAPTURE_FAILED", &msgCtx{kind: "CAPTURE_FAILED", sid: sid, node: node, pane: "%42", detail: "tmux: no server running"}},
		{"STUCK_SESSION", &msgCtx{kind: "STUCK_SESSION", sid: sid, detail: "нет хода 30 мин"}},
	}
	for _, c := range cases {
		text, _, open, ok := r.render(c.c)
		if !ok {
			t.Fatalf("%s: ok=false", c.kind)
		}
		fmt.Printf("### %s\n%s\n", c.kind, text)
		if open != "" {
			fmt.Printf("(кнопка «Открыть»: %s)\n", open)
		}
		fmt.Println()
	}
	// Инвариант п.1: в тексте нет голых sid (sid встречается только как имя).
	for _, c := range cases {
		text, _, _, _ := r.render(c.c)
		if strings.Contains(text, sid) && sname != sid && !strings.Contains(text, sname) {
			t.Errorf("%s: sid %s в тексте без имени: %q", c.kind, sid, text)
		}
	}
	_ = model.NotifyKinds
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o600)
}
