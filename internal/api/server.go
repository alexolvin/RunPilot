package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"runpilot/internal/browser"
	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/gateway"
	"runpilot/internal/model"
	"runpilot/internal/monitor"
	"runpilot/internal/node"
	"runpilot/internal/notify"
	"runpilot/internal/proto"
	"runpilot/internal/scheduler"
	"runpilot/internal/sid"
	"runpilot/internal/store"
	"runpilot/internal/texts"
	"runpilot/profiles"

	"github.com/gorilla/websocket"
)

// Server — HTTP/WS-сервер координатора (Э2: канал узла, runpilot run, state;
// Э4: планировщик, why, pause).
type Server struct {
	cfg *config.Config
	// cfgServersMu — мьютекс среза cfg.Servers (единственного мутируемого
	// поля конфига в работе): запись — setCfgServer/removeCfgServer из
	// HTTP-обработчиков CRUD; чтение — MinContextWindow/IntersectionModalities
	// (hello узла), spawn/externals/views. Гонку чтения с записью обнаружил
	// -race (Т7, v0.3.71). Запись — copy-on-write: срез замещается новым,
	// читатели получают заголовок среза под RLock (serversSnapshot) и
	// работают со снимком без мьютекса — старый срез писатель не изменяет.
	cfgServersMu sync.RWMutex
	store        *store.Store
	hub          *Hub
	clk          clock.Clock
	log          *slog.Logger
	token        string
	sched        *scheduler.Scheduler
	mon          *monitor.Monitor
	prof         *profiles.Qwen
	// notify — уведомление оператора (Э7: Telegram); по умолчанию в лог.
	notify func(text string)
	// wolSend — v0.3.44 WoL: отправка magic packet (тесты подменяют;
	// nil — wol.Send).
	wolSend func(dst, mac string) error
	// version — версия координатора (GET /api/v1/meta, v2 раздел 15.1).
	version string
	// buildTimeUnix — commit timestamp координатора (vcs.time); несётся в
	// update-команде узлу для детекта отката (W12).
	buildTimeUnix int64

	// serverDrain — пауза сервера (runpilot server drain; v0.3.68 ТЗ 2.2:
	// маршрут /drain и команда CLI ставят паузу); ставится из serve.go
	// (монитор — единственный источник состояния сервера).
	serverDrain func(name string, on bool) error
	// serverModelOff — состояние MODEL_OFF/UP по факту модели (v0.3.68,
	// ТЗ 2.3): ставится из serve.go (монитор). nil (тесты) — no-op.
	serverModelOff func(name string, loaded bool)
	// modelCmdMu + modelCmd — ожидаемое состояние модели от команды
	// RunPilot (v0.3.68, ТЗ 2.4): сервер → LOADED (start/switch) или
	// UNLOADED (stop). Уведомление поднимается только если факт разошёлся
	// с ожиданием (выгрузка без команды RunPilot).
	modelCmdMu sync.Mutex
	modelCmd   map[string]model.ModelFact
	// serverReg — реестр серверов в работе (W6 CRUD): AddOrUpdate/Remove.
	serverReg serverReg

	// minContextFn — item 3: минимальный размер контекста по серверам
	// (из /v1/models, monitor → serve.go ctxObserver). nil — контекст
	// неизвестен (0 → узел не меняет contextWindowSize). Ставится до
	// подключения узлов; чтение — в обработчиках (обёртка thread-safe).
	minContextFn func() int

	// poolSig — подпись пула (W15 этап 3): «modalities|contextWindow». При
	// смене (сервер добавлен/удалён/модальности/контекст) — пуш config всем
	// узлам (переписать per-сессии system-settings.json). Чтение/запись под
	// poolSigMu.
	poolSig   string
	poolSigMu sync.Mutex

	// pusher — п.6(c): пуш set_status/set_summary координатор → узлы. Ставится
	// из serve.go (после планировщика); nil — пуш выключен (тесты без пушера).
	// Чтение в handleNodeWS (переподключение → ResendHost) — после Set*.
	pusher *StatusPusher

	// execRootsPusher — пуш EXEC-корней (KindExecRoots) координатор → узел:
	// правило «кодер вне очереди». Ставится из serve.go; nil — пуш выключен
	// (тесты). Чтение в handleNodeWS/handleJobCreate/handleJobFinish/embedded.
	execRootsPusher *ExecRootsPusher

	// notifyTestFn — «Отправить проверочное сообщение» (v0.3.0 Этап 1): вызов
	// Forum.TestMessage. Ставится из serve.go; nil (тесты/нет бота) → 503.
	notifyTestFn func(context.Context) error

	// notifyForum — движок Telegram-уведомлений (v0.3.10): статус токена,
	// проверка токена/цели, «Найти чаты». Ставится из serve.go; nil (тесты)
	// → 503 NO_BOT.
	notifyForum *notify.Forum

	// gw — шлюз: при GONE отменяет идущие запросы sid и снимает аренду
	// ТОЛЬКО после inflight(sid)=0. Ставится из serve.go; nil (тесты) →
	// аренда снимается сразу (releaseOnGone).
	gw *gateway.Gateway

	// browser — менеджер Xvfb+Chrome связей (ТЗ Relay §8); ставится из
	// serve.go; nil (тесты) → браузерные проверки возвращают статус.
	browser *browser.Browser

	// updateOps — асинхронные self-update узлов (W12 7b): id → операция.
	updateMu  sync.Mutex
	updateOps map[string]*UpdateOp

	// Активные SSE-подключения (cancel их контекста = разрыв для клиента;
	// используется стендом для проверки RESYNC, v2 CONTROL 2).
	sseMu      sync.Mutex
	sseSeq     int64
	sseCancels map[int64]context.CancelFunc

	// extFingerprint — 8.2: отпечаток последнего live-множества внешних
	// кодеров; меняется только при реальном изменении (host,pid,status) →
	// событие EXTERNALS шлём не каждый цикл, а только при изменении.
	// applyExternals вызывается с разных узлов-горутин → extMu обязателен.
	extMu          sync.Mutex
	extFingerprint string

	// captureFails — подряд сбоев capture-pane на панель (узел/pane)
	// (ТЗ v0.3.71 4.1): причина сбоя несётся на каждом снимке-сбое,
	// событие capture_failed (уведомление CAPTURE_FAILED) — одно на
	// серию (на N-м сбое, paneCaptureFailMax); успешный снимок серию
	// сбрасывает. WS-петля соединения и ApplyNodeMsg (встроенный узел)
	// — разные горутины → мьютекс обязателен.
	captureFailsMu sync.Mutex
	captureFails   map[string]int

	// pendingNodeRemoval — узлы, ожидающие удаления after_turns (W6).
	removalMu      sync.Mutex
	pendingRemoval map[string]bool

	// idemCache — Idempotency-Key (O2): ответ первого запроса на повтор
	// (двойное нажатие / повтор сети) — тот же ответ, без повторного эффекта.
	idemMu     sync.Mutex
	idemCache  map[string]idemRec
	idemMaxAge time.Duration

	// warnedVer — версии Qwen Code, по которым уже прислан [WARN] untested (C6).
	warnedVerMu sync.Mutex
	warnedVer   map[string]bool

	// mediaProbes — W15: результаты медиа-проб по серверам (установка
	// input_modalities только по PASS). Пусто — пробы не выполнялись.
	probeMu     sync.Mutex
	mediaProbes map[string]*mediaProbeResult

	// undoQueue — отмена массовой операции (O5): снимок до «Очистить очередь»
	// (вернуть записи) / «Вернуть все» (снова в HOLD) + дедлайн web.undo_sec.
	undoMu      sync.Mutex
	undoEntries []model.QueueEntry
	undoHolds   []string
	undoExpiry  time.Time
	undoKind    string

	// resolveHost — hostname → IPv4 tailscale-IP (enroll auto_install): при
	// выключенном MagicDNS / хосте вне /etc/hosts ssh не резолвит имя. Дефолт
	// resolveTailnetHost (tailscale status); в тестах — nil или заглушка.
	resolveHost func(string) (string, bool)

	// hostConflictMu + hostConflict — редкий WARN при конфликте имени хоста
	// (N7): не чаще раза в 5 минут на пару (host, token_host); подавленные
	// — счётчик suppressed (не спам 1 раз/сек в лог).
	hostConflictMu sync.Mutex
	hostConflict   map[string]*hostConflictRec
}

// hostConflictRec — состояние редкого WARN конфликта имени хоста (N7).
type hostConflictRec struct {
	lastWarn   time.Time
	suppressed int
}

// logHostConflict — редкий WARN при конфликте имени хоста (N7): не чаще раза
// в hostConflictWarnInterval на пару (host, token_host); подавленные —
// счётчик suppressed в следующем WARN.
func (s *Server) logHostConflict(host, tokenHost, tokenOsUser, addr string) {
	key := host + "\x00" + tokenHost
	s.hostConflictMu.Lock()
	if s.hostConflict == nil {
		s.hostConflict = make(map[string]*hostConflictRec)
	}
	now := s.clk.Now()
	rec, ok := s.hostConflict[key]
	if !ok {
		rec = &hostConflictRec{lastWarn: now}
		s.hostConflict[key] = rec
	} else if now.Sub(rec.lastWarn) < hostConflictWarnInterval {
		rec.suppressed++
		s.hostConflictMu.Unlock()
		return // подавлено — WARN не пишем
	}
	suppressed := rec.suppressed
	rec.lastWarn = now
	rec.suppressed = 0
	s.hostConflictMu.Unlock()
	args := []any{"host", host, "token_host", tokenHost, "token_os_user", tokenOsUser, "addr", addr}
	if suppressed > 0 {
		args = append(args, "suppressed", suppressed)
	}
	s.log.Warn("api: node: конфликт имени хоста", args...)
}

// idemRec — кэшированный ответ первого запроса с данным Idempotency-Key.
type idemRec struct {
	status      int
	contentType string
	body        []byte
	at          time.Time
}

// bodyCapture — перехват статуса и тела ответа для кэша идемпотентности.
type bodyCapture struct {
	w           http.ResponseWriter
	status      int
	contentType string
	body        *bytes.Buffer
}

func (b *bodyCapture) Header() http.Header { return b.w.Header() }

func (b *bodyCapture) WriteHeader(c int) {
	if b.status == 0 {
		b.status = c
	}
	b.w.WriteHeader(c)
}

func (b *bodyCapture) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	if b.contentType == "" {
		b.contentType = b.w.Header().Get("Content-Type")
	}
	b.body.Write(p)
	return b.w.Write(p)
}

