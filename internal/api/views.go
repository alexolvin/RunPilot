package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"runpilot/internal/client"
	"runpilot/internal/model"
	"runpilot/internal/scheduler"
	"runpilot/internal/store"
)

// schedOr503 — планировщик обязан быть (все команды TUI/CLI).
func (s *Server) schedOr503(w http.ResponseWriter) bool {
	if s.sched == nil {
		httpError(w, http.StatusServiceUnavailable, "NO_SCHEDULER", "планировщик не запущен")
		return false
	}
	return true
}

// --- сущности с полем actions (v2 раздел 15.2) ---

// SessionView — сессия + действия (поля store.SessionRecord раскрываются
// плоским JSON-ключом; добавляются actions, untested).
type SessionView struct {
	store.SessionRecord
	Actions  []model.Action `json:"actions"`
	Untested bool           `json:"untested,omitempty"`
	// п.6: время начала удержания (queue_entry.held_since); не nil, только
	// если сессия удерживает запрос (held_request=true).
	HeldSince *time.Time `json:"held_since,omitempty"`
	// W13 этап 2: сервер текущего слота и правило выбора («В работе»).
	// Server — сервер действующей аренды; Rule — правило ТЗ §5
	// (pin|prefer|warm_cache|priority|lru), пусто = аренда до правила.
	Server string `json:"server,omitempty"`
	Rule   string `json:"rule,omitempty"`
	// v0.3.12: позиция в очереди (1 = первая); 0 = не в очереди.
	QueuePosition int `json:"queue_position,omitempty"`
	// v0.3.68 (ТЗ 1.10): время потери связи узла сессии — из состояния
	// узла (scheduler.nodeDown), а не из записи сессии; веб рисует
	// подпись «Узел недоступен с ЧЧ:ММ» (в том числе у сессий на паузе).
	// nil — узел на связи.
	NodeDownSince *time.Time `json:"node_down_since,omitempty"`
}

// attachNodeDown — v0.3.68 (ТЗ 1.10): время потери связи узла сессии
// (подпись «Узел недоступен с ЧЧ:ММ»). Источник — состояние узла
// (scheduler.nodeDown; ключ = идентичность узла host[:os_user] —
// SessionRecord.NodeID). Узел после обрыва снят с учёта в реестре
// хаба, поэтому время несёт view сессии.
func (s *Server) attachNodeDown(sv SessionView, rec store.SessionRecord) SessionView {
	if s.sched != nil {
		if ts, ok := s.sched.NodeDownSince(rec.NodeID()); ok {
			sv.NodeDownSince = &ts
		}
	}
	return sv
}

// NodeView — узел + действия (плоско, как api.NodeInfo без Conn).
type NodeView struct {
	Host string `json:"Host"`
	// OsUser — пользователь ОС узла; идентичность = host:os_user.
	OsUser          string `json:"OsUser"`
	HostIP          string `json:"HostIP"`
	RUNPILOTVersion string `json:"RUNPILOTVersion"`
	TmuxVersion     string `json:"TmuxVersion"`
	TmuxBin         string `json:"TmuxBin"`
	// v0.3.11: «Подключиться снаружи» — под каким пользователем владелец
	// делает ssh (пусто = OsUser, без sudo); TmuxBin — с учётом overrides.
	ConnectUser string   `json:"ConnectUser,omitempty"`
	OS          string   `json:"OS"`
	Sockets     []string `json:"Sockets"`
	// W6 (5.3, J7): число отцепленных (UNMANAGED) панелей узла.
	Unmanaged int            `json:"unmanaged"`
	Actions   []model.Action `json:"actions"`
	// W7 (14.4, N9/N10): здоровье узла (проблемы, расхождение часов, диск).
	Health *NodeHealthView `json:"health,omitempty"`
}

// GatewayInfo — эндпоинт шлюза для диалога «Новая сессия» (W9 доп-3c):
// с каким окружением runpilot запускает кодера и что требуется в конфиге qwen.
// W15 этап 1: эффективные лимиты тел (max_body_mb / max_buffered_mb).
type GatewayInfo struct {
	URL           string `json:"url"`
	ModelAlias    string `json:"model_alias"`
	MaxBodyMB     int    `json:"max_body_mb"`
	MaxBufferedMB int    `json:"max_buffered_mb"`
}

