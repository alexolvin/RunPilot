package node

// 8.3 X1: adopt (принять открытую tmux-панель под runpilot), дельта pane_gone
// и полный список unmanaged в цикле.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"runpilot/internal/proto"
)

// paneLine — строка list-panes (10 tab-полей).
func paneLine(sess, id string, pid int, cmd string, dead int, sid, exit, dir string) string {
	return fmt.Sprintf("%s\t0\t0\t%s\t%d\t%s\t%d\t%s\t%s\t%s",
		sess, id, pid, cmd, dead, sid, exit, dir)
}

// scanRespond — responder fakeExec для скана/снимка: ps → psOut,
// capture-pane → screenOut, list-panes (любая форма) → paneOut,
// остальные tmux (send-keys/respawn/set-option) → пустой ответ OK.
func scanRespond(psOut, paneOut, screenOut string) func(string, ...string) (string, error) {
	return func(name string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		switch {
		case name == "ps":
			return psOut, nil
		case strings.Contains(joined, "capture-pane"):
			return screenOut, nil
		case strings.Contains(joined, "list-panes"):
			return paneOut, nil
		default:
			return "", nil
		}
	}
}

// TestAdopt — полный путь: UNMANAGED + IDLE → quit_text → respawn-pane -k →
// @runpilot_sid → ADOPTED.
func TestAdopt(t *testing.T) {
	const paneID = "%30"
	// Кода не запущен (bash в панели) — «выход» мгновенный; панель жива.
	psOut := "1\t0\t0\t999999\t/sbin/init\n4242\t1\t1000\t50\tbash\n"
	paneOut := paneLine("manproj", paneID, 4242, "bash", 0, "", "", "~/proj")
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, idleScreen)}
	n := newTestNode(t, ex)
	seedUnmanaged(t, n, PaneInfo{PaneID: paneID})

	m := proto.New(proto.KindAdopt)
	m.CmdID = "c1"
	m.PaneID = paneID
	m.SID = "NEWSID"
	m.Env = map[string]string{"OPENAI_API_KEY": "runpilot"}
	// v0.3.68 (ТЗ 1.9): кодера в панели нет — «Начать заново» (без
	// идентификатора разговора).
	m.Fresh = true
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResAdopted {
		t.Fatalf("Result = %q, хочу ADOPTED", rep.Result)
	}
	if !ex.callContains("send-keys", "-l", n.prof.QuitText) {
		t.Error("не отправлен quit_text (send-keys -l)")
	}
	if !ex.callContains("send-keys", n.prof.SubmitKeys) {
		t.Error("не отправлена submit-клавиша")
	}
	if !ex.callContains("respawn-pane", "-k", paneID) {
		t.Error("нет respawn-pane -k")
	}
	if !ex.callContains("set-option", "@runpilot_sid", "NEWSID") {
		t.Error("не поставлен @runpilot_sid")
	}
}

// TestAdoptNotIdle — кодер в панели BUSY → NOT_IDLE (ТЗ: только IDLE).
func TestAdoptNotIdle(t *testing.T) {
	const paneID = "%31"
	psOut := "1\t0\t0\t999999\t/sbin/init\n5001\t1\t1000\t50\tqwen\n"
	paneOut := paneLine("busy", paneID, 5001, "qwen", 0, "", "", "/p")
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, busyScreen)}
	n := newTestNode(t, ex)
	seedUnmanaged(t, n, PaneInfo{PaneID: paneID})

	m := proto.New(proto.KindAdopt)
	m.CmdID = "c1"
	m.PaneID = paneID
	m.SID = "NEWSID"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResNotIdle {
		t.Fatalf("Result = %q, хочу NOT_IDLE", rep.Result)
	}
	if ex.callContains("respawn-pane") {
		t.Error("respawn при BUSY запрещён")
	}
}

