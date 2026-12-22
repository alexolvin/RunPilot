// Package config — строгая загрузка конфигурации runpilot (раздел 13 ТЗ).
//
// Неизвестный ключ — ошибка (код выхода CLI 2). Все значения по умолчанию
// живут только в defaults.go — единственном источнике чисел.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"runpilot/internal/model"
)

// ErrUnknownField — в YAML есть ключ, которого нет в схеме.
var ErrUnknownField = errors.New("config: unknown field")

// ErrInvalid — схема валидна, но значения не проходят семантическую проверку.
var ErrInvalid = errors.New("config: invalid")

// Config — корень конфигурации (~/.config/runpilot/config.yaml).
//
// v2 (раздел 4): ключи разделены на bootstrap (нужны до открытия БД) и
// рабочие (в БД, редактируются из веба). Рабочие ключи — см. schema.go;
// единственный источник значений по умолчанию — defaults.go.
type Config struct {
	Coordinator Coordinator `yaml:"coordinator"`
	Scheduler   Scheduler   `yaml:"scheduler"`
	Dispatch    Dispatch    `yaml:"dispatch"`
	Turn        Turn        `yaml:"turn"`
	Gateway     Gateway     `yaml:"gateway"`
	Monitor     Monitor     `yaml:"monitor"`
	Limits      Limits      `yaml:"limits"`
	Servers     []Server    `yaml:"servers"`
	Profiles    Profiles    `yaml:"profiles"`
	Notify      Notify      `yaml:"notify"`
	Retention   Retention   `yaml:"retention"`
	Client      Client      `yaml:"client"`
	Node        Node        `yaml:"node"`
	Web         Web         `yaml:"web"`
	Log         Log         `yaml:"log"`
	// v2 (раздел 4.2): новые рабочие группы.
	Faults    Faults    `yaml:"faults"`
	Enroll    Enroll    `yaml:"enroll"`
	External  External  `yaml:"external"`
	Jobs      Jobs      `yaml:"jobs"`
	Backup    Backup    `yaml:"backup"`
	Media     Media     `yaml:"media"`
	Relay     Relay     `yaml:"relay"`
	Browser   Browser   `yaml:"browser"`
	LlmAssist LlmAssist `yaml:"llm_assist"`
	// v0.3.9: сторож (watchdog) — проверка несовместимых сочетаний.
	Watchdog Watchdog `yaml:"watchdog"`
}

// Browser — параметры браузера координатора (ТЗ Relay, раздел 8/16):
// Xvfb + Google Chrome под управлением go-rod.
type Browser struct {
	ChromePath         string `yaml:"chrome_path"`
	XvfbPath           string `yaml:"xvfb_path"`
	Display            string `yaml:"display"`
	Screen             string `yaml:"screen"`
	ProfileDir         string `yaml:"profile_dir"`
	MaxTabs            int    `yaml:"max_tabs"`
	Proxy              string `yaml:"proxy"`
	Headless           bool   `yaml:"headless"`
	PageLoadTimeoutSec int    `yaml:"page_load_timeout_sec"`
	IdleStopMin        int    `yaml:"idle_stop_min"`
	ViewJPEGQuality    int    `yaml:"view_jpeg_quality"`
	ViewMaxWidth       int    `yaml:"view_max_width"`
	ViewIdleCloseMin   int    `yaml:"view_idle_close_min"`
}

// Relay — параметры связи сессии с проектом оркестратора (ТЗ Relay, раздел 16).
// Все числа/пути/регулярки/шаблоны берутся только отсюда (строгое правило 1).
type Relay struct {
	ReportKeywords []string `yaml:"report_keywords"`
	// TerminalMarkerRegex — маркер отчёта в истории терминала (◆︎).
	TerminalMarkerRegex string `yaml:"terminal_marker_regex"`
	// AgentBlockRegex — заголовок блока для агента в ответе оркестратора.
	AgentBlockRegex string `yaml:"agent_block_regex"`
	// FreeTextLabels — подписи пункта «свой вариант» в диалоге (проверка по снимку).
	FreeTextLabels []string `yaml:"free_text_labels"`
	// StopWord — блок для агента, равный этому тексту, завершает связь.
	StopWord string `yaml:"stop_word"`
	// RecordingSettleMS — отсутствие изменений записи, считающее её стабилизировавшейся.
	RecordingSettleMS int `yaml:"recording_settle_ms"`
	// RecordingWaitMaxSec — макс. ожидание записи перед переходом к терминалу.
	RecordingWaitMaxSec int `yaml:"recording_wait_max_sec"`
	// ScrollbackLines — глубина истории терминала (capture-pane -S).
	ScrollbackLines      int    `yaml:"scrollback_lines"`
	AttachMaxFiles       int    `yaml:"attach_max_files"`
	AttachMaxKB          int    `yaml:"attach_max_kb"`
	UploadTimeoutSec     int    `yaml:"upload_timeout_sec"`
	SendTemplate         string `yaml:"send_template"`
	QuestionTemplate     string `yaml:"question_template"`
	OversizeNoteTemplate string `yaml:"oversize_note_template"`
	MinSendIntervalSec   int    `yaml:"min_send_interval_sec"`
	SendConfirmSec       int    `yaml:"send_confirm_sec"`
	AnswerTimeoutMin     int    `yaml:"answer_timeout_min"`
	AnswerStableSec      int    `yaml:"answer_stable_sec"`
	InputWaitSec         int    `yaml:"input_wait_sec"`
	MaxAutoCycles        int    `yaml:"max_auto_cycles"`
}

// Media — параметры медиа-проб (цикл W15). ProbeManyImages — N картинок в
// одном запросе P-many-image; значение = model.chatCompression.
// screenshotTriggerThreshold Qwen Code (20) — максимум, который кодер шлёт.
type Media struct {
	ProbeManyImages int `yaml:"probe_many_images"`
}

