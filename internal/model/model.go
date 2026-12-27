// Package model — сущности (раздел 4 ТЗ) и конечные автоматы как чистые функции.
//
// Поля токенов отсутствуют (строгое правило 3). Все времена — UTC.
package model

import "time"

// SessionState — состояния автомата сессии (раздел 4).
type SessionState string

const (
	SessionIdle        SessionState = "IDLE"
	SessionQueued      SessionState = "QUEUED"
	SessionDispatching SessionState = "DISPATCHING"
	SessionRunning     SessionState = "RUNNING"
	SessionDetached    SessionState = "DETACHED"
	SessionHold        SessionState = "HOLD"
	SessionGone        SessionState = "GONE"
)

// AllSessionStates — все состояния автомата (кроме начального «∅»).
var AllSessionStates = []SessionState{
	SessionIdle, SessionQueued, SessionDispatching,
	SessionRunning, SessionDetached, SessionHold, SessionGone,
}

// RelayState — состояния автомата связи (ТЗ Relay §5).
type RelayState string

const (
	RelayOff          RelayState = "OFF"
	RelayArmed        RelayState = "ARMED"
	RelayCollecting   RelayState = "COLLECTING"
	RelaySending      RelayState = "SENDING"
	RelayWaitingAnswer RelayState = "WAITING_ANSWER"
	RelayDelivering   RelayState = "DELIVERING"
	RelayNeedsLogin   RelayState = "NEEDS_LOGIN"
	RelayHold         RelayState = "HOLD"
	RelayDone         RelayState = "DONE"
)

// AllRelayStates — все состояния автомата связи.
var AllRelayStates = []RelayState{
	RelayOff, RelayArmed, RelayCollecting, RelaySending,
	RelayWaitingAnswer, RelayDelivering, RelayNeedsLogin, RelayHold, RelayDone,
}

// SessionKind — вид сессии (v2 разделы 2.4/2.5): PANE — кодер в tmux-панели
// (проверки панели действуют), JOB — задание cron (runpilot exec, без панели).
// API — псевдо-сессия безсессионного API-клиента (sid=api:<name>, без панели).
const (
	KindPane = "PANE"
	KindJob  = "JOB"
	KindAPI  = "API"
)

// ServerState — состояния сервера (раздел 4).
type ServerState string

const (
	ServerUp       ServerState = "UP"
	ServerDown     ServerState = "DOWN"
	// ServerOverloaded — «Перегружен» (владелец 2026-12-17): /health
	// успешен, но медленнее monitor.health_slow_sec — эндпоинт отстаёт,
	// узел работает. Жёлтая точка; новые ходы выдаются (Assignable),
	// идущие не отцепляются; DOWN-алерт не шлётся; в UP возвращается
	// после upAfter быстрых проб подряд.
	ServerOverloaded ServerState = "OVERLOADED"
	// v2 (S11): key_env не задана в окружении службы — сервер не годится.
	ServerKeyMissing ServerState = "KEY_MISSING"
	// v2 (S7/S8): модель недоступна (заданная не найдена / несколько при auto).
	ServerModelProblem ServerState = "MODEL_PROBLEM"
	// v2 (S4/S5): карантин по серии отказов (faults.quarantine_count за
	// faults.window_sec) на faults.quarantine_sec. Сервер не выдаёт аренды.
	ServerQuarantined ServerState = "QUARANTINED"
	// v0.3.0 (этап 3): машина прокси авто-выключена (autostop: shutdown -h now)
	// и ждёт внешнего включения питания. Отличается от DOWN тем, что отказ
	// ОЖИДАЕМЫЙ (не сбой) и обратим: сервер не алертит, не попадает в карантин,
	// на карточке показывается как «спит». Ставится оператором (команда sleep)
	// или инференсом; живой /health-проб автоматически возвращает в UP.
	// Не выдаёт аренды, пока не проснётся.
	ServerSleeping ServerState = "SLEEPING"
	// v0.3.60 (владелец 2026-12-17): кнопка «Остановить» в блоке «Модель
	// сервера» — модель остановлена, машина работает. Синяя точка; в выдачу
	// не берётся (модель не отвечает — 502 гейта ожидаема). Прилипающее:
	// health-пробы состояние не меняют (как SLEEPING). Снимается только
	// успешными start/switch (Monitor.Pause из serverVllmControl).
	//
	// v0.3.68 (ТЗ 2.1/2.2): «Пауза» — модель загружена, владелец поставил
	// паузу. Аренд нет, идущие ходы доделываются. Прилипающее состояние
	// меняет только монитор, поэтому пауза переживает рестарт
	// координатора, обрыв узла и временную недоступность сервера (цикл
	// DOWN→UP её не снимает). Заменён прежний DRAINING; прежний PAUSED
	// («модель остановлена») переехал в MODEL_OFF.
	ServerPaused ServerState = "PAUSED"
	// v0.3.68 (ТЗ 2.1): «Модель не загружена» — модель выгружена или
	// загружается. Аренд нет (модель не отвечает — 502 гейта ожидаем).
	// Прилипающее: ставится фактом с узла (ModelFact, ТЗ 2.3), health-пробы
	// состояние не меняют. Возврат в UP — только загрузка модели
	// (Monitor.ModelLoaded(false)); выгрузка модели на паузе снимает паузу.
	ServerModelOff ServerState = "MODEL_OFF"
)