func (s *Server) idemGet(key string) (idemRec, bool) {
	s.idemMu.Lock()
	defer s.idemMu.Unlock()
	rec, ok := s.idemCache[key]
	if ok && s.clk.Now().Sub(rec.at) > s.idemMaxAge {
		delete(s.idemCache, key)
		ok = false
	}
	return rec, ok
}

func (s *Server) idemPut(key string, rec idemRec) {
	s.idemMu.Lock()
	defer s.idemMu.Unlock()
	// Ограниченный кэш: выкидываем устаревшие, при переполнении — всё.
	if len(s.idemCache) >= idemCacheMax {
		now := s.clk.Now()
		for k, r := range s.idemCache {
			if now.Sub(r.at) > s.idemMaxAge {
				delete(s.idemCache, k)
			}
		}
	}
	if len(s.idemCache) >= idemCacheMax {
		s.idemCache = map[string]idemRec{}
	}
	s.idemCache[key] = rec
}

// DropSSE — разорвать все активные SSE-подключения (стенд: проверка RESYNC).
func (s *Server) DropSSE() {
	s.sseMu.Lock()
	for _, c := range s.sseCancels {
		c()
	}
	s.sseCancels = map[int64]context.CancelFunc{}
	s.sseMu.Unlock()
}

// NewServer собирает сервер; токен — из env (coordinator.token_env).
func NewServer(cfg *config.Config, st *store.Store, hub *Hub, clk clock.Clock, log *slog.Logger) *Server {
	return &Server{
		cfg: cfg, store: st, hub: hub, clk: clk, log: log,
		token:          os.Getenv(cfg.Coordinator.TokenEnv),
		notify:         func(text string) { log.Info("runpilot: " + text) },
		sseCancels:     map[int64]context.CancelFunc{},
		pendingRemoval: map[string]bool{},
		idemCache:      map[string]idemRec{},
		idemMaxAge:     idemCacheTTL,
		warnedVer:      map[string]bool{},
		modelCmd:       map[string]model.ModelFact{},
		captureFails:   map[string]int{},
		// enroll auto_install: hostname → tailscale-IP (MagicDNS может быть выкл).
		resolveHost: resolveTailnetHost,
	}
}

// SetNotify — хук уведомления оператора (Э7: Telegram; по умолчанию в лог).
func (s *Server) SetNotify(fn func(text string)) {
	if fn != nil {
		s.notify = fn
	}
}

// MarkNodeRemoval — пометить узел на удаление after_turns (W6 CONTROL 7).
func (s *Server) MarkNodeRemoval(host string) {
	s.removalMu.Lock()
	s.pendingRemoval[host] = true
	s.removalMu.Unlock()
}

// PendingRemoval — есть ли пометка удаления узла.
func (s *Server) PendingRemoval(host string) bool {
	s.removalMu.Lock()
	defer s.removalMu.Unlock()
	return s.pendingRemoval[host]
}

// SetVersion — версия координатора (для meta); ставится из serve.go.
func (s *Server) SetVersion(v string) { s.version = v }

// SetBuildTime — commit timestamp координатора (vcs.time); ставится из serve.go.
func (s *Server) SetBuildTime(t int64) { s.buildTimeUnix = t }

// SetScheduler — планировщик (Э4): хуки снимков/узлов + why/pause.
func (s *Server) SetScheduler(sch *scheduler.Scheduler) { s.sched = sch }

// SetStatusPusher — п.6(c): пуш строки статуса (set_status/set_summary)
// координатор → узлы. Вызывается из serve.go после планировщика; при
// переподключении узла handleNodeWS зовёт pusher.ResendHost.
func (s *Server) SetStatusPusher(p *StatusPusher) { s.pusher = p }

// SetExecRootsPusher — пуш EXEC-корней (KindExecRoots) координатор → узел.
func (s *Server) SetExecRootsPusher(p *ExecRootsPusher) { s.execRootsPusher = p }

// SetNotifyTest — «Отправить проверочное сообщение» (v0.3.0 Этап 1): функция
// Forum.TestMessage. Ставится из serve.go, когда бот поднят.
func (s *Server) SetNotifyTest(fn func(context.Context) error) { s.notifyTestFn = fn }

// SetNotifyForum — движок Telegram-уведомлений (v0.3.10, п.3): статус
// токена, check-token, check-target, find-chats. Ставится из serve.go.
func (s *Server) SetNotifyForum(f *notify.Forum) { s.notifyForum = f }

// SetGateway — шлюз для снятия аренды при GONE (отмена идущих запросов +
// аренда после inflight(sid)=0). Вызывается из serve.go.
func (s *Server) SetGateway(gw *gateway.Gateway) { s.gw = gw }

// SetBrowser — менеджер Xvfb+Chrome связей (ТЗ Relay §8, §15.4). Вызывается
// из serve.go; nil (тесты) → браузерные проверки возвращают статус.
func (s *Server) SetBrowser(b *browser.Browser) { s.browser = b }

// releaseOnGone — снять аренду сессии при GONE: через шлюз (отменить идущие
// запросы sid, снять аренду после inflight(sid)=0). Без шлюза (тесты) — сразу.
func (s *Server) releaseOnGone(sid, reason string) {
	if s.gw != nil {
		s.gw.ReleaseOnGone(sid, reason)
		return
	}
	_ = s.store.LeaseRelease(sid, reason, s.clk.Now())
}

// ExecRootsPush — разослать узлам набор EXEC-корней, только при изменении
// (create/finish exec, тик). nil-пушер — no-op (тесты).
func (s *Server) ExecRootsPush() {
	if s.execRootsPusher != nil {
		s.execRootsPusher.PushAll()
	}
}

// ExecRootsResend — переподключение/подключение узла: отправить ему актуальный
// набор EXEC-корней. nil-пушер — no-op.
func (s *Server) ExecRootsResend(host string) {
	if s.execRootsPusher != nil {
		s.execRootsPusher.ResendHost(host)
	}
}

// SetMonitor — монитор (Э6): серверная часть doctor (/api/v1/doctor).
func (s *Server) SetMonitor(mon *monitor.Monitor) { s.mon = mon }

// SetMinContextWindow — item 3: источник минимального размера контекста
// (обёртка monitor/ctxObserver). Вызывается при отправке config/spawn/
// qwen_settings узлу (msg.ContextWindow), чтобы кодер объявлял реальный
// контекст, а не гадание по имени модели.
func (s *Server) SetMinContextWindow(fn func() int) { s.minContextFn = fn }

// MinContextWindow — минимальное окно контекста по серверам пула.
// Статический context_tokens (из конфига) — основной источник; динамический
// (monitor /v1/models) — фолбэк, если статический не задан.
func (s *Server) MinContextWindow() int {
	min := 0
	for _, sv := range s.serversSnapshot() {
		if sv.ContextTokens > 0 && (min == 0 || sv.ContextTokens < min) {
			min = sv.ContextTokens
		}
	}
	if min > 0 {
		return min
	}
	if s.minContextFn == nil {
		return 0
	}
	return s.minContextFn()
}

// IntersectionModalities — пересечение input_modalities всех серверов пула
// (W15 этап 3): сессия может мигрировать на любой сервер, поэтому кодеру
// объявляются только модальности, поддерживаемые ВСЕМИ серверами. Порядок
// фиксированный (image, video) для стабильного system-settings.json.
func (s *Server) IntersectionModalities() []string {
	servers := s.serversSnapshot()
	if len(servers) == 0 {
		return nil
	}
	// Пересечение: модальность в результате, если есть во всех серверах.
	common := map[string]bool{"image": true, "video": true}
	for _, sv := range servers {
		have := map[string]bool{}
		for _, m := range sv.InputModalities {
			have[m] = true
		}
		for _, m := range []string{"image", "video"} {
			if !have[m] {
				common[m] = false
			}
		}
	}
	var out []string
	for _, m := range []string{"image", "video"} {
		if common[m] {
			out = append(out, m)
		}
	}
	return out
}

// poolSignature — текущая подпись пула: «modalities|contextWindow».
func (s *Server) poolSignature() string {
	return strings.Join(s.IntersectionModalities(), ",") + "|" + strconv.Itoa(s.MinContextWindow())
}

// maybePushPoolConfig — W15 этап 3: при смене пула (модальности/контекст)
// пуш config всем узлам (переписать per-сессии system-settings.json). Вызвать
// после изменения серверов (create/patch/delete) и на смене контекста.
func (s *Server) maybePushPoolConfig() {
	sig := s.poolSignature()
	s.poolSigMu.Lock()
	changed := s.poolSig != sig
	s.poolSig = sig
	s.poolSigMu.Unlock()
	if !changed {
		return
	}
	cfgMsg := proto.New(proto.KindConfig)
	cfgMsg.ModelAlias = s.cfg.Profiles.Qwen.ModelAlias
	cfgMsg.GatewayURL = s.cfg.Coordinator.GatewayURL
	cfgMsg.ContextWindow = s.MinContextWindow()
	cfgMsg.InputModalities = s.IntersectionModalities()
	for _, n := range s.hub.Nodes() {
		if err := s.hub.PushToNode(n.ID(), cfgMsg); err != nil {
			s.log.Warn("api: пуш config (смена пула): "+err.Error(), "node", n.ID())
		}
	}
	s.log.Info("api: смена пула — пуш config узлам", "sig", sig)
}

// SetServerDrain — пауза/снятие с паузы сервера (Э5); состояние меняет
// монитор, планировщик узнаёт через Servers.OnChange (v0.3.68 ТЗ 2.2).
// Запрошенное состояние не достигнуто — замыкание возвращает
// *DrainNotReached (v0.3.71 ТЗ 3.3: /drain отвечает 409 с причиной).
func (s *Server) SetServerDrain(fn func(name string, on bool) error) { s.serverDrain = fn }

// DrainNotReached — запрошенное состояние паузы не достигнуто (v0.3.71
// ТЗ 3.3): сервер находится в другом состоянии (пауза no-op из
// MODEL_OFF/SLEEPING/QUARANTINED) или сервер не найден. Reason —
// человекочитаемая причина (фактическое состояние); маршрут /drain
// отвечает 409 DRAIN_NOT_REACHED, CLI печатает причину.
type DrainNotReached struct{ Reason string }

func (e *DrainNotReached) Error() string { return e.Reason }

// SetServerModelOff — переход MODEL_OFF ↔ UP по факту загрузки модели
// (v0.3.68, ТЗ 2.3): ставится из serve.go (монитор — единственный источник
// состояния сервера).
func (s *Server) SetServerModelOff(fn func(name string, loaded bool)) { s.serverModelOff = fn }

