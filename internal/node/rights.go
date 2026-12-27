package node

// Права узла-исполнителя (v0.3.71, ТЗ 2.2): узел с gpu_server проверяет
// свои права при подключении, раз в час и после отказа команды:
//   - доступ к docker (docker info — та же проверка, что require_docker
//     скрипта vllm);
//   - запись в каталог состояния vllm (проба-файл в stateDir);
//   - sudo -n nvidia-smi --query-gpu=power.limit --format=csv выполняется;
//   - в выводе sudo -n -l есть NOPASSWD-правило для vllm-autostop.
//
// Код возврата `sudo -l <команда>` не используется (ТЗ 2.2): правило
// ищется в списке разрешённых команд. Сам vllm-autostop для проверки не
// запускается. Результат уходит координатору сообщением KindExecutorRights
// (Механика «одно уведомление при смене результата» — на координаторе).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"runpilot/internal/proto"
)

// Имена недостающих прав (протокол): стабильные ключи для координатора
// (уведомление, doctor, hub). Человекочитаемые подписи — RightsLabels.
const (
	RightDocker       = "docker"        // доступ к docker
	RightStateWrite   = "state_write"   // запись в каталог состояния vllm
	RightSudoNvidia   = "sudo_nvidia"   // sudo -n nvidia-smi
	RightSudoAutostop = "sudo_autostop" // NOPASSWD-правило для vllm-autostop
)

// RightsLabels — человекочитаемые подписи недостающих прав (единый источник
// для уведомлений и doctor).
var RightsLabels = map[string]string{
	RightDocker:       "доступ к docker",
	RightStateWrite:   "запись в " + vllmStateDir,
	RightSudoNvidia:   "sudo -n nvidia-smi",
	RightSudoAutostop: "правило sudoers для vllm-autostop",
}

// RightsReport — результат проверки прав исполнителя.
type RightsReport struct {
	Missing []string            // недостающие права (имена Right*); пусто — все на месте
	Detail  string              // пояснение (тексты ошибок проверок)
	Reasons map[string]string   // имя права → причина отказа (v0.3.71 ТЗ 3.4)
}

// RightsLabelsList — подписи недостающих прав в том же порядке (имя без
// подписи → само имя). Единый источник для уведомлений и doctor (ТЗ 2.3/2.4).
func RightsLabelsList(missing []string) []string {
	out := make([]string, 0, len(missing))
	for _, r := range missing {
		if l, ok := RightsLabels[r]; ok {
			out = append(out, l)
		} else {
			out = append(out, r)
		}
	}
	return out
}

// sudoersNvidiaBin — полный путь nvidia-smi для готовой строки sudoers
// (sudoers не раскрывает PATH — путь записывается абсолютный).
const sudoersNvidiaBin = "/usr/bin/nvidia-smi"

// RightsSudoersLine — готовая строка sudoers для недостающих sudo-прав
// (ТЗ 2.3: уведомление с готовой строкой sudoers). user — пользователь ОС
// узла; autostop — путь к скрипту vllm-autostop. Пусто, если sudo-прав не
// хватает нет (строка нужна только для sudo_nvidia/sudo_autostop).
func RightsSudoersLine(user string, missing []string, autostop string) string {
	var cmds []string
	for _, r := range missing {
		switch r {
		case RightSudoNvidia:
			cmds = append(cmds, sudoersNvidiaBin)
		case RightSudoAutostop:
			cmds = append(cmds, autostop)
		}
	}
	if len(cmds) == 0 || user == "" {
		return ""
	}
	return user + " ALL=(root) NOPASSWD: " + strings.Join(cmds, ", ")
}

// RightsEnabled — узел-исполнитель (ТЗ 2.2: «узел с gpu_server»).
func (n *Node) RightsEnabled() bool { return n.cfg.Node.GPUServer != "" }

// RunRights — тикер прав исполнителя (ТЗ 2.2): первый цикл сразу (при
// подключении), далее раз в час и по сигналу после отказа команды
// (rightsKick). Результат — KindExecutorRights{server, rights_missing,
// rights_detail, rights_sudoers}; координатор уведомление поднимает только
// при смене результата (ТЗ 2.3).
func (n *Node) RunRights(ctx context.Context, send func(proto.Msg) error) error {
	server := n.cfg.Node.GPUServer
	t := time.NewTicker(rightsCheckInterval)
	defer t.Stop()
	run := func() {
		rep := CheckRights(ctx, n.ex, vllmStateDir, vllmAutostop)
		m := proto.New(proto.KindExecutorRights)
		m.Server = server
		m.RightsMissing = rep.Missing
		m.RightsDetail = rep.Detail
		m.RightsReasons = rep.Reasons
		m.RightsSudoers = RightsSudoersLine(OSUser(), rep.Missing, vllmAutostop)
		if err := send(m); err != nil {
			n.log.Warn("node: rights: отправка: " + err.Error())
		}
	}
	run() // первый цикл сразу (при подключении)
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("node: rights: остановлен: %w", ctx.Err())
		case <-n.rightsKick:
			run() // отказ команды — проверка немедленно (ТЗ 2.2)
		case <-t.C:
			run()
		}
	}
}