// Assignable — сервер участвует в выдаче аренды: UP или OVERLOADED
// (отстаёт, но работает — новые ходы выдаются, идущие доделываются).
// PAUSED/MODEL_OFF — намерение владельца (новых аренд нет); остальные
// состояния в выдачу не годятся.
func (s ServerState) Assignable() bool {
	return s == ServerUp || s == ServerOverloaded
}

// ModelFact — состояние модели сервера по факту (v0.3.68, ТЗ 2.3): узел
// с gpu_server определяет его по контейнеру активного профиля и ответу
// апстрима гейта. Источник истины — факт, а не последняя команда: загрузка
// и выгрузка командой vllm в терминале видны так же, как из веба.
type ModelFact string

const (
	// ModelLoaded — контейнер активного профиля работает, апстрим отвечает.
	ModelLoaded ModelFact = "LOADED"
	// ModelLoading — контейнер запущен, апстрим ещё не отвечает.
	ModelLoading ModelFact = "LOADING"
	// ModelUnloaded — контейнера активного профиля нет (модель выгружена).
	ModelUnloaded ModelFact = "UNLOADED"
	// ModelUnknown — не определить (нет доступа к docker). Состояние
	// сервера не меняет.
	ModelUnknown ModelFact = "UNKNOWN"
)

// FaultClass — класс отказа сервера (раздел 7.1 С4/С5/С6): классифицируется
// по телу ответа (шаблон) и коду HTTP.
type FaultClass string

const (
	FaultNone          FaultClass = ""
	FaultOOM           FaultClass = "OOM"
	FaultEngineDead    FaultClass = "ENGINE_DEAD"
	FaultContextLength FaultClass = "CONTEXT_LENGTH"
)

// SlotState — состояния слота (раздел 4).
type SlotState string

const (
	SlotFree     SlotState = "FREE"
	SlotLeased   SlotState = "LEASED"
	SlotCooldown SlotState = "COOLDOWN"
	SlotExternal SlotState = "EXTERNAL"
)

// LeaseState — состояния аренды (раздел 4).
type LeaseState string

const (
	LeasePending    LeaseState = "PENDING"
	LeaseActive     LeaseState = "ACTIVE"
	LeaseReleased   LeaseState = "RELEASED"
	LeaseRecovering LeaseState = "RECOVERING"
)

// LeaseOrigin — происхождение аренды.
type LeaseOrigin string

const (
	LeaseOriginDispatch LeaseOrigin = "DISPATCH"
	LeaseOriginImplicit LeaseOrigin = "IMPLICIT"
	LeaseOriginMigrated LeaseOrigin = "MIGRATED"
)

// TurnOutcome — исход хода (раздел 4).
type TurnOutcome string

const (
	TurnOK        TurnOutcome = "OK"
	TurnError     TurnOutcome = "ERROR"
	TurnCancelled TurnOutcome = "CANCELLED"
	TurnLost      TurnOutcome = "LOST"
)

// TurnResult — исходы по последнему генерирующему запросу (раздел 8).
type TurnResult string

const (
	ResultOK             TurnResult = "OK"
	ResultErrorTransient TurnResult = "ERROR_TRANSIENT"
	ResultErrorClient    TurnResult = "ERROR_CLIENT"
)