// LlmAssist — помощник LLM связи (ТЗ Relay §13). Вызов — через шлюз под
// JOB-арендой relay-assist, temperature 0; строгий JSON, невалидный → 1 повтор
// → HOLD(LLM_INVALID).
type LlmAssist struct {
	Class         string `yaml:"class"`           // класс модели шлюза
	MaxTokens     int    `yaml:"max_tokens"`      // лимит токенов ответа
	TimeoutSec    int    `yaml:"timeout_sec"`     // таймаут одного вызова
	MaxInputKB    int    `yaml:"max_input_kb"`    // обрезка входа с конца (КБ)
	MinQuoteChars int    `yaml:"min_quote_chars"` // мин. длина quote (проверка)
}

// Watchdog — v0.3.9: сторож (каждые 15 с) — несовместимые сочетания
// (состояние сессии × аренда × запись очереди × удержанный запрос).
type Watchdog struct {
	// StuckSec — недопустимое сочетание дольше этого (сек) → восстановление.
	StuckSec int `yaml:"stuck_sec"`
}

// Log — параметры ротации лога координатора.
type Log struct {
	Path    string `yaml:"path"`    // путь к лог-файлу (пусто — stderr)
	MaxMB   int    `yaml:"max_mb"`  // максимальный размер (МБ); 0 — без ротации
	Backups int    `yaml:"backups"` // сколько бэкапов (.1, .2, ...)
}

type Coordinator struct {
	Bind             string   `yaml:"bind"`
	AllowCIDRs       []string `yaml:"allow_cidrs"`
	GatewayPort      int      `yaml:"gateway_port"`
	APIPort          int      `yaml:"api_port"`
	GatewayURL       string   `yaml:"gateway_url"`
	TokenEnv         string   `yaml:"token_env"`
	DBPath           string   `yaml:"db_path"`
	ShutdownGraceSec int      `yaml:"shutdown_grace_sec"`
	// v2 (раздел 2.3): повтор привязки API/шлюза к coordinator.bind и
	// встроенный узел.
	BindRetrySec int    `yaml:"bind_retry_sec"`
	BindAlertMin int    `yaml:"bind_alert_min"`
	HeartbeatSec int    `yaml:"heartbeat_sec"`
	DistDir      string `yaml:"dist_dir"`
	EmbeddedNode bool   `yaml:"embedded_node"`
	// SSHKeys — приватные ключи координатора для ssh-подключения к узлам
	// (enroll auto_install). Пусто = ssh сам перебирает ~/.ssh/ (старое
	// поведение). Ротация без простоя: добавить новый ключ в список (ssh
	// попробует оба), разнести новый публичный по узлам, затем убрать старый.
	SSHKeys []string `yaml:"ssh_keys"`
}

// Web — параметры веб-слушателя (v2 раздел 2.1). Только петлевой адрес:
// доверять заголовкам Tailscale-User-* можно только через tailscale serve.
//
// Bind/Port/PublicURL — bootstrap (раздел 4.1); остальные ключи — рабочие
// (раздел 4.2), живут в БД.
type Web struct {
	Bind            string `yaml:"bind"`
	Port            int    `yaml:"port"`
	PublicURL       string `yaml:"public_url"`
	SessionTTLDays  int    `yaml:"session_ttl_days"`
	LoginRatePerMin int    `yaml:"login_rate_per_min"`
	// v2 (раздел 4.2): рабочие ключи веб-подсистемы.
	ServerMetricsIntervalMS int `yaml:"server_metrics_interval_ms"`
	PasteVerifySec          int `yaml:"paste_verify_sec"`
	PasteMaxKB              int `yaml:"paste_max_kb"`
	SpawnReadySec           int `yaml:"spawn_ready_sec"`
	DirsMax                 int `yaml:"dirs_max"`
	SSEReplay               int `yaml:"sse_replay"`
	SSEClientsMax           int `yaml:"sse_clients_max"`
	UndoSec                 int `yaml:"undo_sec"`
	PageSize                int `yaml:"page_size"`
	IdempotencyTTLSec       int `yaml:"idempotency_ttl_sec"`
	// W6 (5.1/5.3/14.2): таймауты операций управления.
	ProbeTimeoutSec  int `yaml:"probe_timeout_sec"`   // пробный запрос сервера (5.1)
	NodeOpTimeoutSec int `yaml:"node_op_timeout_sec"` // dirs / uninstall узла (5.3, 13.2)
	UpdateTimeoutSec int `yaml:"update_timeout_sec"`  // self-update узла (14.2)
}

type Scheduler struct {
	TickMS             int `yaml:"tick_ms"`
	AgingSec           int `yaml:"aging_sec"`
	PreferWaitSec      int `yaml:"prefer_wait_sec"`
	PinUnavailableSec  int `yaml:"pin_unavailable_sec"`
	AffinityTTLSec     int `yaml:"affinity_ttl_sec"`
	ResumeBackoffSec   int `yaml:"resume_backoff_sec"`
	AutoRequeueMax     int `yaml:"auto_requeue_max"`
	SnapshotMaxAgeSec  int `yaml:"snapshot_max_age_sec"`
	DispatchStableSec  int `yaml:"dispatch_stable_sec"`
	ExternalConfirmSec int `yaml:"external_confirm_sec"`
	CooldownSec        int `yaml:"cooldown_sec"`
	RecoveryWindowSec  int `yaml:"recovery_window_sec"`
}

type Dispatch struct {
	NodeReplyTimeoutSec int `yaml:"node_reply_timeout_sec"`
	StartConfirmSec     int `yaml:"start_confirm_sec"`
	ResumeKeyDelayMS    int `yaml:"resume_key_delay_ms"`
	BudgetP95MS         int `yaml:"budget_p95_ms"`
}

type Turn struct {
	DoneQuietSec         int `yaml:"done_quiet_sec"`
	DoneStableSec        int `yaml:"done_stable_sec"`
	ToolHoldMaxSec       int `yaml:"tool_hold_max_sec"`
	ApprovalHoldMaxSec   int `yaml:"approval_hold_max_sec"`
	UnknownMaxSec        int `yaml:"unknown_max_sec"`
	NodeLostReleaseSec   int `yaml:"node_lost_release_sec"`
	AutoEnqueueStableSec int `yaml:"auto_enqueue_stable_sec"`
	// v2 (раздел 4.2): период грации принудительного завершения кодера.
	KillGraceSec int `yaml:"kill_grace_sec"`
}

