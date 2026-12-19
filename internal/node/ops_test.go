package node

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/detect"
	"runpilot/internal/proto"
	"runpilot/profiles"
)

// newTestNode — узел на fakeExec с дефолтным конфигом.
func newTestNode(t *testing.T, ex *fakeExec) *Node {
	t.Helper()
	cfg := config.Defaults()
	cfg.Node.TmuxSockets = []string{"default"}
	cfg.Node.Tests.Socket = ""
	prof, err := profiles.LoadEmbeddedQwen()
	if err != nil {
		t.Fatal(err)
	}
	n, err := New(cfg, prof, ex, clock.NewReal(),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// --- validateDir (CONTROL 6, раздел 13.2) ---

func TestValidateDir(t *testing.T) {
	rootA := t.TempDir()
	rootB := t.TempDir()
	proj := filepath.Join(rootA, "proj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	// Симлинк внутри rootA → каталог вне (rootB/leak).
	leak := filepath.Join(rootB, "leak")
	if err := os.Mkdir(leak, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(rootA, "link")
	if err := os.Symlink(leak, link); err != nil {
		t.Fatal(err)
	}

	ex := &fakeExec{}
	n := newTestNode(t, ex)
	n.SetProjectRoots([]string{rootA})

	// Ограничение на расположение снято (владелец 2026-12-05): любой
	// существующий каталог — OK, в т.ч. вне старых project_roots и симлинк
	// на такой каталог; отказ только за несуществующим (DIR_NOT_FOUND).
	cases := []struct {
		name string
		dir  string
		want string
	}{
		{"inside", proj, ""},
		{"root-itself", rootA, ""},
		{"outside", leak, ""},
		{"symlink-outside", link, ""},
		{"missing", filepath.Join(rootA, "nope"), proto.ResDirNotFound},
	}
	for _, c := range cases {
		if got := n.validateDir(c.dir); got != c.want {
			t.Errorf("validateDir(%s) = %q, хочу %q", c.name, got, c.want)
		}
	}
}

// --- spawn (CONTROL 5, раздел 13.2) ---

func TestSpawn(t *testing.T) {
	dir := t.TempDir()
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		s := strings.Join(args, " ")
		switch {
		case strings.Contains(s, "has-session"):
			return "", errors.New("no session") // имя свободно
		case strings.Contains(s, "new-session"):
			return "", nil
		case strings.Contains(s, "list-panes"):
			return "%0\n", nil
		case strings.Contains(s, "set-option"):
			return "", nil
		}
		return "", nil
	}
	n := newTestNode(t, ex)
	n.SetProjectRoots([]string{dir})

	m := proto.New(proto.KindSpawn)
	m.CmdID = "c1"
	m.Name = "sess-x"
	m.Dir = dir
	m.SID = "SS00000001"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResSpawned {
		t.Fatalf("Result = %q, хочу SPAWNED (detail=%q)", rep.Result, rep.Detail)
	}
	if rep.Detail != "%0" {
		t.Errorf("Detail (панель) = %q, хочу %%0", rep.Detail)
	}
	// Панель получила @runpilot_sid (CONTROL 5: pane with @runpilot_sid ≤5s).
	if !ex.callContains("set-option", "@runpilot_sid", "SS00000001") {
		t.Error("spawn не поставил @runpilot_sid на панель")
	}
	// W14: новая сессия сразу в YOLO mode — --approval-mode yolo в аргументах кодера.
	if !ex.callContains("new-session", "--approval-mode", "yolo") {
		t.Error("spawn не передал --approval-mode yolo кодеру")
	}
}

// TestSpawnCoderExitKeepsPane — спавн обёрнут в bash -c: кодер → при выходе
// ставит @runpilot_exit (код) и остаётся в панели (exec bash -l). Выход кодера
// НЕ закрывает панель → сессия не GONE; возобновление — qwen --session-id
// $QWEN_SESSION_ID в той же панели.
func TestSpawnCoderExitKeepsPane(t *testing.T) {
	dir := t.TempDir()
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		s := strings.Join(args, " ")
		switch {
		case strings.Contains(s, "has-session"):
			return "", errors.New("no session") // имя свободно
		case strings.Contains(s, "new-session"):
			return "", nil
		case strings.Contains(s, "list-panes"):
			return "%0\n", nil
		case strings.Contains(s, "set-option"):
			return "", nil
		}
		return "", nil
	}
	n := newTestNode(t, ex)
	n.SetProjectRoots([]string{dir})

	m := proto.New(proto.KindSpawn)
	m.CmdID = "c1"
	m.Name = "sess-x"
	m.Dir = dir
	m.SID = "SS00000001"
	m.QwenSessionID = "e8632c3c-3260-4ca6-9327-3bb2adc4d1e1"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResSpawned {
		t.Fatalf("Result = %q, хочу SPAWNED (detail=%q)", rep.Result, rep.Detail)
	}
	// Обёртка bash -c: кодер → @runpilot_exit → exec bash -l (панель жива).
	if !ex.callContains("new-session", "bash", "-c") {
		t.Error("spawn не обёрнул кодера в bash -c")
	}
	if !ex.callContains("exec bash -l") {
		t.Error("spawn не добавил 'exec bash -l' (панель должна пережить выход кодера)")
	}
	if !ex.callContains("tmux set-option -p @runpilot_exit") {
		t.Error("spawn не ставит @runpilot_exit при выходе кодера")
	}
	// QWEN_SESSION_ID — для возобновления кодера в той же панели.
	if !ex.callContains("QWEN_SESSION_ID=e8632c3c-3260-4ca6-9327-3bb2adc4d1e1") {
		t.Error("spawn не передал QWEN_SESSION_ID в env панели")
	}
}

// TestSpawnTmuxSessionExists — tmux-сессия с таким именем уже существует
// (не через runpilot) → TMUX_SESSION_EXISTS (ТЗ «запуск на узле выбранного
// пользователя»: NAME_IN_USE — для runpilot-БД координатора, здесь — tmux).
func TestSpawnTmuxSessionExists(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "has-session") {
			return "", nil // сессия уже есть → коллизия
		}
		return "", errors.New("unexpected")
	}
	d := t.TempDir()
	n := newTestNode(t, ex)
	n.SetProjectRoots([]string{d})
	m := proto.New(proto.KindSpawn)
	m.CmdID = "c1"
	m.Name = "taken"
	m.Dir = d
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResTmuxSessionExists {
		t.Fatalf("Result = %q, хочу %q", rep.Result, proto.ResTmuxSessionExists)
	}
}