// StateView — срез координатора с действиями сущностей (v2 15.2).
type StateView struct {
	Mode     string                `json:"mode"`
	Sessions []SessionView         `json:"sessions"`
	Panes    []PaneInfo            `json:"panes"`
	Nodes    []NodeView            `json:"nodes"`
	Servers  []scheduler.ServerRow `json:"servers"`
	Gateway  GatewayInfo           `json:"gateway"`
	// 8.3 X1: живые UNMANAGED-панели («вне runpilot») по узлам.
	Unmanaged []UnmanagedView `json:"unmanaged,omitempty"`
	// ActiveLeases — число активных аренд (не RELEASED). Ворота «0 активных
	// аренд» при выкате координатора сверяют это поле /api/v1/state.
	ActiveLeases int `json:"active_leases"`
}

// sessionView — запись сессии → с действиями (вычисляет сервер, untested C6).
func sessionView(rec store.SessionRecord) SessionView {
	return SessionView{SessionRecord: rec, Actions: model.SessionActions(rec.State, rec.HoldReason),
		Untested: qwenUntested(rec.AgentVersion)}
}

// nodeView — узел → с действиями.
func nodeView(n NodeInfo) NodeView {
	return NodeView{
		Host: n.Host, OsUser: n.OsUser, HostIP: n.HostIP,
		RUNPILOTVersion: n.RUNPILOTVersion,
		TmuxVersion:     n.TmuxVersion, TmuxBin: n.TmuxBin, OS: n.OS, Sockets: n.Sockets,
		Actions: model.NodeActions(),
	}
}

// --- чтение: очередь, серверы, статистика, экран ---

// handleQueue — GET /api/v1/queue (раздел 11 ТЗ; колонка WHY).
func (s *Server) handleQueue(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	rows := s.sched.QueueView()
	writeJSON(w, rows)
}

// handleServers — GET /api/v1/servers (раздел 11 ТЗ).
func (s *Server) handleServers(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	writeJSON(w, s.sched.ServersView())
}

// handleServerFlaps — GET /api/v1/servers/flaps?since=<duration>.
func (s *Server) handleServerFlaps(w http.ResponseWriter, r *http.Request) {
	since := r.URL.Query().Get("since")
	d, err := time.ParseDuration(since)
	if err != nil || d <= 0 {
		d = defFlapsSince
	}
	if s.mon == nil {
		writeJSON(w, []client.ServerFlapsRow{})
		return
	}
	flaps := s.mon.Flaps(d)
	rows := make([]client.ServerFlapsRow, 0, len(flaps))
	for _, f := range flaps {
		rows = append(rows, client.ServerFlapsRow{
			Name:     f.Name,
			Count:    f.Count,
			LastFlap: f.LastFlap.Format(time.RFC3339),
		})
	}
	writeJSON(w, rows)
}

// doctorServerRow — сервер в /api/v1/doctor (серверная часть, Э6).
type doctorServerRow struct {
	Name           string   `json:"name"`
	State          string   `json:"state,omitempty"`
	MetricsMissing bool     `json:"metrics_missing"`
	FoundVLLM      []string `json:"found_vllm,omitempty"`
	AbsentVLLM     []string `json:"absent_vllm,omitempty"`
}

// handleDoctor — GET /api/v1/doctor (раздел 13 ТЗ): серверная часть
// проверок. По каждому серверу: состояние, metrics_missing (раздел 5
// ТЗ) и найденные/отсутствующие vllm: метрики (раздел 10 ТЗ).
func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	states := map[string]string{}
	if s.sched != nil {
		for _, v := range s.sched.ServersView() {
			states[v.Name] = v.State
		}
	}
	servers := s.serversSnapshot()
	rows := make([]doctorServerRow, 0, len(servers))
	for _, sc := range servers {
		row := doctorServerRow{Name: sc.Name, State: states[sc.Name]}
		if s.mon != nil {
			if last, ok := s.mon.LastMetrics(sc.Name); ok {
				row.FoundVLLM = last.Found
				row.AbsentVLLM = last.Missing()
			}
			row.MetricsMissing = s.mon.Sample(sc.Name).Missing
		}
		rows = append(rows, row)
	}
	writeJSON(w, map[string]any{"servers": rows})
}

