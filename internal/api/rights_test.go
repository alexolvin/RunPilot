package api

// ТЗ v0.3.71 2.3 (Т8): executor_rights — уведомление ОДНО; повтор —
// только после СМЕНЫ результата; восстановление (missing пусто) — событие
// разрешения (форум правит то же сообщение EXECUTOR_RIGHTS). Результат —
// в hub (doctor, карточка сервера).

import (
	"testing"

	"runpilot/internal/node"
	"runpilot/internal/proto"
)

const rightsNode = "gpu-node:nodeuser"

const rightsLineBoth = "nodeuser ALL=(root) NOPASSWD: /usr/bin/nvidia-smi, /opt/club3090-local/vllm-autostop"
const rightsLineAutostop = "nodeuser ALL=(root) NOPASSWD: /opt/club3090-local/vllm-autostop"

// rightsMsg — сообщение KindExecutorRights узла (как RunRights).
func rightsMsg(missing []string, detail, sudoers string) proto.Msg {
	m := proto.New(proto.KindExecutorRights)
	m.Server = "vzu5"
	m.RightsMissing = missing
	m.RightsDetail = detail
	m.RightsSudoers = sudoers
	m.RightsReasons = map[string]string{}
	for _, r := range missing {
		m.RightsReasons[r] = "причина: " + r
	}
	return m
}

// TestExecutorRightsNotifyOncePerChange — ТЗ 2.3: одно уведомление при
// смене результата; повтор того же результата — без дубля; смена —
// второе событие; восстановление (missing пусто) — событие разрешения;
// повтор восстановления — без дубля.
func TestExecutorRightsNotifyOncePerChange(t *testing.T) {
	_, st, srv, hub := unmanagedTestServer(t)

	detail1 := "sudo -n nvidia-smi: exit status 1; sudo -n -l: нет NOPASSWD-правила для /opt/club3090-local/vllm-autostop"

	// Первый отчёт: два права недостаёт → ОДНО событие; missing —
	// человекочитаемые подписи (единый источник RightsLabelsList).
	srv.ApplyNodeMsg(rightsNode, rightsMsg(
		[]string{node.RightSudoNvidia, node.RightSudoAutostop}, detail1, rightsLineBoth))
	evs := notifyActions(t, st, "executor_rights")
	if len(evs) != 1 {
		t.Fatalf("первый отчёт: событий = %d, хочу 1", len(evs))
	}
	missing, _ := evs[0]["missing"].([]any)
	wantMissing := []string{"sudo -n nvidia-smi", "правило sudoers для vllm-autostop"}
	if len(missing) != len(wantMissing) {
		t.Fatalf("missing = %v, хочу %v (подписи прав)", missing, wantMissing)
	}
	for i := range wantMissing {
		if missing[i] != wantMissing[i] {
			t.Errorf("missing[%d] = %v, хочу %q", i, missing[i], wantMissing[i])
		}
	}
	if evs[0]["sudoers"] != rightsLineBoth {
		t.Errorf("sudoers = %v, хочу готовую строку %q", evs[0]["sudoers"], rightsLineBoth)
	}
	if evs[0]["node"] != rightsNode {
		t.Errorf("node = %v, хочу %s", evs[0]["node"], rightsNode)
	}

	// Результат в hub — последний известный (doctor, карточка).
	ri, ok := hub.ExecutorRights(rightsNode)
	if !ok || len(ri.Missing) != 2 || ri.Sudoers != rightsLineBoth {
		t.Fatalf("hub: rights = %+v (ok=%v)", ri, ok)
	}

	// Повтор того же результата — без дубля (ТЗ 2.3).
	srv.ApplyNodeMsg(rightsNode, rightsMsg(
		[]string{node.RightSudoNvidia, node.RightSudoAutostop}, detail1, rightsLineBoth))
	if evs := notifyActions(t, st, "executor_rights"); len(evs) != 1 {
		t.Fatalf("повтор: событий = %d, хочу 1 (дедупликация по результату)", len(evs))
	}

	// Смена результата (пропало sudo_nvidia, изменилась детализация) —
	// второе событие.
	detail2 := "sudo -n -l: нет NOPASSWD-правила для /opt/club3090-local/vllm-autostop"
	srv.ApplyNodeMsg(rightsNode, rightsMsg([]string{node.RightSudoAutostop}, detail2, rightsLineAutostop))
	evs = notifyActions(t, st, "executor_rights")
	if len(evs) != 2 {
		t.Fatalf("смена результата: событий = %d, хочу 2", len(evs))
	}
	if evs[1]["sudoers"] != rightsLineAutostop {
		t.Errorf("sudoers = %v, хочу %q", evs[1]["sudoers"], rightsLineAutostop)
	}

	// Восстановление: missing пусто → ТРЕТЬЕ событие (форум resolve'ит
	// тему EXECUTOR_RIGHTS).
	srv.ApplyNodeMsg(rightsNode, rightsMsg(nil, "", ""))
	evs = notifyActions(t, st, "executor_rights")
	if len(evs) != 3 {
		t.Fatalf("восстановление: событий = %d, хочу 3 (событие разрешения)", len(evs))
	}
	ri, _ = hub.ExecutorRights(rightsNode)
	if len(ri.Missing) != 0 || ri.Detail != "" {
		t.Errorf("hub: Missing=%v Detail=%q, хочу пусто (восстановлено)", ri.Missing, ri.Detail)
	}

	// Повтор восстановления — без дубля.
	srv.ApplyNodeMsg(rightsNode, rightsMsg(nil, "", ""))
	if evs := notifyActions(t, st, "executor_rights"); len(evs) != 3 {
		t.Fatalf("повтор восстановления: событий = %d, хочу 3", len(evs))
	}
}

// TestExecutorRightsFirstReportAlwaysNotifies — первый отчёт узла
// (prev=nil) — событие независимо от результата: полный набор прав
// (missing пусто) тоже логируется как результат проверки (hub получает
// At/Detail; дублей нет — следующий одинаковый отчёт молчит).
func TestExecutorRightsFirstReportAlwaysNotifies(t *testing.T) {
	_, st, srv, hub := unmanagedTestServer(t)

	// Полный набор прав с первого раза.
	srv.ApplyNodeMsg(rightsNode, rightsMsg(nil, "", ""))
	if evs := notifyActions(t, st, "executor_rights"); len(evs) != 1 {
		t.Fatalf("первый отчёт (полный набор): событий = %d, хочу 1", len(evs))
	}
	ri, ok := hub.ExecutorRights(rightsNode)
	if !ok || len(ri.Missing) != 0 {
		t.Fatalf("hub: rights = %+v (ok=%v)", ri, ok)
	}
	// Один и тот же отчёт повторно — без дубля.
	srv.ApplyNodeMsg(rightsNode, rightsMsg(nil, "", ""))
	if evs := notifyActions(t, st, "executor_rights"); len(evs) != 1 {
		t.Fatalf("повтор: событий = %d, хочу 1", len(evs))
	}
}