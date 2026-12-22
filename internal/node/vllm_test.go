package node

// vllm_control (фаза 1 объединения RunPilot и скрипта vllm): узел исполняет
// фиксированные команды /usr/local/bin/vllm. Пути подменяются переменными
// пакета; конфиг — временный файл с ДУБЛИРУЮЩИМСЯ ключом профиля (особенность
// прод-конфига: python-yaml берёт последний — узел не должен на этом падать).

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runpilot/internal/proto"
)

// vllmConfigFixture — config.yaml с дублем ключа qwen4-35b (как на проде).
// Поле container нужно проверке факта (ТЗ 3.4): без него состояние модели —
// UNKNOWN, и start/stop не подтвердились бы.
const vllmConfigFixture = `defaults:
  image: vllm/vllm-openai:v0.30.0
  port: 8005
profiles:
  qwen4-35b:
    model: /models/a
    container: vllm-a
  qwen4-35b-u:
    model: /models/b
    container: vllm-b
  qwen4-35b:
    model: /models/c
`

// vllmTestEnv — временные config.yaml + state/; переменные пакета
// подменяются с восстановлением (t.Cleanup).
func vllmTestEnv(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, []byte(vllmConfigFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	oldCfg, oldState := vllmConfigPath, vllmStateDir
	vllmConfigPath, vllmStateDir = cfg, state
	t.Cleanup(func() { vllmConfigPath, vllmStateDir = oldCfg, oldState })
}

// status — профили (сортировка, без дублей), активный профиль из state/default,
// вывод скрипта status; CmdID проставляется в ответ.
func TestNodeVllmStatus(t *testing.T) {
	vllmTestEnv(t)
	if err := os.WriteFile(filepath.Join(vllmStateDir, "default"),
		[]byte("qwen4-35b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "active model: model\nport 8005\n", nil
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction = "v1", "status"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.CmdID != "v1" {
		t.Fatalf("CmdID = %q, хочу v1", rep.CmdID)
	}
	if rep.Result != proto.ResVllmOK {
		t.Fatalf("result = %s, хочу VLLM_OK", rep.Result)
	}
	if got := strings.Join(rep.VllmProfiles, ","); got != "qwen4-35b,qwen4-35b-u" {
		t.Fatalf("profiles = %q, хочу сортировку без дублей", got)
	}
	if rep.VllmActive != "qwen4-35b" {
		t.Fatalf("active = %q, хочу qwen4-35b", rep.VllmActive)
	}
	if !strings.Contains(rep.VllmStatus, "8005") {
		t.Fatalf("status = %q, хочу вывод скрипта", rep.VllmStatus)
	}
	if !ex.callContains("/usr/local/bin/vllm", "status") {
		t.Fatalf("нет вызова vllm status: %+v", ex.calls)
	}
}

// state/default нет (скрипт ещё не запускался) — active пустой, статус есть.
func TestNodeVllmStatusNoState(t *testing.T) {
	vllmTestEnv(t)
	ex := &fakeExec{}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction = "v2", "status"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmOK || rep.VllmActive != "" {
		t.Fatalf("reply = %+v, хочу VLLM_OK + пустой active", rep)
	}
}

// Фаза 2: дисплей autostop в status — минуты из флага (30 → 30; флага нет →
// 0), сервис — из systemctl is-active; exec-ошибка systemctl не отказ
// (service = unknown), статус-скрипта при этом остаётся.
func TestNodeVllmStatusAutostopDisplay(t *testing.T) {
	vllmTestEnv(t)
	flag := filepath.Join(t.TempDir(), "enabled")
	oldFlag := vllmAutostopFlag
	vllmAutostopFlag = flag
	t.Cleanup(func() { vllmAutostopFlag = oldFlag })
	if err := os.WriteFile(flag, []byte("30\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if name == "systemctl" {
			return "active\n", nil
		}
		return "active model: model\n", nil
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction = "v14", "status"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.VllmAutostopMinutes != 30 || rep.VllmAutostopService != "active" {
		t.Fatalf("дисплей = %d/%q, хочу 30/active", rep.VllmAutostopMinutes, rep.VllmAutostopService)
	}
	if !ex.callContains("systemctl", "is-active", vllmAutostopService) {
		t.Fatalf("нет вызова systemctl is-active: %+v", ex.calls)
	}
	// Флага нет — минуты 0 (выключен), сервис по-прежнему возвращается.
	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	rep, err = n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.VllmAutostopMinutes != 0 || rep.VllmAutostopService != "active" {
		t.Fatalf("без флага: дисплей = %d/%q, хочу 0/active", rep.VllmAutostopMinutes, rep.VllmAutostopService)
	}
	// systemctl не отвечает — unknown, а не отказ; статус остаётся.
	ex2 := &fakeExec{}
	ex2.respond = func(name string, args ...string) (string, error) {
		if name == "systemctl" {
			return "", errors.New("systemctl: not found")
		}
		return "active model: model\n", nil
	}
	n2 := newTestNode(t, ex2)
	rep, err = n2.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmOK || rep.VllmAutostopService != "unknown" {
		t.Fatalf("без юнита: reply = %+v, хочу VLLM_OK + unknown", rep)
	}
}

// start неизвестного профиля — отказ БЕЗ вызова скрипта (защита от опечатки
// в имени: скрипт не должен получать произвольное имя профиля).
func TestNodeVllmStartUnknownProfile(t *testing.T) {
	vllmTestEnv(t)
	ex := &fakeExec{}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction, m.VllmProfile = "v3", "start", "nope"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmFailed || !strings.Contains(rep.Detail, "профиль не найден") {
		t.Fatalf("reply = %+v, хочу VLLM_FAILED + причину", rep)
	}
	if ex.callCount("/usr/local/bin/vllm") != 0 {
		t.Fatalf("скрипт не должен вызываться: %+v", ex.calls)
	}
}

// start известного профиля — вызов vllm start <профиль> и проверка факта
// (ТЗ v0.3.68 3.4): контейнер running, апстрим ещё не отвечает → LOADING →
// VLLM_OK.
func TestNodeVllmStartOK(t *testing.T) {
	vllmTestEnv(t)
	if err := os.WriteFile(filepath.Join(vllmStateDir, "default"),
		[]byte("qwen4-35b-u\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if name == dockerBin {
			return "vllm-b\trunning\n", nil
		}
		return "active model: model\n", nil
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction, m.VllmProfile = "v4", "start", "qwen4-35b-u"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmOK {
		t.Fatalf("result = %s, хочу VLLM_OK (detail = %q)", rep.Result, rep.Detail)
	}
	if !ex.callContains("/usr/local/bin/vllm", "start", "qwen4-35b-u") {
		t.Fatalf("нет вызова vllm start qwen4-35b-u: %+v", ex.calls)
	}
	if !ex.callContains(dockerBin, "ps") {
		t.Fatalf("нет проверки факта (docker ps): %+v", ex.calls)
	}
}

// ТЗ v0.3.68 3.4: код 0 скрипта start не гарантия — контейнер не запущен
// (факт UNLOADED): VLLM_FAILED, в Detail факт и ожидаемое состояние.
func TestNodeVllmStartFactNotConfirmed(t *testing.T) {
	vllmTestEnv(t)
	if err := os.WriteFile(filepath.Join(vllmStateDir, "default"),
		[]byte("qwen4-35b-u\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := &fakeExec{}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction, m.VllmProfile = "v16", "start", "qwen4-35b-u"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmFailed ||
		!strings.Contains(rep.Detail, "UNLOADED") ||
		!strings.Contains(rep.Detail, "LOADING или LOADED") {
		t.Fatalf("reply = %+v, хочу VLLM_FAILED + факт UNLOADED", rep)
	}
}

// Ошибка скрипта start — VLLM_FAILED с текстом в Detail.
func TestNodeVllmStartFailed(t *testing.T) {
	vllmTestEnv(t)
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "", errors.New("docker compose up: exit 1")
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction, m.VllmProfile = "v5", "start", "qwen4-35b"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmFailed || !strings.Contains(rep.Detail, "exit 1") {
		t.Fatalf("reply = %+v, хочу VLLM_FAILED + Detail", rep)
	}
}

// stop — вызов vllm stop и проверка факта (ТЗ v0.3.68 3.4): контейнеров нет
// → UNLOADED → VLLM_OK; ошибка скрипта — VLLM_FAILED.
func TestNodeVllmStop(t *testing.T) {
	vllmTestEnv(t)
	if err := os.WriteFile(filepath.Join(vllmStateDir, "default"),
		[]byte("qwen4-35b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if name == dockerBin {
			return "", nil // контейнеров нет — модель выгружена
		}
		return "vLLM остановлен, порт освобождён\n", nil
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction = "v6", "stop"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmOK {
		t.Fatalf("result = %s, хочу VLLM_OK (detail = %q)", rep.Result, rep.Detail)
	}
	if !ex.callContains("/usr/local/bin/vllm", "stop") {
		t.Fatalf("нет вызова vllm stop: %+v", ex.calls)
	}
	if !ex.callContains(dockerBin, "ps") {
		t.Fatalf("нет проверки факта (docker ps): %+v", ex.calls)
	}
	ex2 := &fakeExec{}
	ex2.respond = func(name string, args ...string) (string, error) {
		return "", errors.New("no container")
	}
	n2 := newTestNode(t, ex2)
	m.CmdID = "v7"
	rep, err = n2.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmFailed || !strings.Contains(rep.Detail, "no container") {
		t.Fatalf("reply = %+v, хочу VLLM_FAILED + Detail", rep)
	}
}

// ТЗ v0.3.68 3.4: stop с кодом 0, но контейнер активного профиля ещё
// работает (факт LOADING): VLLM_FAILED, Detail содержит факт.
func TestNodeVllmStopFactNotConfirmed(t *testing.T) {
	vllmTestEnv(t)
	if err := os.WriteFile(filepath.Join(vllmStateDir, "default"),
		[]byte("qwen4-35b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if name == dockerBin {
			return "vllm-a\trunning\n", nil
		}
		return "", nil
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction = "v17", "stop"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmFailed || !strings.Contains(rep.Detail, "LOADING") {
		t.Fatalf("reply = %+v, хочу VLLM_FAILED + факт LOADING", rep)
	}
}

// autostop: минуты → аргумент скрипта; 0 → off; VLLM_OK.
func TestNodeVllmAutostop(t *testing.T) {
	ex := &fakeExec{}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction, m.VllmMinutes = "v8", "autostop", 30
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmOK {
		t.Fatalf("result = %s, хочу VLLM_OK", rep.Result)
	}
	if !ex.callContains("vllm-autostop", "30") {
		t.Fatalf("нет вызова vllm-autostop 30: %+v", ex.calls)
	}
	m.CmdID, m.VllmMinutes = "v9", 0
	rep, err = n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmOK || !ex.callContains("vllm-autostop", "off") {
		t.Fatalf("minutes=0: reply = %+v, вызов off не найден: %+v", rep, ex.calls)
	}
}

// минуты вне диапазона 0..1440 — отказ без вызова скрипта.
func TestNodeVllmAutostopOutOfRange(t *testing.T) {
	ex := &fakeExec{}
	n := newTestNode(t, ex)
	for _, minutes := range []int{-1, 1441} {
		m := proto.New(proto.KindVllmControl)
		m.CmdID, m.VllmAction, m.VllmMinutes = "v10", "autostop", minutes
		rep, err := n.Handle(context.Background(), m)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Result != proto.ResVllmFailed || !strings.Contains(rep.Detail, "диапазона") {
			t.Fatalf("minutes=%d: reply = %+v, хочу VLLM_FAILED + диапазон", minutes, rep)
		}
	}
	if ex.callCount("vllm-autostop") != 0 {
		t.Fatalf("скрипт не должен вызываться: %+v", ex.calls)
	}
}

// autostop требует root: при отказе прямого вызова — повтор через sudo -n
// (прецедент gpu.go); sudo прошёл — VLLM_OK.
func TestNodeVllmAutostopSudoFallback(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if name == "sudo" {
			return "", nil
		}
		return "", errors.New("permission denied")
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction, m.VllmMinutes = "v11", "autostop", 15
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmOK {
		t.Fatalf("result = %s, хочу VLLM_OK (через sudo)", rep.Result)
	}
	if !ex.callContains("sudo", "-n", "vllm-autostop", "15") {
		t.Fatalf("нет вызова sudo -n vllm-autostop 15: %+v", ex.calls)
	}
}

// Отказали оба вызова — Detail содержит причину каждого.
func TestNodeVllmAutostopBothFailed(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "", errors.New("permission denied")
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction, m.VllmMinutes = "v12", "autostop", 15
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmFailed ||
		!strings.Contains(rep.Detail, "permission denied") ||
		!strings.Contains(rep.Detail, "sudo -n") {
		t.Fatalf("reply = %+v, хочу причины обоих вызовов", rep)
	}
}

// Неизвестное действие — VLLM_FAILED с именем действия.
func TestNodeVllmUnknownAction(t *testing.T) {
	ex := &fakeExec{}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction = "v13", "reload"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmFailed || !strings.Contains(rep.Detail, "reload") {
		t.Fatalf("reply = %+v, хочу VLLM_FAILED + имя действия", rep)
	}
}

// Предложение C: время последнего запроса — последний POST из access.log
// (последующие GET-пробы не мешают); POST'ов нет или журнала нет — 0, статус
// при этом остаётся VLLM_OK.
func TestNodeVllmLastRequest(t *testing.T) {
	vllmTestEnv(t)
	log := filepath.Join(t.TempDir(), "access.log")
	oldLog := vllmGateLog
	vllmGateLog = log
	t.Cleanup(func() { vllmGateLog = oldLog })
	content := strings.Join([]string{
		"2026-12-15T08:15:50 100.95.195.40 model=moxmate POST /v1/chat/completions 200",
		"2026-12-15T08:16:20 100.95.195.40 model=- GET /metrics 200",
		"2026-12-15T08:17:05 100.95.195.40 model=moxmate POST /v1/chat/completions 200",
		"2026-12-15T08:17:30 100.95.195.40 model=- GET /v1/models 200",
		"",
	}, "\n")
	if err := os.WriteFile(log, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 15, 8, 17, 5, 0, time.Local).Unix()
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "active model: model\n", nil
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindVllmControl)
	m.CmdID, m.VllmAction = "v15", "status"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.VllmLastRequestTs != want {
		t.Fatalf("last_request_ts = %d, хочу %d (последний POST, не GET-пробы)",
			rep.VllmLastRequestTs, want)
	}
	// POST'ов нет (только GET) — 0.
	if err := os.WriteFile(log,
		[]byte("2026-12-15T08:16:20 100.95.195.40 model=- GET /metrics 200\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err = n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.VllmLastRequestTs != 0 {
		t.Fatalf("без POST: last_request_ts = %d, хочу 0", rep.VllmLastRequestTs)
	}
	// Журнала нет — 0, статус при этом остаётся VLLM_OK.
	vllmGateLog = filepath.Join(t.TempDir(), "absent.log")
	rep, err = n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResVllmOK || rep.VllmLastRequestTs != 0 {
		t.Fatalf("без журнала: reply = %+v, хочу VLLM_OK + 0", rep)
	}
}
