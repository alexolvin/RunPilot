package node

// v0.3.68 (ТЗ 1.8): restore — «Восстановить» завершённую сессию. Ветки:
//   - кодер жив, адрес его шлюза = /s/<sid>/v1 → метка @runpilot_sid без
//     перезапуска процесса и без клавиш (повторный вызов идемпотентен);
//   - у кодера чужой адрес шлюза → PANE_FOREIGN;
//   - кодера нет, qwen_session_id задан → respawn-pane с --resume <uuid>;
//   - кодера нет, qwen_session_id пуст → CONTEXT_UNKNOWN + записи
//     разговоров каталога панели;
//   - панели нет → PANE_GONE.
//
// Панель ищется и по pane_id (socketFor), и по имени tmux-сессии опросом
// настроенных сокетов (PaneID пуст — все GONE-сессии прода).

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"runpilot/internal/proto"
)

// restoreMsg — команда restore сессии SID (панель PANE_ID, tmux-сессия TS,
// запись разговора QSID). Env — окружение кодера (как spawnEnv координатора).
func restoreMsg(sid, paneID, ts, qsid string) proto.Msg {
	m := proto.New(proto.KindRestore)
	m.CmdID = "c-restore"
	m.SID = sid
	m.PaneID = paneID
	m.TmuxSession = ts
	m.QwenSessionID = qsid
	m.Env = map[string]string{"OPENAI_API_KEY": "runpilot"}
	return m
}

// restoreNode — узел с gateway_url и подменённым readOpenAIBaseURL:
// адрес шлюза кодеров — из envs (таблица процессов синтетическая,
// /proc/<pid>/environ реального узла нет — как procStartTimeFn).
func restoreNode(t *testing.T, ex *fakeExec, envs map[int]string) *Node {
	t.Helper()
	n := newTestNode(t, ex)
	n.SetGatewayURL(testExternalGateway)
	old := readOpenAIBaseURL
	readOpenAIBaseURL = func(pid int) string { return envs[pid] }
	t.Cleanup(func() { readOpenAIBaseURL = old })
	return n
}

// TestRestoreLiveCoder — кодер жив, адрес его шлюза = /s/<sid>/v1 этой
// сессии: вернуть метку @runpilot_sid, снять @runpilot_exit и записать
// system-settings.json — процесс НЕ перезапускать, клавиши НЕ отправлять
// (ТЗ 1.8 ветка 1; повторный вызов идёт тем же путём — 200 без действий).
func TestRestoreLiveCoder(t *testing.T) {
	const paneID = "%40"
	// Реальное дерево: bash-обёртка (pane_pid) → qwen (кодер).
	psOut := "1\t0\t0\t999999\t/sbin/init\n" +
		"4242\t1\t1000\t50\tbash\n" +
		"4243\t4242\t1000\t50\tqwen\n"
	paneOut := paneLine("OlvinLab", paneID, 4242, "bash", 0, "", "", "/home/user/OlvinLab")
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, idleScreen)}
	n := restoreNode(t, ex, map[int]string{4243: GatewayCoderURL(testExternalGateway, "S-REST")})
	seedPane(t, n, paneID, "default")

	rep, err := n.Handle(context.Background(), restoreMsg("S-REST", paneID, "OlvinLab", "uuid-1"))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResRestored || rep.Detail != paneID {
		t.Fatalf("Result/Detail = %q/%q, хочу %q/%s",
			rep.Result, rep.Detail, proto.ResRestored, paneID)
	}
	if !ex.callContains("set-option", "@runpilot_sid", "S-REST") {
		t.Error("метка @runpilot_sid не возвращена")
	}
	if !ex.callContains("-u", "@runpilot_exit") {
		t.Error("@runpilot_exit не снят")
	}
	if ex.callContains("respawn-pane") {
		t.Error("кодер жив — respawn не нужен")
	}
	if ex.callContains("send-keys") {
		t.Error("кодер жив — клавиши не отправляются")
	}
}

// TestRestorePaneForeign — у кодера чужой sid (адрес шлюза ≠ /s/<sid>/v1
// этой сессии) → PANE_FOREIGN с текущим адресом в Detail; панель не
// трогается (ни respawn, ни метка).
func TestRestorePaneForeign(t *testing.T) {
	const paneID = "%41"
	psOut := "1\t0\t0\t999999\t/sbin/init\n4244\t1\t1000\t50\tqwen\n"
	paneOut := paneLine("PartyPad", paneID, 4244, "qwen", 0, "", "", "/home/user/PartyPad")
	foreign := GatewayCoderURL(testExternalGateway, "OTHER-SID")
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, idleScreen)}
	n := restoreNode(t, ex, map[int]string{4244: foreign})
	seedPane(t, n, paneID, "default")

	rep, err := n.Handle(context.Background(), restoreMsg("S-REST", paneID, "PartyPad", "uuid-1"))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResPaneForeign || rep.Detail != foreign {
		t.Fatalf("Result/Detail = %q/%q, хочу PANE_FOREIGN/%s",
			rep.Result, rep.Detail, foreign)
	}
	if ex.callContains("respawn-pane") || ex.callContains("set-option", "@runpilot_sid", "S-REST") {
		t.Error("чужой кодер — панель не трогается")
	}
}

