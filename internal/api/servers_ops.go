package api

// Серверы (разделы 5.1/5.2, 3.4 ТЗ v2): мастер (создание + пробный запрос),
// удаление в обоих режимах (CONTROL 7), управление (drain/undrain/test-request).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/store"
	"runpilot/internal/wol"
)

// serverReg — реестр серверов в работе (шлюз) для CRUD + фаза 4 (switch:
// состояние и готовность для drain-then-switch).
type serverReg interface {
	AddOrUpdate(c config.Server) error
	Remove(name string)
	StateOf(name string) model.ServerState
	HealthOK(name string, ctx context.Context) bool
}

// SetServerReg — реестр серверов (шлюз); ставится из serve.go.
func (s *Server) SetServerReg(r serverReg) { s.serverReg = r }

var serverNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func validServerName(n string) bool { return serverNameRe.MatchString(n) }

// validWakeMAC — v0.3.44 WoL: MAC-адрес для wake_mac (пустой допустим —
// WoL выключен; непустой проходит разбор net.ParseMAC).
func validWakeMAC(s string) bool {
	_, err := net.ParseMAC(s)
	return err == nil
}

// handleServerCreate — POST /api/v1/servers: создать сервер (мастер, 5.1).
func (s *Server) handleServerCreate(w http.ResponseWriter, r *http.Request) {
	var c config.Server
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if !validServerName(c.Name) {
		httpError(w, http.StatusBadRequest, "BAD_NAME", "имя [a-z0-9-]{1,32}, начинается с буквы/цифры")
		return
	}
	if _, err := s.store.GetServer(c.Name); err == nil {
		httpError(w, http.StatusConflict, "NAME_IN_USE", "сервер уже существует")
		return
	}
	if c.Slots <= 0 {
		c.Slots = 1
	}
	if c.WakeMAC != "" && !validWakeMAC(c.WakeMAC) {
		httpError(w, http.StatusBadRequest, "BAD_WAKE_MAC", "wake_mac: некорректный MAC-адрес")
		return
	}
	if c.GpuPowerLimitWatts > 0 {
		s.applyGpuPowerLimit(c)
	}
	if err := s.store.UpsertServer(c, s.clk.Now()); err != nil {
		httpError(w, http.StatusInternalServerError, "STORE", err.Error())
		return
	}
	s.applyServerConfig(c)
	s.log.Info("api: сервер создан", "server", c.Name, "slots", c.Slots)
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]string{"name": c.Name})
}

