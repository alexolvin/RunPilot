package node

// Состояние модели по факту (v0.3.68, ТЗ 2.3): узел с gpu_server определяет
// LOADED/LOADING/UNLOADED/UNKNOWN по контейнеру активного профиля
// (docker ps) и ответу апстрима гейта (адрес из gate.upstream в
// /opt/vllm/config.yaml). Источник истины — факт, а не последняя команда:
// загрузка и выгрузка командой vllm в терминале видны координатору так же,
// как из веба.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"runpilot/internal/model"
	"runpilot/internal/proto"
)

// ModelFactEnabled — узел сообщает состояние модели (ТЗ 2.3: «узел с
// gpu_server»). От node.gpu не зависит: состояние определяется
// docker-контейнером активного профиля, а не телеметрией карт.
func (n *Node) ModelFactEnabled() bool { return n.cfg.Node.GPUServer != "" }

// RunModelFact — тикер состояния модели: каждые
// monitor.metrics_interval_sec узел определяет факт и шлёт
// KindModelFact{server, vllm_model_state, vllm_model_detail}. Ошибка docker
// — UNKNOWN (состояние сервера не меняется), цикл продолжается.
func (n *Node) RunModelFact(ctx context.Context, send func(proto.Msg) error) error {
	server := n.cfg.Node.GPUServer
	interval := time.Duration(n.cfg.Monitor.MetricsIntervalSec) * time.Second
	if interval <= 0 {
		interval = time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	run := func() {
		fact, detail := n.vllmModelFact(ctx)
		m := proto.New(proto.KindModelFact)
		m.Server = server
		m.VllmModelState = string(fact)
		m.VllmModelDetail = detail
		if err := send(m); err != nil {
			n.log.Warn("node: model_fact: отправка: " + err.Error())
		}
	}
	run() // первый цикл сразу
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("node: model_fact: остановлен: %w", ctx.Err())
		case <-t.C:
			run()
		}
	}
}

// vllmModelFact — факт состояния модели: (состояние, пояснение). Пояснение
// уходит на страницу сервера («апстрим не отвечает», состояние контейнера,
// текст ошибки docker).
//
// Таблица:
//   - нет активного профиля (state/default пуст) — UNLOADED (модель не
//     выбиралась и выгружена);
//   - docker недоступен / контейнер не задан в конфиге — UNKNOWN;
//   - контейнера нет или он exited — UNLOADED;
//   - контейнер running, апстрим отвечает 200 — LOADED;
//   - контейнер running, апстрим не отвечает — LOADING;
//   - контейнер в ином состоянии (created/restarting) — LOADING.
func (n *Node) vllmModelFact(ctx context.Context) (model.ModelFact, string) {
	profile := vllmActiveProfile()
	if profile == "" {
		return model.ModelUnloaded, ""
	}
	container := vllmProfileContainer(profile)
	if container == "" {
		return model.ModelUnknown,
			"в профиле " + profile + " не задано поле container (" + vllmConfigPath + ")"
	}
	cctx, cancel := context.WithTimeout(ctx, modelFactProbeTimeout)
	defer cancel()
	out, err := n.ex.Output(cctx, dockerBin, "ps", "-a",
		"--filter", "name=^"+container+"$",
		"--format", dockerNamesStateFormat)
	if err != nil {
		return model.ModelUnknown, execDetail(out, err)
	}
	names, state, ok := strings.Cut(strings.TrimSpace(strings.Split(string(out), "\n")[0]), "\t")
	if !ok || names == "" {
		return model.ModelUnloaded, ""
	}
	if state == dockerStateExited {
		return model.ModelUnloaded, ""
	}
	if state != dockerStateRunning {
		return model.ModelLoading, "контейнер " + names + " в состоянии " + state
	}
	upstream := vllmGateUpstream()
	if upstream == "" {
		return model.ModelLoading, "gate.upstream не задан в " + vllmConfigPath
	}
	if n.vllmUpstreamReady(cctx, upstream) {
		return model.ModelLoaded, ""
	}
	return model.ModelLoading, "апстрим " + upstream + " не отвечает"
}

// vllmUpstreamReady — отвечает ли апстрим гейта (GET /health → 200).
// Проверка идёт мимо гейта: адрес берётся из gate.upstream (ТЗ 2.3).
func (n *Node) vllmUpstreamReady(ctx context.Context, upstream string) bool {
	client := &http.Client{Timeout: modelFactProbeTimeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		modelFactURLScheme+upstream+modelFactHealthPath, nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, modelFactBodyMax))
	return resp.StatusCode == http.StatusOK
}