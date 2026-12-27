// Package proto — JSON-сообщения канала узла (разделы 13/15.5 ТЗ).
//
// Каждое сообщение несёт поля type и proto. Текущая мажорная версия — 2;
// координатор принимает N и N−1 (совместимость), hello несёт features.
package proto

import (
	"fmt"
	"strings"
	"time"
)

// Коды result в reply (разделы 7/8 ТЗ).
const (
	ResSent        = "SENT"
	ResAlreadyBusy = "ALREADY_BUSY"
	ResPaneGone    = "PANE_GONE"
	ResPaneWaitUI  = "PANE_WAIT_UI"
	ResPaneChanged = "PANE_CHANGED"
	ResEmptyInput  = "EMPTY_INPUT"
	ResBadKeys     = "BAD_KEYS"
	ResDrain       = "DRAIN"

	// Ввод в панель (раздел 13.1 ТЗ, v2).
	ResPasted          = "PASTED"
	ResPasteMismatch   = "PASTE_MISMATCH"
	ResPasteSubmitted  = "PASTE_SUBMITTED"
	ResApproved        = "APPROVED"
	ResApproveNoEffect = "APPROVE_NO_EFFECT"

	// proto 2: сессии, обновление, каталоги (разделы 13.2/13.5/14.2 ТЗ, v2).
	ResSpawned               = "SPAWNED"
	ResNameInUse             = "NAME_IN_USE"
	ResTmuxSessionExists     = "TMUX_SESSION_EXISTS"
	ResAgentNotFound         = "AGENT_NOT_FOUND"
	ResRespawned             = "RESPAWNED"
	ResDirForbidden          = "DIR_FORBIDDEN"
	ResDirNotFound           = "DIR_NOT_FOUND"
	ResTestDirsNotConfigured = "TEST_DIRS_NOT_CONFIGURED"
	ResDirRequired           = "DIR_REQUIRED"
	ResPrecheckFailed        = "PRECHECK_FAILED" // W13 этап 7: предпроверка (409)
	ResKilled                = "KILLED"
	ResProcessChanged        = "PROCESS_CHANGED"
	ResProcessGone           = "PROCESS_GONE"
	ResUpdated               = "UPDATED"
	ResUpdateFailed          = "NODE_UPDATE_FAILED"
	// W12 (ТЗ 14): защита self-update. Noop — целевая версия = текущей (узел
	// ничего не делает и не перезапускается). Refused — откат без downgrade=true
	// или версия скачанного бинарника ≠ ожидаемой.
	ResUpdateNoop    = "UPDATE_NOOP"
	ResUpdateRefused = "UPDATE_REFUSED"
	ResUninstalled   = "UNINSTALLED"
	ResAgentExit     = "AGENT_EXIT"

	// adopt (8.3 X1): «Перезапустить под runpilot» — панель принята в управление.
	ResAdopted = "ADOPTED"
	ResNotIdle = "NOT_IDLE"
	ResManaged = "MANAGED"

	// restore (v0.3.68, ТЗ 1.8): «Восстановить» — живой кодер со своим sid
	// (метка @runpilot_sid возвращена, процесс не перезапускался); у кодера
	// чужой адрес шлюза; qwen_session_id пуст и запись разговора не выбрана
	// (Detail/Chats — записи разговоров каталога).
	ResRestored       = "RESTORED"
	ResPaneForeign    = "PANE_FOREIGN"
	ResContextUnknown = "CONTEXT_UNKNOWN"

	// read_report_file (ТЗ Relay §6.2): файл вне каталога / не .md / сверх лимита.
	ResPathForbidden = "PATH_FORBIDDEN"
	ResExtForbidden  = "EXT_FORBIDDEN"
	ResTooLarge      = "TOO_LARGE"

	// gpu_power_limit (v0.3.30): узел применил / отклонил ограничение
	// мощности GPU (Detail — текст ошибки nvidia-smi при отклонении).
	ResGPUPowerSet    = "GPU_POWER_SET"
	ResGPUPowerFailed = "GPU_POWER_FAILED"

	// vllm_control (фаза 1): узел выполнил команду скрипта vllm / отклонил
	// (Detail — текст ошибки скрипта при отклонении).
	ResVllmOK     = "VLLM_OK"
	ResVllmFailed = "VLLM_FAILED"
)