// TestSpawnTestSessionForbiddenDir — тестовая сессия (flag) в каталоге
// project_roots, но вне node.tests.allowed_dirs → DIR_FORBIDDEN.
func TestSpawnTestSessionForbiddenDir(t *testing.T) {
	dir := t.TempDir()
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "", errors.New("unexpected")
	}
	n := newTestNode(t, ex)
	n.SetProjectRoots([]string{dir})
	// allowed_dirs — НЕ dir.
	n.cfg.Node.Tests.AllowedDirs = []string{"/tmp/rp-test-not-exist"}

	m := proto.New(proto.KindSpawn)
	m.CmdID = "c1"
	m.Name = "test-x"
	m.Dir = dir
	m.SID = "SS00000001"
	m.Test = true
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResDirForbidden {
		t.Fatalf("Result = %q, хочу DIR_FORBIDDEN (detail=%q)", rep.Result, rep.Detail)
	}
	// tmux new-session не вызывался.
	if ex.callCount("new-session") != 0 {
		t.Error("spawn не должен был вызывать tmux new-session")
	}
}

// TestSpawnTestSessionUsesRPTSocket — тестовая сессия в allowed_dirs →
// tmux -L rp-test (не -L default).
func TestSpawnTestSessionUsesRPTSocket(t *testing.T) {
	dir := t.TempDir()
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		s := strings.Join(args, " ")
		switch {
		case strings.Contains(s, "has-session"):
			return "", errors.New("no session")
		case strings.Contains(s, "new-session"):
			return "", nil
		case strings.Contains(s, "list-panes"):
			return "%0\n", nil
		case strings.Contains(s, "set-option"):
			return "", nil
		}
		return "", nil
	}
	n := newTestNode(t, ex)
	n.SetProjectRoots([]string{dir})
	// Разрешённый тестовый каталог.
	n.cfg.Node.Tests.AllowedDirs = []string{dir}
	n.cfg.Node.Tests.Socket = "rp-test"

	m := proto.New(proto.KindSpawn)
	m.CmdID = "c1"
	m.Name = "test-y"
	m.Dir = dir
	m.SID = "SS00000001"
	m.Test = true
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResSpawned {
		t.Fatalf("Result = %q, хочу SPAWNED (detail=%q)", rep.Result, rep.Detail)
	}
	// tmux вызывался с -L rp-test (тестовый сокет).
	if !ex.callContains("-L", "rp-test") {
		t.Error("spawn тестовой сессии должен использовать -L rp-test")
	}
	// -L default НЕ использовался.
	if ex.callContains("-L", "default") {
		t.Error("spawn тестовой сессии не должен использовать -L default")
	}
}

