package node

// ТЗ v0.3.71 2.2 (Т8): проверка прав узла-исполнителя — полный набор,
// каждое отсутствующее право отдельно, правило sudo с паролем.
//
// Код возврата `sudo -l <команда>` не используется (ТЗ 2.2): правило
// ищется в списке разрешённых команд `sudo -n -l` — правило с паролем
// (без NOPASSWD) RIGHT'om не считается. Сам vllm-autostop не запускается.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"runpilot/internal/proto"
)

const rightsAutostop = "/opt/club3090-local/vllm-autostop"

// sudoersNopasswdBoth — вывод sudo -n -l с полным набором sudo-прав.
const sudoersNopasswdBoth = `User nodeuser may run the following commands on gpu-node:
    (root) NOPASSWD: /usr/bin/nvidia-smi, /opt/club3090-local/vllm-autostop
`

// sudoersPasswordRule — правило для autostop БЕЗ NOPASSWD (с паролем):
// `sudo -l <команда>` для него успешен, но права нет (ТЗ 2.2).
const sudoersPasswordRule = `User nodeuser may run the following commands on gpu-node:
    (root) /opt/club3090-local/vllm-autostop
`

// sudoersNopasswdAll — универсальное правило NOPASSWD: ALL.
const sudoersNopasswdAll = `User nodeuser may run the following commands on gpu-node:
    (root) NOPASSWD: ALL
`

// rightsExec — fakeExec для CheckRights: okDocker — доступ к docker,
// nvidiaErr — ошибка sudo -n nvidia-smi, sudoLOut/sudoLErr — sudo -n -l.
func rightsExec(okDocker bool, nvidiaErr error, sudoLOut string, sudoLErr error) *fakeExec {
	return &fakeExec{respond: func(name string, args ...string) (string, error) {
		switch name {
		case dockerBin:
			if !okDocker {
				return "", errors.New("cannot connect to the Docker daemon")
			}
			return "Containers: 1\n", nil
		case "sudo":
			if strings.Contains(strings.Join(args, " "), "-l") {
				return sudoLOut, sudoLErr
			}
			return "", nvidiaErr
		}
		return "", nil
	}}
}

func rightsReport(t *testing.T, ex *fakeExec, stateDir string) RightsReport {
	t.Helper()
	rep := CheckRights(context.Background(), ex, stateDir, rightsAutostop)
	return rep
}

// TestRightsFullSet — полный набор прав: ничего не недостаёт.
func TestRightsFullSet(t *testing.T) {
	stateDir := t.TempDir()
	rep := rightsReport(t, rightsExec(true, nil, sudoersNopasswdBoth, nil), stateDir)
	if len(rep.Missing) != 0 {
		t.Fatalf("Missing = %v, хочу пусто (полный набор)", rep.Missing)
	}
	if rep.Detail != "" {
		t.Errorf("Detail = %q, хочу пусто", rep.Detail)
	}
	if len(rep.Reasons) != 0 {
		t.Errorf("Reasons = %v, хочу пусто", rep.Reasons)
	}
	// Проба записи удалась — временный файл не остался.
	if _, err := os.Stat(filepath.Join(stateDir, rightsProbeName)); !os.IsNotExist(err) {
		t.Errorf("проба записи осталась: stat err=%v", err)
	}
}

// TestRightsEachMissingRight — каждое отсутствующее право отдельно:
// Missing содержит ровно его; остальные права на месте.
func TestRightsEachMissingRight(t *testing.T) {
	tmp := t.TempDir()
	okState := t.TempDir()
	// stateDir — файл (не каталог): MkdirAll гарантированно падает у
	// любого пользователя (chmod не зависит от root).
	fileState := filepath.Join(tmp, "not-a-dir")
	if err := os.WriteFile(fileState, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name     string
		ex       *fakeExec
		stateDir string
		want     string
	}{
		{"docker", rightsExec(false, nil, sudoersNopasswdBoth, nil), okState, RightDocker},
		{"state_write", rightsExec(true, nil, sudoersNopasswdBoth, nil), fileState, RightStateWrite},
		{"sudo_nvidia", rightsExec(true, errors.New("exit status 1"), sudoersNopasswdBoth, nil), okState, RightSudoNvidia},
		{"sudo_autostop", rightsExec(true, nil, sudoersPasswordRule, nil), okState, RightSudoAutostop},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rep := rightsReport(t, c.ex, c.stateDir)
			if len(rep.Missing) != 1 || rep.Missing[0] != c.want {
				t.Fatalf("Missing = %v, хочу [%s]", rep.Missing, c.want)
			}
			if rep.Reasons[c.want] == "" {
				t.Errorf("Reasons[%s] пуст — причина отказа обязательна (ТЗ 3.4)", c.want)
			}
			if !strings.Contains(rep.Detail, rightDetailMarker(c.want)) {
				t.Errorf("Detail = %q — нет пояснения для %s", rep.Detail, c.want)
			}
		})
	}
}

