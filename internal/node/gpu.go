package node

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"runpilot/internal/monitor"
	"runpilot/internal/proto"
)

// gpuTimeout — таймаут на одну команду GPU (не порог ТЗ).
const gpuTimeout = gpuTimeoutSec * time.Second

// gpuCommand — фиксированная команда без оболочки (раздел 10 ТЗ):
// узел запускает только её, аргументы не собираются из внешних данных.
func gpuCommand(gpu string) (name string, args []string, ok bool) {
	switch gpu {
	case "nvidia":
		return "nvidia-smi", []string{
			"--query-gpu=index,utilization.gpu,temperature.gpu,power.draw,power.limit",
			"--format=csv,noheader,nounits",
		}, true
	case "amd":
		return "rocm-smi", []string{
			"--showuse", "--showtemp", "--showpower", "--json",
		}, true
	default:
		return "", nil, false
	}
}

// gpuPowerLimit — команда координатора KindGPUPowerLimit (v0.3.30):
// ограничение мощности карт машины узла. До v0.3.30 команда выполнялась
// на координаторе, где nvidia-smi и сами карты отсутствуют — ограничение
// не применялось (владелец 2026-12-11). Watts > 0 — поставить лимит;
// 0 — сброс к дефолту. Ошибка команды — GPU_POWER_FAILED с текстом в
// Detail (координатор логирует WARN).
func (n *Node) gpuPowerLimit(ctx context.Context, m proto.Msg) (*Reply, error) {
	if m.GPUPowerWatts < 0 {
		return &Reply{CmdID: m.CmdID, Result: proto.ResGPUPowerFailed, Detail: "отрицательное число ватт"}, nil
	}
	cctx, cancel := context.WithTimeout(ctx, gpuTimeout)
	defer cancel()
	sets, err := n.gpuPowerSets(cctx, m.GPUPowerWatts)
	if err != nil {
		return &Reply{CmdID: m.CmdID, Result: proto.ResGPUPowerFailed, Detail: err.Error()}, nil
	}
	for _, args := range sets {
		out, err := n.ex.Output(cctx, "nvidia-smi", args...)
		if err == nil {
			continue
		}
		// nvidia-smi -pl требует root: на машинах с картами стандарт флота —
		// узкая sudoers-правило для nvidia-smi (пользователь узла NOPASSWD),
		// узел повторяет через sudo -n. Без правила sudo -n падает сразу, и
		// обе причины уходят в Detail (координатор видит их в WARN).
		detail := execDetail(out, err)
		sout, serr := n.ex.Output(cctx, "sudo", append([]string{"-n", "nvidia-smi"}, args...)...)
		if serr == nil {
			continue
		}
		return &Reply{CmdID: m.CmdID, Result: proto.ResGPUPowerFailed,
			Detail: detail + "; sudo -n: " + execDetail(sout, serr)}, nil
	}
	return &Reply{CmdID: m.CmdID, Result: proto.ResGPUPowerSet, Detail: strconv.Itoa(m.GPUPowerWatts)}, nil
}

// gpuPowerSets — аргументы nvidia-smi: watts > 0 — единый -pl на все
// карты; watts == 0 — дефолтные лимиты опрашиваются у карт и
// применяются покарточно: свежие сборки nvidia-smi (проверено в проде
// 2026-12-11) не знают -rgpl.
func (n *Node) gpuPowerSets(ctx context.Context, watts int) ([][]string, error) {
	if watts > 0 {
		return [][]string{{"-pl", strconv.Itoa(watts)}}, nil
	}
	out, err := n.ex.Output(ctx, "nvidia-smi", "--query-gpu=index,power.default_limit", "--format=csv,noheader,nounits")
	if err != nil {
		return nil, err
	}
	var sets [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		idx, lim, ok := strings.Cut(strings.TrimSpace(line), ",")
		if !ok || strings.TrimSpace(lim) == "" {
			return nil, fmt.Errorf("gpu: разбор дефолтного лимита: %q", line)
		}
		sets = append(sets, []string{"-i", strings.TrimSpace(idx), "-pl", strings.TrimSpace(lim)})
	}
	return sets, nil
}

// execDetail — причина отказа команды: err.Error() даёт лишь «exit status
// N», поэтому берём stderr (ExitError.Stderr), а если он пуст — stdout:
// сборки nvidia-smi пишут причину (например «Insufficient Permissions»)
// в stdout.
func execDetail(out []byte, err error) string {
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(ee.Stderr) > 0 {
		return strings.TrimSpace(string(ee.Stderr))
	}
	if len(out) > 0 {
		return strings.TrimSpace(string(out))
	}
	return err.Error()
}

// GPUEnabled — телеметрия включена: node.gpu задан и указано имя сервера,
// к строке которого привязываются карты (node.gpu_server).
func (n *Node) GPUEnabled() bool {
	_, _, ok := gpuCommand(n.cfg.Node.GPU)
	return ok && n.cfg.Node.GPUServer != ""
}

// RunGPU — телеметрия GPU (раздел 10 ТЗ): каждые
// monitor.metrics_interval_sec фиксированная команда → KindGPU{server,
// cards}. Ошибка команды/разбора — WARN и пропуск цикла (последнее
// значение у координатора остаётся).
func (n *Node) RunGPU(ctx context.Context, send func(proto.Msg) error) error {
	name, args, ok := gpuCommand(n.cfg.Node.GPU)
	if !ok {
		return fmt.Errorf("node: gpu: неизвестный node.gpu %q", n.cfg.Node.GPU)
	}
	if n.cfg.Node.GPUServer == "" {
		return fmt.Errorf("node: gpu: не задан node.gpu_server")
	}
	interval := time.Duration(n.cfg.Monitor.MetricsIntervalSec) * time.Second
	t := time.NewTicker(interval)
	defer t.Stop()
	run := func() {
		cctx, cancel := context.WithTimeout(ctx, gpuTimeout)
		defer cancel()
		out, err := n.ex.Output(cctx, name, args...)
		if err != nil {
			n.log.Warn("node: gpu: " + err.Error())
			return
		}
		var cards []proto.GPUCard
		if n.cfg.Node.GPU == "nvidia" {
			cards, err = monitor.ParseNvidia(out)
		} else {
			cards, err = monitor.ParseROCm(out)
		}
		if err != nil {
			n.log.Warn("node: gpu: разбор: " + err.Error())
			return
		}
		m := proto.New(proto.KindGPU)
		m.Server = n.cfg.Node.GPUServer
		m.Cards = cards
		if err := send(m); err != nil {
			n.log.Warn("node: gpu: отправка: " + err.Error())
		}
	}
	run() // первый цикл сразу
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("node: gpu: остановлен: %w", ctx.Err())
		case <-t.C:
			run()
		}
	}
}