type Gateway struct {
	HoldMaxSec           int `yaml:"hold_max_sec"`
	MaxBodyMB            int `yaml:"max_body_mb"`
	MaxBufferedMB        int `yaml:"max_buffered_mb"`
	RetryAfterSec        int `yaml:"retry_after_sec"`
	MaxInflight          int `yaml:"max_inflight"`
	ReadHeaderTimeoutSec int `yaml:"read_header_timeout_sec"`
}

// MaxBodyBytes — gateway.max_body_mb в байтах (раздел 6 ТЗ).
// Константа живёт здесь, а не в шлюзе: в internal/gateway запрещены
// числовые литералы кроме 0 и 1 (строгое правило 2).
func (g Gateway) MaxBodyBytes() int64 { return int64(g.MaxBodyMB) * mib }

// MaxBufferedBytes — gateway.max_buffered_mb в байтах (сумма тел в памяти
// шлюза: проксируемые и удержанные).
func (g Gateway) MaxBufferedBytes() int64 { return int64(g.MaxBufferedMB) * mib }

// BodyTooLargeMessage — тело 413 (код runpilot_body_too_large), побайтно.
// sizeBytes — фактический размер тела (Content-Length). nMiB — округление в
// большую сторону (тело больше лимита нацелом).
func (g Gateway) BodyTooLargeMessage(sizeBytes int64) string {
	nMiB := (sizeBytes + mib - 1) / mib
	return fmt.Sprintf(
		`{"error":{"message":"runpilot: request body %d MiB exceeds gateway.max_body_mb=%d","type":"invalid_request_error","code":"runpilot_body_too_large"}}`,
		nMiB, g.MaxBodyMB)
}

// mib — мегабайт в двоичном счёте.
const mib = kibi * kibi

type Monitor struct {
	HealthIntervalSec int `yaml:"health_interval_sec"`
	HealthTimeoutSec  int `yaml:"health_timeout_sec"`
	HealthDownAfter   int `yaml:"health_down_after"`
	HealthUpAfter     int `yaml:"health_up_after"`
	// HealthSlowSec — успешный /health медленнее порога → состояние
	// OVERLOADED («Перегружен», владелец 2026-12-17): эндпоинт отстаёт,
	// но работает. Сравнение времени ответа — на стороне монитора.
	HealthSlowSec      int `yaml:"health_slow_sec"`
	MetricsIntervalSec int `yaml:"metrics_interval_sec"`
	MetricsTimeoutSec  int `yaml:"metrics_timeout_sec"`
	RateWindowSec      int `yaml:"rate_window_sec"`
	HistoryWindowMin   int `yaml:"history_window_min"`
	// v2 (раздел 4.2): рабочие ключи мониторинга.
	ModelsRefreshSec int `yaml:"models_refresh_sec"`
	DiskFreeMinMB    int `yaml:"disk_free_min_mb"`
	DiskCheckSec     int `yaml:"disk_check_sec"`
	SafeProbeSec     int `yaml:"safe_probe_sec"`
}

type Limits struct {
	MaxSessionsPerNode   int `yaml:"max_sessions_per_node"`
	MaxQueueLength       int `yaml:"max_queue_length"`
	MaxPaneSnapshotBytes int `yaml:"max_pane_snapshot_bytes"`
	// TokenMinLen — минимальная длина RUNPILOT_TOKEN (v2 раздел 16): короче →
	// serve не стартует.
	TokenMinLen int `yaml:"token_min_len"`
}

// Server — локальный OpenAI-совместимый бэкенд (vLLM).
type Server struct {
	Name            string   `yaml:"name"`
	Priority        int      `yaml:"priority"`
	Slots           int      `yaml:"slots"`
	Accept          []string `yaml:"accept"`
	HealthURL       string   `yaml:"health_url"`
	MetricsURL      string   `yaml:"metrics_url"`
	MaxOutputTokens int      `yaml:"max_output_tokens"`
	// ContextTokens — max_model_len vLLM сервера (статическое значение из
	// compose-файла; не зависит от /v1/models). Окно сессии = min по серверам.
	ContextTokens       int  `yaml:"context_tokens"`
	FirstByteTimeoutSec int  `yaml:"first_byte_timeout_sec"`
	RequireDirect       bool `yaml:"require_direct"`
	// InputModalities — входные модальности сервера (подмножество {image,
	// video}); пусто по умолчанию. Ставится только по PASS медиа-проб (этап
	// 2 цикла W15); установка без PASS отклоняется с ответом vLLM.
	InputModalities []string `yaml:"input_modalities"`
	// ModelAliases — публичные имена модели, которые сервер отдаёт (схема
	// имён моделей v2): имя сессии проверяется по спискам всех достижимых
	// серверов на создании/pin; на проходе шлюза чужое имя подменяется
	// внутренней моделью (Upstreams.OpenAI.Model) + одноразовый WARN.
	// Пусто — сервер принимает любое имя (совместимость).
	ModelAliases []string `yaml:"model_aliases"`
	// ModelDisplayName — отображаемое имя модели сервера для API-шлюза
	// (поле name в GET /v1/models, владелец 2026-12-16): публичное имя
	// (ModelAliases) определяет выбор модели клиентом, а отображаемое имя
	// показывает, какая модель за ним стоит (клиенты показывают name,
	// иначе — id). Пусто — name не объявляется. Значение применяется ко
	// всем алиасам сервера.
	ModelDisplayName string    `yaml:"model_display_name,omitempty"`
	Upstreams        Upstreams `yaml:"upstreams"`
	// ExternalOccupiesSlot — v0.3.0 этап 3: внешний клиент прокси (другой
	// арендатор, не RunPilot) занимает слот. nil = по умолчанию true (внешняя
	// нагрузка выводит слоты в EXTERNAL, RunPilot не переполняет сервер).
	// Статическое поле мастера сервера (не рабочие настройки).
	ExternalOccupiesSlot *bool `yaml:"external_occupies_slot,omitempty"`
	// WakeURL — v0.3.0 B6: эндпоинт пробуждения машины прокси. Когда все
	// серверы, принимающие класс, в SLEEPING, шлюз шлёт POST сюда (best-effort,
	// таймаут 5 с) перед удержанием. Пусто — без пробуждения (только удержание).
	WakeURL string `yaml:"wake_url,omitempty"`
	// WakeMAC — v0.3.44 WoL: MAC-адрес NIC машины прокси для пробуждения
	// magic-пакетом (UDP :9; отправляет координатор — единственная всегда
	// включённая машина). Приоритет над wake_url. Пусто — WoL выключен.
	WakeMAC string `yaml:"wake_mac,omitempty"`
	// WakeDest — адрес-получатель magic-пакета: broadcast сегмента (x.x.x.255),
	// unicast или адрес, проброшенный роутером (машина на другом сегменте).
	// Пусто — wol.Broadcast (limited broadcast 255.255.255.255).
	WakeDest string `yaml:"wake_dest,omitempty"`
	// GpuPowerLimitWatts — v0.3.12: ограничение мощности GPU (nvidia-smi -pl).
	// 0 — без ограничения (default). Применяется координатором при сохранении.
	GpuPowerLimitWatts int `yaml:"gpu_power_limit_watts,omitempty"`
}

