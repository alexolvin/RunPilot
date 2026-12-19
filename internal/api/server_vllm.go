package api

// Управление моделью сервера скриптом vllm (фаза 1 объединения RunPilot и
// скрипта vllm, владелец 2026-12-14): координатор сам скрипт не трогает —
// команда KindVllmControl уходит узлу на машине сервера (узлы RunPilot стоят
// на обеих GPU-серверах), узел исполняет фиксированные команды
// /usr/local/bin/vllm (раздел 10 ТЗ — без оболочки; аргументы валидируются
// на узле). Фаза 4 (владелец 2026-12-14, «начинай фазы 3-4»): действие
// switch — сквозное переключение профиля из UI: сервер выводится из выдачи
// (DRAINING), узлу уходит start, drain снимается только после готовности
// гейта (/health healthy), иначе сервер вернулся бы в выдачу с 502.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/store"
)


// serverVllmStatus — GET /api/v1/servers/{name}/vllm: профили config.yaml
// узла, активный профиль, вывод скрипта status, состояние watchdog autostop
// (минуты из флага + vllm-autostop.service — дисплей фазы 2).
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
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"server":           name,
		"profiles":         rep.VllmProfiles,
		"active":           rep.VllmActive,
		"status":           rep.VllmStatus,
		"autostop_minutes": rep.VllmAutostopMinutes,
		"autostop_service": rep.VllmAutostopService,
		"last_request_ts":  rep.VllmLastRequestTs,
	})
}

// serverVllmControl — POST /api/v1/servers/{name}/vllm: действие
// {"action": "start"|"stop"|"autostop"|"switch", "profile": "...", "minutes": N}.
// start/stop/switch — только без активных ходов (иначе оборвём сессию на
// середине модели — 409 SERVER_BUSY); autostop разрешён всегда (запросы не
// трогает). switch (фаза 4) — drain-then-switch: сервер в DRAINING на время
// перезагрузки модели, drain снимается после готовности гейта.
// v0.3.60: stop ставит сервер в PAUSED («Пауза»), start/switch снимают.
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
	// Фаза 4: switch — drain-then-switch. Сервер выводится из выдачи
	// (DRAINING); drain снимает watchSwitchReady после готовности гейта.
	// Если оператор уже вывел сервер — его drain не трогаем: переключение
	// его не снимает (иначе сняли бы чужой операторский drain).
	nodeAction := body.Action
	drained := false
	if body.Action == "switch" {
		nodeAction = "start" // узел понимает start/stop/autostop/status
		if s.serverReg != nil && s.serverReg.StateOf(name) != model.ServerDraining &&
			s.serverDrain != nil {
			if err := s.serverDrain(name, true); err != nil {
				httpError(w, http.StatusInternalServerError, "DRAIN_FAILED", err.Error())
				return
			}
			drained = true
		}
	}
	rep, err := s.dispatchVllm(r.Context(), c, nodeAction, body.Profile, body.Minutes)
	if err != nil {
		s.restoreDrain(name, drained, "ошибка узла")
		httpError(w, http.StatusBadGateway, "NODE_UNREACHABLE", err.Error())
		return
	}
	if rep.Result != proto.ResVllmOK {
		s.restoreDrain(name, drained, "отказ узла")
		httpError(w, http.StatusBadGateway, "VLLM_FAILED", rep.Detail)
		return
	}
	// v0.3.60 (владелец): stop — сервер в PAUSED («Пауза», синяя точка:
	// модель не запущена, исключение из выдачи); start/switch — возврат
	// в UP. Монитор — единственный источник состояния (sink → gateway).
	switch body.Action {
	case "stop":
		s.pauseServer(name, true)
	case "start", "switch":
		s.pauseServer(name, false)
	}
	if drained {
		go s.watchSwitchReady(name)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"server": name, "action": body.Action,
		"result": rep.Result, "detail": rep.Detail,
		"drained": drained,
	})
}

// pauseServer — v0.3.60: состояние PAUSED/UP через монитор (команды
// оператора vllm stop/start/switch). Монитор не подключён (тесты, ранний
// старт координатора) — no-op.
// v0.3.64: применённая пауза переживает рестарт координатора
// (operator_state server_paused; восстановление — monitor.Pause при
// старте, serve.go). Из DRAINING/SLEEPING Pause — no-op (операторский
// drain важнее): запись не создаётся.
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

// restoreDrain — снять drain, выставленный switch'ем, при отказе узла:
// модель не перезагружалась, сервер возвращается в выдачу. Ошибки снимания
// логируются, а не проглатываются (сервер останется в DRAINING — оператор
// снимет drain вручную).
func (s *Server) restoreDrain(name string, drained bool, cause string) {
	if !drained {
		return
	}
	if err := s.serverDrain(name, false); err != nil {
		s.log.Warn("api: vllm switch: drain не снят после отказа",
			"server", name, "cause", cause, "err", err)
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

// watchSwitchReady — дождаться готовности гейта и снять drain после
// успешного switch: `vllm start` отдаёт управление до загрузки модели
// (docker compose up -d detached), снять drain сразу — значит вернуть
// сервер с 502 в выдачу. Опрос /health до healthy либо таймаута; по
// таймауту сервер остаётся в DRAINING (модель могла не подняться — drain
// снимает оператор вручную).
func (s *Server) watchSwitchReady(name string) {
	deadline := time.Now().Add(vllmSwitchWatchTimeout)
	tick := time.NewTicker(vllmSwitchPollInterval)
	defer tick.Stop()
	for range tick.C {
		ctx, cancel := context.WithTimeout(context.Background(), vllmSwitchProbeTimeout)
		ok := s.serverReg != nil && s.serverReg.HealthOK(name, ctx)
		cancel()
		if ok {
			if err := s.serverDrain(name, false); err != nil {
				s.log.Warn("api: vllm switch: drain не снят после готовности",
					"server", name, "err", err)
			} else {
				s.log.Info("api: vllm switch: модель готова, drain снят", "server", name)
			}
			return
		}
		if time.Now().After(deadline) {
			s.log.Warn("api: vllm switch: модель не готова за таймаут, сервер оставлен в DRAINING",
				"server", name)
			return
		}
	}
}

// dispatchVllm — команда KindVllmControl узлу сервера. Разрешение узла —
// gpuNodeFor (телеметрия GPU-сервера, иначе HostIP апстрима): узел стоит на
// машине GPU-сервера — тот же источник, что и для ограничения мощности.
// Таймаут: start/stop — перезагрузка модели (узел держит до 240 с),
// status/autostop — быстрые.
func (s *Server) dispatchVllm(ctx context.Context, c config.Server,
	action, profile string, minutes int) (proto.Msg, error) {
	nodeID, ok := s.gpuNodeFor(c)
	if !ok {
		return proto.Msg{}, fmt.Errorf("узел сервера %s не найден", c.Name)
	}
	m := proto.New(proto.KindVllmControl)
	m.VllmAction, m.VllmProfile, m.VllmMinutes = action, profile, minutes
	d := vllmTimeoutLong
	if action == "status" || action == "autostop" {
		d = vllmTimeoutShort
	}
	return s.dispatchToNodeTimeout(ctx, nodeID, m, d)
}