// TestAdoptNoCoderRespawns — v0.3.66: UNKNOWN и кодера в панели нет
// (bash-обёртка — кодер завершился) → штатный выход пропускается, панель
// сразу пересоздаётся (respawn-pane -k + @runpilot_sid) → ADOPTED.
// Сценарий владельца 2026-12-19: «Подключить к RunPilot» для %7 OlvinLab
// на vzu5-big — до правки adopt отдавал NOT_IDLE «UNKNOWN».
func TestAdoptNoCoderRespawns(t *testing.T) {
	const paneID = "%34"
	psOut := "1\t0\t0\t999999\t/sbin/init\n4243\t1\t1000\t50\tbash\n"
	paneOut := paneLine("OlvinLab", paneID, 4243, "bash", 0, "", "", "~/proj")
	bashScreen := "user@vzu5-big:~/OlvinLab$\n"
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, bashScreen)}
	n := newTestNode(t, ex)
	seedUnmanaged(t, n, PaneInfo{PaneID: paneID})

	m := proto.New(proto.KindAdopt)
	m.CmdID = "c1"
	m.PaneID = paneID
	m.SID = "NEWSID"
	m.Env = map[string]string{"OPENAI_API_KEY": "runpilot"}
	// v0.3.68 (ТЗ 1.9): кодера в панели нет — «Начать заново».
	m.Fresh = true
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResAdopted {
		t.Fatalf("Result = %q, хочу ADOPTED", rep.Result)
	}
	if ex.callContains("send-keys") {
		t.Error("send-keys при отсутствии кодера не нужен (выходить не к кому)")
	}
	if ex.callContains("--resume") {
		t.Error("«Начать заново» — respawn без --resume")
	}
	if !ex.callContains("respawn-pane", "-k", paneID) {
		t.Error("нет respawn-pane -k")
	}
	if !ex.callContains("set-option", "@runpilot_sid", "NEWSID") {
		t.Error("не поставлен @runpilot_sid")
	}
}

// TestAdoptUnknownWithCoderQuits — v0.3.67: экран UNKNOWN (разметка не
// описана профилем) но кодер-процесс в панели жив → штатный выход
// (quit_text + submit), ожидание выхода кодера, respawn → ADOPTED. До
// правки guard требовал IDLE и отдавал NOT_IDLE «UNKNOWN» (инцидент
// владельца 2026-12-20: vzu5-big %7 OlvinLab — qwen 0.30.2, ввод с
// отступом «  * …» + оверлей фидбэка).
//
// v0.3.72 (задача Б): профиль 0.31.x распознаёт тот экран (ввод с
// отступом + опрос PartyPad → PROMPT, см. TestAdoptPromptWithCoderQuits)
// — ветка UNKNOWN проверяется экраном с нераспознанным маркером ввода.
func TestAdoptUnknownWithCoderQuits(t *testing.T) {
	const paneID = "%35"
	// Реальное дерево процессов %7: bash-обёртка (pane_pid) → qwen (кодер).
	psWithCoder := "1\t0\t0\t999999\t/sbin/init\n" +
		"2916502\t1\t1000\t50\tbash\n" +
		"2916504\t2916502\t1000\t50\tqwen\n"
	psNoCoder := "1\t0\t0\t999999\t/sbin/init\n2916502\t1\t1000\t50\tbash\n"
	paneOut := paneLine("OlvinLab", paneID, 2916502, "bash", 0, "", "", "~/OlvinLab")
	// Маркер ввода «◇» профилем не описан (0.31.x распознаёт «  * …» и
	// «  > …») → экран UNKNOWN.
	unknownScreen := "────────────────────────────────────────────────\n" +
		"  ◇   Type your message or @path/to/file\n" +
		"────────────────────────────────────────────────\n" +
		"  ➜ /tmp/proj · qwen3.6-27b\n"
	// Stateful ps: guard видит кодера; после /quit кодер завершился —
	// первый же опрос цикла ожидания выходит (тест без 20s таймаута).
	psCalls := 0
	ex := &fakeExec{respond: func(name string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		switch {
		case name == "ps":
			psCalls++
			if psCalls == 1 {
				return psWithCoder, nil
			}
			return psNoCoder, nil
		case strings.Contains(joined, "capture-pane"):
			return unknownScreen, nil
		case strings.Contains(joined, "list-panes"):
			return paneOut, nil
		default:
			return "", nil
		}
	}}
	n := newTestNode(t, ex)
	seedUnmanaged(t, n, PaneInfo{PaneID: paneID})

	m := proto.New(proto.KindAdopt)
	m.CmdID = "c1"
	m.PaneID = paneID
	m.SID = "NEWSID"
	m.Env = map[string]string{"OPENAI_API_KEY": "runpilot"}
	// v0.3.68 (ТЗ 1.9): кодер жив, идентификатора разговора в аргументах
	// нет — «Начать заново» (тест проверяет выход/ожидание/respawn).
	m.Fresh = true
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResAdopted {
		t.Fatalf("Result = %q, хочу ADOPTED", rep.Result)
	}
	if !ex.callContains("send-keys", "-l", n.prof.QuitText) {
		t.Error("не отправлен quit_text (send-keys -l)")
	}
	if !ex.callContains("send-keys", n.prof.SubmitKeys) {
		t.Error("не отправлена submit-клавиша")
	}
	if !ex.callContains("respawn-pane", "-k", paneID) {
		t.Error("нет respawn-pane -k")
	}
	if !ex.callContains("set-option", "@runpilot_sid", "NEWSID") {
		t.Error("не поставлен @runpilot_sid")
	}
}