// TestSpawnTestSessionDirsNotConfigured — пустые allowed_dirs →
// TEST_DIRS_NOT_CONFIGURED.
func TestSpawnTestSessionDirsNotConfigured(t *testing.T) {
	dir := t.TempDir()
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "", errors.New("unexpected")
	}
	n := newTestNode(t, ex)
	n.SetProjectRoots([]string{dir})
	// allowed_dirs пустой.
	n.cfg.Node.Tests.AllowedDirs = []string{}

	m := proto.New(proto.KindSpawn)
	m.CmdID = "c1"
	m.Name = "test-x"
	m.Dir = dir
	m.SID = "SS00000001"
	m.Test = true
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResTestDirsNotConfigured {
		t.Fatalf("Result = %q, хочу TEST_DIRS_NOT_CONFIGURED (detail=%q)", rep.Result, rep.Detail)
	}
}

// TestSpawnTestSessionPathTraversal — /allowed/../outside → DIR_FORBIDDEN.
func TestSpawnTestSessionPathTraversal(t *testing.T) {
	root := t.TempDir()
	allowed := filepath.Join(root, "test")
	outside := filepath.Join(root, "outside")
	for _, d := range []string{allowed, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "", errors.New("unexpected")
	}
	n := newTestNode(t, ex)
	n.SetProjectRoots([]string{root})
	n.cfg.Node.Tests.AllowedDirs = []string{allowed}

	// Запрашиваем outside через ../ из allowed.
	m := proto.New(proto.KindSpawn)
	m.CmdID = "c1"
	m.Name = "test-trav"
	m.Dir = filepath.Join(allowed, "..", "outside")
	m.SID = "SS00000002"
	m.Test = true
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResDirForbidden {
		t.Fatalf("Result = %q, хочу DIR_FORBIDDEN (detail=%q)", rep.Result, rep.Detail)
	}
}

// TestSpawnTestSessionSymlinkEscape — симлинк из allowed каталога, указывающий
// наружу → DIR_FORBIDDEN.
func TestSpawnTestSessionSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	allowed := filepath.Join(root, "test")
	outside := filepath.Join(root, "outside")
	for _, d := range []string{allowed, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Симлинк в allowed → outside.
	link := filepath.Join(allowed, "leak")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "", errors.New("unexpected")
	}
	n := newTestNode(t, ex)
	n.SetProjectRoots([]string{root})
	n.cfg.Node.Tests.AllowedDirs = []string{allowed}

	m := proto.New(proto.KindSpawn)
	m.CmdID = "c1"
	m.Name = "test-sym"
	m.Dir = link // симлинк в allowed, но указывает на outside
	m.SID = "SS00000003"
	m.Test = true
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResDirForbidden {
		t.Fatalf("Result = %q, хочу DIR_FORBIDDEN (detail=%q)", rep.Result, rep.Detail)
	}
}

