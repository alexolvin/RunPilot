package api

// Новая сессия из веба (раздел 13.2, CONTROL 5/6): координатор сам создаёт
// tmux-сессию на узле (spawn) и ставит @runpilot_sid. Каталог валидируется узлом
// (существование → DIR_NOT_FOUND); ограничение на расположение снято
// (владелец 2026-12-05). Тестовые сессии — каталог в allowed_dirs узла
// (checkTestDir → DIR_FORBIDDEN).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"time"
	"unicode"

	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/sid"
	"runpilot/internal/store"
)

// checkTestDir — координаторная проверка каталога тестовой сессии.
// Возвращает ("", nil) при OK; (code, nil) при отказе.
// nodeDirs — node.tests.allowed_dirs узла (из hello).
func checkTestDir(dir string, nodeDirs []string) (string, string) {
	if len(nodeDirs) == 0 {
		return proto.ResTestDirsNotConfigured, "тестовые каталоги не настроены (node.tests.allowed_dirs)"
	}
	clean := filepath.Clean(dir)
	for _, d := range nodeDirs {
		if withinDir(filepath.Clean(d), clean) {
			return "", ""
		}
	}
	return proto.ResDirForbidden, "каталог " + clean + " вне разрешённых тестовых каталогов"
}

// withinDir — p внутри root (после filepath.Clean).
func withinDir(root, p string) bool {
	root, p = filepath.Clean(root), filepath.Clean(p)
	if p == root {
		return true
	}
	return len(p) > len(root) && strings.HasPrefix(p, root+"/")
}

// isTestSessionName — имя похоже на тестовую сессию (префиксы из proto).
func isTestSessionName(name string) bool {
	return proto.IsTestSessionName(name)
}

// sanitizeSessionName — имя tmux-сессии БЕЗ пробелов и спецсимволов (v0.3.8
// задача 3): отображаемое имя (SessionRecord.Name) сохраняет пробелы, а
// tmux-имя (реальная сессия + команда «Подключиться снаружи») — нет.
// Пробелы и небезопасные символы → «-»; безопасные [A-Za-z0-9._-] — как есть.
func sanitizeSessionName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == ' ' || unicode.IsSpace(r):
			b.WriteRune('-')
		case r == '-' || r == '_' || r == '.' ||
			(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	s := b.String()
	if s == "" {
		s = "session"
	}
	return s
}

// SpawnRequest — POST /api/v1/sessions/spawn.
type SpawnRequest struct {
	Name        string   `json:"name"`
	Dir         string   `json:"dir"`
	Node        string   `json:"node"`
	// Agent — агент (профиль) узла; пусто = профиль узла по умолчанию (qwen).
	Agent       string   `json:"agent"`
	Prio        string   `json:"prio"`
	Pin         string   `json:"pin"`
	Prefer      string   `json:"prefer"`
	AutoEnqueue bool     `json:"auto_enqueue"`
	Test        bool     `json:"test"`
	Args        []string `json:"args"`
	// Model — имя модели сессии (схема имён v2): пусто = глобальный алиас
	// profiles.qwen.model_alias. Гарантия: имя должно входить в model_aliases
	// всех достижимых серверов (pin → только пин-сервер).
	Model string `json:"model"`
}