// OccupiesSlot — занимает ли внешний клиент прокси слот (по умолчанию true).
func (sr Server) OccupiesSlot() bool {
	return sr.ExternalOccupiesSlot == nil || *sr.ExternalOccupiesSlot
}

type Upstreams struct {
	OpenAI UpstreamOpenAI `yaml:"openai"`
}

type UpstreamOpenAI struct {
	URL    string `yaml:"url"`
	Model  string `yaml:"model"`
	KeyEnv string `yaml:"key_env"`
}

type Profiles struct {
	Qwen ProfileQwen `yaml:"qwen"`
}

// ProfileQwen — профиль агента qwen (единственный в этой редакции).
type ProfileQwen struct {
	ModelAlias string `yaml:"model_alias"`
	// Command — абсолютный путь к кодеру (qwen). Пусто — command профиля
	// (profiles/qwen.yaml). Узел запускает кодера с PATH, в начало которого
	// добавлен каталог Command (там же node из nvm). install.sh находит путь
	// через `command -v qwen` в login-оболочке и пишет сюда.
	Command string `yaml:"command"`
	// ClientTimeoutSec — таймаут генерирующего запроса кодера (сек).
	// runpilot run выставляет QWEN_CODE_API_TIMEOUT_MS = ClientTimeoutSec×1000
	// в env кодера (перекрывает встроенный/override-профиль и env оператора);
	// значение приходит только из координатора (ответ POST /api/v1/run).
	ClientTimeoutSec int `yaml:"client_timeout_sec"`
}

// ClientTimeoutMS — таймаут генерирующего запроса кодера в миллисекундах
// (источник QWEN_CODE_API_TIMEOUT_MS): ClientTimeoutSec × 1000. Единственная
// точка преобразования сек→мс (R2: без магического 1000 в business-коде).
func (q ProfileQwen) ClientTimeoutMS() int {
	return q.ClientTimeoutSec * msPerSec
}

type Notify struct {
	Telegram Telegram `yaml:"telegram"`
	// v2 (раздел 4.2): рабочие ключи оповещений о событиях.
	Alerts Alerts `yaml:"alerts"`
}

type Telegram struct {
	// BotTokenEnv — bootstrap (раздел 4.1): имя переменной с секретом.
	// Запасной источник токена: если в настройках (БД) пусто — берётся env.
	BotTokenEnv string `yaml:"bot_token_env"`
	// v0.3.10: токен бота в БД (секретная настройка). Пусто → env BotTokenEnv.
	Token string `yaml:"token"`
	// v0.3.10: напоминание по активному условию (мин). 0 → default 15.
	RemindEveryMin int `yaml:"remind_every_min"`
	// v2 (раздел 4.2): рабочие ключи.
	ChatIDs    []string `yaml:"chat_ids"`
	MinTurnSec int      `yaml:"min_turn_sec"`
	Kinds      []string `yaml:"kinds"`
	// v0.3.0: цели-форумы {chat_id, thread_id}. thread_id 0/1 → поле
	// message_thread_id НЕ отправляется (тема 1 = General). Пустой список —
	// цели из ChatIDs (thread_id=0). Заменяет ChatIDs при заполненности.
	Targets []Target `yaml:"targets"`
	// AllowedUserIDs — user_id, которым разрешены кнопки-действия; от других —
	// answerCallbackQuery с отказом + событие в аудит.
	AllowedUserIDs []int64 `yaml:"allowed_user_ids"`
	// QueueWaitWarnSec — запрос в очереди старше этого (сек) → уведомление.
	QueueWaitWarnSec int `yaml:"queue_wait_warn_sec"`
	// ExternalHoldWarnSec — внешний клиент держит сервер дольше этого (сек) →
	// уведомление.
	ExternalHoldWarnSec int `yaml:"external_hold_warn_sec"`
}

// Target — цель уведомления: чат (супергруппа-форум) и её тема.
// Name — человекочитаемое название цели (веб, v0.3.10); не влияет на отправку.
// json-теги: рабочий снимок (SetFieldJSON) и веб используют те же имена,
// что yaml; старое значение в БД (имена полей Go) тоже разбирается —
// encoding/json совпадает и по точному имени поля.
type Target struct {
	Name     string `yaml:"name" json:"name"`
	ChatID   int64  `yaml:"chat_id" json:"chat_id"`
	ThreadID int64  `yaml:"thread_id" json:"thread_id"`
}

// Alerts — рабочие ключи оповещений (v2 раздел 4.2).
type Alerts struct {
	QueueWaitMin    int `yaml:"queue_wait_min"`
	WaitUISec       int `yaml:"wait_ui_sec"`
	PromptRemindMin int `yaml:"prompt_remind_min"`
	// StaleSnapshotWarnSec — сессия в очереди с причиной stale_snapshot дольше
	// этого (сек) → уведомление с именем узла (v0.3.4, srv-a). 0 — выключено.
	StaleSnapshotWarnSec int `yaml:"stale_snapshot_warn_sec"`
}

type Retention struct {
	RequestsDays     int `yaml:"requests_days"`
	EventsDays       int `yaml:"events_days"`
	GoneSessionsDays int `yaml:"gone_sessions_days"`
	// v2 (раздел 4.2): сроки хранения рабочих данных.
	AuditDays         int `yaml:"audit_days"`
	NotificationsDays int `yaml:"notifications_days"`
	ExternalDays      int `yaml:"external_days"`
}