// handleServerGet — GET /api/v1/servers/{name}: конфигурация сервера.
func (s *Server) handleServerGet(w http.ResponseWriter, r *http.Request) {
	c, err := s.store.GetServer(r.PathValue("name"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сервера")
			return
		}
		httpError(w, http.StatusInternalServerError, "STORE", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(c)
}

// patchUpstms — апстрим в PATCH (только переданные поля меняются).
type patchUpstms struct {
	OpenAI *patchOpenAI `json:"openai"`
}

type patchOpenAI struct {
	URL    *string `json:"url"`
	Model  *string `json:"model"`
	KeyEnv *string `json:"key_env"`
}

// handleServerPatch — PATCH /api/v1/servers/{name}: частичное обновление.
func (s *Server) handleServerPatch(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	cur, err := s.store.GetServer(name)
	if err != nil {
		httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сервера")
		return
	}
	var patch struct {
		Priority           *int         `json:"priority"`
		Slots              *int         `json:"slots"`
		HealthURL          *string      `json:"health_url"`
		MetricsURL         *string      `json:"metrics_url"`
		MaxOutputTokens    *int         `json:"max_output_tokens"`
		RequireDirect      *bool        `json:"require_direct"`
		GpuPowerLimitWatts *int         `json:"gpu_power_limit_watts"`
		Accept             []string     `json:"accept"`
		InputModalities    []string     `json:"input_modalities"`
		ModelAliases       []string     `json:"model_aliases"`
		ModelDisplayName   *string      `json:"model_display_name"`
		WakeMAC            *string      `json:"wake_mac"`
		WakeDest           *string      `json:"wake_dest"`
		Upstreams          *patchUpstms `json:"upstreams"`
	}
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if patch.Priority != nil {
		cur.Priority = *patch.Priority
	}
	if patch.Slots != nil && *patch.Slots > 0 {
		if *patch.Slots < cur.Slots {
			s.evictExcessLeases(name, *patch.Slots)
		}
		cur.Slots = *patch.Slots
	}
	if patch.HealthURL != nil {
		cur.HealthURL = *patch.HealthURL
	}
	if patch.MetricsURL != nil {
		cur.MetricsURL = *patch.MetricsURL
	}
	if patch.MaxOutputTokens != nil {
		cur.MaxOutputTokens = *patch.MaxOutputTokens
	}
	if patch.RequireDirect != nil {
		cur.RequireDirect = *patch.RequireDirect
	}
	if patch.Accept != nil {
		cur.Accept = patch.Accept
	}
	if patch.InputModalities != nil {
		// W15: установка модальности только по PASS медиа-проб; иначе —
		// отклонение с ответом vLLM (статус + тело без base64).
		if err := s.mediaProbeAllowed(name, cur.InputModalities, patch.InputModalities); err != nil {
			var f *mediaProbeFailure
			if errors.As(err, &f) {
				httpError(w, http.StatusBadRequest, "MODALITY_NO_PASS",
					"модальность "+f.Modality+": "+f.Body)
			} else {
				httpError(w, http.StatusBadRequest, "MODALITY_NO_PASS", err.Error())
			}
			return
		}
		cur.InputModalities = patch.InputModalities
	}
	if patch.ModelAliases != nil {
		// Схема имён моделей v2: список публичных имён сервера. Пустой
		// список = «принимает любое имя» (совместимость).
		cur.ModelAliases = trimNames(patch.ModelAliases)
	}
	if patch.ModelDisplayName != nil {
		// Отображаемое имя для /v1/models (поле name): пробелы обрезаются;
		// пустая строка — выключить (клиент покажет id).
		cur.ModelDisplayName = strings.TrimSpace(*patch.ModelDisplayName)
	}
	if patch.WakeMAC != nil {
		// v0.3.44 WoL: пустая строка — выключить WoL; непустая —
		// валидируемый MAC-адрес.
		if *patch.WakeMAC != "" && !validWakeMAC(*patch.WakeMAC) {
			httpError(w, http.StatusBadRequest, "BAD_WAKE_MAC", "wake_mac: некорректный MAC-адрес")
			return
		}
		cur.WakeMAC = *patch.WakeMAC
	}
	if patch.WakeDest != nil {
		cur.WakeDest = *patch.WakeDest
	}
	if u := patch.Upstreams; u != nil && u.OpenAI != nil {
		if u.OpenAI.URL != nil {
			cur.Upstreams.OpenAI.URL = *u.OpenAI.URL
		}
		if u.OpenAI.Model != nil {
			cur.Upstreams.OpenAI.Model = *u.OpenAI.Model
		}
		if u.OpenAI.KeyEnv != nil {
			cur.Upstreams.OpenAI.KeyEnv = *u.OpenAI.KeyEnv
		}
	}
	if patch.GpuPowerLimitWatts != nil {
		cur.GpuPowerLimitWatts = *patch.GpuPowerLimitWatts
		// Повторное применение безусловное и идемпотентное: ранее не
		// применённый лимит (или потерянный после перезагрузки узла) должен
		// примениться заново при сохранении, даже если значение не
		// изменилось (владелец 2026-12-11).
		s.applyGpuPowerLimit(cur)
	}
	if err := s.store.UpsertServer(cur, s.clk.Now()); err != nil {
		httpError(w, http.StatusInternalServerError, "STORE", err.Error())
		return
	}
	s.applyServerConfig(cur)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(cur)
}

// evictExcessLeases — при сокращении слотов: снять аренды с номеров
// выше нового лимита и вернуть сессии в очередь (RESUME).
func (s *Server) evictExcessLeases(server string, maxSlots int) {
	leases, err := s.store.LeaseListByServer(server)
	if err != nil {
		s.log.Warn("evict: LeaseListByServer", "server", server, "err", err)
		return
	}
	now := s.clk.Now()
	for _, l := range leases {
		if l.Slot <= maxSlots {
			continue
		}
		if err := s.store.LeaseRelease(l.SID, model.ReleaseSlotRemoved, now); err != nil {
			s.log.Warn("evict: LeaseRelease", "sid", l.SID, "err", err)
			continue
		}
		sess, err := s.store.GetSession(l.SID)
		if err != nil {
			continue
		}
		_ = s.store.SetSessionState(l.SID, model.SessionQueued, "", now)
		_ = s.store.QueueUpsert(model.QueueEntry{
			SID:        l.SID,
			Class:      model.ClassRealtime,
			Priority:   sess.Priority,
			EnqueuedAt: now,
			Constraint: model.Constraint{Kind: sess.ConstraintKind, Server: sess.ConstraintServer},
			Mode:       model.QueueModeResume,
		})
		s.log.Info("evict: сессия возвращена в очередь", "sid", l.SID, "server", server, "slot", l.Slot, "maxSlots", maxSlots)
	}
}

// applyGpuPowerLimit — установить ограничение мощности GPU сервера
// (v0.3.30). Карты живут на узле-исполнителе (node.gpu_server), а не на
// координаторе: до v0.3.30 nvidia-smi запускался локально на координаторе
// и всегда падал (nvidia-smi там нет) — ограничение не применялось.
// Выбор узла — gpuExecNode (ТЗ v0.3.71 2.1). Команда KindGPUPowerLimit
// уходит узлу через hub. Ошибка — WARN (не блокирует сохранение).
func (s *Server) applyGpuPowerLimit(c config.Server) {
	watts := c.GpuPowerLimitWatts
	nodeID, err := s.gpuExecNode(c.Name)
	if err != nil {
		s.log.Warn("gpu: узел-исполнитель не выбран — ограничение не применено",
			"server", c.Name, "watts", watts, "err", err.Error())
		s.notify(fmt.Sprintf("runpilot: [WARN] %s: ограничение мощности GPU %d Вт не применено: %s", c.Name, watts, err.Error()))
		return
	}
	m := proto.New(proto.KindGPUPowerLimit)
	m.GPUPowerWatts = watts
	rep, err := s.dispatchToNodeTimeout(context.Background(), nodeID, m, gpuPowerTimeout)
	if err != nil {
		s.log.Warn("gpu: узел недоступен — ограничение не применено",
			"server", c.Name, "node", nodeID, "watts", watts, "err", err.Error())
		s.notify(fmt.Sprintf("runpilot: [WARN] %s: ограничение мощности GPU %d Вт не применено: узел %s недоступен: %s", c.Name, watts, nodeID, err.Error()))
		return
	}
	if rep.Result != proto.ResGPUPowerSet {
		s.log.Warn("gpu: узел отклонил ограничение", "server", c.Name,
			"node", nodeID, "watts", watts, "result", rep.Result, "detail", rep.Detail)
		s.notify(fmt.Sprintf("runpilot: [WARN] %s: ограничение мощности GPU %d Вт не применено: узел %s отклонил: %s %s", c.Name, watts, nodeID, rep.Result, rep.Detail))
		return
	}
	s.log.Info("gpu: ограничение мощности применено на узле",
		"server", c.Name, "node", nodeID, "watts", watts)
}

// gpuExecNode — узел-исполнитель сервера (ТЗ v0.3.71 2.1): подключённый
// узел, у которого gpu_server равен имени сервера (hub.NodesWithGPUServer).
// Единый выбор для applyGpuPowerLimit и dispatchVllm; подбор по HostIP и
// наименьшему имени (gpuNodeFor) удалён — на машине с двумя узлами он
// выбирал не исполнителя. Узла нет или их несколько — команда не
// отправляется, ошибка называет причину и узлы.
func (s *Server) gpuExecNode(name string) (string, error) {
	nodes := s.hub.NodesWithGPUServer(name)
	switch len(nodes) {
	case 0:
		return "", fmt.Errorf("узел-исполнитель %s не подключён", name)
	case 1:
		return nodes[0].ID(), nil
	default:
		ids := make([]string, 0, len(nodes))
		for _, n := range nodes {
			ids = append(ids, n.ID())
		}
		return "", fmt.Errorf("узел-исполнитель %s объявлен дублями (%s): уберите дубль gpu_server", name, strings.Join(ids, ", "))
	}
}

// ReapplyGpuPower — ТЗ v0.3.71 2.5: после подключения узла-исполнителя
// (и после перезагрузки машины — узел переподключается и снова проходит
// подключение) заданное ограничение мощности применяется снова:
// nvidia-smi -pl на узле сбрасывается перезагрузкой, факт сверяется
// повторной командой. gpuServer — node.gpu_server узла; пусто — узел не
// исполнитель. Вызывается асинхронно (go): dispatch ждёт ответ узла
// через цикл чтения соединения.
func (s *Server) ReapplyGpuPower(gpuServer string) {
	if gpuServer == "" {
		return
	}
	srv, err := s.store.GetServer(gpuServer)
	if err != nil || srv.GpuPowerLimitWatts <= 0 {
		return
	}
	s.applyGpuPowerLimit(srv)
}

// handleServerDelete — DELETE /api/v1/servers/{name}?mode=now|after_turns
// (CONTROL 7, 5.2). now: без активных ходов — сразу; с активными — «удаляется».
func (s *Server) handleServerDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = "now"
	}
	if _, err := s.store.GetServer(name); err != nil {
		httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сервера")
		return
	}
	switch mode {
	case "now":
		if s.serverUsed(name) == 0 {
			s.FinalizeServerRemoval(name)
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"deleted": name})
			return
		}
		s.markServerRemoving(name)
		w.WriteHeader(http.StatusAccepted)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"removing": name})
	case "after_turns":
		s.markServerRemoving(name)
		w.WriteHeader(http.StatusAccepted)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"removing": name})
	default:
		httpError(w, http.StatusBadRequest, "BAD_MODE", "mode=now|after_turns")
	}
}