// Mode — режим координатора (v2 раздел 3.1). NORMAL/PAUSED — базовое ТЗ
// (6.1); EMERGENCY (6.2) и SAFE_MODE (6.4) — W7. Приоритет: принудительный
// (стенд/тест) > EMERGENCY > SAFE_MODE > PAUSED > NORMAL.
type Mode string

const (
	ModeNormal    Mode = "NORMAL"
	ModePaused    Mode = "PAUSED"
	ModeEmergency Mode = "EMERGENCY"
	ModeSafeMode  Mode = "SAFE_MODE"
)

// QueueClass — класс записи очереди (раздел 5).
type QueueClass int

// String возвращает имя класса, как в TUI/API.
func (c QueueClass) String() string {
	switch c {
	case ClassRealtime:
		return "realtime"
	case ClassHigh:
		return "high"
	case ClassNormal:
		return "normal"
	case ClassLow:
		return "low"
	case ClassBatch:
		return "batch"
	}
	return "unknown"
}

// QueueClassParse разбирает имя класса. "resume" — alias уровня "realtime"
// (до переименования v0.3.63 верхний уровень назывался resume; старые
// accept-списки, REST-клиенты и записи БД продолжают использовать это имя).
func QueueClassParse(s string) (QueueClass, bool) {
	switch s {
	case "realtime", "resume":
		return ClassRealtime, true
	case "high":
		return ClassHigh, true
	case "normal":
		return ClassNormal, true
	case "low":
		return ClassLow, true
	case "batch":
		return ClassBatch, true
	}
	return 0, false
}

// PriorityToClass — ЕДИНСТВЕННОЕ отображение приоритета 1–9 на внутренний
// класс очереди (раздел 5): 7–9 → high, 4–6 → normal, 1–3 → low.
func PriorityToClass(p int) QueueClass {
	switch {
	case p >= PriorityHighThreshold:
		return ClassHigh
	case p >= PriorityNormThreshold:
		return ClassNormal
	default:
		return ClassLow
	}
}

// HoldReason — коды причин удержания (раздел 4).
type HoldReason string

const (
	HoldEmptyInput        HoldReason = "EMPTY_INPUT"
	HoldStartNotConfirmed HoldReason = "START_NOT_CONFIRMED"
	HoldRequeueLimit      HoldReason = "REQUEUE_LIMIT"
	HoldPaneUnknown       HoldReason = "PANE_UNKNOWN"
	HoldNodeLost          HoldReason = "NODE_LOST"
	HoldNodeDrain         HoldReason = "NODE_DRAIN"
	HoldOperator          HoldReason = "OPERATOR"
	HoldUpstream4XX       HoldReason = "UPSTREAM_4XX"
	HoldDependencyFailed  HoldReason = "DEPENDENCY_FAILED"
	HoldPinUnavailable    HoldReason = "PIN_UNAVAILABLE"
	// v2 (раздел 3.3): новые коды hold_reason.
	HoldAgentExited     HoldReason = "AGENT_EXITED"  // кодер в панели завершился
	HoldEmergency       HoldReason = "EMERGENCY"     // ход прерван аварийной остановкой
	HoldApprovalTimeout HoldReason = "APPROVAL_TIMEOUT" // кодер ждёт разрешения дольше approval_hold_max_sec
)

// GoneReason — коды причин завершения GONE-сессии (v0.3.68, ТЗ 1.7):
// хранятся в записи сессии (gone_reason, миграция 037) и видны на её
// странице. releaseOrphanPanes снимает метку панели только с OWNER-сессии
// (или если запись удалена retention); остальные причины — сессия
// возвращается операцией «Восстановить» (ТЗ 1.8). Пусто = старая запись
// (до миграции 037).
type GoneReason string

const (
	GoneOwner      GoneReason = "OWNER"       // сессию закрыл владелец
	GonePaneGone   GoneReason = "PANE_GONE"   // панель пропала (успешное сканирование сокета)
	GoneUnmanaged  GoneReason = "UNMANAGED"   // метка снята с панели — панель вне runpilot
	GoneCrash      GoneReason = "CRASH"       // корень кодера мёртв без штатного finish
	GoneClientLost GoneReason = "CLIENT_LOST" // клиент runpilot exec пропал (JOB)
	GoneDone       GoneReason = "DONE"        // задание завершено (JOB)
	GoneProbe      GoneReason = "PROBE"       // медиа-проба завершена
)