type Client struct {
	Coordinator string `yaml:"coordinator"`
	TokenEnv    string `yaml:"token_env"`
}

// Node — параметры узла. Host/TmuxSockets/GPU/GPUServer — bootstrap
// (раздел 4.1); ScanIntervalSec и ниже — рабочие (раздел 4.2).
type Node struct {
	Host            string   `yaml:"host"`
	TmuxSockets     []string `yaml:"tmux_sockets"`
	ScanIntervalSec int      `yaml:"scan_interval_sec"`
	// PulseIntervalSec — период пульса снимка НЕизменённой Busy-панели (W13
	// этап 4): период отправки < snapshot_max_age_sec, иначе снимок устареет.
	// Non-Busy (QUEUED/DISPATCHING) панели шлются каждый scan-цикл.
	PulseIntervalSec int    `yaml:"pulse_interval_sec"`
	GPU              string `yaml:"gpu"`
	GPUServer        string `yaml:"gpu_server"`
	// v0.3.0 этап 3 / v0.3.1: узел читает у локального прокси нагрузку.
	// ProxyMetricsURL — /metrics прокси (vLLM Prometheus): in_flight и
	// external из метрик. ProxyAccessLog — путь к логу (только «последние
	// клиенты»). ProxyServer — имя сервера (как gpu_server). Пусто — выключен.
	ProxyMetricsURL string `yaml:"proxy_metrics_url"`
	ProxyAccessLog  string `yaml:"proxy_access_log"`
	ProxyServer     string `yaml:"proxy_server"`
	ProxyWindowSec  int    `yaml:"proxy_window_sec"`
	// v2 (раздел 4.2): рабочие ключи.
	OfflineAfterSec     int      `yaml:"offline_after_sec"`
	HealthIntervalSec   int      `yaml:"health_interval_sec"`
	ProjectRootsDefault []string `yaml:"project_roots_default"`
	// ProjectDirMatch — подстрока для фильтра каталогов в диалоге (W13 этап 8).
	// Пусто — все каталоги project_roots.
	ProjectDirMatch string `yaml:"project_dir_match"`
	// StateDir — каталог состояния узла (W15 этап 3): per-сессии
	// <state_dir>/qwen/<sid>/system-settings.json (модальности + контекст).
	StateDir string `yaml:"state_dir"`
	// TmuxBin — абсолютный путь к бинарнику tmux (v0.3.2). Пусто — "tmux"
	// из PATH. На gpu-node: /usr/local/bin/tmux (3.5a из исходников).
	TmuxBin string `yaml:"tmux_bin"`
	// Tests — тестовые сессии (v0.3.2): разрешённые каталоги и отдельный
	// tmux-сокет.
	Tests NodeTests `yaml:"tests"`
}

// NodeTests — параметры тестовых сессий (v0.3.2): каталоги + сокет.
type NodeTests struct {
	// AllowedDirs — разрешённые каталоги для тестовых сессий (тесты/стенд).
	AllowedDirs []string `yaml:"allowed_dirs"`
	// Socket — tmux-сокет для тестовых сессий (отдельный от default).
	Socket string `yaml:"socket"`
}

// Faults — параметры обработки отказов серверов (v2 раздел 4.2).
type Faults struct {
	WindowSec       int `yaml:"window_sec"`
	QuarantineCount int `yaml:"quarantine_count"`
	QuarantineSec   int `yaml:"quarantine_sec"`
	FlapCount       int `yaml:"flap_count"`
	FlapWindowSec   int `yaml:"flap_window_sec"`
}

// Enroll — параметры подключения и самообновления узлов (v2 раздел 4.2).
type Enroll struct {
	TokenTTLMin        int `yaml:"token_ttl_min"`
	UpdateRetryMin     int `yaml:"update_retry_min"`
	SelftestTimeoutSec int `yaml:"selftest_timeout_sec"`
}

// External — обработка внешних процессов (v2 раздел 4.2).
type External struct {
	Detect       bool `yaml:"detect"`
	KillGraceSec int  `yaml:"kill_grace_sec"`
}

// Jobs — задания cron (runpilot exec, v2 раздел 4.2).
type Jobs struct {
	HeartbeatSec        int `yaml:"heartbeat_sec"`
	HeartbeatTimeoutSec int `yaml:"heartbeat_timeout_sec"`
	WaitMaxDefaultSec   int `yaml:"wait_max_default_sec"`
	// Slots — максимум одновременных JOB-аренд (раздел 8.1, CONTROL 6).
	Slots int `yaml:"slots"`
}

// Backup — копии БД (v2 раздел 4.2).
type Backup struct {
	// DailyAtUTC — время ежедневной копии в UTC, формат "HH:MM".
	DailyAtUTC string `yaml:"daily_at_utc"`
	Keep       int    `yaml:"keep"`
}

// DefaultPath — путь конфигурации машины по умолчанию.
func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "runpilot", "config.yaml"), nil
}

// Load читает конфиг из path; если файла нет — только defaults.
// Разбор строгий: KnownFields(true), неизвестный ключ — ErrUnknownField.
func Load(path string) (*Config, error) {
	cfg := Defaults()
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return cfg, cfg.Validate()
	case err != nil:
		return nil, err
	}
	return LoadBytes(data)
}