// FinalizeServerRemoval — завершить удаление (5.2): БД + реестр + cfg.
// Вызывается при mode=now без ходов и из планировщика (OnServerIdle).
func (s *Server) FinalizeServerRemoval(name string) {
	if err := s.store.DeleteServer(name); err != nil {
		s.log.Warn("api: удаление сервера: "+err.Error(), "server", name)
		return
	}
	if s.serverReg != nil {
		s.serverReg.Remove(name)
	}
	s.removeCfgServer(name)
	s.log.Info("api: сервер удалён", "server", name)
	// W15 этап 3: смена пула (сервер удалён) → пуш config узлам.
	s.maybePushPoolConfig()
}

// markServerRemoving — дренаж (новые ходы не выдаются) + пометка «удаляется».
func (s *Server) markServerRemoving(name string) {
	if s.serverDrain != nil {
		_ = s.serverDrain(name, true)
	}
	if s.sched != nil {
		s.sched.MarkServerRemoving(name)
	}
}

// applyServerConfig — применить конфиг сервера в работе (шлюз + cfg).
func (s *Server) applyServerConfig(c config.Server) {
	if s.serverReg != nil {
		_ = s.serverReg.AddOrUpdate(c)
	}
	s.setCfgServer(c)
	// W15 этап 3: смена пула (модальности) → пуш config узлам.
	s.maybePushPoolConfig()
}