// --- list_dirs ---

func TestListDirs(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"b", "a"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ex := &fakeExec{}
	n := newTestNode(t, ex)
	n.SetProjectRoots([]string{root})
	m := proto.New(proto.KindListDirs)
	m.CmdID = "c1"
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != ResSent {
		t.Fatalf("Result = %q, хочу SENT", rep.Result)
	}
	dirs := strings.Split(rep.Detail, "\n")
	if len(dirs) != 2 || !strings.HasSuffix(dirs[0], "/a") || !strings.HasSuffix(dirs[1], "/b") {
		t.Errorf("dirs = %v, хочу [a b] в порядке сортировки", dirs)
	}
	want, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Roots) != 1 || rep.Roots[0] != want {
		t.Errorf("Roots = %v, хочу [%s]", rep.Roots, want)
	}
}

// TestListDirsZeroConfig — узел с нулевым Config (Web.DirsMax = 0: минимальный
// конфиг узла без web-секции). До фикса listDirs обрезал dirs до dirs[:0] →
// пустой список; после фикса (DirsMaxOrDefault, defaults.go) — все каталоги.
func TestListDirsZeroConfig(t *testing.T) {
	cfg := &config.Config{} // нулевой: Web.DirsMax = 0
	cfg.Node.TmuxSockets = []string{"default"}
	prof, err := profiles.LoadEmbeddedQwen()
	if err != nil {
		t.Fatal(err)
	}
	n, err := New(cfg, prof, &fakeExec{}, clock.NewReal(),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for _, sub := range []string{"BotBoss", "migration"} {
		if err := os.Mkdir(filepath.Join(root, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	n.SetProjectRoots([]string{root})
	m := proto.New(proto.KindListDirs)
	m.CmdID = "c1"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != ResSent {
		t.Fatalf("Result = %q, хочу SENT", rep.Result)
	}
	var dirs []string
	for _, d := range strings.Split(rep.Detail, "\n") {
		if d != "" {
			dirs = append(dirs, d)
		}
	}
	t.Logf("listDirs (DirsMax=0): %d каталогов: %v", len(dirs), dirs)
	if len(dirs) != 2 {
		t.Errorf("listDirs = %d каталогов (%v), хочу 2", len(dirs), dirs)
	}
}

// list_dirs → reply.msg(): Roots попадает в существующее поле proto
// ProjectRoots (подсказка веба с конкретными путями).
func TestReplyMsgCarriesRoots(t *testing.T) {
	m := Reply{CmdID: "c1", Result: ResSent, Roots: []string{"/root/a"}}.msg()
	if len(m.ProjectRoots) != 1 || m.ProjectRoots[0] != "/root/a" {
		t.Errorf("ProjectRoots = %v, хочу [/root/a]", m.ProjectRoots)
	}
	if m.CmdID != "c1" || m.Result != ResSent {
		t.Errorf("msg() = %+v", m)
	}
}

// --- kill_session / release_pane / respawn ---

func TestKillSession(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "list-panes") {
			return "sessname\t0\t0\t%7\t1234\tbash\t0\t\t\t/dir\n", nil
		}
		if strings.Contains(strings.Join(args, " "), "display-message") {
			return "sessname\n", nil
		}
		return "", nil
	}
	n := newTestNode(t, ex)
	seedPane(t, n, "%7", "default")
	m := proto.New(proto.KindKillSession)
	m.CmdID = "c1"
	m.PaneID = "%7"
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResKilled || rep.Detail != "sessname" {
		t.Fatalf("Result=%q Detail=%q, хочу KILLED/sessname", rep.Result, rep.Detail)
	}
	if !ex.callContains("kill-session", "sessname") {
		t.Error("kill-session не вызван с именем сессии")
	}
}

// TestKillSessionByName — v0.3.65: kill по имени tmux-сессии (PaneID пуст):
// has-session находит сокет → kill-session → KILLED. Диалог «Сессия уже
// существует» убивает мешающую сессию без панели-метки.
func TestKillSessionByName(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "has-session") {
			return "", nil // сессия есть
		}
		return "", nil
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindKillSession)
	m.CmdID = "c1"
	m.TmuxSession = "OlvinLab"
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResKilled || rep.Detail != "OlvinLab" {
		t.Fatalf("Result=%q Detail=%q, хочу KILLED/OlvinLab", rep.Result, rep.Detail)
	}
	if !ex.callContains("kill-session", "OlvinLab") {
		t.Error("kill-session не вызван с именем сессии")
	}
}