// ConstraintKind — вид ограничения записи (раздел 4).
type ConstraintKind string

const (
	ConstraintNone   ConstraintKind = "none"
	ConstraintPin    ConstraintKind = "pin"
	ConstraintPrefer ConstraintKind = "prefer"
)

// Constraint — ограничение pin:<srv> / prefer:<srv>.
type Constraint struct {
	Kind   ConstraintKind
	Server string
}

// NoConstraint — отсутствие ограничения.
var NoConstraint = Constraint{Kind: ConstraintNone}

// String даёт каноническую запись: none | pin:X | prefer:X.
func (c Constraint) String() string {
	if c.Kind == ConstraintNone || c.Server == "" {
		return string(ConstraintNone)
	}
	return string(c.Kind) + ":" + c.Server
}

// ConstraintParse разбирает "none" | "pin:X" | "prefer:X".
func ConstraintParse(s string) (Constraint, bool) {
	switch s {
	case "", string(ConstraintNone):
		return NoConstraint, true
	}
	for _, kind := range []ConstraintKind{ConstraintPin, ConstraintPrefer} {
		prefix := string(kind) + ":"
		if len(s) > len(prefix) && s[:len(prefix)] == prefix {
			return Constraint{Kind: kind, Server: s[len(prefix):]}, true
		}
	}
	return Constraint{}, false
}

// QueueMode — режим записи очереди (раздел 4).
type QueueMode string

const (
	QueueModeSubmit QueueMode = "submit"
	QueueModeResume QueueMode = "resume"
)

// PaneState — состояния панели по детектору (раздел 4).
type PaneState string

const (
	PaneBusy    PaneState = "BUSY"
	PanePrompt  PaneState = "PROMPT"
	PaneIdle    PaneState = "IDLE"
	PaneWaitUI  PaneState = "WAIT_UI"
	PaneUnknown PaneState = "UNKNOWN"
)

// PaneUnmanaged — панель с кодером, не запущенным через runpilot run (раздел 4).
// Состояние отображения, не входит в автомат сессии.
const PaneUnmanaged PaneState = "UNMANAGED"

// PaneKey — глобально-уникальный идентификатор панели координатора:
// Node — идентичность узла (NodeInfo.ID() = host:os_user), Pane — tmux
// pane_id (локален для tmux-сервера узла; %N уникален только в пределах
// сервера, поэтому голый pane_id не может быть глобальным ключом — два узла
// с собственными tmux-серверами могут иметь панели с одинаковым %N).
// Все реестры координатора (hub.panes/bySID/unmanaged, scheduler.paneRec,
// status_push.lastStatus) ключуются PaneKey. Голый pane_id живёт только в
// proto.* (провод) и в коде узла.
type PaneKey struct {
	Node string
	Pane string
}

// PaneKeyOf — ключ панели из идентичности узла и tmux pane_id.
func PaneKeyOf(node, paneID string) PaneKey { return PaneKey{Node: node, Pane: paneID} }

// Session — сущность session (раздел 4).
type Session struct {
	SID              string
	Name             string
	Host             string
	HostIP           string
	TmuxSession      string
	Window           int
	PaneID           string
	Profile          string
	AgentVersion     string
	State            SessionState
	StateChangedAt   time.Time
	HoldReason       HoldReason
	Class            QueueClass
	Constraint       Constraint
	AutoEnqueue      bool
	LastServer       string
	LastTurnEnd      time.Time
	LastMigratedFrom string
	Attempts         int
	CreatedAt        time.Time
}

// QueueEntry — запись очереди (раздел 4).
type QueueEntry struct {
	SID              string
	Class            QueueClass
	// Priority — пользовательский приоритет сессии 1–9 (v0.3.12, 9 =
	// наивысший). ВТОРИЧНЫЙ ранг выдачи внутри уровня класса (v0.3.63:
	// уровень — первичный ключ); класс по умолчанию — от PriorityToClass.
	Priority         int
	EnqueuedAt       time.Time
	NotBefore        time.Time
	Constraint       Constraint
	AfterSID         string
	Mode             QueueMode
	HeldRequest      bool
	IneligibleReason string
	IneligibleSince  time.Time
	// Attempts — счётчик автоперепостановок (П.5: при CONFLICT QueueUpsert
	// сохраняет MAX(старое, новое) — повтор не сбрасывает).
	Attempts int
	// HeldSince — время начала удержания (время по internal/clock). Уставляется
	// при входе в удержание (holdPass), при ретрае сохраняется MIN. п.6:
	// видимость удержания (веб-бейдж HELD + таймер now−held_since, tmux-статус).
	HeldSince time.Time
}