// serverUsed — активные ходы сервера (из вида планировщика).
func (s *Server) serverUsed(name string) int {
	if s.sched == nil {
		return 0
	}
	for _, row := range s.sched.ServersView() {
		if row.Name == name {
			return row.Used
		}
	}
	return 0
}

// handleServerOp — POST /api/v1/servers/{name}/{op}.
func (s *Server) handleServerOp(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	op := r.PathValue("op")
	if _, err := s.store.GetServer(name); err != nil {
		httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сервера")
		return
	}
	switch op {
	case "drain":
		s.serverOpDrain(w, name, true)
	case "undrain":
		s.serverOpDrain(w, name, false)
	case "test-request":
		s.serverTestRequest(w, name)
	case "unquarantine":
		s.serverOpUnquarantine(w, name)
	case "cancel-turns":
		s.serverOpCancelTurns(w, name)
	case "use-model":
		s.serverOpUseModel(w, r, name)
	case "disable":
		s.serverOpDisable(w, name, true)
	case "enable":
		s.serverOpDisable(w, name, false)
	case "sleep":
		s.serverOpSleep(w, name, true)
	case "wake":
		s.serverOpSleep(w, name, false)
	default:
		httpError(w, http.StatusNotFound, "NOT_FOUND", "нет операции: "+op)
	}
}