// TestKillSessionByNameNotFound — сессии нет ни на одном сокете → PANE_GONE
// (нечего убивать; координатор засчитывает как успех).
func TestKillSessionByNameNotFound(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "", errors.New("no session")
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindKillSession)
	m.CmdID = "c1"
	m.TmuxSession = "ghost"
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != ResPaneGone {
		t.Fatalf("Result=%q, хочу PANE_GONE", rep.Result)
	}
	if ex.callContains("kill-session", "ghost") {
		t.Error("kill-session вызван без has-session-попадания")
	}
}

// TestKillSessionSIDMismatch — координатор несёт SID, а панель принадлежит
// другой сессии (tmux-рестарт, %0 повторно выдана): узел отказывается убивать.
func TestKillSessionSIDMismatch(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "list-panes") {
			// Панель %7 сейчас принадлежит сессии OTHER (sid S-other).
			return "sessname\t0\t0\t%7\t1234\tbash\t0\tS-other\t\t/dir\n", nil
		}
		return "", nil
	}
	n := newTestNode(t, ex)
	seedPane(t, n, "%7", "default")
	m := proto.New(proto.KindKillSession)
	m.CmdID, m.PaneID, m.SID = "c1", "%7", "S-want"
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResPaneChanged {
		t.Fatalf("Result=%q, хочу PANE_CHANGED (SID-несовпадение)", rep.Result)
	}
	if ex.callContains("kill-session", "sessname") {
		t.Error("kill-session вызван при SID-несовпадении")
	}
}

// TestKillSessionTmuxSessionMismatch — имя tmux-сессии не совпадает: отказ.
func TestKillSessionTmuxSessionMismatch(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "list-panes") {
			return "realname\t0\t0\t%7\t1234\tbash\t0\t\t\t/dir\n", nil
		}
		return "", nil
	}
	n := newTestNode(t, ex)
	seedPane(t, n, "%7", "default")
	m := proto.New(proto.KindKillSession)
	m.CmdID, m.PaneID, m.TmuxSession = "c1", "%7", "wantname"
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResPaneChanged {
		t.Fatalf("Result=%q, хочу PANE_CHANGED (tmux-имя не совпадает)", rep.Result)
	}
}

// TestKillSessionNotInSnapshot — инцидент владельца (2026-12-05): kill_session
// сразу после spawn, пока снимок узла ещё не видел панель. Старый код брал
// сокет из снимка (socketFor) и возвращал PANE_GONE без попытки — tmux-сессия
// выживала удаление. Опрос сокетов находит панель: KILLED + kill-session.
func TestKillSessionNotInSnapshot(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "list-panes") {
			return "rpcheck\t0\t0\t%17\t1234\tbash\t0\tS-want\t\t/dir\n", nil
		}
		return "", nil
	}
	n := newTestNode(t, ex)
	// Панель НЕ посеяна в снимок — именно этот случай и ломался.
	m := proto.New(proto.KindKillSession)
	m.CmdID, m.PaneID, m.SID, m.TmuxSession = "c1", "%17", "S-want", "rpcheck"
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResKilled || rep.Detail != "rpcheck" {
		t.Fatalf("Result=%q Detail=%q, хочу KILLED/rpcheck", rep.Result, rep.Detail)
	}
	if !ex.callContains("kill-session", "rpcheck") {
		t.Error("kill-session не вызван: панель вне снимка не найдена опросом сокетов")
	}
}