// SetProfile — профиль qwen (W6 spawn: окружение/команда агента).
func (s *Server) SetProfile(p *profiles.Qwen) { s.prof = p }

// emptyPathSegment — внятный отказ при пустом сегменте пути (v0.3.61):
// клиент не передал параметр («GET /api/v1/sessions//peek?n=15»). ServeMux
// канонизирует «//» в «/», и такой запрос уходит на соседний маршрут
// (/api/v1/sessions/peek → PATCH|DELETE /api/v1/sessions/{t}) — внешний
// клиент получал 405 Method Not Allowed без указания причины. Отказ
// выдаётся до канонизации, поэтому «параметр пуст» и «sid == peek»
// различимы.
func (s *Server) emptyPathSegment(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "//") {
			httpError(w, http.StatusBadRequest, "BAD_REQUEST",
				"пустой сегмент пути (параметр не передан): "+r.URL.Path)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Routes — все операторские/данные маршруты /api/v1/* БЕЗ аутентификации и
// БЕЗ канала узла (v2 раздел 15.1: веб-слушатель монтирует те же
// обработчики, что и API-слушатель, с cookie-аутентификацией).
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/run", s.handleRun)
	mux.HandleFunc("PATCH /api/v1/sessions/{sid}/pane", s.handlePane)
	mux.HandleFunc("PATCH /api/v1/sessions/{t}", s.handleSessionPatch)
	mux.HandleFunc("GET /api/v1/sessions/{t}/relay", s.handleRelayGet)
	mux.HandleFunc("POST /api/v1/sessions/{t}/relay/{action}", s.handleRelayAction)
	mux.HandleFunc("POST /api/v1/relay/check", s.handleRelayCheck)
	mux.HandleFunc("GET /api/v1/browser", s.handleBrowserGet)
	mux.HandleFunc("POST /api/v1/browser/tabs", s.handleBrowserOpenTab)
	// v2 (W6, 13.2): новая сессия из веба + проверка имени.
	mux.HandleFunc("POST /api/v1/sessions/spawn", s.handleSpawn)
	mux.HandleFunc("GET /api/v1/sessions/name-check", s.handleNameCheck)
	// v0.3.65: «Завершить tmux-сессию на узле» — из диалога «Сессия уже
	// существует», когда имя занято tmux-сессией без кодера (контекста нет).
	mux.HandleFunc("POST /api/v1/tmux/kill", s.handleTmuxKill)
	mux.HandleFunc("GET /api/v1/state", s.handleState)
	mux.HandleFunc("GET /api/v1/sessions", s.handleSessions)
	mux.HandleFunc("GET /api/v1/sessions/{sid}/why", s.handleWhy)
	mux.HandleFunc("GET /api/v1/sessions/{t}/peek", s.handlePeek)
	mux.HandleFunc("POST /api/v1/sessions/{t}/enqueue", s.handleEnqueue)
	mux.HandleFunc("POST /api/v1/sessions/{t}/dequeue", s.handleDequeue)
	mux.HandleFunc("POST /api/v1/sessions/{t}/requeue", s.handleRequeue)
	mux.HandleFunc("POST /api/v1/queue/undo", s.handleQueueUndo)
	mux.HandleFunc("POST /api/v1/sessions/{t}/prio", s.handlePrio)
	mux.HandleFunc("POST /api/v1/sessions/{t}/priority", s.handleSetPriority)
	mux.HandleFunc("POST /api/v1/sessions/{t}/pin", func(w http.ResponseWriter, r *http.Request) {
		s.handleConstraint(w, r, model.ConstraintPin)
	})
	mux.HandleFunc("POST /api/v1/sessions/{t}/prefer", func(w http.ResponseWriter, r *http.Request) {
		s.handleConstraint(w, r, model.ConstraintPrefer)
	})
	mux.HandleFunc("POST /api/v1/sessions/{t}/unpin", func(w http.ResponseWriter, r *http.Request) {
		s.handleConstraint(w, r, model.ConstraintNone)
	})
	mux.HandleFunc("POST /api/v1/sessions/{t}/hold", s.handleHold)
	mux.HandleFunc("POST /api/v1/sessions/{t}/unhold", s.handleUnhold)
	mux.HandleFunc("POST /api/v1/sessions/{t}/auto-enqueue", s.handleAutoEnqueue)
	mux.HandleFunc("POST /api/v1/sessions/{t}/cancel", s.handleCancel)
	// W15 этап 3: перезапуск кодера (только IDLE, --continue).
	mux.HandleFunc("POST /api/v1/sessions/{sid}/restart", s.handleRestart)
	// v0.3.68 (ТЗ 1.8): «Восстановить» — GONE-сессия или сессия
	// HOLD(AGENT_EXITED) возвращается под управление тем же sid, именем,
	// приоритетом и настройками.
	mux.HandleFunc("POST /api/v1/sessions/{sid}/restore", s.handleRestore)
	mux.HandleFunc("POST /api/v1/pause", s.handlePause)
	mux.HandleFunc("POST /api/v1/resume", s.handleResume)
	// v2 (W7, 6.2): аварийная остановка + снятие.
	mux.HandleFunc("POST /api/v1/emergency", s.handleEmergency)
	mux.HandleFunc("POST /api/v1/emergency/release", s.handleEmergencyRelease)
	mux.HandleFunc("POST /api/v1/sessions/hold-emergency/requeue", s.handleRequeueEmergency)
	// Административное снятие аренды.
	mux.HandleFunc("POST /api/v1/leases/release", s.handleLeaseRelease)
	mux.HandleFunc("POST /api/v1/nodes/{h}/drain", s.handleNodeDrain)
	mux.HandleFunc("POST /api/v1/servers/{s}/drain", s.handleServerDrain)
	// v2 (W6, 5.1/5.2): серверы — мастер, удаление, управление.
	mux.HandleFunc("POST /api/v1/servers", s.handleServerCreate)
	mux.HandleFunc("POST /api/v1/servers/probe", s.handleServerProbe)
	// W15: медиа-пробы (P-image/P-video/P-many-*) через шлюз (аренда пин-сервера).
	mux.HandleFunc("POST /api/v1/servers/{name}/media-probe", s.handleMediaProbe)
	// Фаза 1 объединения: управление моделью сервера скриптом vllm (узел).
	mux.HandleFunc("GET /api/v1/servers/{name}/vllm", s.serverVllmStatus)
	mux.HandleFunc("POST /api/v1/servers/{name}/vllm", s.serverVllmControl)
	mux.HandleFunc("GET /api/v1/servers_flaps", s.handleServerFlaps)
	mux.HandleFunc("GET /api/v1/servers/{name}", s.handleServerGet)
	mux.HandleFunc("PATCH /api/v1/servers/{name}", s.handleServerPatch)
	mux.HandleFunc("DELETE /api/v1/servers/{name}", s.handleServerDelete)
	mux.HandleFunc("POST /api/v1/servers/{name}/{op}", s.handleServerOp)
	// v2 (W7, 8.2): внешние кодеры — список, «Игнорировать», «Завершить».
	mux.HandleFunc("GET /api/v1/externals", s.handleExternals)
	mux.HandleFunc("POST /api/v1/externals/ignore", s.handleExternalIgnore)
	mux.HandleFunc("DELETE /api/v1/externals/ignore/{id}", s.handleExternalIgnoreDelete)
	mux.HandleFunc("POST /api/v1/externals/kill", s.handleExternalKill)
	// v2 (W6, раздел 14/5.3): узлы — подключение, список, удаление, обновление, dirs.
	mux.HandleFunc("POST /api/v1/nodes/enroll", s.handleNodeEnroll)
	mux.HandleFunc("GET /api/v1/nodes", s.handleNodes)
	mux.HandleFunc("GET /api/v1/nodes/settings-check", s.handleNodeSettingsCheck)
	// v0.3.68 (ТЗ 3.2): connected nodes and their gpu_server — doctor check
	// «two nodes with the same gpu_server».
	mux.HandleFunc("GET /api/v1/nodes/gpu-servers", s.handleNodesGPUServers)
	mux.HandleFunc("DELETE /api/v1/nodes/{host}", s.handleNodeDelete)
	mux.HandleFunc("POST /api/v1/nodes/{host}/update", s.handleNodeUpdate)
	mux.HandleFunc("GET /api/v1/nodes/{host}/update/{id}", s.handleNodeUpdateStatus)
	mux.HandleFunc("GET /api/v1/nodes/{host}/dirs", s.handleNodeDirs)
	// v0.3.11: настройки «Подключиться снаружи» узла (connect_user, tmux_bin).
	mux.HandleFunc("PATCH /api/v1/nodes/{host}/connect", s.handleNodeConnect)
	mux.HandleFunc("GET /api/v1/queue", s.handleQueue)
	mux.HandleFunc("GET /api/v1/api-clients", s.handleApiClients)
	mux.HandleFunc("POST /api/v1/api-clients", s.handleApiClientCreate)
	mux.HandleFunc("POST /api/v1/api-clients/{name}/enable", func(w http.ResponseWriter, r *http.Request) {
		s.handleApiClientSetEnabled(w, r, true)
	})
	mux.HandleFunc("POST /api/v1/api-clients/{name}/disable", func(w http.ResponseWriter, r *http.Request) {
		s.handleApiClientSetEnabled(w, r, false)
	})
	mux.HandleFunc("POST /api/v1/api-clients/{name}/reissue", s.handleApiClientReissue)
	mux.HandleFunc("GET /api/v1/api-clients/{name}", s.handleApiClientGet)
	mux.HandleFunc("PATCH /api/v1/api-clients/{name}", s.handleApiClientUpdate)
	mux.HandleFunc("DELETE /api/v1/api-clients/{name}", s.handleApiClientDelete)
	mux.HandleFunc("GET /api/v1/servers", s.handleServers)
	mux.HandleFunc("GET /api/v1/stats", s.handleStats)
	mux.HandleFunc("GET /api/v1/events", s.handleEvents)
	mux.HandleFunc("GET /api/v1/journal", s.handleJournal)
	mux.HandleFunc("GET /api/v1/monitoring", s.handleMonitoring)
	mux.HandleFunc("GET /api/v1/notifications", s.handleNotifications)
	mux.HandleFunc("POST /api/v1/notifications/{id}/read", s.handleNotificationRead)
	mux.HandleFunc("POST /api/v1/notifications/read-all", s.handleNotificationsReadAll)
	mux.HandleFunc("GET /api/v1/doctor", s.handleDoctor)
	mux.HandleFunc("GET /api/v1/meta", s.handleMeta)
	mux.HandleFunc("POST /api/v1/internal/dispatch", s.handleDispatch)
	mux.HandleFunc("GET /api/v1/internal/dispatch-latency", s.handleDispatchLatency)
	// v2 (раздел 4): рабочие настройки — схема, изменения, ревизии, откат,
	// экспорт и импорт.
	mux.HandleFunc("GET /api/v1/settings", s.handleGetSettings)
	mux.HandleFunc("PATCH /api/v1/settings", s.handlePatchSettings)
	mux.HandleFunc("GET /api/v1/settings/schema", s.handleSettingsSchema)
	mux.HandleFunc("GET /api/v1/settings/revisions", s.handleSettingsRevisions)
	mux.HandleFunc("POST /api/v1/settings/revert", s.handleSettingsRevert)
	mux.HandleFunc("GET /api/v1/settings/export", s.handleSettingsExport)
	mux.HandleFunc("POST /api/v1/settings/import", s.handleSettingsImport)
	// v0.3.0 Этап 1: «Настройки → Уведомления → Отправить проверочное сообщение».
	mux.HandleFunc("POST /api/v1/settings/notify-test", s.handleNotifyTest)
	// v0.3.10 (п.3): полная настройка Telegram из веба.
	mux.HandleFunc("GET /api/v1/notifications/telegram/status", s.handleTgStatus)
	mux.HandleFunc("POST /api/v1/notifications/telegram/check-token", s.handleTgCheckToken)
	mux.HandleFunc("POST /api/v1/notifications/telegram/check-target", s.handleTgCheckTarget)
	mux.HandleFunc("POST /api/v1/notifications/telegram/find-chats", s.handleTgFindChats)
	// v2 (раздел 12): командная строка — общий разбор веб/Telegram.
	mux.HandleFunc("POST /api/v1/command", s.handleCommand)
	mux.HandleFunc("GET /api/v1/command/complete", s.handleCommandComplete)
	// v0.3.0 Этап 2: ввод и кепресс-кнопки из веба убраны (PASTE/APPROVE/
	// COMPRESS/launch-command/stop). Те же действия доступны из Telegram-форума
	// (этап 1) через тот же command.Executor. Оставлены: очередь (приоритет,
	// переупорядочение, снятие аренды), спавн без промпта, закрытие/завершение,
	// захват внешних кодеров.
	// v2 (8.3 X1, 5.4): приём открытых tmux-панелей («вне runpilot») и удаление
	// GONE-сессий.
	mux.HandleFunc("POST /api/v1/unmanaged/{host}/{pane_id}/adopt", s.handleAdopt)
	// v0.3.8: «Завершить» (убить кодера UNMANAGED-панели с удалённым cwd),
	// «Скрыть»/«Показать» (ignore-правило node+session).
	mux.HandleFunc("POST /api/v1/unmanaged/kill", s.handleUnmanagedKill)
	mux.HandleFunc("POST /api/v1/unmanaged/hide", s.handleUnmanagedHide)
	mux.HandleFunc("POST /api/v1/unmanaged/unhide", s.handleUnmanagedUnhide)
	mux.HandleFunc("DELETE /api/v1/sessions/{sid}", s.handleSessionDelete)
	// v0.3.61: пустой сегмент пути — 400 с причиной, а не канонизация
	// ServeMux («//» → «/») с последующим 405 на соседнем маршруте.
	return s.emptyPathSegment(mux)
}

// EnrollHandler — /enroll/<token>/… (14.2): токен в пути — аутентификация.
// Отдельный mux: API-слушатель монтирует его в Handler(), а веб-слушатель —
// публично, без cookie (curl -fsSL … | bash с чистой машины не имеет
// cookie веба; Routes() эти маршруты не содержит).
func (s *Server) EnrollHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/enroll/{token}/{rest...}", http.HandlerFunc(s.handleEnroll))
	return mux
}

// Handler — API-слушатель (v2 раздел 2.1): Bearer-токен оператора +
// канал узла (WS). Канал узла НЕ монтируется на веб-слушатель.
// W6: дистрибутив (только токен узла) и /enroll/<token>/ (токен в пути)
// идут ДО общего /api/v1/ со своей аутентификацией.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/node", s.nodeAuth(http.HandlerFunc(s.handleNodeWS)))
	mux.Handle("GET /api/v1/node/version", s.nodeAuth(http.HandlerFunc(s.handleNodeVersion)))
	mux.Handle("GET /api/v1/dist/", http.HandlerFunc(s.handleDist))
	mux.Handle("/enroll/", s.EnrollHandler())
	// Раздел 14 ТЗ: /metrics — Bearer-токен оператора.
	if s.gw != nil {
		mux.Handle("GET /metrics", s.auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s.gw.MetricsHandler().ServeHTTP(w, r)
		})))
	}
	// runpilot exec (раздел 8.1): токен оператора ИЛИ узла с host_ip — своя
	// аутентификация. Точные method+path-паттерны (без subtree-редиректа).
	mux.Handle("POST /api/v1/jobs", s.jobsAuth(http.HandlerFunc(s.handleJobCreate)))
	mux.Handle("GET /api/v1/jobs/{sid}/wait", s.jobsAuth(http.HandlerFunc(s.handleJobWait)))
	mux.Handle("POST /api/v1/jobs/{sid}/heartbeat", s.jobsAuth(http.HandlerFunc(s.handleJobHeartbeat)))
	mux.Handle("POST /api/v1/jobs/{sid}/finish", s.jobsAuth(http.HandlerFunc(s.handleJobFinish)))
	mux.Handle("POST /api/v1/jobs/{sid}/exec_pgid", s.jobsAuth(http.HandlerFunc(s.handleJobExecPGID)))
	mux.Handle("/api/v1/", s.auth(s.idempotent(s.Routes())))
	// Страж — и на внешнем mux: ServeMux чистит путь до маршрутизации,
	// поэтому вложенный Routes() «//» уже не видит — внешний отдал бы
	// 307 на очищенный путь, и причина потерялась бы.
	return s.emptyPathSegment(mux)
}

// authFailType — тип токена для лога отказа авторизации (W11 доп-3, п.4):
// оператор / узел / неизвестный / отсутствует. По Bearer-заголовку; значение
// токена не раскрывает.
func (s *Server) authFailType(r *http.Request) string {
	tok := bearerToken(r)
	if tok == "" {
		return "отсутствует"
	}
	if s.token != "" && tok == s.token {
		return "оператор"
	}
	if _, _, ok := s.store.VerifyNodeToken(tok); ok {
		return "узел"
	}
	return "неизвестный"
}

// logAuthFail — одна строка в журнал координатора при отказе авторизации
// (401/403, W11 доп-3, п.4): адрес клиента, путь, тип токена. Значение
// токена в журнал не пишется. tokenType — явный тип (для токена в пути,
// например enroll); пусто — тип из Bearer-заголовка.
func (s *Server) logAuthFail(r *http.Request, status int, code, msg, tokenType string) {
	if tokenType == "" {
		tokenType = s.authFailType(r)
	}
	s.log.Warn("api: отказ авторизации",
		"status", status, "code", code,
		"client", r.RemoteAddr, "path", r.URL.Path,
		"token_type", tokenType, "msg", msg)
}

// auth — Bearer $RUNPILOT_TOKEN (раздел 14 ТЗ); пустой токен — локальный режим.
func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" {
			if r.Header.Get("Authorization") != "Bearer "+s.token {
				s.logAuthFail(r, http.StatusUnauthorized, "UNAUTHORIZED", "нет Bearer-токена", "")
				httpError(w, http.StatusUnauthorized, "UNAUTHORIZED", "нет Bearer-токена")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// idempotent — Idempotency-Key (O2): повтор того же запроса (двойное нажатие
// или повтор сети) возвращает ответ первого запроса, эффект применяется один
// раз. Без заголовка — прозрачный проход. Кэшируются только 2xx-ответы.
func (s *Server) idempotent(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			next.ServeHTTP(w, r)
			return
		}
		if rec, ok := s.idemGet(key); ok {
			w.Header().Set("Content-Type", rec.contentType)
			w.WriteHeader(rec.status)
			_, _ = w.Write(rec.body)
			return
		}
		buf := &bodyCapture{w: w, body: &bytes.Buffer{}}
		next.ServeHTTP(buf, r)
		if buf.status >= status2xxLo && buf.status < status2xxHi {
			s.idemPut(key, idemRec{status: buf.status, contentType: buf.contentType,
				body: append([]byte(nil), buf.body.Bytes()...), at: s.clk.Now()})
		}
	})
}

// --- runpilot run (коллизии раздела 8 ТЗ) ---

// RunRequest — регистрация сессии.
type RunRequest struct {
	Name         string `json:"name"`
	Host         string `json:"host"`
	HostIP       string `json:"host_ip"`
	Profile      string `json:"profile"`
	AgentVersion string `json:"agent_version"`
	Prio         string `json:"prio"`
	Pin          string `json:"pin"`
	Prefer       string `json:"prefer"`
	AutoEnqueue  bool   `json:"auto_enqueue"`
	Test         bool   `json:"test"`
	Dir          string `json:"dir"`
	// Model — имя модели сессии (схема имён v2): пусто = глобальный алиас.
	// Гарантия: имя ∈ model_aliases достижимых серверов (pin → пин-сервер).
	Model string `json:"model"`
}

// RunResponse — результат регистрации.
type RunResponse struct {
	SID string `json:"sid"`
	// ClientTimeoutMS — таймаут генерирующего запроса кодера (мс), источник —
	// только координатор (profiles.qwen.client_timeout_sec × 1000). runpilot run
	// выставляет его в QWEN_CODE_API_TIMEOUT_MS кодера.
	ClientTimeoutMS int `json:"client_timeout_ms"`
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	var req RunRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if req.Profile != "qwen" {
		httpError(w, http.StatusBadRequest, "BAD_AGENT", "профиль только qwen")
		return
	}
	if req.Name == "" || req.Host == "" {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", "name и host обязательны")
		return
	}

	// Имя занято живой сессией runpilot → NAME_IN_USE.
	if live, err := s.store.FindLiveByName(req.Name); err == nil {
		httpError(w, http.StatusConflict, "NAME_IN_USE",
			fmt.Sprintf("имя занято сессией %s (%s)", live.SID, live.State))
		return
	}
	// Имя совпадает с GONE младше срока хранения → NAME_IN_USE с sid
	// старой записи.
	if gone, err := s.store.FindSessionByName(req.Name); err == nil && gone.State == model.SessionGone {
		age := s.clk.Now().Sub(gone.StateChangedAt)
		if age < time.Duration(s.cfg.Retention.GoneSessionsDays)*hoursPerDay*time.Hour {
			httpError(w, http.StatusConflict, "NAME_IN_USE",
				fmt.Sprintf("имя занято GONE-записью %s (снимется через retention)", gone.SID))
			return
		}
	}
	// Тестовая сессия — каталог в allowed_dirs узла (координаторная проверка).
	if req.Test || isTestSessionName(req.Name) {
		if req.Dir == "" {
			httpError(w, http.StatusBadRequest, proto.ResDirRequired, "каталог обязателен для тестовой сессии")
			return
		}
		node, ok := s.hub.Node(req.Host)
		if !ok {
			httpError(w, http.StatusServiceUnavailable, "NO_NODE",
				fmt.Sprintf("узел %s не подключён", req.Host))
			return
		}
		if code, detail := checkTestDir(req.Dir, node.TestDirs); code != "" {
			httpError(w, http.StatusBadRequest, code, detail)
			return
		}
	}

	prio := req.Prio
	if prio == "" {
		prio = model.ClassNormal.String() // класс по умолчанию — NORMAL
	}
	class, ok := model.QueueClassParse(prio)
	if !ok {
		httpError(w, http.StatusBadRequest, "BAD_PRIO", "неизвестный класс очереди: "+prio)
		return
	}
	c := model.NoConstraint
	if req.Pin != "" {
		c = model.Constraint{Kind: model.ConstraintPin, Server: req.Pin}
	} else if req.Prefer != "" {
		c = model.Constraint{Kind: model.ConstraintPrefer, Server: req.Prefer}
	}
	// Схема имён v2: гарантия создания — имя сессии ∈ списки достижимых
	// серверов (pin → только пин-сервер; иначе весь пул).
	req.Model = strings.TrimSpace(req.Model)
	if detail := s.checkSessionModel(req.Model, req.Pin); detail != "" {
		httpError(w, http.StatusBadRequest, "MODEL_NOT_ALLOWED", detail)
		return
	}
	newSID, err := sid.New()
	if err != nil {
		httpError(w, http.StatusInternalServerError, "SID", err.Error())
		return
	}
	now := s.clk.Now()
	rec := store.SessionRecord{
		SID: newSID, Name: req.Name, Host: req.Host, HostIP: req.HostIP,
		Profile: req.Profile, AgentVersion: req.AgentVersion,
		State: model.SessionIdle, StateChangedAt: now,
		Class: class, ConstraintKind: c.Kind, ConstraintServer: c.Server,
		AutoEnqueue: req.AutoEnqueue, CreatedAt: now,
		Model: req.Model,
	}
	if err := s.store.CreateSession(rec); err != nil {
		s.log.Error("api: runpilot run: создание сессии: " + err.Error())
		httpError(w, http.StatusInternalServerError, "STORE", err.Error())
		return
	}
	s.checkAgentVersion(newSID, req.AgentVersion) // C6: версия без фикстур → WARN
	s.recordSessionCreated(newSID, now)           // SSE: вебо узнаёт о сессии без релоада
	s.log.Info("api: runpilot run: сессия создана", "sid", newSID, "name", req.Name)
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(RunResponse{
		SID:             newSID,
		ClientTimeoutMS: s.cfg.Profiles.Qwen.ClientTimeoutMS(),
	})
}

// handlePane — клиент сообщает панель после tmux new-session.
func (s *Server) handlePane(w http.ResponseWriter, r *http.Request) {
	si := r.PathValue("sid")
	var body struct {
		TmuxSession  string `json:"tmux_session"`
		Window       int    `json:"window"`
		PaneID       string `json:"pane_id"`
		AgentVersion string `json:"agent_version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if body.PaneID == "" {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", "pane_id обязателен")
		return
	}
	if err := s.store.UpdateSessionPane(si, body.TmuxSession, body.PaneID, body.AgentVersion, body.Window); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сессии")
			return
		}
		httpError(w, http.StatusInternalServerError, "STORE", err.Error())
		return
	}
	if body.AgentVersion != "" {
		s.checkAgentVersion(si, body.AgentVersion) // C6: версия без фикстур → WARN
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleState — срез координатора (state, mode, nodes) для веба и CLI.
// v0.3.68 (ТЗ 1.7): GONE-сессии входят в срез — страница завершённой
// сессии (причина завершения, кнопка «Восстановить» по 1.8) рисуется из
// /state; списки страниц фильтруют состояние сами (GONE не показывают).
func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	sessions, err := s.store.ListSessions(true)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "STORE", err.Error())
		return
	}
	st := s.hub.State(sessions)
	mode := "NORMAL"
	if s.sched != nil {
		mode = s.sched.Mode()
	}
	// v2 15.2: сущности (сессия, узел) несут доступные действия.
	view := StateView{Mode: mode, Panes: st.Panes}
	// п.6: held_since удерживающих запрос (held_request=true) из очереди.
	var heldSince map[string]*time.Time
	if qs, err := s.store.QueueList(); err == nil {
		for i := range qs {
			qe := qs[i]
			if qe.HeldRequest && !qe.HeldSince.IsZero() {
				hs := qe.HeldSince
				if heldSince == nil {
					heldSince = map[string]*time.Time{}
				}
				heldSince[qe.SID] = &hs
			}
		}
	}
	// W13 этап 2: сервер текущего слота + правило выбора по действующим
	// арендам («В работе»). ActiveLeases — счётчик для воре-гейта «0 активных аренд».
	leaseBySID := map[string]model.Lease{}
	if ls, err := s.store.LeaseListActive(); err == nil {
		view.ActiveLeases = len(ls)
		for _, l := range ls {
			leaseBySID[l.SID] = l
		}
	}
	// v0.3.12: позиция в очереди (для «N-я в очереди» в шапке).
	queuePos := map[string]int{}
	if qs, err := s.store.QueueList(); err == nil {
		for i := range qs {
			queuePos[qs[i].SID] = i + 1
		}
	}
	for _, rec := range st.Sessions {
		// v0.3.68 (ТЗ 1.10): время потери связи узла — из состояния узла.
		sv := s.attachNodeDown(sessionView(rec), rec)
		if hs, ok := heldSince[rec.SID]; ok {
			sv.HeldSince = hs
		}
		if l, ok := leaseBySID[rec.SID]; ok {
			sv.Server = l.Server
			sv.Rule = l.Rule
		}
		if p, ok := queuePos[rec.SID]; ok {
			sv.QueuePosition = p
		}
		view.Sessions = append(view.Sessions, sv)
	}
	for _, n := range st.Nodes {
		nv := nodeView(n)
		nv.Unmanaged = s.hub.UnmanagedCount(n.Host)
		if hv, ok := s.hub.NodeHealth(n.Host); ok {
			nv.Health = &hv
		}
		// v0.3.11: «Подключиться снаружи» — настройки узла (connect_user;
		// tmux_bin — override над значением, которое сообщает узел).
		if cu, tb, err := s.store.NodeSetting(n.Host, n.OsUser); err == nil {
			nv.ConnectUser = cu
			if tb != "" {
				nv.TmuxBin = tb
			}
		}
		view.Nodes = append(view.Nodes, nv)
	}
	if s.sched != nil {
		view.Servers = s.sched.ServersView()
	}
	// W9 доп-3c: эндпоинт шлюза для диалога «Новая сессия».
	// W15 этап 1: эффективные лимиты тел.
	view.Gateway = GatewayInfo{
		URL:           s.cfg.Coordinator.GatewayURL,
		ModelAlias:    s.cfg.Profiles.Qwen.ModelAlias,
		MaxBodyMB:     s.cfg.Gateway.MaxBodyMB,
		MaxBufferedMB: s.cfg.Gateway.MaxBufferedMB,
	}
	// 8.3 X1: «вне runpilot» — живые UNMANAGED-панели узлов. v0.3.8: помечаем
	// скрытые правилом «Скрыть» (node+session) → веб ведёт их в «Скрыте».
	unm := make([]UnmanagedView, 0, len(st.Unmanaged))
	for _, u := range st.Unmanaged {
		u.Ignored = s.store.IgnoreMatchSession(u.Host, u.Session)
		unm = append(unm, u)
	}
	view.Unmanaged = unm
	json.NewEncoder(w).Encode(view)
}

// handleMeta — GET /api/v1/meta (v2 раздел 15.1): версия, режим,
// перечисления с подписями (из internal/texts), единицы.
func (s *Server) handleMeta(w http.ResponseWriter, r *http.Request) {
	mode := "NORMAL"
	if s.sched != nil {
		mode = s.sched.Mode()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(texts.Meta(s.version, mode))
}

// handleSessions — список сессий (runpilot ls, Э5).
func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	all := r.URL.Query().Get("all") == "true"
	sessions, err := s.store.ListSessions(all)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "STORE", err.Error())
		return
	}
	// v2 15.2: сессии несут доступные действия; v0.3.68 (ТЗ 1.10) —
	// время потери связи узла (подпись «Узел недоступен с ЧЧ:ММ»).
	views := make([]SessionView, 0, len(sessions))
	for _, rec := range sessions {
		views = append(views, s.attachNodeDown(sessionView(rec), rec))
	}
	json.NewEncoder(w).Encode(views)
}

// handleDispatch — Э2-замер dispatch p95: координатор → узел → reply.
// С Э4 dispatch вызывает планировщик; метод hub.Dispatch общий.
func (s *Server) handleDispatch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SID        string `json:"sid"`
		Mode       string `json:"mode"`
		ExpectHash uint64 `json:"expect_hash"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if body.SID == "" {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", "нужен sid")
		return
	}
	info, ok := s.hub.PaneBySID(body.SID)
	if !ok {
		httpError(w, http.StatusNotFound, "PANE_NOT_FOUND", "нет снимка панели сессии")
		return
	}
	key := model.PaneKeyOf(info.Host, info.Pane.PaneID)
	m := proto.New(proto.KindDispatch)
	m.SID, m.PaneID, m.Mode, m.ExpectHash = body.SID, info.Pane.PaneID, body.Mode, body.ExpectHash

	ctx, cancel := context.WithTimeout(r.Context(),
		time.Duration(s.cfg.Dispatch.NodeReplyTimeoutSec)*time.Second)
	defer cancel()
	t0 := s.clk.Now()
	reply, err := s.hub.Dispatch(ctx, key, m)
	if err != nil {
		httpError(w, http.StatusBadGateway, "DISPATCH", err.Error())
		return
	}
	json.NewEncoder(w).Encode(map[string]any{
		"result": reply.Result, "detail": reply.Detail,
		"rtt_ms": s.clk.Now().Sub(t0).Milliseconds(),
	})
}

// handleWhy — GET /api/v1/sessions/{sid}/why (раздел 5 ТЗ): причина,
// набор кандидатов и невыполненные предикаты.
func (s *Server) handleWhy(w http.ResponseWriter, r *http.Request) {
	if s.sched == nil {
		httpError(w, http.StatusServiceUnavailable, "NO_SCHEDULER", "планировщик не запущен")
		return
	}
	why, err := s.sched.Why(r.PathValue("sid"))
	if err != nil {
		httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сессии")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(why)
}

// handlePause — POST /api/v1/pause {on: bool} (раздел 5 ТЗ).
func (s *Server) handlePause(w http.ResponseWriter, r *http.Request) {
	if s.sched == nil {
		httpError(w, http.StatusServiceUnavailable, "NO_SCHEDULER", "планировщик не запущен")
		return
	}
	var body struct {
		On bool `json:"on"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.sched.Pause(body.On)
	w.WriteHeader(http.StatusNoContent)
}

// handleDispatchLatency — GET /api/v1/internal/dispatch-latency:
// задержки диспетчеризации, мс (приёмка p95 ≤ budget_p95_ms).
func (s *Server) handleDispatchLatency(w http.ResponseWriter, r *http.Request) {
	if s.sched == nil {
		httpError(w, http.StatusServiceUnavailable, "NO_SCHEDULER", "планировщик не запущен")
		return
	}
	samples := s.sched.DispatchLatency()
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	p95 := int64(0)
	if n := len(samples); n > 0 {
		idx := n * p95Percent / percentWhole
		if idx >= n {
			idx = n - 1
		}
		p95 = samples[idx]
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"n": len(samples), "p95_ms": p95, "samples_ms": samples,
	})
}

// --- канал узла (WS, раздел 13 ТЗ) ---

var wsUpgrader = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

func (s *Server) handleNodeWS(w http.ResponseWriter, r *http.Request) {
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	// v0.3.68 (ТЗ 1.4): дедлайн чтения координатора — три периода
	// nodePingInterval; продлевается pong (узел отвечает на ping
	// координатора) и любым сообщением узла. Замёрзший узел (TCP-чёрная
	// дыра) разбивает read-цикл — без дедлайна цикл висел бы вечно и
	// отключённый узел оставался бы в реестре.
	readTimeout := nodeReadTimeoutPeriods * nodePingInterval
	conn.SetReadDeadline(time.Now().Add(readTimeout))
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(readTimeout))
		return nil
	})

	// Первое сообщение — hello; неизвестная мажорная версия → закрытие
	// соединения (раздел 13 ТЗ).
	var hello proto.Msg
	if err := conn.ReadJSON(&hello); err != nil {
		return
	}
	if hello.Type != proto.KindHello || !proto.Acceptable(hello.Proto) {
		_ = conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseProtocolError, "неизвестная версия протокола"),
			time.Now().UTC().Add(time.Second))
		return
	}
	// host_ip обязан совпадать с удалённым адресом соединения (раздел 14 ТЗ).
	remoteIP, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || remoteIP != hello.HostIP {
		s.log.Warn("api: node: host_ip не совпадает", "host", hello.Host,
			"hello", hello.HostIP, "remote", remoteIP)
		_ = conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseProtocolError, "host_ip не совпадает с удалённым адресом"),
			time.Now().UTC().Add(time.Second))
		return
	}

	host := hello.Host
	if host == "" {
		host = remoteIP
	}
	// Идентичность узла = host:os_user (ТЗ «запуск сессий на узле выбранного
	// пользователя»): два узла с одним host и разными os_user сосуществуют.
	nodeID := host
	if hello.OsUser != "" {
		nodeID = host + ":" + hello.OsUser
	}
	// N7: конфликт имени хоста — hello утверждает узел (host, os_user), а
	// токен привязан к другому. Соединение закрывается, имя хоста не меняется.
	// Legacy-токен (os_user='') совпадает по host только (совместимость).
	if id := tokenIdentity(r.Context()); id.host != "" {
		identityMatch := id.host == host && (id.osUser == "" || id.osUser == hello.OsUser)
		if !identityMatch && s.hub.HasHost(host) {
			// Rедкий WARN (≤1/5 мин на пару host/token_host) + счётчик
			// подавленных — без спама раз в секунду в координатор-лог.
			s.logHostConflict(host, id.host, id.osUser, r.RemoteAddr)
			_ = conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "HOST_CONFLICT: имя хоста занято узлом с другим токеном"),
				time.Now().UTC().Add(time.Second))
			return
		}
	}
	lc := &lockedNodeConn{Conn: conn}
	// v0.3.68 (ТЗ 1.4): поколение соединения — завершающие действия
	// выполняет только текущее (регистрация нового закрывает предыдущее).
	gen := s.hub.Register(&NodeInfo{
		Host: host, OsUser: hello.OsUser, HostIP: hello.HostIP,
		RUNPILOTVersion: hello.RUNPILOTVersion, TmuxVersion: hello.TmuxVersion,
		TmuxBin: hello.TmuxBin,
		OS:      hello.OS, Sockets: hello.Sockets, TestDirs: hello.TestDirs, Conn: lc,
		// v0.3.68 (ТЗ 3.2): gpu_server узла — выбор исполнителя vllm-команд.
		GpuServer: hello.GpuServer,
	})
	// Миграция старых сессий (os_user пуст) на идентичность узла host:os_user.
	if err := s.store.MigrateSessionOsUser(host, hello.OsUser); err != nil {
		s.log.Warn("api: node: миграция os_user сессий", "host", host, "err", err)
	}
	defer func() {
		// v0.3.68 (ТЗ 1.4): завершающие действия — только у текущего
		// соединения; старое, закрывшись позже, не снимает с учёта уже
		// переподключившийся узел. Захваченный мьютекс завершения
		// удерживаем до конца действий: регистрация нового соединения
		// этого узла ждёт их окончания.
		fin := s.hub.FinishConnection(nodeID, gen)
		if fin == nil {
			return
		}
		defer fin.Unlock()
		// Узел отключился — снять все его снимки панелей: старая привязка
		// SID→PaneKey не должна пережить отключение (рестарт tmux повторно
		// выдаст %0, и чужая новая сессия могла привязаться к старой панели).
		// Состояние сессий обрабатывает NodeLost (HOLD(NODE_LOST) → GONE).
		s.hub.DropPanesOfHost(nodeID, map[string]bool{})
		if s.sched != nil {
			s.sched.NodeLost(nodeID)
		}
		// Строки external_process узла → GONE (убираются из live-списка).
		_ = s.store.ExternalDeleteByNode(nodeID, s.clk.Now())
		// v0.3.0 B6: auto-SLEEPING — узел с прокси отключился → сервер спит.
		// Снимаем proxy_load и переводим сервер в SLEEPING (монитор подтвердит
		// через /health, что машина недоступна; живой health сам разбудит).
		for _, srv := range s.hub.DropProxyLoadOfNode(nodeID) {
			if s.mon != nil {
				s.mon.Sleep(srv, true)
			}
			s.log.Info("api: node: auto-SLEEPING (узел прокси отключился)", "node", nodeID, "server", srv)
		}
	}()
	s.log.Info("api: node: подключился", "node", nodeID, "runpilot", hello.RUNPILOTVersion)
	if s.sched != nil {
		s.sched.NodeSeen(nodeID)
	}
	// W12 (ТЗ 14: «Автообновления aqm нет»): несовпадение версий узла и
	// координатора — ТОЛЬКО WARN. Никакого авто-self-update: обновление узла —
	// только по команде оператора (API/веб/CLI/процедура выката). Видимость —
	// бейдж в вебе (VersionMismatch) и WARN в doctor узла.
	if s.version != "" && hello.RUNPILOTVersion != s.version {
		s.log.Warn("api: node: mismatch версий (автообновления нет — обновите узел вручную)",
			"host", host, "node", hello.RUNPILOTVersion, "coordinator", s.version)
	}
	// W9 доп-3c: hello-ответ — конфиг узла: эндпоинт qwen code (model_alias +
	// gateway_url). Узел приводит ~/.qwen/settings.json в порядок (idempotent),
	// чтобы окружение сессии OPENAI_BASE_URL шлюза не перебивалось.
	cfgMsg := proto.New(proto.KindConfig)
	cfgMsg.ModelAlias = s.cfg.Profiles.Qwen.ModelAlias
	cfgMsg.GatewayURL = s.cfg.Coordinator.GatewayURL
	// item 3: размер контекста (min по серверам) → contextWindowSize.
	cfgMsg.ContextWindow = s.MinContextWindow()
	// W15 этап 3: модальности пула (пересечение) → modalities кодера.
	cfgMsg.InputModalities = s.IntersectionModalities()
	if err := lc.WriteJSON(cfgMsg); err != nil {
		s.log.Warn("api: node: config (hello-ответ): "+err.Error(), "host", host)
		return
	}
	// EXEC-корни (KindExecRoots): при подключении/переподключении узла —
	// актуальный набор (правило «кодер вне очереди»).
	s.ExecRootsResend(nodeID)
	// П.6(c): после переподключения (hello + первый полный список panes)
	// переотправить строки статуса всех панелей узла + сводку. Только на
	// ПЕРВОМ panes соединения: узел шлёт полный список и по hello, и далее
	// по циклу скана — повторная ResendHost на каждый список нарушила бы
	// «не отправлять неизменившийся текст».
	firstPanes := true

	for {
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		// Любое сообщение продлевает дедлайн чтения (v0.3.68, ТЗ 1.4).
		conn.SetReadDeadline(time.Now().Add(readTimeout))
		// Двоичные кадры (вывод PTY) не используются — терминал убран (v0.3.0).
		if msgType == websocket.BinaryMessage {
			continue
		}
		var m proto.Msg
		if err := json.Unmarshal(data, &m); err != nil {
			return
		}
		switch m.Type {
		case proto.KindPanes:
			s.applyPanes(nodeID, m.Panes, m.SocketScans)
			if firstPanes {
				firstPanes = false
				if s.pusher != nil {
					s.pusher.ResendHost(nodeID)
				}
				// ТЗ 1.3 (v0.3.68): возврат узла запускает ПЕРВЫЙ успешный
				// полный список панелей соединения (не само подключение).
				s.NodeReturn(nodeID)
				// ТЗ v0.3.71 2.5: после подключения узла-исполнителя (и
				// после перезагрузки машины — узел переподключается)
				// заданное ограничение мощности применяется снова.
				// Асинхронно: dispatch ждёт ответ через цикл чтения.
				go s.ReapplyGpuPower(hello.GpuServer)
			}
		case proto.KindPane:
			if m.Pane != nil {
				s.hub.SetPane(nodeID, *m.Pane)
				if s.sched != nil {
					s.sched.PaneUpdate(model.PaneKeyOf(nodeID, m.Pane.PaneID), m.Pane.SID,
						model.PaneState(m.Pane.State), m.Pane.Hash, s.clk.Now(),
						m.Pane.AgentExit, m.Pane.CaptureFailed)
				}
				s.onPaneCapture(nodeID, *m.Pane)
			}
		case proto.KindPaneGone:
			s.onPaneGone(nodeID, m.PaneID, m.SID)
		case proto.KindUnmanaged:
			s.hub.SetUnmanaged(nodeID, m.Unmanaged)
		case proto.KindReply:
			s.hub.DeliverReply(m)
		case proto.KindGPU:
			// Э6: телеметрия GPU узла (server → карты).
			s.hub.SetGPU(m.Server, nodeID, m.Cards)
		case proto.KindProxyLoad:
			// v0.3.0 этап 3 / v0.3.1: узел читает у прокси /metrics (in_flight,
			// external) и access.log (tenants).
			s.hub.SetProxyLoad(nodeID, m.Server, m.InFlight, m.External, m.Tenants)
		case proto.KindModelFact:
			// v0.3.68 (ТЗ 2.3): состояние модели сервера по факту — источник
			// истины для MODEL_OFF ↔ UP.
			s.onModelFact(m.Server, nodeID, model.ModelFact(m.VllmModelState), m.VllmModelDetail)
		case proto.KindExecutorRights:
			// v0.3.71 (ТЗ 2.2/2.3): права узла-исполнителя.
			s.onRights(nodeID, m)
		case proto.KindExternal:
			// 8.2: внешние кодеры вне tmux/runpilot.
			s.applyExternals(nodeID, m.Externals)
		case proto.KindAgentExit, proto.KindNodeHealth, proto.KindUpdateStatus,
			proto.KindExecRootDead:
			s.onNodeInbound(nodeID, m)
		default:
			s.log.Warn("api: node: неизвестное сообщение", "type", m.Type, "node", nodeID)
		}
	}
}

// onNodeInbound — проактивные сообщения узла proto 2: agent_exit (агент в
// панели завершился → планировщику тик по sid), node_health (диск/qwen),
// update_status (результат self-update), exec_root_dead (корень exec мёртв
// без finish → снять аренду + GONE).
func (s *Server) onNodeInbound(nodeID string, m proto.Msg) {
	switch m.Type {
	case proto.KindAgentExit:
		// 7.3 C1: кодер в панели завершился/убит → аренда AGENT_EXITED,
		// ход LOST, сессия HOLD(AGENT_EXITED).
		s.log.Info("api: node: агент завершился", "node", nodeID, "sid", m.SID, "code", m.ExitCode)
		if s.sched != nil && m.SID != "" {
			s.sched.AgentExit(m.SID, m.ExitCode)
		}
	case proto.KindNodeHealth:
		s.applyNodeHealth(nodeID, m)
	case proto.KindUpdateStatus:
		s.log.Info("api: node: self-update", "node", nodeID, "result", m.Result,
			"version", m.Version)
	case proto.KindExecRootDead:
		s.onExecRootDead(m.SID, m.PID)
	}
}

// onExecRootDead — узел хоста сообщил: EXEC-корень мёртв (PID исчез или время
// старта не совпало) без штатного finish (kill -9/падение). Сессия GONE,
// аренда освобождена (T17: слот свободен ≤ 3 с). Идемпотентно: штатный finish —
// тот же путь; повторный отчёт по уже GONE-сессии игнорируется.
func (s *Server) onExecRootDead(sid string, pid int) {
	if sid == "" {
		return
	}
	sess, err := s.store.GetSession(sid)
	if errors.Is(err, store.ErrNotFound) || sess.State == model.SessionGone {
		return // уже завершена (штатный finish / повторный отчёт)
	}
	now := s.clk.Now()
	s.log.Warn("api: execroot: корень мёртв без finish → GONE",
		"sid", sid, "pid", pid, "state", sess.State)
	// Аренда снимает шлюз ПОСЛЕ inflight(sid)=0 (отменяет идущие запросы).
	s.releaseOnGone(sid, model.ReleaseCrash)
	_ = s.store.QueueDelete(sid)
	_ = s.store.JobDelete(sid)
	_ = s.store.EventRecord(model.Event{TS: now, Kind: model.KindJobState, SID: sid,
		Payload: mustJSON(map[string]any{
			"outcome": "LOST", "reason": "exec_root_dead", "pid": pid,
		})})
	_ = s.store.SetSessionState(sid, model.SessionGone, "", now)
	_ = s.store.SetSessionGoneReason(sid, string(model.GoneCrash)) // ТЗ 1.7
	// Корень больше не живой (GONE): снять из пуша (узел хоста сбросит map).
	s.ExecRootsPush()
}

// applyNodeHealth — node_health узла (N9/N10, 14.4): проблемы (нет tmux/qwen,
// мало места на диске) и расхождение часов — в hub (страница узла) + [WARN].
func (s *Server) applyNodeHealth(nodeID string, m proto.Msg) {
	var problems []string
	if m.TmuxVersion == "" {
		problems = append(problems, "no_tmux")
	}
	if m.QwenPath == "" {
		problems = append(problems, "no_qwen")
	}
	if m.DiskFreeMB > 0 && m.DiskFreeMB < s.cfg.Monitor.DiskFreeMinMB {
		problems = append(problems, "disk_low")
	}
	var skewMS int64
	if m.NodeTimeMS > 0 {
		skewMS = m.NodeTimeMS - s.clk.Now().UnixMilli()
	}
	s.hub.SetNodeHealth(nodeID, NodeHealthView{
		Problems:    problems,
		TimeSkewMS:  skewMS,
		DiskFreeMB:  m.DiskFreeMB,
		QwenVersion: m.QwenVersion,
	})
	if len(problems) > 0 {
		s.log.Warn("api: node: здоровье: проблемы", "node", nodeID, "problems", problems)
	}
}

// applyPanes — полный список панелей узла: снимки в hub + diff на
// исчезнувшие (PaneGone, Э4) + хук планировщика по каждому снимку.
// scans — статус сканирования каждого сокета (v0.3.68, ТЗ 1.6); nil —
// узел старой версии (статусов сокета нет).
func (s *Server) applyPanes(nodeID string, panes []proto.Pane, scans map[string]string) {
	newIDs := map[string]bool{}
	for _, p := range panes {
		newIDs[p.PaneID] = true
	}
	// v0.3.68 (ТЗ 1.6): сокеты известных панелей узла ДО дропа — для
	// расхождения: GONE только по сокетам с «успехом» или «сервера нет».
	socketsOf := map[string]string{}
	for _, p := range s.hub.PanesOfHost(nodeID) {
		if p.Pane.SID != "" {
			socketsOf[p.Pane.SID] = p.Pane.Socket
		}
	}
	goneSIDs := s.hub.DropPanesOfHost(nodeID, newIDs)
	// v0.3.68 (ТЗ 1.6): PaneGone для панели сокета в состоянии «ошибка» не
	// отправляется — панель сохранена, её живость неизвестна.
	if scans != nil {
		var kept []string
		for _, sid := range goneSIDs {
			if sock, ok := socketsOf[sid]; ok && scans[sock] == proto.SocketScanError {
				continue
			}
			kept = append(kept, sid)
		}
		goneSIDs = kept
	}
	// C10: снят @runpilot_sid → панель есть, опции нет → сессия GONE, панель UNMANAGED.
	unlabeled := s.hub.MarkUnmanaged(nodeID, panes)
	s.hub.SetPanes(nodeID, panes)
	// C6: узел сообщает версию кодера в снимке (version_cmd при запуске).
	for _, p := range panes {
		s.syncAgentVersion(p)
	}
	if s.sched != nil {
		for _, sid := range goneSIDs {
			s.sched.PaneGone(model.PaneKey{}, sid)
		}
		for _, sid := range unlabeled {
			s.sched.PaneGone(model.PaneKey{}, sid)
		}
		for _, p := range panes {
			// Полный список не несёт причину снимка по панелям — false
			// (причина приходит дельтами KindPane каждый scan-цикл).
			s.sched.PaneUpdate(model.PaneKeyOf(nodeID, p.PaneID), p.SID,
				model.PaneState(p.State), p.Hash, s.clk.Now(), p.AgentExit, false)
		}
	}
	// v0.3.68 (ТЗ 1.7): причина завершения в записи сессии — после перехода
	// PaneGone (метод store пишет только GONE-запись; первая причина
	// сохраняется — асинхронная дельта не перетирает причину «закрыл
	// владелец»). C10 (метка снята) — своя причина.
	for _, sid := range goneSIDs {
		_ = s.store.SetSessionGoneReason(sid, string(model.GonePaneGone))
	}
	for _, sid := range unlabeled {
		_ = s.store.SetSessionGoneReason(sid, string(model.GoneUnmanaged))
	}
	s.reconcilePanesWithStore(nodeID, panes, scans, socketsOf)
	s.releaseOrphanPanes(nodeID, panes)
}

// reconcilePanesWithStore — полная сверка с БД: сессия (PANE, не GONE)
// узла, чья панель отсутствует в полном списке узла → GONE. Закрывает
// сценарий «потерянная сессия»: координатор перезапустился, полный список
// пришёл уже без панели (hub её не знал — diff по памяти не сработал).
// scans — статусы сканирования сокетов (v0.3.68, ТЗ 1.6): GONE только по
// сокетам с «успехом» или «сервера tmux нет»; nil (узел старой версии) —
// сверка сессию не завершает. socketsOf — сокеты панелей, известных hub
// до дропа (по ним определяется сокет отсутствующей сессии).
func (s *Server) reconcilePanesWithStore(nodeID string, panes []proto.Pane, scans map[string]string, socketsOf map[string]string) {
	if scans == nil {
		return // узел старой версии: статусов сокетов нет — отсутствию не доверяем
	}
	inList := map[string]bool{}
	for _, p := range panes {
		if p.SID != "" {
			inList[p.SID] = true
		}
	}
	recs, err := s.store.ListSessions(true)
	if err != nil {
		return
	}
	gone := 0
	for _, r := range recs {
		// Сравнение по идентичности узла (host:os_user): сессия узла, чья
		// панель отсутствует в полном списке → GONE.
		if r.NodeID() != nodeID || r.Kind != model.KindPane ||
			r.State == model.SessionGone || inList[r.SID] {
			continue
		}
		// v0.3.68 (ТЗ 1.6): GONE только по сокетам с «успехом» или «сервера
		// tmux нет». Сокет сессии известен hub — проверяем его статус; сокет
		// неизвестен (hub не знал панель) — при любом сокете в «ошибке»
		// отсутствию не доверяем.
		if sock, ok := socketsOf[r.SID]; ok {
			if st := scans[sock]; st != proto.SocketScanOK && st != proto.SocketScanNoServer {
				continue
			}
		} else if scansHaveError(scans) {
			continue
		}
		if s.sched != nil {
			s.sched.PaneGone(model.PaneKey{}, r.SID)
		}
		_ = s.store.SetSessionGoneReason(r.SID, string(model.GonePaneGone)) // ТЗ 1.7
		gone++
	}
	if gone > 0 {
		s.log.Warn("api: node: сверка с БД: панели не найдены → GONE",
			"node", nodeID, "count", gone)
	}
}

// scansHaveError — есть ли сокет в состоянии «ошибка» (v0.3.68, ТЗ 1.6).
func scansHaveError(scans map[string]string) bool {
	for _, st := range scans {
		if st == proto.SocketScanError {
			return true
		}
	}
	return false
}

// releaseOrphanPanes — v0.3.65: сессия GONE (или удалена retention), а панель
// узла ещё помечена @runpilot_sid. Так возникает, когда сессия завершена
// (владельцем или успешным сканированием сокета без панели), но tmux-панель
// выжила (инцидент владельца 2026-12-18: vzu5-big). Метка остаётся вечно — панель невидима и
// в управляемых (сессия GONE), и в «Вне runpilot» (метка есть), и блокирует
// спавн одноимённой сессии (TMUX_SESSION_EXISTS без контекста).
// v0.3.68 (ТЗ 1.7): метка снимается, только если сессию закрыл владелец
// (gone_reason=OWNER) или её запись удалена (retention); GONE по другой
// причине с живой панелью — метка остаётся, сессия возвращается операцией
// «Восстановить» (ТЗ 1.8). Снимаем метку (release_pane, 5.4): панель с
// живым кодером переходит в «Вне runpilot» (принимается), панель без кодера
// просто перестаёт быть сиротой (узел пошлёт pane_gone — снимок снят).
// Диспетчим асинхронно: метка снята — в следующем полном списке панели уже
// нет, повтор не нужен; сбой — повтор в следующем цикле (идемпотентно).
func (s *Server) releaseOrphanPanes(nodeID string, panes []proto.Pane) {
	var orphans []proto.Pane
	for _, p := range panes {
		if p.SID == "" {
			continue
		}
		rec, err := s.store.GetSession(p.SID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			continue // сбой БД — не решаем, что метка сиротская
		}
		if err == nil && rec.State != model.SessionGone {
			continue // сессия жива — метка на месте
		}
		// v0.3.68 (ТЗ 1.7): GONE по другой причине — метка остаётся, сессия
		// возвращается операцией «Восстановить» (ТЗ 1.8). ErrNotFound выше
		// (запись удалена retention) — метка снимается.
		if err == nil && rec.GoneReason != string(model.GoneOwner) {
			continue
		}
		orphans = append(orphans, p)
	}
	if len(orphans) == 0 {
		return
	}
	go func() {
		for _, p := range orphans {
			m := proto.New(proto.KindReleasePane)
			m.PaneID = p.PaneID
			ctx, cancel := context.WithTimeout(context.Background(), nodeCmdTimeout)
			_, err := s.hub.DispatchToNode(ctx, nodeID, m)
			cancel()
			if err != nil {
				s.log.Warn("api: release_pane: сиротская метка не снята",
					"node", nodeID, "pane", p.PaneID, "err", err.Error())
				continue
			}
			s.log.Info("api: release_pane: сиротская метка снята (сессия GONE)",
				"node", nodeID, "pane", p.PaneID, "sid", p.SID)
		}
	}()
}

// onPaneCapture — снимок панели от узла (ТЗ v0.3.71 4.1): «снимок не
// получен» (CaptureFailed) и «экран не распознан» (Capture=false,
// State=UNKNOWN) различаются по признаку на КАЖДОМ снимке. Событие
// KindNotify action=capture_failed (v0.3.6) — форум превращает его в
// уведомление CAPTURE_FAILED — записывается ОДНО на серию: на N-м
// подряд сбое (paneCaptureFailMax); успешный снимок серию сбрасывает.
func (s *Server) onPaneCapture(nodeID string, p proto.Pane) {
	s.captureFailsMu.Lock()
	defer s.captureFailsMu.Unlock()
	if s.captureFails == nil {
		s.captureFails = map[string]int{}
	}
	key := nodeID + "/" + p.PaneID
	if !p.CaptureFailed {
		delete(s.captureFails, key) // успешный снимок — серия закончена
		return
	}
	s.captureFails[key]++
	if s.captureFails[key] != paneCaptureFailMax {
		return // уведомление одно на серию (на N-м подряд сбое)
	}
	_ = s.store.EventRecord(model.Event{
		TS:   s.clk.Now(),
		Kind: model.KindNotify,
		SID:  p.SID,
		Payload: mustJSON(map[string]any{
			"action": "capture_failed",
			"node":   nodeID,
			"pane":   p.PaneID,
			"sid":    p.SID,
			"detail": p.CaptureErr,
		}),
	})
}

// onRights — executor_rights узла-исполнителя (v0.3.71, ТЗ 2.2/2.3):
// результат в hub; при СМЕНЕ результата — одна строка WARN и одно событие
// KindNotify action=executor_rights (форум превращает его в уведомление
// EXECUTOR_RIGHTS: имя узла, недостающие права, готовая строка sudoers).
// Повтор — только после изменения результата; восстановление (missing
// пусто) — событие разрешения: форум правит то же сообщение.
func (s *Server) onRights(nodeID string, m proto.Msg) {
	prev := s.hub.SetExecutorRights(nodeID, m.RightsMissing, m.RightsDetail, m.RightsSudoers, m.RightsReasons)
	if prev != nil && equalRights(prev.Missing, m.RightsMissing) && prev.Detail == m.RightsDetail {
		return // результат не изменился — повтора нет (ТЗ 2.3)
	}
	labels := node.RightsLabelsList(m.RightsMissing)
	if len(labels) > 0 {
		s.log.Warn("api: права исполнителя: не хватает прав",
			"node", nodeID, "missing", strings.Join(labels, ", "), "detail", m.RightsDetail)
	}
	_ = s.store.EventRecord(model.Event{
		TS:   s.clk.Now(),
		Kind: model.KindNotify,
		Payload: mustJSON(map[string]any{
			"action":  "executor_rights",
			"node":    nodeID,
			"missing": labels,
			"sudoers": m.RightsSudoers,
		}),
	})
}

// NodeReturn — первый полный список панелей узла (v0.3.68, ТЗ 1.3):
// сессии HOLD(NODE_LOST) этого узла возвращаются по таблице 1.3. Вызывается
// из WS-петли соединения (первый KindPanes) и встроенным узлом после
// стартового списка.
func (s *Server) NodeReturn(nodeID string) {
	if s.sched != nil {
		s.sched.NodeReturn(nodeID)
	}
}

// ApplyNodeMsg — сообщение «узел → координатор» тем же путём, что и
// WS-транспорт (v2 раздел 2.5: встроенный узел). Узел уже зарегистрирован;
// nodeID — идентичность узла (host:os_user).
func (s *Server) ApplyNodeMsg(nodeID string, m proto.Msg) {
	switch m.Type {
	case proto.KindPanes:
		s.applyPanes(nodeID, m.Panes, m.SocketScans)
	case proto.KindPane:
		if m.Pane != nil {
			s.hub.SetPane(nodeID, *m.Pane)
			if s.sched != nil {
				s.sched.PaneUpdate(model.PaneKeyOf(nodeID, m.Pane.PaneID), m.Pane.SID,
					model.PaneState(m.Pane.State), m.Pane.Hash, s.clk.Now(),
					m.Pane.AgentExit, m.Pane.CaptureFailed)
			}
			s.onPaneCapture(nodeID, *m.Pane)
		}
	case proto.KindPaneGone:
		s.onPaneGone(nodeID, m.PaneID, m.SID)
	case proto.KindUnmanaged:
		s.hub.SetUnmanaged(nodeID, m.Unmanaged)
	case proto.KindReply:
		s.hub.DeliverReply(m)
	case proto.KindGPU:
		s.hub.SetGPU(m.Server, nodeID, m.Cards)
	case proto.KindProxyLoad:
		s.hub.SetProxyLoad(nodeID, m.Server, m.InFlight, m.External, m.Tenants)
	case proto.KindModelFact:
		s.onModelFact(m.Server, nodeID, model.ModelFact(m.VllmModelState), m.VllmModelDetail)
	case proto.KindExecutorRights:
		s.onRights(nodeID, m)
	case proto.KindExternal:
		s.applyExternals(nodeID, m.Externals)
	case proto.KindAgentExit, proto.KindNodeHealth, proto.KindUpdateStatus,
		proto.KindExecRootDead:
		s.onNodeInbound(nodeID, m)
	default:
		s.log.Warn("api: node: неизвестное сообщение", "type", m.Type, "node", nodeID)
	}
}

// onPaneGone — панель исчезла (delta узла): снять снимок, сессию — в GONE.
// nodeID — идентичность узла (из аутентифицированного соединения).
func (s *Server) onPaneGone(nodeID, paneID, sid string) {
	key := model.PaneKeyOf(nodeID, paneID)
	if id := s.hub.DropPane(key); id != "" {
		sid = id
	}
	if s.sched != nil && sid != "" {
		s.sched.PaneGone(key, sid)
	}
	if sid != "" {
		_ = s.store.SetSessionGoneReason(sid, string(model.GonePaneGone)) // ТЗ 1.7
	}
}

// NodeSeen — узел зарегистрирован (встроенный узел, v2 2.5): уведомить
// планировщик (раздел 13 ТЗ).
func (s *Server) NodeSeen(host string) {
	if s.sched != nil {
		s.sched.NodeSeen(host)
	}
}

// NodeLost — узел отключился: уведомить планировщик (раздел 13 ТЗ).
func (s *Server) NodeLost(host string) {
	if s.sched != nil {
		s.sched.NodeLost(host)
	}
}

// httpError — тело ошибки: код + текущее состояние/подробности
// (раздел 13 ТЗ: 409 недопустимый переход — тело содержит код).
func httpError(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"code": code, "detail": detail})
}
