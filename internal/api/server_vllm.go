package api

// Управление моделью сервера скриптом vllm (фаза 1 объединения RunPilot и
// скрипта vllm, владелец 2026-12-14): координатор сам скрипт не трогает —
// команда KindVllmControl уходит узлу на машине сервера (узлы RunPilot стоят
// на обеих GPU-серверах), узел исполняет фиксированные команды
// /usr/local/bin/vllm (раздел 10 ТЗ — без оболочки; аргументы валидируются
// на узле).
//
// v0.3.68 (ТЗ 2.2/2.3): состояние сервера определяет факт с узла
// (onModelFact), а не команда — загрузка и выгрузка командой vllm в
// терминале видны так же, как из веба; switch больше не выводит сервер из
// выдачи, смена модели проходит через MODEL_OFF с подписью «загружается».

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/node"
	"runpilot/internal/proto"
	"runpilot/internal/store"
)


// serverVllmStatus — GET /api/v1/servers/{name}/vllm: профили config.yaml
// узла, активный профиль, вывод скрипта status, состояние watchdog autostop
// (минуты из флага + vllm-autostop.service — дисплей фазы 2).
//
// v0.3.68 (ТЗ 2.3/2.6): model_state/model_state_at/model_state_detail —
// состояние модели по факту с узла; active_loaded — профиль выбран загруженной
// моделью (иначе это «последний профиль», ТЗ 2.6); model_node — узел-
// исполнитель (строка «Исполнитель», ТЗ 2.6).
func (s *Server) serverVllmStatus(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	c, err := s.store.GetServer(name)
	if err != nil {
		httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сервера")
		return
	}
	rep, err := s.dispatchVllm(r.Context(), c, "status", "", 0)
	if err != nil {
		httpError(w, http.StatusBadGateway, "NODE_UNREACHABLE", err.Error())
		return
	}
	if rep.Result != proto.ResVllmOK {
		httpError(w, http.StatusBadGateway, "VLLM_FAILED", rep.Detail)
		return
	}
	ms, hasMS := s.hub.ModelState(name)
	modelState, modelStateAt, modelStateDetail, modelNode := "", time.Time{}, "", ""
	if hasMS {
		modelState, modelStateAt, modelStateDetail = string(ms.Fact), ms.At, ms.Detail
		modelNode = ms.Node
	}
	// v0.3.68 (ТЗ 3.2): узлы, объявляющие gpu_server=<имя>. Больше одного —
	// дубль: предупреждение на странице сервера (в doctor — FAIL).
	execNodes := s.hub.NodesWithGPUServer(name)
	gpuNodes := make([]string, 0, len(execNodes))
	for _, n := range execNodes {
		gpuNodes = append(gpuNodes, n.ID())
	}
	// v0.3.71 (ТЗ 3.4): «Технические данные» — права исполнителя по строке
	// на каждое с причиной отказа (2.2) и мощность: задано (config) и
	// фактически (телеметрия узла) по каждой карте.
	execNode, _ := s.gpuExecNode(name)
	var techRights map[string]any
	if ri, ok := s.hub.ExecutorRights(execNode); ok {
		lines := make([]map[string]any, 0, len(ri.Missing))
		for _, right := range ri.Missing {
			label := right
			if l, ok2 := node.RightsLabels[right]; ok2 {
				label = l
			}
			lines = append(lines, map[string]any{
				"right": right, "label": label, "reason": ri.Reasons[right],
			})
		}
		techRights = map[string]any{
			"node": ri.Node, "lines": lines,
			"sudoers": ri.Sudoers, "at": ri.At,
		}
	}
	techPower := map[string]any{"set_w": c.GpuPowerLimitWatts}
	if gi, ok := s.hub.GPU(name); ok {
		techPower["cards"] = gi.Cards
		techPower["at"] = gi.At
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"server":            name,
		"profiles":          rep.VllmProfiles,
		"active":            rep.VllmActive,
		"active_loaded":     hasMS && ms.Fact == model.ModelLoaded && rep.VllmActive != "",
		"status":            rep.VllmStatus,
		"autostop_minutes":  rep.VllmAutostopMinutes,
		"autostop_service":  rep.VllmAutostopService,
		"last_request_ts":   rep.VllmLastRequestTs,
		"model_state":       modelState,
		"model_state_at":    modelStateAt,
		"model_state_detail": modelStateDetail,
		"model_node":        modelNode,
		"gpu_server_nodes":  gpuNodes,
		"tech_rights":       techRights,
		"tech_power":        techPower,
	})
}