// LoadBytes — разбор Config из YAML-байтов (та же строгость, что у Load).
// v0.3.68: нужен миграции YAML — устаревшие ключи отсекаются до разбора
// (pruneStale), чтобы старое значение не мешало старту.
func LoadBytes(data []byte) (*Config, error) {
	cfg := Defaults()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil {
		var terr *yaml.TypeError
		if errors.As(err, &terr) {
			for _, msg := range terr.Errors {
				if strings.Contains(msg, "not found in type") {
					return nil, fmt.Errorf("%w: %s", ErrUnknownField, strings.Join(terr.Errors, "; "))
				}
			}
			return nil, fmt.Errorf("%w: %s", ErrInvalid, strings.Join(terr.Errors, "; "))
		}
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return cfg, cfg.Validate()
}

// Validate — семантические проверки. Числа берёт из конфига, не из литералов
// (проверяются свойства, а не пороговые значения).
func (c *Config) Validate() error {
	var problems []string

	if len(c.Coordinator.AllowCIDRs) == 0 {
		problems = append(problems, "coordinator.allow_cidrs пуст после загрузки defaults")
	} else if _, err := ParseCIDRs(c.Coordinator.AllowCIDRs); err != nil {
		problems = append(problems, fmt.Sprintf("coordinator.allow_cidrs: %v", err))
	}

	ports := map[string]int{
		"coordinator.gateway_port": c.Coordinator.GatewayPort,
		"coordinator.api_port":     c.Coordinator.APIPort,
		"web.port":                 c.Web.Port,
	}
	for name, p := range ports {
		if p < 0 || p > maxPort {
			problems = append(problems, name+" вне диапазона портов")
		}
	}

	positive := map[string]int{
		"scheduler.tick_ms":               c.Scheduler.TickMS,
		"scheduler.aging_sec":             c.Scheduler.AgingSec,
		"scheduler.prefer_wait_sec":       c.Scheduler.PreferWaitSec,
		"scheduler.pin_unavailable_sec":   c.Scheduler.PinUnavailableSec,
		"scheduler.affinity_ttl_sec":      c.Scheduler.AffinityTTLSec,
		"scheduler.resume_backoff_sec":    c.Scheduler.ResumeBackoffSec,
		"scheduler.auto_requeue_max":      c.Scheduler.AutoRequeueMax,
		"scheduler.snapshot_max_age_sec":  c.Scheduler.SnapshotMaxAgeSec,
		"scheduler.dispatch_stable_sec":   c.Scheduler.DispatchStableSec,
		"scheduler.external_confirm_sec":  c.Scheduler.ExternalConfirmSec,
		"scheduler.cooldown_sec":          c.Scheduler.CooldownSec,
		"scheduler.recovery_window_sec":   c.Scheduler.RecoveryWindowSec,
		"dispatch.node_reply_timeout_sec": c.Dispatch.NodeReplyTimeoutSec,
		"dispatch.start_confirm_sec":      c.Dispatch.StartConfirmSec,
		"dispatch.resume_key_delay_ms":    c.Dispatch.ResumeKeyDelayMS,
		"dispatch.budget_p95_ms":          c.Dispatch.BudgetP95MS,
		"turn.done_quiet_sec":             c.Turn.DoneQuietSec,
		"turn.done_stable_sec":            c.Turn.DoneStableSec,
		"turn.tool_hold_max_sec":          c.Turn.ToolHoldMaxSec,
		"turn.approval_hold_max_sec":      c.Turn.ApprovalHoldMaxSec,
		"turn.unknown_max_sec":            c.Turn.UnknownMaxSec,
		"turn.node_lost_release_sec":      c.Turn.NodeLostReleaseSec,
		"turn.auto_enqueue_stable_sec":    c.Turn.AutoEnqueueStableSec,
		"gateway.hold_max_sec":            c.Gateway.HoldMaxSec,
		"gateway.max_body_mb":             c.Gateway.MaxBodyMB,
		"gateway.max_buffered_mb":         c.Gateway.MaxBufferedMB,
		"gateway.retry_after_sec":         c.Gateway.RetryAfterSec,
		"gateway.max_inflight":            c.Gateway.MaxInflight,
		"gateway.read_header_timeout_sec": c.Gateway.ReadHeaderTimeoutSec,
		"monitor.health_interval_sec":     c.Monitor.HealthIntervalSec,
		"monitor.health_timeout_sec":      c.Monitor.HealthTimeoutSec,
		"monitor.health_down_after":       c.Monitor.HealthDownAfter,
		"monitor.health_up_after":         c.Monitor.HealthUpAfter,
		"monitor.health_slow_sec":         c.Monitor.HealthSlowSec,
		"monitor.metrics_interval_sec":    c.Monitor.MetricsIntervalSec,
		"monitor.metrics_timeout_sec":     c.Monitor.MetricsTimeoutSec,
		"monitor.rate_window_sec":         c.Monitor.RateWindowSec,
		"monitor.history_window_min":      c.Monitor.HistoryWindowMin,
		"limits.max_sessions_per_node":    c.Limits.MaxSessionsPerNode,
		"limits.max_queue_length":         c.Limits.MaxQueueLength,
		"limits.max_pane_snapshot_bytes":  c.Limits.MaxPaneSnapshotBytes,
		"retention.requests_days":         c.Retention.RequestsDays,
		"retention.events_days":           c.Retention.EventsDays,
		"retention.gone_sessions_days":    c.Retention.GoneSessionsDays,
		"notify.telegram.min_turn_sec":    c.Notify.Telegram.MinTurnSec,
		"node.scan_interval_sec":          c.Node.ScanIntervalSec,
		"node.pulse_interval_sec":         c.Node.PulseIntervalSec,
		"coordinator.shutdown_grace_sec":  c.Coordinator.ShutdownGraceSec,
		"coordinator.bind_retry_sec":      c.Coordinator.BindRetrySec,
		"coordinator.bind_alert_min":      c.Coordinator.BindAlertMin,
		"coordinator.heartbeat_sec":       c.Coordinator.HeartbeatSec,
		"limits.token_min_len":            c.Limits.TokenMinLen,
		"web.session_ttl_days":            c.Web.SessionTTLDays,
		"web.login_rate_per_min":          c.Web.LoginRatePerMin,
		// v2 (раздел 4.2): новые рабочие ключи.
		"turn.kill_grace_sec":             c.Turn.KillGraceSec,
		"monitor.models_refresh_sec":      c.Monitor.ModelsRefreshSec,
		"monitor.disk_free_min_mb":        c.Monitor.DiskFreeMinMB,
		"monitor.disk_check_sec":          c.Monitor.DiskCheckSec,
		"monitor.safe_probe_sec":          c.Monitor.SafeProbeSec,
		"faults.window_sec":               c.Faults.WindowSec,
		"faults.quarantine_count":         c.Faults.QuarantineCount,
		"faults.quarantine_sec":           c.Faults.QuarantineSec,
		"faults.flap_count":               c.Faults.FlapCount,
		"faults.flap_window_sec":          c.Faults.FlapWindowSec,
		"web.server_metrics_interval_ms":  c.Web.ServerMetricsIntervalMS,
		"web.paste_verify_sec":            c.Web.PasteVerifySec,
		"web.paste_max_kb":                c.Web.PasteMaxKB,
		"web.spawn_ready_sec":             c.Web.SpawnReadySec,
		"web.dirs_max":                    c.Web.DirsMax,
		"web.sse_replay":                  c.Web.SSEReplay,
		"web.sse_clients_max":             c.Web.SSEClientsMax,
		"web.undo_sec":                    c.Web.UndoSec,
		"web.page_size":                   c.Web.PageSize,
		"web.idempotency_ttl_sec":         c.Web.IdempotencyTTLSec,
		"enroll.token_ttl_min":            c.Enroll.TokenTTLMin,
		"enroll.update_retry_min":         c.Enroll.UpdateRetryMin,
		"enroll.selftest_timeout_sec":     c.Enroll.SelftestTimeoutSec,
		"node.offline_after_sec":          c.Node.OfflineAfterSec,
		"node.health_interval_sec":        c.Node.HealthIntervalSec,
		"external.kill_grace_sec":         c.External.KillGraceSec,
		"jobs.heartbeat_sec":              c.Jobs.HeartbeatSec,
		"jobs.heartbeat_timeout_sec":      c.Jobs.HeartbeatTimeoutSec,
		"jobs.wait_max_default_sec":       c.Jobs.WaitMaxDefaultSec,
		"jobs.slots":                      c.Jobs.Slots,
		"notify.alerts.queue_wait_min":    c.Notify.Alerts.QueueWaitMin,
		"notify.alerts.wait_ui_sec":       c.Notify.Alerts.WaitUISec,
		"notify.alerts.prompt_remind_min": c.Notify.Alerts.PromptRemindMin,
		// v0.3.0: Telegram-форум (Этап 1). Списки (targets/allowed_user_ids) —
		// как chat_ids/kinds, через list-механизм; сюда только int-ключи.
		"notify.telegram.queue_wait_warn_sec":    c.Notify.Telegram.QueueWaitWarnSec,
		"notify.telegram.external_hold_warn_sec": c.Notify.Telegram.ExternalHoldWarnSec,
		"retention.audit_days":                   c.Retention.AuditDays,
		"retention.notifications_days":           c.Retention.NotificationsDays,
		"retention.external_days":                c.Retention.ExternalDays,
		"backup.keep":                            c.Backup.Keep,
		"media.probe_many_images":                c.Media.ProbeManyImages,
		// v0.3.9: сторож.
		"watchdog.stuck_sec": c.Watchdog.StuckSec,
	}
	for name, v := range positive {
		if v <= 0 {
			problems = append(problems, name+" должен быть > 0")
		}
	}

	if c.Profiles.Qwen.ModelAlias == "" {
		problems = append(problems, "profiles.qwen.model_alias пуст")
	}
	if c.Node.GPU != "none" && c.Node.GPU != "nvidia" && c.Node.GPU != "amd" {
		problems = append(problems, "node.gpu должен быть none|nvidia|amd")
	}
	if !validClockHM(c.Backup.DailyAtUTC) {
		problems = append(problems, `backup.daily_at_utc должен быть в формате "HH:MM"`)
	}
	// v0.3.6: notify.telegram.kinds — каждый вид в каноническом списке.
	for _, k := range c.Notify.Telegram.Kinds {
		if !model.IsValidNotifyKind(k) {
			problems = append(problems, "notify.telegram.kinds: неизвестный вид "+k)
		}
	}

	// Раздел 4.5: перекрёстные проверки.
	if c.Turn.DoneQuietSec >= c.Dispatch.StartConfirmSec {
		problems = append(problems, "turn.done_quiet_sec должен быть меньше dispatch.start_confirm_sec")
	}
	if c.Turn.DoneStableSec >= c.Dispatch.StartConfirmSec {
		problems = append(problems, "turn.done_stable_sec должен быть меньше dispatch.start_confirm_sec")
	}
	// W13 этап 4: период отправки снимка < snapshot_max_age_sec, иначе снимок
	// устаревает. Период отправки = scan_interval_sec (non-Busy панели) и
	// pulse_interval_sec (Busy-панели).
	if c.Node.ScanIntervalSec >= c.Scheduler.SnapshotMaxAgeSec {
		problems = append(problems, "node.scan_interval_sec должен быть меньше scheduler.snapshot_max_age_sec (иначе снимок устаревает)")
	}
	if c.Node.PulseIntervalSec >= c.Scheduler.SnapshotMaxAgeSec {
		problems = append(problems, "node.pulse_interval_sec должен быть меньше scheduler.snapshot_max_age_sec (иначе снимок устаревает)")
	}

	// Встроенный узел: хост gateway_url = coordinator.bind. Кодеры встроенного
	// узла ходят в шлюз через хост gateway_url, и источником их соединений
	// становится этот адрес; host_ip встроенного узла = coordinator.bind —
	// шлюз сверяет источник с host_ip сессии (remoteIP == sess.HostIP).
	if c.Coordinator.GatewayURL != "" && c.Coordinator.Bind != "" {
		u, err := url.Parse(c.Coordinator.GatewayURL)
		if err != nil {
			problems = append(problems, "coordinator.gateway_url: "+err.Error())
		} else if u.Hostname() != c.Coordinator.Bind {
			problems = append(problems, fmt.Sprintf(
				"coordinator.gateway_url хост(%s) != coordinator.bind(%s)", u.Hostname(), c.Coordinator.Bind))
		}
	}

	maxFirstByte := 0
	maxFirstByteName := ""
	seen := map[string]bool{}
	for i, s := range c.Servers {
		if s.Name == "" {
			problems = append(problems, fmt.Sprintf("servers[%d].name пуст", i))
		} else if !validServerName(s.Name) {
			problems = append(problems, fmt.Sprintf("servers[%d].name %q не соответствует шаблону", i, s.Name))
		} else if seen[s.Name] {
			problems = append(problems, "servers: дублирующееся имя "+s.Name)
		}
		seen[s.Name] = true
		if s.Slots < 1 {
			problems = append(problems, s.Name+": slots < 1")
		}
		if len(s.Accept) == 0 {
			problems = append(problems, s.Name+": accept пуст")
		}
		// v0.3.63: accept — имена уровней единой шкалы (realtime, high,
		// normal, low, batch); «resume» — alias уровня realtime.
		for _, a := range s.Accept {
			if _, ok := model.QueueClassParse(a); !ok {
				problems = append(problems, s.Name+": accept содержит "+a)
			}
		}
		for _, m := range s.InputModalities {
			if m != "image" && m != "video" {
				problems = append(problems, s.Name+": input_modalities содержит "+m)
			}
		}
		if s.Upstreams.OpenAI.URL == "" || s.Upstreams.OpenAI.Model == "" || s.Upstreams.OpenAI.KeyEnv == "" {
			problems = append(problems, s.Name+": upstreams.openai требует url, model и key_env")
		} else if !isAbsoluteHTTPURL(s.Upstreams.OpenAI.URL) {
			problems = append(problems, s.Name+": upstreams.openai.url должен быть абсолютным http/https")
		}
		if s.FirstByteTimeoutSec > maxFirstByte {
			maxFirstByte = s.FirstByteTimeoutSec
			maxFirstByteName = s.Name
		}
	}

	// В.7: инвариант — клиент обязан пережить удержание + первый байт:
	// client_timeout_sec > gateway.hold_max_sec + max(servers[].first_byte_timeout_sec).
	// Нарушение — отрицание (<=), включая равенство. Проверка после слияния
	// с defaults, по максимуму first_byte всех серверов.
	if len(c.Servers) > 0 &&
		c.Profiles.Qwen.ClientTimeoutSec <= c.Gateway.HoldMaxSec+maxFirstByte {
		problems = append(problems, fmt.Sprintf(
			"profiles.qwen.client_timeout_sec(%d) должен быть > gateway.hold_max_sec(%d) + max(servers[].first_byte_timeout_sec) сервера %s(%d) = %d; минимум %d",
			c.Profiles.Qwen.ClientTimeoutSec, c.Gateway.HoldMaxSec,
			maxFirstByteName, maxFirstByte,
			c.Gateway.HoldMaxSec+maxFirstByte, c.Gateway.HoldMaxSec+maxFirstByte+1))
	}

	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", ErrInvalid, strings.Join(problems, "; "))
	}
	return nil
}