// Lease — аренда слота (раздел 4).
type Lease struct {
	ID            int64
	SID           string
	Server        string
	Slot          int
	State         LeaseState
	Origin        LeaseOrigin
	GrantedAt     time.Time
	ReleasedAt    time.Time
	ReleaseReason string
	Requests      int
	// Rule — правило выбора слота (W13 этап 2): pin|prefer|warm_cache|
	// priority|lru. Пусто = аренда до введения правила.
	Rule string
}

// Turn — ход (раздел 4).
type Turn struct {
	ID          int64
	SID         string
	SessionName string
	StartedAt   time.Time
	EndedAt     time.Time
	Servers     []string // > 1 при миграции
	Outcome     TurnOutcome
	Requests    int
}

// Request — запрос хода. Тело не хранится (раздел 4, строгое правило 7).
type Request struct {
	ID         int64
	SID        string
	TurnID     int64
	Server     string
	Path       string
	Status     int
	TStart     time.Time
	TFirstByte time.Time
	TEnd       time.Time
	HeldMS     int64
	Error      string
	// BodyBytes — размер тела запроса, байт (W15 этап 1: поле body_bytes).
	BodyBytes int64
}

// Event — событие (раздел 4, схема приложения Б).
type Event struct {
	ID      int64 // в БД (SSE: id/after); 0 при записи
	TS      time.Time
	Kind    string
	SID     string
	Server  string
	Payload []byte
}

// Виды событий (приложение Б ТЗ).
const (
	KindSessionState = "SESSION_STATE"
	KindQueueEnqueue = "QUEUE_ENQUEUE"
	KindQueueDequeue = "QUEUE_DEQUEUE"
	KindQueueSkip    = "QUEUE_SKIP"
	KindLeaseGrant   = "LEASE_GRANT"
	KindLeaseRelease = "LEASE_RELEASE"
	KindDispatch     = "DISPATCH"
	KindTurnEnd      = "TURN_END"
	KindServerState  = "SERVER_STATE"
	// v2 (S7/S8): наблюдение моделей — SERVER_MODEL_CHANGED / MODEL_PROBLEM.
	KindServerModel = "SERVER_MODEL"
	// Схема имён моделей v2: запрос с именем вне model_aliases сервера —
	// имя подменено внутренней моделью + одноразовый WARN. payload: sid,
	// server, requested, replaced.
	KindModelMismatch = "MODEL_MISMATCH"
	// v2 (S4/S5): отказ класса OOM/ENGINE_DEAD — SERVER_FAULT (payload:
	// class, count, window); при пороге — переход в карантин.
	KindServerFault = "SERVER_FAULT"
	KindNodeState   = "NODE_STATE"
	KindHold        = "HOLD"
	KindNotify      = "NOTIFY"
	// v2 (6.2/6.4): смена режима координатора (NORMAL/PAUSED/EMERGENCY/
	// SAFE_MODE). Пишется в БД — виден в журнале и телем.
	KindMode = "MODE"
	// v2 (раздел 15.4): RESYNC — досылка больше буфера SSE; клиент заново
	// берёт GET /api/v1/state. Событие не пишется в БД — только в поток.
	KindResync = "RESYNC"
	// Живая загрузка серверов (gen_tok_s, power, kv_pct, слоты): координатор
	// шлёт снимок ServersView по всем SSE-соединениям раз в
	// web.server_metrics_interval_ms. Не пишется в БД (живой поток).
	KindServerMetrics = "SERVER_METRICS"
	// v2 (8.1): состояние задания runpilot exec (JOB): finish (OK/ERROR),
	// CLIENT_LOST (X5). payload: outcome, exit_code, signal.
	KindJobState = "JOB_STATE"
	// v2 (8.2): внешний кодер вне tmux/runpilot. payload: source, target, exe.
	KindExternalProc = "EXTERNAL_PROCESS"
	// v2 (8.2): live-множество внешних кодеров изменилось (появился/исчез/
	// сменил статус). Веб ре-берёт GET /externals (event-driven, не поллинг).
	KindExternals = "EXTERNALS"
	// Подключение узла (auto_install): результат ssh-установки. payload:
	// result (ok/failed), output. Server = host узла.
	KindNodeEnroll = "NODE_ENROLL"
	// v0.3.9: сторож (watchdog) — несовместимое сочетание обнаружено и
	// восстановлено. payload: was, became, reason.
	KindWatchdogRepair = "WATCHDOG_REPAIR"
)