// serverVllmControl — POST /api/v1/servers/{name}/vllm: действие
// {"action": "start"|"stop"|"autostop"|"switch", "profile": "...", "minutes": N}.
// start/stop/switch — только без активных ходов (иначе оборвём сессию на
// середине модели — 409 SERVER_BUSY); autostop разрешён всегда (запросы не
// трогает).
//
// v0.3.68 (ТЗ 2.2): выгрузка/загрузка модели и пауза — разные вещи.
// Состояние меняет факт с узла (onModelFact): stop → MODEL_OFF,
// start/switch → LOADING, затем UP. Отдельного вывода сервера из выдачи на
// время switch нет — смена модели проходит через MODEL_OFF с подписью
// «загружается».
func (s *Server) serverVllmControl(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var body struct {
		Action  string `json:"action"`
		Profile string `json:"profile"`
		Minutes int    `json:"minutes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	switch body.Action {
	case "start", "stop", "autostop", "switch":
	default:
		httpError(w, http.StatusBadRequest, "BAD_ACTION", "action=start|stop|autostop|switch")
		return
	}
	if (body.Action == "start" || body.Action == "switch") && body.Profile == "" {
		httpError(w, http.StatusBadRequest, "BAD_PROFILE",
			"нужен профиль: {\"action\":\"start|switch\",\"profile\":\"...\"}")
		return
	}
	if body.Action == "autostop" &&
		(body.Minutes < 0 || body.Minutes > vllmMaxAutostopMin) {
		httpError(w, http.StatusBadRequest, "BAD_MINUTES",
			"минуты autostop вне диапазона 0..1440")
		return
	}
	c, err := s.store.GetServer(name)
	if err != nil {
		httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сервера")
		return
	}
	if body.Action != "autostop" && s.serverUsed(name) > 0 {
		httpError(w, http.StatusConflict, "SERVER_BUSY",
			"на сервере активные ходы: дождитесь завершения или снимите ходы")
		return
	}
	// Предложение D: start/switch на выключенной машине — сначала пробуждение:
	// WoL-пакет, затем опрос состояния машины до UP (загрузка + подключение
	// узла). Без WakeMAC пробуждение невозможно — отказ с пояснением вместо
	// молчаливого no-op wakeMachine. По таймауту — 504: команда не уходит
	// узлу (узла всё равно нет — диспатч упёрся бы в NODE_UNREACHABLE).
	if (body.Action == "start" || body.Action == "switch") && s.serverReg != nil &&
		s.serverReg.StateOf(name) == model.ServerDown {
		if c.WakeMAC == "" {
			httpError(w, http.StatusBadGateway, "NODE_UNREACHABLE",
				"машина выключена, а wake_mac не задан: пробуди вручную или patch wake_mac")
			return
		}
		if !s.waitMachineUp(name, r.Context()) {
			httpError(w, http.StatusGatewayTimeout, "WAKE_TIMEOUT",
				"машина не вернулась по WoL за отведённое время")
			return
		}
	}
	// v0.3.68 (ТЗ 2.2): switch — та же загрузка, что и start: узел понимает
	// start/stop/autostop/status, отдельного вывода из выдачи нет.
	nodeAction := body.Action
	if body.Action == "switch" {
		nodeAction = "start"
	}
	rep, err := s.dispatchVllm(r.Context(), c, nodeAction, body.Profile, body.Minutes)
	if err != nil {
		httpError(w, http.StatusBadGateway, "NODE_UNREACHABLE", err.Error())
		return
	}
	if rep.Result != proto.ResVllmOK {
		httpError(w, http.StatusBadGateway, "VLLM_FAILED", rep.Detail)
		return
	}
	// v0.3.68 (ТЗ 2.2/2.4): состояние придёт фактом с узла; здесь —
	// ожидание (для уведомления при расхождении) и снятие паузы на
	// загрузку (после загрузки сервер всегда «Работает»).
	switch body.Action {
	case "stop":
		s.markModelCmd(name, model.ModelUnloaded)
	case "start", "switch":
		s.markModelCmd(name, model.ModelLoaded)
		s.pauseServer(name, false)
		go s.watchModelLoad(name)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"server": name, "action": body.Action,
		"result": rep.Result, "detail": rep.Detail,
	})
}

// pauseServer — v0.3.60: состояние PAUSED/UP через монитор (команда
// владельца vllm start/switch снимает паузу — после загрузки сервер всегда
// «Работает», ТЗ 2.2). Монитор не подключён (тесты, ранний старт
// координатора) — no-op.
// v0.3.64: применённая пауза переживает рестарт координатора
// (operator_state server_paused; восстановление — monitor.Pause при
// старте, serve.go). Из MODEL_OFF/SLEEPING Pause — no-op: пауза без
// загруженной модели бессмысленна, её снимает загрузка.
func (s *Server) pauseServer(name string, on bool) {
	if s.mon == nil {
		return
	}
	st, ok := s.mon.Pause(name, on)
	if !ok {
		return
	}
	if (on && st != model.ServerPaused) || (!on && st == model.ServerPaused) {
		return
	}
	if err := s.store.SetOperatorState(name, store.OperatorStateServerPaused, on); err != nil {
		s.log.Warn("api: пауза сервера не сохранена", "server", name, "err", err)
	}
}

// waitMachineUp — предложение D: WoL-пакет выключенной машине и опрос
// состояния машины до UP (загрузка + подключение узла). false — по таймауту
// (vllmWakeBootTimeout) или отключению клиента. Темп — vllmWakePollInterval.
// Срабатывает только для start/switch на DOWN — вызывающий проверил состояние.
func (s *Server) waitMachineUp(name string, ctx context.Context) bool {
	s.wakeMachine(name)
	deadline := time.Now().Add(vllmWakeBootTimeout)
	tick := time.NewTicker(vllmWakePollInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
			if s.serverReg.StateOf(name) != model.ServerDown {
				s.log.Info("api: vllm: машина проснулась, продолжаю команду", "server", name)
				return true
			}
			if time.Now().After(deadline) {
				s.log.Warn("api: vllm: машина не проснулась за таймаут", "server", name)
				return false
			}
		}
	}
}


// dispatchVllm — команда KindVllmControl узлу сервера. Разрешение узла —
// gpuExecNode (ТЗ v0.3.71 2.1): подключённый узел, у которого gpu_server
// равен имени сервера; узла нет или он объявлен дублями — команда не
// отправляется, ошибка называет причину и узлы (502 NODE_UNREACHABLE).
// Таймаут: start/stop — перезагрузка модели (узел держит до 240 с),
// status/autostop — быстрые.
func (s *Server) dispatchVllm(ctx context.Context, c config.Server,
	action, profile string, minutes int) (proto.Msg, error) {
	nodeID, err := s.gpuExecNode(c.Name)
	if err != nil {
		return proto.Msg{}, err
	}
	m := proto.New(proto.KindVllmControl)
	m.VllmAction, m.VllmProfile, m.VllmMinutes = action, profile, minutes
	d := vllmTimeoutLong
	if action == "status" || action == "autostop" {
		d = vllmTimeoutShort
	}
	return s.dispatchToNodeTimeout(ctx, nodeID, m, d)
}