// TestAdoptPromptWithCoderQuits — v0.3.72 (задача Б): профиль 0.31.x
// распознаёт экран владельца 0.30.2 (ввод с отступом + оверлей опроса
// PartyPad «How is Qwen doing…») как PROMPT («ждёт решения»). Кодер жив
// и ждёт решения пользователя — adopt не блокируется (в отличие от
// BUSY/WAIT_UI): штатный выход (quit_text + submit), ожидание выхода
// кодера, respawn → ADOPTED.
func TestAdoptPromptWithCoderQuits(t *testing.T) {
	const paneID = "%38"
	psWithCoder := "1\t0\t0\t999999\t/sbin/init\n" +
		"2916502\t1\t1000\t50\tbash\n" +
		"2916504\t2916502\t1000\t50\tqwen\n"
	psNoCoder := "1\t0\t0\t999999\t/sbin/init\n2916502\t1\t1000\t50\tbash\n"
	paneOut := paneLine("OlvinLab", paneID, 2916502, "bash", 0, "", "", "~/OlvinLab")
	// Экран qwen 0.30.2/0.31.x: ввод с отступом + опрос PartyPad —
	// approval_regex матчит «How is Qwen doing this session» → PROMPT
	// (порядок классификации wait→busy→approval→idle).
	promptScreen := "────────────────────────────────────────────────\n" +
		"  *   Type your message or @path/to/file\n" +
		"────────────────────────────────────────────────\n" +
		"  ➜ /tmp/proj · qwen3.6-27b\n" +
		" How is Qwen doing this session?  1) Great  2) Fine  3) Meh  0) Dismiss\n"
	// Stateful ps: guard видит кодера; после /quit кодер завершился —
	// первый же опрос цикла ожидания выходит (тест без 20s таймаута).
	psCalls := 0
	ex := &fakeExec{respond: func(name string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		switch {
		case name == "ps":
			psCalls++
			if psCalls == 1 {
				return psWithCoder, nil
			}
			return psNoCoder, nil
		case strings.Contains(joined, "capture-pane"):
			return promptScreen, nil
		case strings.Contains(joined, "list-panes"):
			return paneOut, nil
		default:
			return "", nil
		}
	}}
	n := newTestNode(t, ex)
	seedUnmanaged(t, n, PaneInfo{PaneID: paneID})

	m := proto.New(proto.KindAdopt)
	m.CmdID = "c1"
	m.PaneID = paneID
	m.SID = "NEWSID"
	m.Env = map[string]string{"OPENAI_API_KEY": "runpilot"}
	m.Fresh = true
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResAdopted {
		t.Fatalf("Result = %q, хочу ADOPTED (PROMPT с живым кодером не блокирует adopt)", rep.Result)
	}
	if !ex.callContains("send-keys", "-l", n.prof.QuitText) {
		t.Error("не отправлен quit_text (send-keys -l)")
	}
	if !ex.callContains("send-keys", n.prof.SubmitKeys) {
		t.Error("не отправлена submit-клавиша")
	}
	if !ex.callContains("respawn-pane", "-k", paneID) {
		t.Error("нет respawn-pane -k")
	}
	if !ex.callContains("set-option", "@runpilot_sid", "NEWSID") {
		t.Error("не поставлен @runpilot_sid")
	}
}