// handleSpawn — новая сессия: имя → узел → spawn → @runpilot_sid.
func (s *Server) handleSpawn(w http.ResponseWriter, r *http.Request) {
	var req SpawnRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if req.Dir == "" {
		if req.Test || (req.Name != "" && isTestSessionName(req.Name)) {
			httpError(w, http.StatusBadRequest, proto.ResDirRequired, "каталог обязателен для тестовой сессии")
		} else {
			httpError(w, http.StatusBadRequest, "BAD_REQUEST", "dir обязателен")
		}
		return
	}
	if req.Name == "" {
		req.Name = filepath.Base(req.Dir)
	}
	// Имя занято живой сессией → NAME_IN_USE.
	if live, err := s.store.FindLiveByName(req.Name); err == nil {
		httpError(w, http.StatusConflict, "NAME_IN_USE",
			fmt.Sprintf("имя занято сессией %s (%s)", live.SID, live.State))
		return
	}

	nodeID, err := s.pickNode(req.Node)
	if err != nil {
		httpError(w, http.StatusServiceUnavailable, "NO_NODE", err.Error())
		return
	}
	node, ok := s.hub.Node(nodeID)
	if !ok {
		httpError(w, http.StatusServiceUnavailable, "NO_NODE",
			fmt.Sprintf("узел %s отключился", nodeID))
		return
	}
	// Координаторная проверка: тестовая сессия — каталог в allowed_dirs узла.
	if req.Test || isTestSessionName(req.Name) {
		if code, detail := checkTestDir(req.Dir, node.TestDirs); code != "" {
			httpError(w, http.StatusBadRequest, code, detail)
			return
		}
	}

	newSID, err := sid.New()
	if err != nil {
		httpError(w, http.StatusInternalServerError, "SID", err.Error())
		return
	}
	// Схема имён v2: гарантия создания — имя сессии ∈ списки достижимых
	// серверов (pin → только пин-сервер; иначе весь пул).
	req.Model = strings.TrimSpace(req.Model)
	if detail := s.checkSessionModel(req.Model, req.Pin); detail != "" {
		httpError(w, http.StatusBadRequest, "MODEL_NOT_ALLOWED", detail)
		return
	}
	// R0 ТЗ Relay §3: qwen_session_id (UUIDv4) — --session-id / --chat-recording.
	qwenSID, err := sid.NewUUIDv4()
	if err != nil {
		httpError(w, http.StatusInternalServerError, "QWEN_SID", err.Error())
		return
	}
	env, err := s.spawnEnv(newSID, req.Model)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "ENV", err.Error())
		return
	}

	// v0.3.8 задача 3: tmux-имя без пробелов (display-name с пробелами — в
	// записи сессии). Узел создаёт сессию с m.Name и ищет панель по нему.
	tmuxName := sanitizeSessionName(req.Name)
	m := proto.New(proto.KindSpawn)
	m.Name = tmuxName
	m.Dir = req.Dir
	m.Agent = req.Agent
	m.Env = env
	m.Args = req.Args
	m.SID = newSID
	// R0 ТЗ Relay §3: qwen_session_id → --session-id/--chat-recording.
	m.QwenSessionID = qwenSID
	m.Test = req.Test
	// item 3: размер контекста (min по серверам) → contextWindowSize кодера.
	m.ContextWindow = s.MinContextWindow()
	// W15 этап 3: модальности пула (пересечение) → modalities кодера.
	m.InputModalities = s.IntersectionModalities()
	// Таймаут «панель готова» — из конфига (web.spawn_ready_sec, default 5).
	timeout := time.Duration(s.cfg.Web.SpawnReadySec) * time.Second
	// Spawn ДО записи: при неудаче (DIR_FORBIDDEN и пр.) записи не остаётся.
	rep, err := s.dispatchToNodeTimeout(r.Context(), nodeID, m, timeout)
	if err != nil {
		httpError(w, http.StatusServiceUnavailable, "NODE", err.Error())
		return
	}
	if rep.Result != proto.ResSpawned {
		if rep.Result == proto.ResTmuxSessionExists {
			// tmux-сессия с таким именем уже существует на узле (внешняя):
			// 409 с node и name — вебо показывает диалог «Сессия уже
			// существует» с «Подключить к RunPilot» (adopt) и «Отмена».
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]string{
				"code": proto.ResTmuxSessionExists, "node": nodeID, "name": tmuxName,
			})
			return
		}
		status := http.StatusBadRequest
		if rep.Result == "NAME_IN_USE" || rep.Result == proto.ResPrecheckFailed {
			status = http.StatusConflict
		}
		httpError(w, status, rep.Result, rep.Detail)
		return
	}
	now := s.clk.Now()
	rec := store.SessionRecord{
		SID: newSID, Name: req.Name, Host: node.Host, OsUser: node.OsUser,
		HostIP: node.HostIP, TmuxSession: tmuxName,
		Profile: "qwen", State: model.SessionIdle, StateChangedAt: now,
		Class: model.ClassNormal, ConstraintKind: model.ConstraintNone,
		AutoEnqueue: req.AutoEnqueue, CreatedAt: now,
		QwenSessionID: qwenSID,
		Model:         req.Model,
	}
	if req.Pin != "" {
		rec.ConstraintKind = model.ConstraintPin
		rec.ConstraintServer = req.Pin
	} else if req.Prefer != "" {
		rec.ConstraintKind = model.ConstraintPrefer
		rec.ConstraintServer = req.Prefer
	}
	if err := s.store.CreateSession(rec); err != nil {
		httpError(w, http.StatusInternalServerError, "STORE", err.Error())
		return
	}
	// Панель с @runpilot_sid зарегистрирована сразу (CONTROL 5: ≤5s).
	pane := proto.Pane{PaneID: rep.Detail, SID: newSID, State: "IDLE"}
	s.hub.SetPane(nodeID, pane)
	if s.sched != nil {
		s.sched.PaneUpdate(model.PaneKeyOf(nodeID, rep.Detail), newSID, model.PaneIdle, 0, now, "")
	}
	// Событие создания (SSE): открытое вебо узнаёт о сессии без перезагрузки
	// (до этого список обновлялся только при RESYNC/релоаде).
	s.recordSessionCreated(newSID, now)
	s.log.Info("api: spawn: сессия создана", "sid", newSID, "name", req.Name,
		"node", nodeID, "pane", rep.Detail)
	w.WriteHeader(http.StatusCreated)
	// tmux — имя tmux-сессии (sanitize от имени): вебу нужно для команды
	// «Подключиться снаружи» сразу после создания (галочка «Сохранить путь
	// подключения в буфер»), не дожидаясь скана узла.
	json.NewEncoder(w).Encode(map[string]string{
		"sid": newSID, "name": req.Name, "node": nodeID, "pane": rep.Detail,
		"tmux": tmuxName,
	})
}