// handleStats — GET /api/v1/stats?since=24h (раздел 11 ТЗ; без токенов).
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	sinceDur := statsDefaultHours * time.Hour
	if v := r.URL.Query().Get("since"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			sinceDur = d
		}
	}
	res, err := s.sched.Stats(s.clk.Now().Add(-sinceDur))
	if err != nil {
		httpError(w, http.StatusInternalServerError, "STORE", err.Error())
		return
	}
	writeJSON(w, res)
}

// handlePeek — GET /api/v1/sessions/{t}/peek?n=40 (раздел 11 ТЗ).
func (s *Server) handlePeek(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	n := peekDefault
	if v := r.URL.Query().Get("n"); v != "" {
		if x, err := strconv.Atoi(v); err == nil && x > 0 {
			n = x
		}
	}
	text, err := s.sched.Peek(r.PathValue("t"), n)
	if err != nil {
		httpError(w, http.StatusNotFound, "PANE", err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(text))
}

// --- команды очереди (раздел 11 ТЗ) ---

// handleEnqueue — POST /api/v1/sessions/{t}/enqueue.
func (s *Server) handleEnqueue(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	var body struct {
		Class  string `json:"class"`
		Pin    string `json:"pin"`
		Prefer string `json:"prefer"`
		Front  bool   `json:"front"`
		After  string `json:"after"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	class := model.ClassNormal
	if body.Class != "" {
		c, ok := model.QueueClassParse(body.Class)
		if !ok {
			httpError(w, http.StatusBadRequest, "BAD_PRIO", "неизвестный класс: "+body.Class)
			return
		}
		class = c
	}
	cons := model.NoConstraint
	if body.Pin != "" {
		cons = model.Constraint{Kind: model.ConstraintPin, Server: body.Pin}
	} else if body.Prefer != "" {
		cons = model.Constraint{Kind: model.ConstraintPrefer, Server: body.Prefer}
	}
	// Mode задаётся явно (submit): enqueueLocked выводит класс из
	// приоритета только для пустой записи; явный уровень (вкл. realtime=0)
	// должен сохраниться.
	e := model.QueueEntry{Class: class, Constraint: cons, AfterSID: body.After,
		Mode: model.QueueModeSubmit}
	if err := s.sched.Enqueue(r.PathValue("t"), e, body.Front); err != nil {
		httpError(w, http.StatusBadRequest, "ENQUEUE", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleDequeue — POST /api/v1/sessions/{t}/dequeue.
func (s *Server) handleDequeue(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	if err := s.sched.Dequeue(r.PathValue("t")); err != nil {
		httpError(w, http.StatusBadRequest, "DEQUEUE", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRequeue — POST /api/v1/sessions/{t}/requeue {back}.
func (s *Server) handleRequeue(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	var body struct {
		Back bool `json:"back"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if err := s.sched.Requeue(r.PathValue("t"), body.Back); err != nil {
		httpError(w, http.StatusBadRequest, "REQUEUE", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handlePrio — POST /api/v1/sessions/{t}/prio {class}.
func (s *Server) handlePrio(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	var body struct {
		Class string `json:"class"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	c, ok := model.QueueClassParse(body.Class)
	if !ok {
		httpError(w, http.StatusBadRequest, "BAD_PRIO", "неизвестный класс: "+body.Class)
		return
	}
	if err := s.sched.Prio(r.PathValue("t"), c); err != nil {
		httpError(w, http.StatusBadRequest, "PRIO", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleSetPriority — POST /api/v1/sessions/{t}/priority {priority: 1–9}.
// v0.3.12 п.2: пользовательский приоритет; v0.3.63 — вторичный ранг
// внутри уровня класса (класс выводится PriorityToClass, контракт 1–9).
func (s *Server) handleSetPriority(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	var body struct {
		Priority int `json:"priority"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Priority < model.MinPriority || body.Priority > model.MaxPriority {
		httpError(w, http.StatusBadRequest, "BAD_PRIORITY",
			fmt.Sprintf("приоритет %d вне диапазона %d–%d", body.Priority, model.MinPriority, model.MaxPriority))
		return
	}
	if err := s.sched.SetPriority(r.PathValue("t"), body.Priority); err != nil {
		httpError(w, http.StatusBadRequest, "PRIORITY", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleConstraint — POST /api/v1/sessions/{t}/(pin|prefer|unpin) {server}.
func (s *Server) handleConstraint(w http.ResponseWriter, r *http.Request, kind model.ConstraintKind) {
	if !s.schedOr503(w) {
		return
	}
	t := r.PathValue("t")
	var body struct {
		Server string `json:"server"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	// Схема имён v2: pin с именем сессии — отказ, если пин-сервер не
	// поддерживает имя (пустой список сервера = «любое имя»).
	if kind == model.ConstraintPin && body.Server != "" {
		if sidv := s.resolveSID(t); sidv != "" {
			if sess, err := s.store.GetSession(sidv); err == nil &&
				strings.TrimSpace(sess.Model) != "" {
				if srv, err := s.store.GetServer(body.Server); err == nil &&
					!ServerAllowsModel(srv, sess.Model) {
					httpError(w, http.StatusBadRequest, "MODEL_NOT_ALLOWED",
						"модель «"+sess.Model+"» не поддерживается сервером "+body.Server+
							" (допустимо: "+strings.Join(srv.ModelAliases, ", ")+")")
					return
				}
			}
		}
	}
	var err error
	switch kind {
	case model.ConstraintPin:
		err = s.sched.Pin(t, body.Server)
	case model.ConstraintPrefer:
		err = s.sched.Prefer(t, body.Server)
	default:
		err = s.sched.Unpin(t)
	}
	if err != nil {
		httpError(w, http.StatusBadRequest, "CONSTRAINT", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleHold — POST /api/v1/sessions/{t}/hold.
func (s *Server) handleHold(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	if err := s.sched.Hold(r.PathValue("t")); err != nil {
		httpError(w, http.StatusBadRequest, "HOLD", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleUnhold — POST /api/v1/sessions/{t}/unhold.
func (s *Server) handleUnhold(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	if err := s.sched.Unhold(r.PathValue("t")); err != nil {
		httpError(w, http.StatusBadRequest, "UNHOLD", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleAutoEnqueue — POST /api/v1/sessions/{t}/auto-enqueue {on}.
func (s *Server) handleAutoEnqueue(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	var body struct {
		On bool `json:"on"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if err := s.sched.SetAutoEnqueue(r.PathValue("t"), body.On); err != nil {
		httpError(w, http.StatusBadRequest, "AUTO_ENQUEUE", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleCancel — POST /api/v1/sessions/{t}/cancel (прервать ход).
func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	if err := s.sched.Cancel(r.PathValue("t")); err != nil {
		httpError(w, http.StatusBadGateway, "CANCEL", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleResume — POST /api/v1/resume (снять паузу).
func (s *Server) handleResume(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	s.sched.Pause(false)
	w.WriteHeader(http.StatusNoContent)
}

// handleNodeDrain — POST /api/v1/nodes/{h}/drain {on}.
func (s *Server) handleNodeDrain(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	var body struct {
		On bool `json:"on"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.sched.NodeDrain(r.PathValue("h"), body.On)
	w.WriteHeader(http.StatusNoContent)
}

// handleServerDrain — POST /api/v1/servers/{s}/drain {on}.
// Запрошенное состояние не достигнуто — 409 с причиной (v0.3.71 ТЗ 3.3).
func (s *Server) handleServerDrain(w http.ResponseWriter, r *http.Request) {
	if !s.schedOr503(w) {
		return
	}
	if s.serverDrain == nil {
		httpError(w, http.StatusServiceUnavailable, "NO_DRAIN", "drain не настроен")
		return
	}
	var body struct {
		On bool `json:"on"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if err := s.serverDrain(r.PathValue("s"), body.On); err != nil {
		drainErr(w, err, http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// drainErr — ошибка замыкания serverDrain: DrainNotReached → 409 с причиной
// (v0.3.71 ТЗ 3.3), прочая ошибка → код вызывающего маршрута с кодом DRAIN.
func drainErr(w http.ResponseWriter, err error, otherCode int) {
	var nr *DrainNotReached
	if errors.As(err, &nr) {
		httpError(w, http.StatusConflict, "DRAIN_NOT_REACHED", nr.Reason)
		return
	}
	httpError(w, otherCode, "DRAIN", err.Error())
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