// rightsKickOnFailure — отказ vllm/gpu-команды → немедленная повторная
// проверка прав (ТЗ 2.2 «после отказа команды»). Буфер 1: несколько отказов
// подряд — одна повторная проверка (сигнал уже внутри).
func (n *Node) rightsKickOnFailure(rep *Reply) {
	if rep == nil {
		return
	}
	switch rep.Result {
	case proto.ResGPUPowerFailed, proto.ResVllmFailed:
		select {
		case n.rightsKick <- struct{}{}:
		default:
		}
	}
}

// CheckRightsLocal — проверка прав на этой машине штатными путями узла
// (doctor, ТЗ 2.4): пути — переменные пакета (подмена в тестах).
func CheckRightsLocal(ctx context.Context, ex Execer) RightsReport {
	return CheckRights(ctx, ex, vllmStateDir, vllmAutostop)
}

// CheckRights — ядро проверки прав (ТЗ 2.2). ex — команды узла; stateDir —
// каталог состояния vllm; autostop — путь к скрипту vllm-autostop. Порядок
// проверок — порядок ТЗ; каждая ошибка — своя строка пояснения.
func CheckRights(ctx context.Context, ex Execer, stateDir, autostop string) RightsReport {
	var missing []string
	var details []string
	reasons := map[string]string{}
	cctx, cancel := context.WithTimeout(ctx, rightsProbeTimeout)
	defer cancel()

	// 1. Доступ к docker.
	if out, err := ex.Output(cctx, dockerBin, "info"); err != nil {
		missing = append(missing, RightDocker)
		reasons[RightDocker] = execDetail(out, err)
		details = append(details, "docker: "+execDetail(out, err))
	}

	// 2. Запись в каталог состояния vllm.
	if err := rightsProbeWrite(stateDir); err != nil {
		missing = append(missing, RightStateWrite)
		reasons[RightStateWrite] = err.Error()
		details = append(details, stateDir+": "+err.Error())
	}

	// 3. sudo -n nvidia-smi (точная команда ТЗ 2.2).
	if out, err := ex.Output(cctx, "sudo", "-n", "nvidia-smi",
		"--query-gpu=power.limit", "--format=csv"); err != nil {
		missing = append(missing, RightSudoNvidia)
		reasons[RightSudoNvidia] = execDetail(out, err)
		details = append(details, "sudo -n nvidia-smi: "+execDetail(out, err))
	}

	// 4. NOPASSWD-правило для vllm-autostop в sudo -n -l (код возврата
	// `sudo -l <команда>` не используется; скрипт не запускается).
	out, err := ex.Output(cctx, "sudo", "-n", "-l")
	switch {
	case err != nil:
		missing = append(missing, RightSudoAutostop)
		reasons[RightSudoAutostop] = execDetail(out, err)
		details = append(details, "sudo -n -l: "+execDetail(out, err))
	case !sudoersHasNopasswd(string(out), autostop):
		missing = append(missing, RightSudoAutostop)
		reasons[RightSudoAutostop] = "нет NOPASSWD-правила для " + autostop
		details = append(details, "sudo -n -l: нет NOPASSWD-правила для "+autostop)
	}

	return RightsReport{Missing: missing, Detail: strings.Join(details, "; "), Reasons: reasons}
}

// rightsProbeWrite — проба записи в каталог: создать (каталог при
// необходимости) и удалить временный файл. Отказ — прав не хватает.
func rightsProbeWrite(dir string) error {
	if err := os.MkdirAll(dir, rightsDirPerm); err != nil {
		return err
	}
	probe := filepath.Join(dir, rightsProbeName)
	if err := os.WriteFile(probe, []byte("1"), rightsProbePerm); err != nil {
		return err
	}
	return os.Remove(probe)
}

// sudoersHasNopasswd — есть ли в выводе sudo -l NOPASSWD-правило,
// покрывающее скрипт autostop: строка с NOPASSWD, в которой путь скрипта
// или универсальное правило «NOPASSWD: ALL».
func sudoersHasNopasswd(sudoLOut, script string) bool {
	for _, line := range strings.Split(sudoLOut, "\n") {
		i := strings.Index(line, "NOPASSWD")
		if i < 0 {
			continue
		}
		cmds := strings.TrimSpace(line[i+len("NOPASSWD"):])
		cmds = strings.TrimSpace(strings.TrimPrefix(cmds, ":"))
		if cmds == sudoAllRule || strings.Contains(cmds, script) {
			return true
		}
	}
	return false
}