// serverOpSleep — сон/пробуждение машины прокси (v0.3.0 этап 3, SLEEPING).
// on=true (sleep): UP/DOWN → SLEEPING. on=false (wake): SLEEPING → UP.
// v0.3.44: при пробуждении — WoL magic packet (если настроен wake_mac).
func (s *Server) serverOpSleep(w http.ResponseWriter, name string, on bool) {
	if s.mon == nil {
		httpError(w, http.StatusServiceUnavailable, "NO_MONITOR", "монитор недоступен")
		return
	}
	if !on {
		s.wakeMachine(name)
	}
	st, ok := s.mon.Sleep(name, on)
	if !ok {
		httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сервера")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"server": name, "state": string(st)})
}

// wakeMachine — v0.3.44 WoL: magic packet для пробуждения машины
// (best-effort: ошибка — в лог, на ответ не влияет). Конфиг — из БД
// (свежий после PATCH/POST, в отличие от cfgBy монитора).
func (s *Server) wakeMachine(name string) {
	c, err := s.store.GetServer(name)
	if err != nil || c.WakeMAC == "" {
		return
	}
	dst := wol.Dest(c.WakeDest)
	send := s.wolSend
	if send == nil {
		send = wol.Send
	}
	if err := send(dst, c.WakeMAC); err != nil {
		s.log.Info("api: WoL-пакет не отправлен", "server", name, "mac", c.WakeMAC, "err", err)
		return
	}
	s.log.Info("api: пробуждение машины (WoL)", "server", name, "mac", c.WakeMAC, "dest", dst)
}

// serverOpUnquarantine — снять карантин (раздел 7.1 С4/С5): сервер
// возвращается в состояние здоровья, окно отказов сбрасывается.
func (s *Server) serverOpUnquarantine(w http.ResponseWriter, name string) {
	if s.mon == nil {
		httpError(w, http.StatusServiceUnavailable, "NO_MONITOR", "монитор недоступен")
		return
	}
	s.mon.Unquarantine(name)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"server": name, "state": string(model.ServerUp)})
}

// serverOpCancelTurns — снять ходы с сервера (раздел 7.1 С4): аренды
// RUNNING-сессий (inflight = 0) снимаются (SERVER_DOWN), сессии → очередь.
func (s *Server) serverOpCancelTurns(w http.ResponseWriter, name string) {
	if s.sched == nil {
		httpError(w, http.StatusServiceUnavailable, "NO_SCHED", "планировщик недоступен")
		return
	}
	n := s.sched.CancelServerTurns(name)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"server": name, "released": n})
}

// serverOpUseModel — установить модель сервера (раздел 7.1 С7/С8 «Использовать
// B»): обновляется upstreams.openai.model, сервер возвращается в выдачу.
func (s *Server) serverOpUseModel(w http.ResponseWriter, r *http.Request, name string) {
	var body struct {
		Model string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model == "" {
		httpError(w, http.StatusBadRequest, "BAD_MODEL", "нужно {\"model\": \"...\"}")
		return
	}
	c, err := s.store.GetServer(name)
	if err != nil {
		httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сервера")
		return
	}
	c.Upstreams.OpenAI.Model = body.Model
	if err := s.store.UpsertServer(c, s.clk.Now()); err != nil {
		httpError(w, http.StatusInternalServerError, "STORE", err.Error())
		return
	}
	s.applyServerConfig(c)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"server": name, "model": body.Model})
}