// serverNameRe — шаблон имени сервера (v2 раздел 3.4).
var serverNameRe = regexp.MustCompile(serverNamePattern)

// validServerName — имя соответствует шаблону раздела 3.4.
func validServerName(s string) bool { return serverNameRe.MatchString(s) }

// validClockHM — строка в формате "HH:MM" с валидными часами и минутами.
func validClockHM(s string) bool {
	parts := strings.Split(s, ":")
	if len(parts) != timeFieldsInHM {
		return false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return false
	}
	return h >= 0 && h < hoursPerDay && m >= 0 && m < minutesPerHour
}

// isAbsoluteHTTPURL — абсолютный URL с схемой http или https.
func isAbsoluteHTTPURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

// ParseCIDRs разбирает список CIDR.
func ParseCIDRs(list []string) ([]*net.IPNet, error) {
	out := make([]*net.IPNet, 0, len(list))
	for _, s := range list {
		_, ipnet, err := net.ParseCIDR(s)
		if err != nil {
			return nil, fmt.Errorf("некорректный CIDR %q: %v", s, err)
		}
		out = append(out, ipnet)
	}
	return out, nil
}

// BindInCIDRs — входит ли адрес в один из CIDR.
func BindInCIDRs(bind string, cidrs []*net.IPNet) bool {
	ip := net.ParseIP(bind)
	if ip == nil {
		return false
	}
	for _, c := range cidrs {
		if c.Contains(ip) {
			return true
		}
	}
	return false
}