// handleTmuxKill — POST /api/v1/tmux/kill {host, name}: «Завершить tmux-сессию
// на узле» из диалога «Сессия уже существует» (v0.3.65). Имя занято tmux-
// сессией без кодера (панель-сирота: сессия RunPilot завершена по таймауту
// узла, метка снята — в списке «Вне runpilot» панели нет, контекста у
// диалога нет). Узел убивает tmux-сессию по имени (kill_session без pane_id);
// сессии нет — GONE (нечего убивать). Диалог после успеха повторяет спавн.
func (s *Server) handleTmuxKill(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Host string `json:"host"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil || b.Host == "" || b.Name == "" {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", "host и name обязательны")
		return
	}
	if _, ok := s.hub.Node(b.Host); !ok {
		httpError(w, http.StatusServiceUnavailable, "NODE", "узел не подключён")
		return
	}
	m := proto.New(proto.KindKillSession)
	m.TmuxSession = b.Name // PaneID пуст — kill_session по имени (v0.3.65)
	rep, err := s.dispatchToNodeTimeout(r.Context(), b.Host, m, nodeCmdTimeout)
	if err != nil {
		httpError(w, http.StatusBadGateway, "NODE_UNAVAILABLE", err.Error())
		return
	}
	switch rep.Result {
	case proto.ResKilled:
		s.log.Info("api: tmux/kill: сессия узла завершена", "node", b.Host, "tmux", b.Name)
		writeJSON(w, map[string]string{"result": "KILLED", "detail": rep.Detail})
	case proto.ResPaneGone:
		writeJSON(w, map[string]string{"result": "GONE"})
	default:
		httpError(w, http.StatusBadGateway, rep.Result, rep.Detail)
	}
}

// handleNameCheck — GET /api/v1/sessions/name-check?name= (автодополнение).
func (s *Server) handleNameCheck(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	used := false
	detail := ""
	if name != "" {
		if live, err := s.store.FindLiveByName(name); err == nil {
			used, detail = true, live.SID
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"name": name, "used": used, "sid": detail})
}

// recordSessionCreated — событие создания сессии (SSE-лента): переход
// "" → IDLE. Клиент по незнакомому sid берёт полный срез /api/v1/state
// (в событии — только состояние, без полей сессии).
func (s *Server) recordSessionCreated(sidv string, now time.Time) {
	payload, _ := json.Marshal(map[string]any{"from": "", "to": string(model.SessionIdle)})
	_ = s.store.EventRecord(model.Event{TS: now, Kind: model.KindSessionState, SID: sidv, Payload: payload})
}

// pickNode — узел для spawn: по идентичности (host:os_user) или первый онлайн.
// Возвращает nodeID.
func (s *Server) pickNode(name string) (string, error) {
	nodes := s.hub.Nodes()
	if name != "" {
		for _, n := range nodes {
			if n.ID() == name {
				return name, nil
			}
		}
		return "", fmt.Errorf("узел %s не подключён", name)
	}
	if len(nodes) == 0 {
		return "", fmt.Errorf("нет подключённых узлов")
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID() < nodes[j].ID() })
	return nodes[0].ID(), nil
}

// spawnEnv — окружение кодера управляемой сессии узла (spawn/adopt): env из
// шаблона профиля (раздел 7 ТЗ) + QWEN_CODE_API_TIMEOUT_MS из координатора
// (client_timeout_ms). Таймаут ставится ПОСЛЕ env профиля — как в runpilot run
// (coderEnv): перекрывает операторский override. Без него управляемая сессия
// не переживала silent-hold (client-side timeout qwen = 120s).
//
// Имя модели (схема имён v2): {{.Model}} и {{.ModelAlias}} рендерятся одним
// и тем же разрешённым именем — имя сессии (session.model), иначе глобальный
// алиас profiles.qwen.model_alias. ModelAlias сохранён для совместимости с
// существующими шаблонами env прода.
func (s *Server) spawnEnv(sidv, sessionModel string) (map[string]string, error) {
	out := map[string]string{}
	if s.prof != nil {
		model := ResolveModelName(sessionModel, s.cfg.Profiles.Qwen.ModelAlias)
		data := map[string]any{
			"Gateway":    s.cfg.Coordinator.GatewayURL,
			"SID":        sidv,
			"Model":      model,
			"ModelAlias": model,
		}
		for k, v := range s.prof.Env {
			var buf bytes.Buffer
			if err := template.Must(template.New("env").Parse(v)).Execute(&buf, data); err != nil {
				return nil, fmt.Errorf("шаблон env %s: %w", k, err)
			}
			out[k] = buf.String()
		}
	}
	if ms := s.cfg.Profiles.Qwen.ClientTimeoutMS(); ms > 0 {
		out["QWEN_CODE_API_TIMEOUT_MS"] = strconv.Itoa(ms)
	}
	return out, nil
}

// checkSessionModel — гарантия создания/pin (схема имён v2): пустое имя
// допустимо (глобальный алиас). Pin задан → имя сверяется только с
// пин-сервером; иначе — со всем пулом. Пустая строка = допустимо, непустая =
// пояснение для отказа (400 MODEL_NOT_ALLOWED).
func (s *Server) checkSessionModel(model, pin string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return ""
	}
	if pin != "" {
		srv, err := s.store.GetServer(pin)
		if err != nil {
			return "сервер «" + pin + "» не найден"
		}
		if !ServerAllowsModel(srv, model) {
			return "модель «" + model + "» не поддерживается сервером " + pin +
				" (допустимо: " + strings.Join(srv.ModelAliases, ", ") + ")"
		}
		return ""
	}
	return CheckModelAllowed(model, s.cfg.Servers)
}

// hostIP — IP узла из hub (для записи сессии).
func (s *Server) hostIP(host string) string {
	n, ok := s.hub.Node(host)
	if !ok {
		return ""
	}
	return n.HostIP
}