// Коды снятия аренды (раздел 8 ТЗ + диспетчеризация).
const (
	ReleaseTurnDone        = "TURN_DONE"
	ReleaseToolTimeout     = "TOOL_TIMEOUT"
	ReleaseApprovalTimeout = "APPROVAL_TIMEOUT"
	ReleaseServerDown      = "SERVER_DOWN"
	ReleasePaneUnknown     = "PANE_UNKNOWN"
	ReleaseNodeLost        = "NODE_LOST"
	ReleasePaneGone        = "PANE_GONE"
	ReleaseStartNotConf    = "START_NOT_CONFIRMED"
	ReleaseEmptyInput      = "EMPTY_INPUT"
	// v2 (6.2): аварийная остановка снимает аренды этой причиной, исход
	// хода CANCELLED, сессия → HOLD(EMERGENCY).
	ReleaseEmergency = "EMERGENCY"
	// v2 (6.5): восстановление после аварийного завершения координатора —
	// идущий ход LOST (= ERROR_TRANSIENT), сессия → очередь (resume).
	ReleaseCrash = "CRASH"
	// v2 (8.1, X5): клиент runpilot exec пропал (нет пульса
	// jobs.heartbeat_timeout_sec) — аренда снимается, исход LOST, без
	// перепостановки (повтор — дело cron).
	ReleaseClientLost = "CLIENT_LOST"
	// v2 (7.3, C1): кодер в панели завершился/убит (@runpilot_exit не пусто) —
	// аренда снята, ход LOST, сессия → HOLD(AGENT_EXITED).
	ReleaseAgentExited     = "AGENT_EXITED"
	ReleasePaneChanged     = "PANE_CHANGED"
	ReleasePaneWaitUI      = "PANE_WAIT_UI"
	ReleaseDispatchNoReply = "DISPATCH_NO_REPLY"
	// Административное снятие аренды оператором.
	ReleaseOperator = "OPERATOR"
	// Самовосстановление: сессия GONE, аренда снята как неконсистентная.
	ReleaseInconsistent = "INCONSISTENT"
	// v0.3.12: «Пауза» в работе — текущий запрос доделывается, аренда снимается
	// этой причиной, сессия → HOLD (Продолжить возвращает в очередь).
	ReleasePaused = "PAUSED"
	// v0.3.12 (7.1): число слотов сервера уменьшено — аренда на вышедшем из
	// диапазона слоте снимается (орфаны не остаются в ACTIVE/PENDING).
	ReleaseSlotRemoved = "SLOT_REMOVED"
)

// Коды ineligible_reason (приложение А ТЗ).
const (
	ReasonPause          = "pause"
	ReasonNotBefore      = "not_before"
	ReasonAfterWait      = "after_wait"
	ReasonStaleSnapshot  = "stale_snapshot"
	ReasonNotIdle        = "not_idle"
	ReasonOperatorTyping = "operator_typing"
	ReasonWaitUI         = "wait_ui"
	ReasonPinMismatch    = "pin_mismatch"
	ReasonPinDown        = "pin_down"
	// v0.3.68 (ТЗ 2.5): закреплённый сервер на паузе или без загруженной
	// модели — сессия ждёт с причиной, а не уходит в HOLD(PIN_UNAVAILABLE).
	ReasonPinPaused   = "pin_paused"
	ReasonPinModelOff = "pin_model_off"
	ReasonPreferWait     = "prefer_wait"
	ReasonAccept         = "accept"
	ReasonCooldown       = "cooldown"
	ReasonExternal       = "external"
	ReasonNoUpServer     = "no_up_server"
	ReasonNodeDrain      = "node_drain"
	ReasonHeldOK         = "held_ok"
	// v2 (раздел 3.3): новые коды ineligible_reason.
	ReasonEmergency        = "emergency"
	ReasonSafeMode         = "safe_mode"
	ReasonServerDisabled   = "server_disabled"
	ReasonServerQuarantine = "server_quarantine"
	ReasonModelProblem     = "model_problem"
	ReasonKeyMissing       = "key_missing"
	// v2 (раздел 8.1): число одновременных JOB-аренд = jobs.slots.
	ReasonJobSlots = "job_slots"
	// v0.3.5: capture-pane временно не удался — панель UNKNOWN.
	ReasonCaptureFailed = "capture_failed"
)