// TestAdoptPromptNoCoderRespawns — v0.3.72 (задача Б): PROMPT без кодера
// в панели (опрос PartyPad поверх bash-оболочки — фикстура 0.31.0/
// approval_poll_031) — как в v0.3.66: выход пропускается (выходить не к
// кому), панель сразу пересоздаётся → ADOPTED.
func TestAdoptPromptNoCoderRespawns(t *testing.T) {
	const paneID = "%39"
	psOut := "1\t0\t0\t999999\t/sbin/init\n2916502\t1\t1000\t50\tbash\n"
	paneOut := paneLine("PartyPad", paneID, 2916502, "bash", 0, "", "", "~/PartyPad")
	pollScreen := "●︎ How is Qwen doing this session? (optional)\n" +
		"\n" +
		"1: Good 2: Bad 3: Fine 0: Dismiss\n" +
		"\n" +
		"────────────────────────────────────────────────\n" +
		"[admin@vzu5-big PartyPad]$  Qwen/Qwen4-Max · 262.1k Context 29.6% used\n"
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, pollScreen)}
	n := newTestNode(t, ex)
	seedUnmanaged(t, n, PaneInfo{PaneID: paneID})

	m := proto.New(proto.KindAdopt)
	m.CmdID = "c1"
	m.PaneID = paneID
	m.SID = "NEWSID"
	m.Env = map[string]string{"OPENAI_API_KEY": "runpilot"}
	m.Fresh = true
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResAdopted {
		t.Fatalf("Result = %q, хочу ADOPTED", rep.Result)
	}
	if ex.callContains("send-keys") {
		t.Error("send-keys при отсутствии кодера не нужен (выходить не к кому)")
	}
	if !ex.callContains("respawn-pane", "-k", paneID) {
		t.Error("нет respawn-pane -k")
	}
	if !ex.callContains("set-option", "@runpilot_sid", "NEWSID") {
		t.Error("не поставлен @runpilot_sid")
	}
}

// TestAdoptContextUnknown — v0.3.68 (ТЗ 1.9, дефект 1): идентификатора
// разговора нет (аргументы кодера пусты) и «Начать заново» не задано →
// CONTEXT_UNKNOWN + записи разговоров каталога панели (выбор владельца;
// та же ветка, что restore, ТЗ 1.8). Панель не перезапускается.
func TestAdoptContextUnknown(t *testing.T) {
	const paneID = "%36"
	dir := "/home/user/OlvinLab"
	home := t.TempDir()
	t.Setenv("QWEN_HOME", home)
	chatsDir := filepath.Join(home, "projects", "-home-user-OlvinLab", "chats")
	if err := os.MkdirAll(chatsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	write := func(name, body string, mt time.Time) {
		p := filepath.Join(chatsDir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	write("old.jsonl", "AAAAAAAAAA", now.Add(-time.Hour)) // 10 байт
	write("new.jsonl", "BBBBBBBBBBBBBBBBBBBB", now)       // 20 байт

	psOut := "1\t0\t0\t999999\t/sbin/init\n4248\t1\t1000\t50\tbash\n"
	paneOut := paneLine("OlvinLab", paneID, 4248, "bash", 0, "", "", dir)
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, idleScreen)}
	n := newTestNode(t, ex)
	seedUnmanaged(t, n, PaneInfo{PaneID: paneID})

	m := proto.New(proto.KindAdopt)
	m.CmdID = "c1"
	m.PaneID = paneID
	m.SID = "NEWSID"
	m.Env = map[string]string{"OPENAI_API_KEY": "runpilot"}
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResContextUnknown {
		t.Fatalf("Result = %q, хочу CONTEXT_UNKNOWN", rep.Result)
	}
	if len(rep.Chats) != 2 {
		t.Fatalf("Chats = %+v, хочу 2 записи", rep.Chats)
	}
	if rep.Chats[0].File != "new.jsonl" || rep.Chats[0].Size != 20 ||
		rep.Chats[1].File != "old.jsonl" || rep.Chats[1].Size != 10 {
		t.Fatalf("Chats = %+v, хочу [new.jsonl(20Б), old.jsonl(10Б)] — от свежих к старым",
			rep.Chats)
	}
	if ex.callContains("respawn-pane") || ex.callContains("send-keys") {
		t.Error("без выбора записи панель не перезапускается")
	}
}

// TestAdoptResume — v0.3.68 (ТЗ 1.9, дефект 1): «Сохранить контекст»
// (дефолт) с идентификатором — координатор передаёт его в QwenSessionID →
// respawn-pane с --resume <uuid>: разговор продолжается, панель принимается.
func TestAdoptResume(t *testing.T) {
	const paneID = "%37"
	psOut := "1\t0\t0\t999999\t/sbin/init\n4249\t1\t1000\t50\tbash\n"
	paneOut := paneLine("OlvinLab", paneID, 4249, "bash", 0, "", "", "/home/user/OlvinLab")
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, idleScreen)}
	n := newTestNode(t, ex)
	seedUnmanaged(t, n, PaneInfo{PaneID: paneID})

	m := proto.New(proto.KindAdopt)
	m.CmdID = "c1"
	m.PaneID = paneID
	m.SID = "NEWSID"
	m.Env = map[string]string{"OPENAI_API_KEY": "runpilot"}
	m.QwenSessionID = "uuid-ctx"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResAdopted {
		t.Fatalf("Result = %q, хочу ADOPTED", rep.Result)
	}
	if !ex.callContains("respawn-pane", "-k", paneID) {
		t.Error("нет respawn-pane -k")
	}
	if !ex.callContains("--resume", "uuid-ctx") {
		t.Error("нет --resume <uuid> (разговор должен продолжиться)")
	}
	if !ex.callContains("set-option", "@runpilot_sid", "NEWSID") {
		t.Error("не поставлен @runpilot_sid")
	}
}