// TestKillSessionKillFailureHonest — сбой kill-session — честный KILL_FAILED,
// а не PANE_GONE: координатор не засчитает удаление как успех (иначе tmux-
// сессия выживала при «успешном» удалении).
func TestKillSessionKillFailureHonest(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "list-panes") {
			return "sessname\t0\t0\t%7\t1234\tbash\t0\tS-want\t\t/dir\n", nil
		}
		if strings.Contains(strings.Join(args, " "), "kill-session") {
			return "", errors.New("tmux: kill-session: server error")
		}
		return "", nil
	}
	n := newTestNode(t, ex)
	seedPane(t, n, "%7", "default")
	m := proto.New(proto.KindKillSession)
	m.CmdID, m.PaneID, m.SID = "c1", "%7", "S-want"
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != ResKillFailed {
		t.Fatalf("Result=%q, хочу KILL_FAILED (сбой kill-session — не PANE_GONE)", rep.Result)
	}
}

// TestKillSessionPaneNowhere — панели нет ни на одном сокете: PANE_GONE
// (честный: tmux-сессия действительно исчезла), kill-session не вызывается.
func TestKillSessionPaneNowhere(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "", errors.New("can't find pane: %7")
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindKillSession)
	m.CmdID, m.PaneID, m.SID = "c1", "%7", "S-want"
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != ResPaneGone {
		t.Fatalf("Result=%q, хочу PANE_GONE", rep.Result)
	}
	if c := ex.callCount("kill-session"); c != 0 {
		t.Errorf("kill-session вызван %d раз(а) без панели", c)
	}
}

func TestReleasePane(t *testing.T) {
	ex := &fakeExec{}
	n := newTestNode(t, ex)
	seedPane(t, n, "%9", "default")
	m := proto.New(proto.KindReleasePane)
	m.CmdID = "c1"
	m.PaneID = "%9"
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != ResSent {
		t.Fatalf("Result = %q, хочу SENT", rep.Result)
	}
	if !ex.callContains("set-option", "-u", "@runpilot_sid") {
		t.Error("release_pane не снял @runpilot_sid (unset)")
	}
}

func TestRespawn(t *testing.T) {
	ex := &fakeExec{}
	n := newTestNode(t, ex)
	seedPane(t, n, "%3", "default")
	m := proto.New(proto.KindRespawn)
	m.CmdID = "c1"
	m.PaneID = "%3"
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResRespawned {
		t.Fatalf("Result = %q, хочу RESPAWNED", rep.Result)
	}
	if !ex.callContains("respawn-pane", "%3") {
		t.Error("respawn-pane не вызван")
	}
}

// --- kill_process ---

func TestKillProcess(t *testing.T) {
	ex := &fakeExec{}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindKillProcess)
	m.CmdID = "c1"
	m.PID = 4242
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResKilled || rep.Detail != "TERM:4242" {
		t.Fatalf("Result=%q Detail=%q, хочу KILLED/TERM:4242", rep.Result, rep.Detail)
	}

	bad := proto.New(proto.KindKillProcess)
	bad.CmdID = "c2"
	bad.PID = 0
	rep2, _ := n.Handle(context.Background(), bad)
	if rep2.Result != ResBadKeys {
		t.Errorf("pid=0 → Result=%q, хочу BAD_KEYS", rep2.Result)
	}
}

// --- update / self-update (CONTROL 3, раздел 14.2) ---

// seedPane — добавить managed-панель в снапшот узла, чтобы socketFor нашла
// сокет (реальный путь: cycle синхронизирует управляемые панели в snap).
func seedPane(t *testing.T, n *Node, paneID, socket string) {
	t.Helper()
	n.snap.sync(PaneInfo{PaneID: paneID, Socket: socket}, detect.State(0), 0, "",
		clock.NewReal().Now())
}

// seedUnmanaged — добавить unmanaged-панель в реестр узла, чтобы socketFor
// нашла сокет (реальный путь: cycle заполняет реестр unmanaged, 8.3 X1).
// НЕ кладёт панель в snap — это и ловит исходный баг adopt→PANE_GONE.
func seedUnmanaged(t *testing.T, n *Node, p PaneInfo) {
	t.Helper()
	if p.Socket == "" {
		p.Socket = "default"
	}
	n.umMu.Lock()
	n.unmanaged[p.PaneID] = p
	n.umMu.Unlock()
}