// TestRestoreCoderNoURL — кодер жив, но OPENAI_BASE_URL не найден →
// PANE_FOREIGN («адрес шлюза кодера не найден») — честнее, чем respawn:
// кодер в панели есть, сверить не с чем.
func TestRestoreCoderNoURL(t *testing.T) {
	const paneID = "%41"
	psOut := "1\t0\t0\t999999\t/sbin/init\n4244\t1\t1000\t50\tqwen\n"
	paneOut := paneLine("PartyPad", paneID, 4244, "qwen", 0, "", "", "/home/user/PartyPad")
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, idleScreen)}
	n := restoreNode(t, ex, map[int]string{}) // адрес шлюза не найден
	seedPane(t, n, paneID, "default")

	rep, err := n.Handle(context.Background(), restoreMsg("S-REST", paneID, "PartyPad", "uuid-1"))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResPaneForeign || rep.Detail != "адрес шлюза кодера не найден" {
		t.Fatalf("Result/Detail = %q/%q, хочу PANE_FOREIGN/«адрес шлюза кодера не найден»",
			rep.Result, rep.Detail)
	}
}

// TestRestoreRespawnResume — кодера нет в панели (bash-обёртка),
// qwen_session_id задан → respawn-pane с --resume <uuid> + метка
// @runpilot_sid (ТЗ 1.8 ветка 2; кодер возобновляет запись разговора).
func TestRestoreRespawnResume(t *testing.T) {
	const paneID = "%42"
	psOut := "1\t0\t0\t999999\t/sbin/init\n4245\t1\t1000\t50\tbash\n"
	paneOut := paneLine("BotBoss-A", paneID, 4245, "bash", 0, "", "", "/home/user/BotBoss-A")
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, idleScreen)}
	n := restoreNode(t, ex, map[int]string{})
	seedPane(t, n, paneID, "default")

	rep, err := n.Handle(context.Background(), restoreMsg("S-RES", paneID, "BotBoss-A", "uuid-resume"))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResRespawned || rep.Detail != paneID {
		t.Fatalf("Result/Detail = %q/%q, хочу RESPAWNED/%s",
			rep.Result, rep.Detail, paneID)
	}
	if !ex.callContains("respawn-pane", "-k", paneID) {
		t.Error("нет respawn-pane -k")
	}
	if !ex.callContains("--resume", "uuid-resume") {
		t.Error("нет --resume <uuid>")
	}
	if !ex.callContains("set-option", "@runpilot_sid", "S-RES") {
		t.Error("не поставлен @runpilot_sid")
	}
}

// TestRestoreContextUnknown — кодера нет, qwen_session_id пуст →
// CONTEXT_UNKNOWN + записи разговоров каталога панели (файл, время,
// размер; от свежих к старым) — выбор владельца передаёт координатор.
func TestRestoreContextUnknown(t *testing.T) {
	const paneID = "%43"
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

	psOut := "1\t0\t0\t999999\t/sbin/init\n4246\t1\t1000\t50\tbash\n"
	paneOut := paneLine("OlvinLab", paneID, 4246, "bash", 0, "", "", dir)
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, idleScreen)}
	n := restoreNode(t, ex, map[int]string{})
	seedPane(t, n, paneID, "default")

	rep, err := n.Handle(context.Background(), restoreMsg("S-CU", paneID, "OlvinLab", ""))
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
	if rep.Chats[0].MTime <= rep.Chats[1].MTime {
		t.Fatalf("время записей не по убыванию: %+v", rep.Chats)
	}
}

// TestRestorePaneGone — панели нет ни в снимке, ни в реестре → PANE_GONE
// (tmux не дёргается вовсе).
func TestRestorePaneGone(t *testing.T) {
	ex := &fakeExec{respond: scanRespond("", "", "")}
	n := restoreNode(t, ex, map[int]string{})

	rep, err := n.Handle(context.Background(), restoreMsg("S-GONE", "%99", "Ghost", "uuid-1"))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != ResPaneGone {
		t.Fatalf("Result = %q, хочу PANE_GONE", rep.Result)
	}
	if ex.callContains("respawn-pane") {
		t.Error("панели нет — respawn не нужен")
	}
}

// TestRestorePaneByName — PaneID пуст (все GONE-сессии прода до учёта
// pane_id): панель ищется по имени tmux-сессии опросом настроенных сокетов;
// из нескольких панелей приоритет — с меткой @runpilot_exit (панель кодера
// сессии); кодера нет → respawn с --resume по найденной панели.
func TestRestorePaneByName(t *testing.T) {
	psOut := "1\t0\t0\t999999\t/sbin/init\n4247\t1\t1000\t50\tbash\n"
	// %48 — панель без метки; %49 — кодер завершился (@runpilot_exit=137):
	// приоритетная панель сессии.
	paneOut := paneLine("OlvinLab", "%48", 4247, "bash", 0, "", "", "/home/user/OlvinLab") + "\n" +
		paneLine("OlvinLab", "%49", 4248, "bash", 0, "", "137", "/home/user/OlvinLab")
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, idleScreen)}
	n := restoreNode(t, ex, map[int]string{})

	rep, err := n.Handle(context.Background(), restoreMsg("S-BYNAME", "", "OlvinLab", "uuid-byname"))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResRespawned || rep.Detail != "%49" {
		t.Fatalf("Result/Detail = %q/%q, хочу RESPAWNED/%%49", rep.Result, rep.Detail)
	}
	if !ex.callContains("respawn-pane", "-k", "%49") {
		t.Error("нет respawn-pane -k по найденной панели %49")
	}
	if !ex.callContains("--resume", "uuid-byname") {
		t.Error("нет --resume <uuid>")
	}
	if !ex.callContains("set-option", "@runpilot_sid", "S-BYNAME") {
		t.Error("не поставлен @runpilot_sid")
	}
}