// rightDetailMarker — маркер пояснения в Detail для каждого права.
func rightDetailMarker(right string) string {
	switch right {
	case RightDocker:
		return "docker"
	case RightStateWrite:
		return "not-a-dir"
	case RightSudoNvidia:
		return "sudo -n nvidia-smi"
	case RightSudoAutostop:
		return "sudo -n -l"
	}
	return right
}

// TestRightsSudoRuleVariants — правило sudo с паролем и универсальное
// правило (ТЗ 2.2):
//   - правило для autostop без NOPASSWD → право недостаёт;
//   - `sudo -n -l` упал → право недостаёт;
//   - NOPASSWD: ALL → право на месте;
//   - NOPASSWD-правило с путём скрипта → право на месте.
func TestRightsSudoRuleVariants(t *testing.T) {
	stateDir := t.TempDir()
	cases := []struct {
		name      string
		sudoLOut  string
		sudoLErr  error
		wantHave  bool
	}{
		{"password rule", sudoersPasswordRule, nil, false},
		{"sudo -l failed", "", errors.New("sudo: a password is required"), false},
		{"NOPASSWD ALL", sudoersNopasswdAll, nil, true},
		{"NOPASSWD script path", sudoersNopasswdBoth, nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rep := rightsReport(t, rightsExec(true, nil, c.sudoLOut, c.sudoLErr), stateDir)
			has := true
			for _, r := range rep.Missing {
				if r == RightSudoAutostop {
					has = false
				}
			}
			if has != c.wantHave {
				t.Fatalf("sudo_autostop: have=%v, want %v (Missing=%v, Detail=%q)",
					has, c.wantHave, rep.Missing, rep.Detail)
			}
		})
	}
}

// TestRightsSudoersLine — готовая строка sudoers (ТЗ 2.3): только
// sudo-права; пусто — когда sudo-прав не хватает нет или user пуст.
func TestRightsSudoersLine(t *testing.T) {
	line := RightsSudoersLine("nodeuser",
		[]string{RightSudoNvidia, RightSudoAutostop}, rightsAutostop)
	want := "nodeuser ALL=(root) NOPASSWD: /usr/bin/nvidia-smi, /opt/club3090-local/vllm-autostop"
	if line != want {
		t.Fatalf("line = %q, хочу %q", line, want)
	}
	// Один sudo-право — только его команда.
	line = RightsSudoersLine("nodeuser", []string{RightSudoAutostop}, rightsAutostop)
	if line != "nodeuser ALL=(root) NOPASSWD: /opt/club3090-local/vllm-autostop" {
		t.Fatalf("line = %q, хочу одну команду", line)
	}
	// Не-sudo права — строка не нужна.
	if l := RightsSudoersLine("nodeuser", []string{RightDocker, RightStateWrite}, rightsAutostop); l != "" {
		t.Fatalf("line = %q, хочу пусто (sudo-прав не хватает нет)", l)
	}
	if l := RightsSudoersLine("", []string{RightSudoNvidia}, rightsAutostop); l != "" {
		t.Fatalf("line = %q, хочу пусто (user пуст)", l)
	}
}

// TestRightsLabelsList — подписи недостающих прав; имя без подписи → само
// имя (единый источник уведомлений и doctor).
func TestRightsLabelsList(t *testing.T) {
	got := RightsLabelsList([]string{RightDocker, RightSudoAutostop, "unknown_right"})
	want := []string{"доступ к docker", "правило sudoers для vllm-autostop", "unknown_right"}
	if len(got) != len(want) {
		t.Fatalf("got = %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("got[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestRightsKickOnFailure — отказ vllm/gpu-команды → сигнал немедленной
// повторной проверки (ТЗ 2.2 «после отказа команды»); буфер 1 — несколько
// отказов подряд один сигнал.
func TestRightsKickOnFailure(t *testing.T) {
	n := &Node{rightsKick: make(chan struct{}, 1)}
	n.rightsKickOnFailure(nil)
	n.rightsKickOnFailure(&Reply{Result: proto.ResGPUPowerSet})
	select {
	case <-n.rightsKick:
		t.Fatal("успешный ответ: сигнала нет, хочу")
	default:
	}
	n.rightsKickOnFailure(&Reply{Result: proto.ResGPUPowerFailed})
	n.rightsKickOnFailure(&Reply{Result: proto.ResVllmFailed}) // буфер 1 — второй не кладётся
	select {
	case <-n.rightsKick:
	default:
		t.Fatal("отказ команды: сигнала нет")
	}
	if len(n.rightsKick) > 1 {
		t.Fatalf("сигналов = %d, хочу не более 1 (буфер)", len(n.rightsKick))
	}
}