// withSelftest — временно подменить selftestFunc и вернуть defer-восстановление.
func withSelftest(t *testing.T, fn func(ctx context.Context, bin string, timeout time.Duration) error) {
	t.Helper()
	old := selftestFunc
	selftestFunc = fn
	t.Cleanup(func() { selftestFunc = old })
}

// TestUpdateSelftestFailKeepsOld — CONTROL 3: selftest нового бинарника упал →
// новый НЕ ставится, текущий бинарник остаётся прежним.
func TestUpdateSelftestFailKeepsOld(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "runpilot")
	if err := os.WriteFile(bin, []byte("OLD-BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer node-tok" {
			t.Errorf("download без Bearer-токена узла: %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte("NEW-BIN"))
	}))
	defer srv.Close()

	withSelftest(t, func(_ context.Context, _ string, _ time.Duration) error {
		return errors.New("selftest boom")
	})

	ex := &fakeExec{}
	n := newTestNode(t, ex)
	n.SetBinPath(bin)
	n.SetNodeToken("node-tok")

	m := proto.New(proto.KindUpdate)
	m.CmdID = "c1"
	m.URL = srv.URL
	m.Version = "9.9.9"
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResUpdateFailed {
		t.Fatalf("Result = %q, хочу NODE_UPDATE_FAILED", rep.Result)
	}
	if got, _ := os.ReadFile(bin); string(got) != "OLD-BIN" {
		t.Errorf("бинарник изменился после неудачного selftest: %q", got)
	}
	if _, err := os.Stat(bin + ".new"); !os.IsNotExist(err) {
		t.Errorf("runpilot.new не убран после неудачного selftest")
	}
}

// TestUpdateSuccess — selftest прошёл → бинарник заменён новым (14.2).
func TestUpdateSuccess(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "runpilot")
	if err := os.WriteFile(bin, []byte("OLD-BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("NEW-BIN"))
	}))
	defer srv.Close()
	withSelftest(t, func(_ context.Context, _ string, _ time.Duration) error { return nil })

	ex := &fakeExec{}
	n := newTestNode(t, ex)
	n.SetBinPath(bin)
	n.SetNodeToken("node-tok")

	m := proto.New(proto.KindUpdate)
	m.CmdID = "c1"
	m.URL = srv.URL
	m.Version = "9.9.9"
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResUpdated {
		t.Fatalf("Result = %q, хочу UPDATED", rep.Result)
	}
	if got, _ := os.ReadFile(bin); string(got) != "NEW-BIN" {
		t.Errorf("бинарник не заменён: %q", got)
	}
}

// TestBinVersionFirstLine — `version` выводит две строки (версия + коммит,
// git-сборка); binVersion берёт первую (сверка self-update идёт по версии).
// Без фикса binVersion возвращал «версия\nкоммит» → ≠ m.Version → REFUSED.
func TestBinVersionFirstLine(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "runpilot")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 1.2.3\necho abc1234\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := binVersion(context.Background(), bin); got != "1.2.3" {
		t.Fatalf("binVersion = %q, хочу \"1.2.3\"", got)
	}
}

// TestUpdateSameVersionNoop — W12 (ТЗ 14): целевая версия = текущей → NOOP,
// бинарник не скачивается и не меняется, узел не рестартится.
func TestUpdateSameVersionNoop(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "runpilot")
	if err := os.WriteFile(bin, []byte("OLD-BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	downloaded := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		downloaded = true
		_, _ = w.Write([]byte("NEW-BIN"))
	}))
	defer srv.Close()
	withSelftest(t, func(_ context.Context, _ string, _ time.Duration) error { return nil })

	ex := &fakeExec{}
	n := newTestNode(t, ex)
	n.SetBinPath(bin)
	n.SetNodeToken("node-tok")
	n.SetVersion("9.9.9") // текущая версия узла

	m := proto.New(proto.KindUpdate)
	m.CmdID = "c1"
	m.URL = srv.URL
	m.Version = "9.9.9" // та же версия
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResUpdateNoop {
		t.Fatalf("Result = %q, хочу UPDATE_NOOP", rep.Result)
	}
	if downloaded {
		t.Errorf("бинарник скачан при no-op (не должен)")
	}
	if got, _ := os.ReadFile(bin); string(got) != "OLD-BIN" {
		t.Errorf("бинарник изменился при no-op: %q", got)
	}
}