// Статусы сканирования сокета (v0.3.68, ТЗ 1.6) — результат list-panes
// каждого сокета в первом полном списке панелей (Msg.SocketScans):
// "ok" — успех; "no_server" — сервера tmux этого сокета нет (панели
// гибнут вместе с сервером); "error" — ошибка (панели сохранены — их
// живость неизвестна). Узел старой версии поле не шлёт (nil) —
// координатор отсутствию панели не доверяет.
const (
	SocketScanOK       = "ok"
	SocketScanNoServer = "no_server"
	SocketScanError    = "error"
)

// TestSessionPrefixes — префиксы имён тестовых сессий (единый источник).
var TestSessionPrefixes = []string{"acc-", "test-", "diag-", "hold-", "a4-"}

// IsTestSessionName — имя похоже на тестовую сессию (по префиксу).
func IsTestSessionName(name string) bool {
	for _, p := range TestSessionPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// Kind — значения поля type.
type Kind string

const (
	// Узел → координатор.
	KindHello        Kind = "hello"
	KindPanes        Kind = "panes"
	KindPane         Kind = "pane"
	KindPaneGone     Kind = "pane_gone"
	KindGPU          Kind = "gpu"
	KindReply        Kind = "reply"
	KindAgentExit    Kind = "agent_exit"
	KindNodeHealth   Kind = "node_health"
	KindDirs         Kind = "dirs"
	KindUpdateStatus Kind = "update_status"
	KindExternal     Kind = "external_process"
	KindUnmanaged    Kind = "unmanaged_panes"
	// v0.3.0 этап 3: узел читает у локального прокси запросы в работе и их
	// абонентов (model=- — пробы/health, не абонент) → карточка сервера.
	KindProxyLoad Kind = "proxy_load"
	// v0.3.68 (ТЗ 2.3): состояние модели по факту — узел с gpu_server
	// сообщает LOADED/LOADING/UNLOADED/UNKNOWN; источник истины — факт, а не
	// последняя команда (загрузка/выгрузка командой vllm видна так же, как из
	// веба).
	KindModelFact Kind = "model_fact"
	// EXEC-корень мёртв без finish (kill -9/падение): узел хоста сообщил, что
	// PID корня исчез или время старта не совпало (SID + PID). Координатор
	// снимает аренду + ведёт сессию в GONE (T17: слот свободен ≤ 3 с).
	KindExecRootDead Kind = "exec_root_dead"

	// Координатор → узел.
	KindDispatch      Kind = "dispatch"
	KindSendKeys      Kind = "send_keys"
	KindCapture       Kind = "capture"
	KindPaste         Kind = "paste"
	KindApprove       Kind = "approve"
	KindCompress      Kind = "compress"
	KindSetStatus     Kind = "set_status"
	KindSetSummary    Kind = "set_summary"
	KindDrain         Kind = "drain"
	KindSpawn         Kind = "spawn"
	KindRespawn       Kind = "respawn"
	KindKillSession   Kind = "kill_session"
	KindReleasePane   Kind = "release_pane"
	KindKillProcess   Kind = "kill_process"
	KindListDirs      Kind = "list_dirs"
	KindCheckSettings Kind = "check_settings" // doctor: проверка ~/.qwen/settings.json узла
	KindUpdate        Kind = "update"
	KindUninstall     Kind = "uninstall"
	KindConfig        Kind = "config"
	KindExecRoots     Kind = "exec_roots" // EXEC-корни (PID+время старта+sid) узлу
	KindAdopt         Kind = "adopt"
	// restore (v0.3.68, ТЗ 1.8): «Восстановить» — GONE-сессия или сессия
	// HOLD(AGENT_EXITED) возвращается под управление тем же sid, именем,
	// приоритетом и настройками (панель та же: метка + system-settings без
	// перезапуска живого кодера, либо respawn с --resume).
	KindRestore Kind = "restore"
	// kill_coder_pane (v0.3.8): «Завершить» — убить кодера UNMANAGED-панели
	// (каталог удалён): узел находит PID кодера в дереве панели и шлёт TERM.
	KindKillCoderPane Kind = "kill_coder_pane"
	// gpu_power_limit (v0.3.30): ограничение мощности GPU на машине сервера —
	// nvidia-smi запускается узлом (карты живут не на координаторе).
	KindGPUPowerLimit Kind = "gpu_power_limit"
	// vllm_control (фаза 1 объединения RunPilot и скрипта vllm, владелец
	// 2026-12-14): узел управляет моделью сервера скриптом
	// /usr/local/bin/vllm (профили, старт/стоп, autostop, статус). Профиль
	// узел валидирует по локальному config.yaml, минуты autostop — диапазоном:
	// аргументы не берутся с координатора как есть (раздел 10 ТЗ).
	KindVllmControl Kind = "vllm_control"
	// executor_rights (v0.3.71, ТЗ 2.2): права узла-исполнителя — узел с
	// gpu_server проверяет доступ к docker, запись в каталог состояния vllm,
	// sudo -n nvidia-smi и NOPASSWD-правило для vllm-autostop; результат
	// уходит координатору (при подключении, раз в час и после отказа команды).
	KindExecutorRights Kind = "executor_rights"

	// Связь с оркестратором (ТЗ Relay, раздел 2). turn_report — разобранный
	// последний ход; read_report_file — содержимое .md-файла сессии.
	KindTurnReport     Kind = "turn_report"
	KindReadReportFile Kind = "read_report_file"
	// dialog_answer (ТЗ Relay §12.2): шаги диалога вопроса (клавиши/вставка).
	KindDialogAnswer Kind = "dialog_answer"
)

// Все значения type протокола (для валидации входящих сообщений).
var AllKinds = map[Kind]bool{
	KindHello: true, KindPanes: true, KindPane: true, KindPaneGone: true, KindGPU: true,
	KindReply: true, KindAgentExit: true, KindNodeHealth: true, KindDirs: true,
	KindUpdateStatus: true, KindExternal: true, KindUnmanaged: true, KindProxyLoad: true,
	KindModelFact: true,
	KindExecRootDead: true,
	KindDispatch:     true, KindSendKeys: true, KindCapture: true,
	KindPaste: true, KindApprove: true, KindCompress: true,
	KindSetStatus: true, KindSetSummary: true, KindDrain: true,
	KindSpawn: true, KindRespawn: true, KindKillSession: true, KindReleasePane: true,
	KindKillProcess: true, KindListDirs: true, KindCheckSettings: true,
	KindUpdate: true, KindUninstall: true,
	KindConfig: true, KindExecRoots: true, KindAdopt: true, KindRestore: true,
	KindKillCoderPane: true, KindGPUPowerLimit: true, KindVllmControl: true,
	KindExecutorRights: true,
	KindTurnReport: true, KindReadReportFile: true, KindDialogAnswer: true,
}

// Msg — одно сообщение канала узла. Поля, не относящиеся к type,
// отсутствуют в JSON (omitempty).
type Msg struct {
	Type  Kind `json:"type"`
	Proto int  `json:"proto"`

	// hello
	Host   string `json:"host,omitempty"`
	HostIP string `json:"host_ip,omitempty"`
	// OsUser — пользователь ОС узла (user.Current). Идентичность узла =
	// host:os_user — два узла с одним host и разными os_user сосуществуют.
	OsUser          string `json:"os_user,omitempty"`
	RUNPILOTVersion string `json:"runpilot_version,omitempty"`
	TmuxVersion     string `json:"tmux_version,omitempty"`
	// TmuxBin — путь к tmux-бинарнику узла (node.tmux_bin, v0.3.2). Веб строит
	// команду «Подключиться снаружи» (ssh + tmux attach) с этим бинарником.
	TmuxBin  string   `json:"tmux_bin,omitempty"`
	OS       string   `json:"os,omitempty"`
	Sockets  []string `json:"sockets,omitempty"`
	Features []string `json:"features,omitempty"` // proto 2: spawn/paste/pty/update/external/agent_run
	// TestDirs — разрешённые каталоги тестовых сессий (node.tests.allowed_dirs)
	// для проверки координатором (до диспатча).
	TestDirs []string `json:"test_dirs,omitempty"`
	// GpuServer — gpu_server узла (node.gpu_server): имя GPU-сервера, который
	// обслуживает узел. Координатор выбирает по нему узла-исполнителя vllm-
	// команд сервера (ТЗ v0.3.68 3.2). Узлы без gpu_server поле не шлют.
	GpuServer string `json:"gpu_server,omitempty"`

	// panes
	Panes []Pane `json:"panes,omitempty"`
	// SocketScans — результат сканирования каждого сокета вместе с полным
	// списком панелей (v0.3.68, ТЗ 1.6): сокет → статус SocketScan*.
	SocketScans map[string]string `json:"socket_scans,omitempty"`

	// external_process (8.2): внешние кодеры вне tmux/runpilot.
	Externals []ExternalProc `json:"externals,omitempty"`

	// exec_roots: EXEC-корни сессий (PID+время старта+sid) координатор → узел
	// (правило «кодер вне очереди»): кодер управляем, если потомок PID и время
	// старта корневого процесса совпадает с сохранённым.
	ExecRoots []ExecRoot `json:"exec_roots,omitempty"`

	// unmanaged_panes (8.3 X1): панели с кодером без @runpilot_sid (полный список
	// каждого цикла; пустой список тоже шлётся — координатор сверяет живое).
	Unmanaged []UnmanagedPane `json:"unmanaged,omitempty"`

	// pane
	Pane *Pane `json:"pane,omitempty"`

	// gpu (Э6)
	Server string    `json:"server,omitempty"`
	Cards  []GPUCard `json:"cards,omitempty"`

	// gpu_power_limit (v0.3.30): ватты ограничения мощности; 0 — сброс
	// к дефолтным лимитам карт (узел опрашивает их и применяет покарточно).
	GPUPowerWatts int `json:"gpu_power_watts,omitempty"`

	// vllm_control (фаза 1): действие (status/start/stop/autostop), профиль
	// для start, минуты простоя autostop (0 — выключить). Ответ узла
	// (status): VllmProfiles — профили config.yaml, VllmActive — активный,
	// VllmStatus — вывод скрипта status.
	VllmAction   string   `json:"vllm_action,omitempty"`
	VllmProfile  string   `json:"vllm_profile,omitempty"`
	VllmMinutes  int      `json:"vllm_minutes,omitempty"`
	VllmProfiles []string `json:"vllm_profiles,omitempty"`
	VllmActive   string   `json:"vllm_active,omitempty"`
	VllmStatus   string   `json:"vllm_status,omitempty"`
	// Фаза 2: дисплей autostop — VllmAutostopMinutes (минуты из флага
	// /run/vllm-autostop/enabled; 0 — выключен), VllmAutostopService —
	// состояние vllm-autostop.service (active/inactive/failed/unknown).
	VllmAutostopMinutes int    `json:"vllm_autostop_minutes,omitempty"`
	VllmAutostopService string `json:"vllm_autostop_service,omitempty"`
	// Предложение C: телеметрия autostop — VllmLastRequestTs — unix-время
	// последнего POST (инференса) в access.log гейта узла (0 — нет данных);
	// обратный отсчёт до выключения UI считает по минутам простоя.
	VllmLastRequestTs int64 `json:"vllm_last_request_ts,omitempty"`

	// proxy_load (v0.3.0 этап 3 / v0.3.1): нагрузка прокси из /metrics.
	// InFlight — vllm:num_requests_running; External — vllm:num_requests_waiting.
	// Tenants — «последние клиенты» из access.log (model=<alias>, кроме model=-).
	InFlight int      `json:"in_flight,omitempty"`
	External int      `json:"external,omitempty"`
	Tenants  []string `json:"tenants,omitempty"`

	// model_fact (v0.3.68, ТЗ 2.3): состояние модели сервера по факту —
	// VllmModelState (LOADED/LOADING/UNLOADED/UNKNOWN) и VllmModelDetail —
	// пояснение для страницы сервера («апстрим не отвечает», текст ошибки
	// docker). Механика сервера — m.Server (имя сервера узла).
	VllmModelState string `json:"vllm_model_state,omitempty"`
	VllmModelDetail string `json:"vllm_model_detail,omitempty"`

	// executor_rights (v0.3.71, ТЗ 2.2): права узла-исполнителя.
	// RightsMissing — имена недостающих прав (пусто — все на месте;
	// имена — node.Right*); RightsDetail — пояснение (тексты ошибок проверок);
	// RightsSudoers — готовая строка sudoers для недостающих sudo-прав
	// (ТЗ 2.3: уведомление с готовой строкой; пусто — sudo-права на месте).
	// Механика сервера — m.Server (gpu_server узла).
	RightsMissing []string `json:"rights_missing,omitempty"`
	RightsDetail  string   `json:"rights_detail,omitempty"`
	RightsSudoers string   `json:"rights_sudoers,omitempty"`
	// RightsReasons — причина отказа по каждому недостающему праву
	// (v0.3.71 ТЗ 3.4: «права — по строке на каждое, с причиной отказа»):
	// имя права (node.Right*) → текст ошибки проверки; у прав на месте
	// ключа нет.
	RightsReasons map[string]string `json:"rights_reasons,omitempty"`

	// reply
	CmdID  string `json:"cmd_id,omitempty"`
	Result string `json:"result,omitempty"`
	Detail string `json:"detail,omitempty"`

	// screen (ANSI-снимок, раздел 15.4 ТЗ): размеры панели
	Cols int `json:"cols,omitempty"`
	Rows int `json:"rows,omitempty"`

	// dispatch
	SID           string `json:"sid,omitempty"`
	PaneID        string `json:"pane_id,omitempty"`
	Mode          string `json:"mode,omitempty"`
	ExpectHash    uint64 `json:"expect_hash,omitempty"`
	ResumeText    string `json:"resume_text,omitempty"`
	LaunchCommand string `json:"launch_command,omitempty"`

	// send_keys
	Keys []string `json:"keys,omitempty"`

	// capture
	Lines int `json:"lines,omitempty"`

	// set_status / set_summary / paste (текст)
	Text string `json:"text,omitempty"`

	// paste: отправить submit-клавишу после вставки (compress)
	SubmitAfter bool `json:"submit_after,omitempty"`

	// drain
	On bool `json:"on,omitempty"`

	// spawn / respawn (13.2/13.5): name/dir/env/args; respawn добавляет pane_id.
	Name string            `json:"name,omitempty"`
	Dir  string            `json:"dir,omitempty"`
	Env  map[string]string `json:"env,omitempty"`
	Args []string          `json:"args,omitempty"`
	// Agent — агент спавна (только qwen). Узел валидирует: неизвестный →
	// AGENT_NOT_FOUND. Пусто = qwen (дефолт).
	Agent string `json:"agent,omitempty"`
	// QwenSessionID — UUIDv4 (ТЗ Relay §3): --session-id / --resume / --chat-recording.
	QwenSessionID string `json:"qwen_session_id,omitempty"`
	// Fresh — «Начать заново» (v0.3.68, ТЗ 1.9, adopt): respawn без --resume
	// (новый разговор). Ложь/пусто — «Сохранить контекст» (дефолт):
	// идентификатор берётся из QwenSessionID.
	Fresh bool `json:"fresh,omitempty"`
	// Test — тестовая сессия (v0.3.2): каталог из node.tests.allowed_dirs,
	// сокет node.tests.socket (никогда default).
	Test bool `json:"test,omitempty"`

	// turn_report / read_report_file (ТЗ Relay §2). Path — файл отчёта.
	Path string `json:"path,omitempty"`
	// Ответ turn_report: разобранный последний ход.
	TurnReport *TurnReport `json:"turn_report,omitempty"`

	// dialog_answer (ТЗ Relay §12.2): шаги диалога вопроса.
	DialogSteps []DialogStep `json:"dialog_steps,omitempty"`

	// list_dirs / dirs (13.2): префикс автодополнения и список каталогов.
	Prefix string   `json:"prefix,omitempty"`
	Dirs   []string `json:"dirs,omitempty"`
	// Home — домашний каталог пользователя узла (default-каталог формы
	// «Новая сессия», определяет узел).
	Home string `json:"home,omitempty"`

	// kill_process (6.7/8.2): цель сигнала. KProcUID/KProcExe — сверка
	// идентичности процесса узлом (UID+cmdline+start_time, иначе PROCESS_CHANGED).
	PID       int    `json:"pid,omitempty"`
	StartTime int64  `json:"start_time,omitempty"`
	Signal    string `json:"signal,omitempty"`
	KProcUID  int    `json:"kproc_uid,omitempty"`
	KProcExe  string `json:"kproc_exe,omitempty"`

	// capture (proto 2): просить ANSI-снимок.
	Ansi bool `json:"ansi,omitempty"`

	// update / uninstall / config (14.2/5.3/14.4).
	Version string `json:"version,omitempty"`
	URL     string `json:"url,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	// BuildTime — commit timestamp (vcs.time, unix-сек) бинарника, который
	// ставит координатор. Узел сверяет со своим: target < current → откат,
	// допускается только при Downgrade=true. 0 — неизвестен (e2e без git).
	BuildTime int64 `json:"build_time,omitempty"`
	// Downgrade — явное разрешение отката на более старую версию (W12, ТЗ 14).
	Downgrade    bool     `json:"downgrade,omitempty"`
	ProjectRoots []string `json:"project_roots,omitempty"`
	// config (W9 доп-3c): эндпоинт qwen code — узел приводит
	// ~/.qwen/settings.json в порядок (selectedType=openai, нет
	// modelProviders с id=model_alias), чтобы окружение сессии
	// OPENAI_BASE_URL шлюза не перебивалось собственным конфигом qwen.
	ModelAlias string `json:"model_alias,omitempty"`
	GatewayURL string `json:"gateway_url,omitempty"`
	// item 3: размер контекста модели (min по серверам из /v1/models) — узел
	// пишет его в settings.model.generationConfig.contextWindowSize, чтобы
	// qwen объявлял реальный контекст, а не гадание по имени (1000k).
	ContextWindow int `json:"context_window,omitempty"`
	// W15 этап 3: входные модальности пула (пересечение input_modalities всех
	// серверов) — узел пишет в settings.model.generationConfig.modalities
	// ({"image":bool,"video":bool}), чтобы qwen разрешал read_file медиа.
	InputModalities []string `json:"input_modalities,omitempty"`

	// node_health (14.4): {tmux_version, qwen_path, qwen_version,
	// disk_free_mb, time}. TmuxVersion/QwenPath/QwenVersion/DiskFreeMB — те же
	// поля, что и hello (tmux_version пуст — tmux нет, N9).
	DiskFreeMB  int    `json:"disk_free_mb,omitempty"`
	QwenPath    string `json:"qwen_path,omitempty"`
	QwenVersion string `json:"qwen_version,omitempty"`
	// N10: время узла (ms epoch) для индикации расхождения с часами координатора.
	NodeTimeMS int64 `json:"node_time_ms,omitempty"`

	// agent_exit (7.3, C1): код завершения кодера из @runpilot_exit (0 — штатно,
	// >128 — сигнал; узел парсит опцию панели). SID — из @runpilot_sid.
	ExitCode int `json:"exit_code,omitempty"`

	// TmuxSession — имя tmux-сессии (spawn/kill/approve: сверка панели);
	// Socket — сокет tmux узла. (ПТЯ-канал убран в v0.3.0 Этап 2.)
	TmuxSession string `json:"tmux_session,omitempty"`
	Socket      string `json:"socket,omitempty"`

	// Chats — записи разговоров каталога сессии (ответ restore при
	// CONTEXT_UNKNOWN, ТЗ 1.8): файл, время изменения (unix), размер.
	Chats []ChatRecord `json:"chats,omitempty"`
}

// ChatRecord — запись разговора каталога сессии (CONTEXT_UNKNOWN, ТЗ 1.8):
// <qwen_home>/projects/<каталог с / → ->/chats/<uuid>.jsonl.
type ChatRecord struct {
	File  string `json:"file"`  // имя файла (uuid.jsonl)
	MTime int64  `json:"mtime"` // unix-время изменения
	Size  int64  `json:"size"`  // размер, байт
}

// Pane — состояние управляемой панели (node → coordinator).
type Pane struct {
	PaneID       string `json:"pane_id"`
	SID          string `json:"sid,omitempty"`
	State        string `json:"state"`
	Hash         uint64 `json:"hash"`
	StableSince  string `json:"stable_since"` // RFC3339, часы узла
	InputEmpty   bool   `json:"input_empty"`
	AgentVersion string `json:"agent_version,omitempty"`
	// Терминал (13.4 ТЗ): tmux-сессия и сокет панели — для pty_open.
	Session string `json:"tmux_session,omitempty"`
	Socket  string `json:"socket,omitempty"`
	// CaptureFailed — «снимок не получен»: capture-pane не удался
	// (State=UNKNOWN). ТЗ v0.3.71 4.1: причина несётся на КАЖДОМ
	// снимке-сбое — координатор различает «снимок не получен» и
	// «экран не распознан» (capture удался, состояние UNKNOWN без
	// признака). Событие capture_failed (KindNotify) и уведомление
	// CAPTURE_FAILED координатор пишет один раз на серию (N подряд).
	// CaptureErr — текст ошибки tmux.
	CaptureFailed bool   `json:"capture_failed,omitempty"`
	CaptureErr    string `json:"capture_err,omitempty"`
	// AgentExit — код завершения кодера в панели (@runpilot_exit, 7.3 C1);
	// пусто — кодер жив. v0.3.68 (ТЗ 1.3 строка 7): «кодера нет, терминал
	// жив» — координатор по непустому маркеру в полном списке ставит
	// HOLD(AGENT_EXITED) сессии HOLD(NODE_LOST).
	AgentExit string `json:"agent_exit,omitempty"`
}

// GPUCard — карта из телеметрии (Э6).
type GPUCard struct {
	Index       int `json:"index"`
	UtilPercent int `json:"util_percent"`
	TempC       int `json:"temp_c"`
	PowerW      int `json:"power_w"`
	// PowerLimitW — фактический лимит мощности карты (power.limit;
	// v0.3.71 ТЗ 3.4 «Технические данные»: задано и фактически по каждой
	// карте). 0 — нет данных (например, телеметрия rocm-smi без лимита).
	PowerLimitW int `json:"power_limit_w"`
}

// ExternalProc — внешний кодер вне tmux/runpilot (8.2 ТЗ). Node шлёт source
// (цепочка родителей) и OpenAIBaseURL из /proc environ; координатор по ним
// выводит target (gateway:<sid> / server:<name> / unknown). Значения аргументов
// не сохраняются (R5) — только exe и имена флагов.
type ExternalProc struct {
	PID           int      `json:"pid"`
	PPID          int      `json:"ppid"`
	UID           int      `json:"uid"`
	StartSec      int64    `json:"start_sec"` // etimes (секунд с запуска)
	Exe           string   `json:"exe"`
	Flags         []string `json:"flags,omitempty"`
	Source        string   `json:"source"` // cron|systemd|sshd|tmux|other
	OpenAIBaseURL string   `json:"openai_base_url,omitempty"`
	CWD           string   `json:"cwd,omitempty"` // readlink /proc/<pid>/cwd (для команды перезапуска)
}

// ExecRoot — EXEC-корень сессии (PID процесса runpilot exec + время его
// старта, поле 22 /proc/<pid>/stat + sid). Кодекс правила «кодер вне очереди»:
// кодер управляем, если он потомок PID и время старта корневого процесса
// совпадает с Starttime (защита от переиспользования PID).
type ExecRoot struct {
	PID       int    `json:"pid"`
	Starttime int64  `json:"start_time"`
	SID       string `json:"sid"`
	PGID      int    `json:"pgid,omitempty"` // PGID кодера (kill -PGID SIGKILL)
}

// UnmanagedPane — панель с кодером, запущенным не через runpilot (8.3 X1):
// кандидат на «Перезапустить под runpilot» (adopt). Session/Dir — для карточки
// в вебе; Cmd — текущая команда панели.
type UnmanagedPane struct {
	PaneID  string `json:"pane_id"`
	Session string `json:"session"`
	Dir     string `json:"dir,omitempty"`
	Cmd     string `json:"cmd,omitempty"`
	Socket  string `json:"socket,omitempty"`
	// v0.3.8: окно/панель для команды «Подключиться снаружи» (multi-window →
	// attach -t '<сессия>:<окно>.<панель>').
	Window    int `json:"window,omitempty"`
	PaneIndex int `json:"pane_index,omitempty"`
	// CWDDeleted — cwd кодера удалён (/proc/<pid>/cwd → «(deleted)»): веб
	// показывает «каталог удалён» и кнопку «Завершить» вместо «Перезапустить».
	CWDDeleted bool `json:"cwd_deleted,omitempty"`
	// OsUser/TmuxBin — настройки узла для команды «Подключиться снаружи»
	// (ssh os_user@host "<tmux_bin> -L <socket> attach -t …").
	OsUser  string `json:"os_user,omitempty"`
	TmuxBin string `json:"tmux_bin,omitempty"`
	// v0.3.68 (ТЗ 1.9, дефект 3): sid из адреса шлюза кодера
	// (<base>/s/<sid>/v1) — если он принадлежит завершённой сессии,
	// «Перезапустить под runpilot» выполняет restore вместо adopt.
	// Пусто = кодер не за шлюзом (или кодера в панели нет).
	GatewaySID string `json:"gateway_sid,omitempty"`
	// ResumeID — uuid после --resume в командной строке кодера (идентификатор
	// «Сохранить контекст», ТЗ 1.9). Пусто = аргумента нет.
	ResumeID string `json:"resume_id,omitempty"`
}

// TurnReport — разобранный последний ход (ТЗ Relay §2/§6). Узел → координатор.
type TurnReport struct {
	Source   string          `json:"source"` // recording | terminal
	Found    bool            `json:"found"`
	Report   string          `json:"report,omitempty"`
	Files    []ReportFile    `json:"files,omitempty"`
	Question *ReportQuestion `json:"question,omitempty"`
}

// ReportFile — .md-файл хода (путь + размер).
type ReportFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// ReportQuestion — аргументы неотвеченного ask_user_question.
type ReportQuestion struct {
	Questions []ReportQuestionItem `json:"questions"`
}

// ReportQuestionItem — один вопрос.
type ReportQuestionItem struct {
	Question    string         `json:"question"`
	Options     []ReportOption `json:"options,omitempty"`
	MultiSelect bool           `json:"multi_select,omitempty"`
}

// ReportOption — вариант ответа.
type ReportOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// DialogStep — один шаг диалога вопроса (ТЗ Relay §12.2).
// Key — клавиша из dialog_keys (Up/Down/Enter/Space/Tab); Paste — текст
// для вставки (свободный вариант); Expected — ожидаемая выделенная строка
// после шага (проверка по dialog_selected_regex, пусто — без проверки).
type DialogStep struct {
	Key      string `json:"key,omitempty"`
	Paste    string `json:"paste,omitempty"`
	Expected string `json:"expected,omitempty"`
}

// New — сообщение с корректной версией.
func New(kind Kind) Msg { return Msg{Type: kind, Proto: Version} }

// PaneOf — обёртка для сообщений pane.
func PaneOf(p Pane) Msg {
	m := New(KindPane)
	m.Pane = &p
	return m
}

// Acceptable — верна ли мажорная версия для координатора Version
// (совместимость: N принимает N и N−1; при N=1 допустима только 1).
func Acceptable(p int) bool {
	return p == Version || p == Version-1
}

// Valid — type из известного набора.
func (m Msg) Valid() error {
	if !AllKinds[m.Type] {
		return fmt.Errorf("proto: неизвестный type %q", m.Type)
	}
	if m.Proto != Version {
		return fmt.Errorf("proto: неизвестная версия %d", m.Proto)
	}
	return nil
}

// StableSince — RFC3339-запись времени для поля stable_since
// (RFC3339Nano: с дробной секундой, иначе задержка снимка
// квантуется до секунды и приёмочный замер по received_at
// теряет точность).
func StableSince(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
