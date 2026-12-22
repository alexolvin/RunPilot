package node

// v0.3.68 (ТЗ 1.6): статусы сканирования сокета — «успех», «сервера tmux
// нет», «ошибка»; зависший вызов — «ошибка»; дельта pane_gone не
// отправляется по сокету в «ошибке»; панель без снимка входит в список с
// состоянием UNKNOWN.

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"runpilot/internal/detect"
	"runpilot/internal/proto"
)

// TestTmuxServerOf — tmux-процесс сокета в таблице процессов: именованный
// сервер (`-L <sock>`), дефолтный (tmux без -L); чужой uid не считается.
func TestTmuxServerOf(t *testing.T) {
	uid := os.Geteuid()
	tbl := &procTable{
		uid: map[int]int{7001: uid, 7002: uid, 7003: uid + 1},
		args: map[int]string{
			7001: "tmux -L rp-probe new-session -d -s probe",
			7002: "/usr/bin/tmux new -s rp-agent",
			7003: "tmux -L rp-probe new-session -d -s probe",
		},
	}
	for _, tc := range []struct {
		sock string
		want bool
	}{
		{"rp-probe", true}, // именованный сервер этого uid
		{"", true},         // дефолтный сервер (tmux без -L)
		{"missing", false}, // такого сокета нет
	} {
		if got := tbl.tmuxServerOf(tc.sock, uid); got != tc.want {
			t.Errorf("tmuxServerOf(%q) = %v, хочу %v", tc.sock, got, tc.want)
		}
	}
	// Сервер того же сокета под чужим uid не считается.
	other := &procTable{
		uid:  map[int]int{7003: uid + 1},
		args: map[int]string{7003: "tmux -L rp-probe new-session -d -s probe"},
	}
	if other.tmuxServerOf("rp-probe", uid) {
		t.Error("tmux-сервер чужого uid посчитан своим")
	}
}

// TestScanFailureStatus — зависший вызов (таймаут) → «ошибка»; сервер в
// таблице → «ошибка»; сервера нет → «no_server» (v0.3.68, ТЗ 1.6).
func TestScanFailureStatus(t *testing.T) {
	uid := os.Geteuid()
	withServer := &procTable{
		uid:  map[int]int{7001: uid},
		args: map[int]string{7001: "/usr/bin/tmux -L rp-probe new-session -d -s probe"},
	}
	withoutServer := &procTable{
		uid:  map[int]int{7001: uid},
		args: map[int]string{7001: "qwen"},
	}
	sctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	time.Sleep(5 * time.Millisecond) // таймаут истёк — вызов «зависший»
	hung := sctx.Err() != nil
	if !hung {
		t.Fatal("тестовый контекст не истёк — проверка зависшего вызова невалидна")
	}
	if got := scanFailureStatus(hung, "rp-probe", withoutServer); got != proto.SocketScanError {
		t.Errorf("зависший вызов: %q, хочу error", got)
	}
	if got := scanFailureStatus(false, "rp-probe", withServer); got != proto.SocketScanError {
		t.Errorf("сервер есть, list-panes упал: %q, хочу error", got)
	}
	if got := scanFailureStatus(false, "rp-probe", withoutServer); got != proto.SocketScanNoServer {
		t.Errorf("сервера нет: %q, хочу no_server", got)
	}
}