// ServerRuntime — runtime-состояние сервера (раздел 4).
// Хранится в памяти координатора и восстанавливается монитором при старте
// (раздел 14: состояние сервера — не персистентная очередь/аренды).
type ServerRuntime struct {
	Name           string
	State          ServerState
	DownSince      time.Time
	MetricsMissing bool
}

// Статусы внешнего кодера (8.2 ТЗ).
const (
	ExtActive  = "ACTIVE"
	ExtKilled  = "KILLED"
	ExtGone    = "GONE"
	ExtIgnored = "IGNORED"
)

// Цели внешнего кодера (8.2 ТЗ): вывод координатора по OPENAI_BASE_URL.
const (
	ExtTargetUnknown = "unknown"
	ExtTargetGateway = "gateway:" // gateway:<sid>
	ExtTargetServer  = "server:"  // server:<name>
)

// ExternalProcess — внешний кодер вне tmux/runpilot (8.2 ТЗ). Устойчивый ключ —
// host+pid+start_time. source/target — вывод координатора; exe + flags —
// без значений аргументов (R5).
type ExternalProcess struct {
	Host      string
	PID       int
	UID       int
	StartTime int64
	Source    string
	Exe       string
	Flags     string // пробельный список имён флагов
	CWD       string // readlink /proc/<pid>/cwd (для команды перезапуска)
	Target    string
	Status    string
	FirstSeen time.Time
	LastSeen  time.Time
}

// IgnoreRule — правило «Игнорировать» (8.2 ТЗ): host/exe/flags; пустое поле —
// любое значение, flags — список флагов, которые должны входить в кандидата.
// Session (v0.3.8): отдельный класс — «Скрыть» UNMANAGED-панели, ключ
// host(идентичность узла)+session(имя tmux-сессии), exe/flags пусты.
type IgnoreRule struct {
	ID      int
	Host    string
	Exe     string
	Flags   string
	Session string
	Created time.Time
}

// NotifyKinds — канонический список видов уведомлений (v0.3.6).
// notify.telegram.kinds валидируется против этого списка: неизвестное
// значение → ошибка загрузки конфига / PATCH /api/v1/settings.
var NotifyKinds = []string{
	"PROMPT", "QUEUE_WAIT", "NODE_OFFLINE", "SERVER_DOWN",
	"SLEEPING_WAIT", "EXTERNAL_HOLD", "UPDATE_REFUSED",
	"CRIT", "STALE_SNAPSHOT", "CAPTURE_FAILED", "STUCK_SESSION",
	"EXECUTOR_RIGHTS",
}

// IsValidNotifyKind — вид в каноническом списке.
func IsValidNotifyKind(kind string) bool {
	for _, k := range NotifyKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// NotifyKindLabels — человекочитаемые подписи для видов уведомлений (v0.3.7).
// Единственный источник подписей: схема (config) берёт отсюда.
var NotifyKindLabels = map[string]string{
	"PROMPT":         "Ход завершён",
	"QUEUE_WAIT":     "Ожидание в очереди",
	"NODE_OFFLINE":   "Узел оффлайн",
	"SERVER_DOWN":    "Сервер DOWN",
	"SLEEPING_WAIT":  "Спящий режим",
	"EXTERNAL_HOLD":  "Внешнее удержание",
	"UPDATE_REFUSED": "Отказ обновления",
	"CRIT":           "Критический сбой",
	"STALE_SNAPSHOT": "Stale-снимок",
	"CAPTURE_FAILED": "Ошибка снимка",
	"STUCK_SESSION":  "Застрявшая сессия",
	"EXECUTOR_RIGHTS": "Права исполнителя",
}