// TestGatewaySIDFromURL — sid из адреса шлюза кодера (<base>/s/<sid>/v1);
// без подстроки или пустой sid → "" (ТЗ 1.9, дефект 3).
func TestGatewaySIDFromURL(t *testing.T) {
	cases := []struct{ url, want string }{
		{"http://gw:8787/s/S-1/v1", "S-1"},
		{"http://gw:8787/s/uuid-x/v1/chat", "uuid-x"},
		{"http://gw:8787/v1", ""},
		{"http://gw:8787/s//v1", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := gatewaySIDFromURL(c.url); got != c.want {
			t.Errorf("gatewaySIDFromURL(%q) = %q, хочу %q", c.url, got, c.want)
		}
	}
}

// TestResumeIDFromArgs — uuid из командной строки кодера: --resume
// приоритетнее --session-id; аргументов нет → "" (ТЗ 1.9, дефект 1).
func TestResumeIDFromArgs(t *testing.T) {
	cases := []struct{ args, want string }{
		{"qwen --resume u1 --session-id u2", "u1"},
		{"qwen --session-id u2", "u2"},
		{"qwen --resume", ""},
		{"qwen", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := resumeIDFromArgs(c.args); got != c.want {
			t.Errorf("resumeIDFromArgs(%q) = %q, хочу %q", c.args, got, c.want)
		}
	}
}

// TestCoderPIDInTable — первый PID кодера в дереве панели (cmdline-совпадение);
// кодера нет → 0; re пуст → 0 (ТЗ 1.9: по нему читаются адрес шлюза и аргументы).
func TestCoderPIDInTable(t *testing.T) {
	re := regexp.MustCompile(`qwen`)
	tab := &procTable{
		children: map[int][]int{1: {10}, 10: {11, 12}},
		args: map[int]string{
			1: "/sbin/init", 10: "bash",
			11: "qwen --resume u1", 12: "node app.js",
		},
	}
	if got := coderPIDInTable(tab, 10, re); got != 11 {
		t.Errorf("coderPIDInTable(10) = %d, хочу 11", got)
	}
	if got := coderPIDInTable(tab, 1, re); got != 11 {
		t.Errorf("coderPIDInTable(1) = %d, хочу 11 (BFS через дерево)", got)
	}
	if got := coderPIDInTable(tab, 99, re); got != 0 {
		t.Errorf("coderPIDInTable(99) = %d, хочу 0 (панели нет)", got)
	}
	if got := coderPIDInTable(tab, 10, nil); got != 0 {
		t.Errorf("coderPIDInTable(nil re) = %d, хочу 0", got)
	}
}

// TestCycleUnmanagedGatewaySIDResumeID — цикл (ТЗ 1.9, дефекты 1 и 3):
// UNMANAGED-панель с кодером — снимок несёт GatewaySID (из адреса шлюза
// кодера) и ResumeID (из аргументов кодера).
func TestCycleUnmanagedGatewaySIDResumeID(t *testing.T) {
	psOut := "1\t0\t0\t999999\t/sbin/init\n" +
		"5002\t1\t1000\t50\tqwen --resume uuid-c\n"
	unmanaged := paneLine("s2", "%32", 5002, "qwen", 0, "", "", "/p2")
	ex := &fakeExec{respond: scanRespond(psOut, unmanaged, idleScreen)}
	n := restoreNode(t, ex, map[int]string{5002: GatewayCoderURL(testExternalGateway, "S-XYZ")})

	var msgs []proto.Msg
	if err := n.cycle(context.Background(), func(m proto.Msg) error {
		msgs = append(msgs, m)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.Type != proto.KindUnmanaged || len(m.Unmanaged) != 1 {
			continue
		}
		u := m.Unmanaged[0]
		if u.GatewaySID != "S-XYZ" || u.ResumeID != "uuid-c" {
			t.Fatalf("unmanaged = %+v, хочу GatewaySID=S-XYZ ResumeID=uuid-c", u)
		}
		return
	}
	t.Fatal("нет KindUnmanaged со снимком панели в цикле")
}

// TestAdoptManaged — панель уже с @runpilot_sid → MANAGED.
func TestAdoptManaged(t *testing.T) {
	const paneID = "%32"
	psOut := "1\t0\t0\t999999\t/sbin/init\n5002\t1\t1000\t50\tqwen\n"
	paneOut := paneLine("old", paneID, 5002, "qwen", 0, "OLDSID", "", "/p")
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, idleScreen)}
	n := newTestNode(t, ex)
	seedPane(t, n, paneID, "default")

	m := proto.New(proto.KindAdopt)
	m.CmdID = "c1"
	m.PaneID = paneID
	m.SID = "NEWSID"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResManaged || rep.Detail != "OLDSID" {
		t.Fatalf("Result = %q/%q, хочу MANAGED/OLDSID", rep.Result, rep.Detail)
	}
}

// TestAdoptPaneGone — панели нет ни в снапшоте, ни в реестре unmanaged →
// PANE_GONE (socketFor не нашёл сокет — исходный сценарий «панель отсутствует»).
func TestAdoptPaneGone(t *testing.T) {
	const paneID = "%33"
	ex := &fakeExec{respond: scanRespond("", "", "")}
	n := newTestNode(t, ex)

	m := proto.New(proto.KindAdopt)
	m.CmdID = "c1"
	m.PaneID = paneID
	m.SID = "NEWSID"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != ResPaneGone {
		t.Fatalf("Result = %q, хочу PANE_GONE", rep.Result)
	}
}

// TestCyclePaneGoneAndUnmanaged — цикл: управляемая панель исчезла →
// KindPaneGone дельта; UNMANAGED-панель → полный список unmanaged.
func TestCyclePaneGoneAndUnmanaged(t *testing.T) {
	psOut := "1\t0\t0\t999999\t/sbin/init\n" +
		"5001\t1\t1000\t50\tqwen\n" +
		"5002\t1\t1000\t50\tqwen\n"
	managed := paneLine("s1", "%31", 5001, "qwen", 0, "S1", "", "/p1")
	unmanaged := paneLine("s2", "%32", 5002, "qwen", 0, "", "", "/p2")
	ex := &fakeExec{respond: scanRespond(psOut, managed+"\n"+unmanaged, idleScreen)}
	n := newTestNode(t, ex)

	send := func(m proto.Msg) error { return nil }
	if err := n.cycle(context.Background(), send); err != nil {
		t.Fatal(err)
	}
	// Второй цикл: %31 исчез, %32 осталась.
	ex.respond = scanRespond(psOut, unmanaged, idleScreen)
	var msgs []proto.Msg
	if err := n.cycle(context.Background(), func(m proto.Msg) error {
		msgs = append(msgs, m)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gone, unman := false, -1
	for _, m := range msgs {
		if m.Type == proto.KindPaneGone {
			gone = m.PaneID == "%31" && m.SID == "S1"
		}
		if m.Type == proto.KindUnmanaged {
			unman = len(m.Unmanaged)
		}
	}
	if !gone {
		t.Error("нет дельты pane_gone для %31/S1")
	}
	if unman != 1 {
		t.Errorf("unmanaged = %d, хочу 1 (%%32)", unman)
	}
	// Реестр unmanaged (8.3 X1): после цикла содержит только живую %32.
	if _, ok := n.unmanaged["%32"]; !ok {
		t.Error("реестр unmanaged не содержит %32 после цикла")
	}
	if _, ok := n.unmanaged["%31"]; ok {
		t.Error("реестр unmanaged содержит исчезнувшую %31")
	}
}