// TestScanSocketScans — ScanWithTable возвращает статус по каждому сокету:
// успех → "ok"; ошибка без сервера в таблице → "no_server"; ошибка при
// живом сервере → "error" (v0.3.68, ТЗ 1.6).
func TestScanSocketScans(t *testing.T) {
	uid := os.Geteuid()
	psBase := "1 0 0 999999 /sbin/init\n"

	t.Run("ok", func(t *testing.T) {
		ex := &fakeExec{respond: scanRespond(psBase, "", "")}
		_, _, scans, err := ScanWithTable(context.Background(), ex, []string{"default"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if scans["default"] != proto.SocketScanOK {
			t.Errorf("статус = %q, хочу ok", scans["default"])
		}
	})

	t.Run("no_server", func(t *testing.T) {
		ex := &fakeExec{respond: func(name string, args ...string) (string, error) {
			if name == "ps" {
				return psBase, nil
			}
			return "", errors.New("error connecting to /tmp/tmux-1000/no-such")
		}}
		_, _, scans, err := ScanWithTable(context.Background(), ex, []string{"no-such"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if scans["no-such"] != proto.SocketScanNoServer {
			t.Errorf("статус = %q, хочу no_server", scans["no-such"])
		}
	})

	t.Run("error_server_alive", func(t *testing.T) {
		ps := psBase + "7001 1 " + strconv.Itoa(uid) + " 50 tmux -L rp-probe new-session -d -s probe\n"
		ex := &fakeExec{respond: func(name string, args ...string) (string, error) {
			if name == "ps" {
				return ps, nil
			}
			return "", errors.New("tmux: list-panes: failed")
		}}
		_, _, scans, err := ScanWithTable(context.Background(), ex, []string{"rp-probe"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if scans["rp-probe"] != proto.SocketScanError {
			t.Errorf("статус = %q, хочу error", scans["rp-probe"])
		}
	})
}

// TestCycleErrorSocketKeepsPane — сокет в «ошибке»: панель сохранена в
// снимке, pane_gone не отправлен; при «сервера нет» — pane_gone уходит
// (v0.3.68, ТЗ 1.6).
func TestCycleErrorSocketKeepsPane(t *testing.T) {
	const paneID = "%70"
	uid := os.Geteuid()
	psOut := "1 0 0 999999 /sbin/init\n6001 1 " + strconv.Itoa(uid) + " 50 qwen\n"
	paneOut := paneLine("cs", paneID, 6001, "qwen", 0, "CS1", "", "/p")

	ex := &fakeExec{respond: scanRespond(psOut, paneOut, idleScreen)}
	n := newTestNode(t, ex)
	var msgs []proto.Msg
	send := func(m proto.Msg) error {
		msgs = append(msgs, m)
		return nil
	}

	// Цикл 1 — успех: панель в снимке, статус "ok".
	if err := n.cycle(context.Background(), send); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.snap.panes[paneID]; !ok {
		t.Fatal("панель не в снимке после успешного цикла")
	}
	if st := n.LastScans()["default"]; st != proto.SocketScanOK {
		t.Fatalf("LastScans = %q, хочу ok", st)
	}

	// Цикл 2 — list-panes упал, но tmux-сервер сокета в таблице процессов:
	// «ошибка». Панель сохранена, pane_gone не отправлен.
	before := len(msgs)
	ex.respond = func(name string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		switch {
		case name == "ps":
			return psOut + "\n7001 1 " + strconv.Itoa(uid) + " 50 tmux -L default new-session -d -s probe\n", nil
		case strings.Contains(joined, "list-panes"):
			return "", errors.New("tmux: list-panes: failed")
		default:
			return "", nil
		}
	}
	if err := n.cycle(context.Background(), send); err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs[before:] {
		if m.Type == proto.KindPaneGone {
			t.Fatalf("pane_gone при сокете в «ошибке»: %+v", m)
		}
	}
	if _, ok := n.snap.panes[paneID]; !ok {
		t.Fatal("панель забыта при сокете в «ошибке»")
	}
	if st := n.LastScans()["default"]; st != proto.SocketScanError {
		t.Fatalf("LastScans = %q, хочу error", st)
	}

	// Цикл 3 — сервера сокета в таблице нет: «no_server» → pane_gone уходит.
	before = len(msgs)
	ex.respond = func(name string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		switch {
		case name == "ps":
			return psOut, nil
		case strings.Contains(joined, "list-panes"):
			return "", errors.New("no server running")
		default:
			return "", nil
		}
	}
	if err := n.cycle(context.Background(), send); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range msgs[before:] {
		if m.Type == proto.KindPaneGone && m.PaneID == paneID && m.SID == "CS1" {
			found = true
		}
	}
	if !found {
		t.Fatal("pane_gone по «no_server» не отправлен")
	}
	if _, ok := n.snap.panes[paneID]; ok {
		t.Fatal("панель осталась в снимке после pane_gone")
	}
	if st := n.LastScans()["default"]; st != proto.SocketScanNoServer {
		t.Fatalf("LastScans = %q, хочу no_server", st)
	}
}

// TestPrefillCaptureFailedUnknown — панель без снимка (capture-pane упал в
// Prefill) входит в полный список с состоянием UNKNOWN (v0.3.68, ТЗ 1.6).
func TestPrefillCaptureFailedUnknown(t *testing.T) {
	const paneID = "%71"
	uid := os.Geteuid()
	psOut := "1 0 0 999999 /sbin/init\n6002 1 " + strconv.Itoa(uid) + " 50 qwen\n"
	paneOut := paneLine("pf", paneID, 6002, "qwen", 0, "PF1", "", "/p")
	ex := &fakeExec{respond: failCaptureRespond(psOut, paneOut)}
	n := newTestNode(t, ex)
	if err := n.Prefill(context.Background()); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range n.PaneList() {
		if p.PaneID != paneID {
			continue
		}
		found = true
		if p.State != detect.Unknown.String() {
			t.Errorf("state = %q, хочу UNKNOWN", p.State)
		}
		if p.Socket != "default" {
			t.Errorf("socket = %q, хочу default", p.Socket)
		}
	}
	if !found {
		t.Fatal("панель без снимка отсутствует в полном списке")
	}
	if st := n.LastScans()["default"]; st != proto.SocketScanOK {
		t.Fatalf("LastScans = %q, хочу ok", st)
	}
}