// TestUpdateDowngradeWithoutFlagRefused — W12 (ТЗ 14): откат на более старую
// версию (build_time target < current) без downgrade=true → REFUSED, бинарник
// не скачивается и не меняется.
func TestUpdateDowngradeWithoutFlagRefused(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "runpilot")
	if err := os.WriteFile(bin, []byte("OLD-BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	downloaded := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		downloaded = true
		_, _ = w.Write([]byte("NEW-BIN"))
	}))
	defer srv.Close()
	withSelftest(t, func(_ context.Context, _ string, _ time.Duration) error { return nil })

	ex := &fakeExec{}
	n := newTestNode(t, ex)
	n.SetBinPath(bin)
	n.SetNodeToken("node-tok")
	n.SetVersion("2.0")
	n.SetBuildTime(2000) // текущий build_time

	m := proto.New(proto.KindUpdate)
	m.CmdID = "c1"
	m.URL = srv.URL
	m.Version = "1.0" // старая версия
	m.BuildTime = 1000 // build_time target < current
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResUpdateRefused {
		t.Fatalf("Result = %q, хочу UPDATE_REFUSED", rep.Result)
	}
	if downloaded {
		t.Errorf("бинарник скачан при откате без downgrade (не должен)")
	}
	if got, _ := os.ReadFile(bin); string(got) != "OLD-BIN" {
		t.Errorf("бинарник изменился при откате без downgrade: %q", got)
	}
}

// TestUpdateDowngradeWithFlagAllowed — W12 (ТЗ 14): откат с downgrade=true →
// допускается (бинарник ставится).
func TestUpdateDowngradeWithFlagAllowed(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "runpilot")
	if err := os.WriteFile(bin, []byte("OLD-BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("NEW-BIN"))
	}))
	defer srv.Close()
	withSelftest(t, func(_ context.Context, _ string, _ time.Duration) error { return nil })

	ex := &fakeExec{}
	n := newTestNode(t, ex)
	n.SetBinPath(bin)
	n.SetNodeToken("node-tok")
	n.SetVersion("2.0")
	n.SetBuildTime(2000)

	m := proto.New(proto.KindUpdate)
	m.CmdID = "c1"
	m.URL = srv.URL
	m.Version = "1.0"
	m.BuildTime = 1000
	m.Downgrade = true // явный откат
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResUpdated {
		t.Fatalf("Result = %q, хочу UPDATED", rep.Result)
	}
}

// TestUpdateShamismatch — CONTROL 3-связанное: SHA-256 не сошёлся → отказ.
func TestUpdateShamismatch(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "runpilot")
	if err := os.WriteFile(bin, []byte("OLD-BIN"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("NEW-BIN"))
	}))
	defer srv.Close()

	ex := &fakeExec{}
	n := newTestNode(t, ex)
	n.SetBinPath(bin)
	m := proto.New(proto.KindUpdate)
	m.CmdID = "c1"
	m.URL = srv.URL
	m.SHA256 = strings.Repeat("0", 64) // неверный
	rep, _ := n.Handle(context.Background(), m)
	if rep.Result != proto.ResUpdateFailed {
		t.Fatalf("Result = %q, хочу NODE_UPDATE_FAILED (sha)", rep.Result)
	}
	if got, _ := os.ReadFile(bin); string(got) != "OLD-BIN" {
		t.Errorf("бинарник изменился при sha-mismatch: %q", got)
	}
}