// serverOpDisable — disable/enable сервера (раздел 7.1): disable — из выдачи
// (PAUSED), enable — в выдачу (UP). v0.3.68: PAUSED заменяет DRAINING.
func (s *Server) serverOpDisable(w http.ResponseWriter, name string, off bool) {
	if s.serverDrain != nil {
		if err := s.serverDrain(name, off); err != nil {
			drainErr(w, err, http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	st := "в выдаче"
	if off {
		st = "отключён"
	}
	json.NewEncoder(w).Encode(map[string]string{"server": name, "state": st})
}

// serverOpDrain — маршрут /drain и CLI `server drain|undrain` ставят паузу
// (v0.3.68 ТЗ 2.2: состояние меняет монитор; прежний DRAINING заменён на
// PAUSED).
func (s *Server) serverOpDrain(w http.ResponseWriter, name string, on bool) {
	if s.serverDrain != nil {
		if err := s.serverDrain(name, on); err != nil {
			drainErr(w, err, http.StatusInternalServerError)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	st := "пауза снята"
	if on {
		st = "пауза"
	}
	json.NewEncoder(w).Encode(map[string]string{"server": name, "state": st})
}

// serverTestRequest — пробный запрос (5.1, без сохранения): /health + апстрим.
func (s *Server) serverTestRequest(w http.ResponseWriter, name string) {
	c, _ := s.store.GetServer(name)
	res := map[string]any{"server": name}
	if c.HealthURL != "" {
		res["health_ok"] = httpGetOK(c.HealthURL, s.probeTimeout())
	}
	if u := c.Upstreams.OpenAI.URL; u != "" {
		res["upstream_ok"] = httpGetOK(u+"/models", s.probeTimeout())
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

// probeTimeout — таймаут пробного запроса сервера (5.1).
func (s *Server) probeTimeout() time.Duration {
	return time.Duration(s.cfg.Web.ProbeTimeoutSec) * time.Second
}

func httpGetOK(u string, d time.Duration) bool {
	if _, err := url.Parse(u); err != nil {
		return false
	}
	c := &http.Client{Timeout: d}
	resp, err := c.Get(u)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// handleServerProbe — POST /api/v1/servers/probe (5.1): проверка без сохранения.
func (s *Server) handleServerProbe(w http.ResponseWriter, r *http.Request) {
	var c config.Server
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	res := map[string]any{}
	if c.HealthURL != "" {
		res["health_ok"] = httpGetOK(c.HealthURL, s.probeTimeout())
	} else {
		// Пустой URL — сервер не объявлен, а не «отвечает».
		res["health_ok"] = false
	}
	if u := c.Upstreams.OpenAI.URL; u != "" {
		res["upstream_ok"] = httpGetOK(u+"/models", s.probeTimeout())
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

// --- cfg.Servers (in-memory) ---

// serversSnapshot — заголовок среза серверов конфига под RLock. Запись
// (setCfgServer/removeCfgServer) замещает срез новым (copy-on-write),
// поэтому снимком читатель может пользоваться без мьютекса: писатель
// старый срез не изменяет.
func (s *Server) serversSnapshot() []config.Server {
	s.cfgServersMu.RLock()
	defer s.cfgServersMu.RUnlock()
	return s.cfg.Servers
}

func (s *Server) setCfgServer(c config.Server) {
	s.cfgServersMu.Lock()
	defer s.cfgServersMu.Unlock()
	out := make([]config.Server, 0, len(s.cfg.Servers)+1)
	replaced := false
	for _, sv := range s.cfg.Servers {
		if sv.Name == c.Name {
			out = append(out, c)
			replaced = true
			continue
		}
		out = append(out, sv)
	}
	if !replaced {
		out = append(out, c)
	}
	s.cfg.Servers = out
}

func (s *Server) removeCfgServer(name string) {
	s.cfgServersMu.Lock()
	defer s.cfgServersMu.Unlock()
	out := make([]config.Server, 0, len(s.cfg.Servers))
	for _, sv := range s.cfg.Servers {
		if sv.Name != name {
			out = append(out, sv)
		}
	}
	s.cfg.Servers = out
}