// ValidateBind — запуск serve отклоняется, если bind вне allow_cidrs (ТЗ раздел 13).
func (c *Config) ValidateBind() error {
	if c.Coordinator.Bind == "" {
		return fmt.Errorf("%w: coordinator.bind пуст", ErrInvalid)
	}
	cidrs, err := ParseCIDRs(c.Coordinator.AllowCIDRs)
	if err != nil {
		return err
	}
	if !BindInCIDRs(c.Coordinator.Bind, cidrs) {
		return fmt.Errorf("%w: coordinator.bind %s не входит ни в один CIDR из coordinator.allow_cidrs",
			ErrInvalid, c.Coordinator.Bind)
	}
	return nil
}

// IsLoopback — петлевой ли IP-адрес (раздел 2.1 v2).
func IsLoopback(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.IsLoopback()
}

// ValidateWeb — запуск serve отклоняется, если веб-слушатель не петлевой
// (раздел 2.1 v2: заголовкам Tailscale-User-* можно доверять только через
// единственное петлевое отверстие tailscale serve).
func (c *Config) ValidateWeb() error {
	if c.Web.Bind == "" {
		return fmt.Errorf("%w: web.bind пуст", ErrInvalid)
	}
	if !IsLoopback(c.Web.Bind) {
		return fmt.Errorf("%w: web.bind %s не петлевой (веб — только через tailscale serve)",
			ErrInvalid, c.Web.Bind)
	}
	return nil
}

// ValidateToken — пустой или короче limits.token_min_len токен (v2 раздел 16):
// serve не стартует. token — значение из env (token_env).
func (c *Config) ValidateToken(token string) error {
	if token == "" {
		return fmt.Errorf("%w: токен оператора пуст — локальный режим запрещён", ErrInvalid)
	}
	if len(token) < c.Limits.TokenMinLen {
		return fmt.Errorf("%w: токен короче limits.token_min_len (%d)",
			ErrInvalid, c.Limits.TokenMinLen)
	}
	return nil
}

// ExpandPath раскрывает "~" в начале пути.
func ExpandPath(p string) (string, error) {
	if !strings.HasPrefix(p, "~") {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, strings.TrimPrefix(p, "~")), nil
}

// DBPath — абсолютный путь к файлу БД.
func (c *Config) DBPath() (string, error) {
	return ExpandPath(c.Coordinator.DBPath)
}
