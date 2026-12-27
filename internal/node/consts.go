// Package node — константы (таблица R2): периоды, буферы, поля, схемы.
package node

import "time"

const (
	// gpuTimeoutSec — таймаут на одну команду GPU (не порог ТЗ).
	gpuTimeoutSec = 10

	// binVersionTimeoutSec — таймаут <bin> version (W12: сверка версии при self-update).
	binVersionTimeoutSec = 10

	// scanCallTimeoutSec — таймаут одного вызова tmux list-panes / ps /
	// capture-pane в скан-цикле (v0.3.68, ТЗ 1.6): зависший вызов —
	// «ошибка» этого сокета, цикл не блокируется.
	scanCallTimeoutSec = 10

	// binFilePerm — права загруженного бинарника self-update (14.2): исполняемый.
	binFilePerm = 0o755

	// systemSettingsDirPerm / systemSettingsFilePerm — права per-сессии
	// system-settings.json (W15 этап 3): каталог 0700, файл 0600.
	systemSettingsDirPerm  = 0o700
	systemSettingsFilePerm = 0o600

	// scanInitBuf — начальный буфер сканера (64 KiB).
	scanInitBuf = 64 * 1024
	// procScanMaxBuf — макс. буфер processTable (4 MiB).
	procScanMaxBuf = 4 * 1024 * 1024
	// paneScanMaxBuf — макс. буфер parsePanes (1 MiB).
	paneScanMaxBuf = 1024 * 1024
	// psLeadingFields — число ведущих полей ps-строки (pid, ppid, uid, etimes).
	psLeadingFields = 4
	// psField* — позиции полей ps-строки (pid, ppid, uid, etimes, args…).
	psFieldUID    = 2
	psFieldEtimes = 3

	// Имена процессов-источников для классификации source (8.2 ТЗ):
	// цепочка родителей до PID 1, первое совпадение.
	procRootPID    = 1
	sourceCron     = "cron"
	sourceSystemd  = "systemd"
	sourceSshd     = "sshd"
	sourceTmux     = "tmux"
	sourceOther    = "other"

	// proc — окружение процесса (8.2: OPENAI_BASE_URL из /proc environ).
	procDir          = "/proc"
	procEnvironName  = "environ"
	procStatusName   = "status"
	procCwdName      = "cwd"
	procEnvSep       = "\x00"
	openaiBaseURLKey = "OPENAI_BASE_URL="
	procUidField     = "Uid:"
	// /proc/<pid>/stat: после «)» поля state,ppid,pgrp,… (0-based).
	statFieldPgrp = 2

	// killStartTimeToleranceSec — допуск сверки start_time при kill (8.2):
	// start_time стабилен (now−etimes), допуск покрывает rounding ps etimes.
	killStartTimeToleranceSec = 3
	// decimalBase / int64Bits — основание и разрядность strconv.
	decimalBase = 10
	int64Bits   = 64
	// statStarttimeIdx — 0-based индекс starttime в полях /proc/<pid>/stat после
	// «comm )» (поле 22, 1-based; state=fields[0] → starttime=fields[19]).
	statStarttimeIdx = 19
	// mibInBytes — МБ в байтах (node_health disk_free_mb, 14.4).
	mibInBytes = 1024 * 1024
	// paneFieldCount — число tab-полей вывода list-panes.
	paneFieldCount = 10
	// paneField* — позиции полей list-panes (0=session, 1=window).
	paneFieldPaneIndex = 2
	paneFieldPaneID    = 3
	paneFieldPanePID   = 4
	paneFieldCommand   = 5
	paneFieldDead      = 6
	paneFieldSID       = 7
	paneFieldExit      = 8 // @runpilot_exit (7.3 C1): код завершения кодера
	paneFieldDir       = 9 // cwd панели (8.3 X1): каталог UNMANAGED-панели

	// Периоды снимков управляемых панелей (раздел 7 ТЗ): 1 с для
	// DISPATCHING/RUNNING/DETACHED, 2 с для QUEUED, 5 с для остальных.
	// BUSY — активный ход (1 с); IDLE/PROMPT/WAIT_UI — ожидание или
	// удержание (2 с); UNKNOWN — не диспетчеризуется (5 с).
	periodBusy    = time.Second
	periodWaiting = 2 * time.Second
	periodUnknown = 5 * time.Second

	// adopt (8.3 X1): ожидание выхода кодера после quit_text (дальше
	// respawn-pane -k принудительно) и период опроса.
	adoptQuitWait = 20 * time.Second
	adoptPoll     = time.Second

	// Задержки переподключения (раздел 13 ТЗ): экспоненциальные 1 → 30 с.
	wsBackoffBase = time.Second
	wsBackoffMax  = 30 * time.Second
	// wsBackoffFactor — множитель экспоненциальной задержки.
	wsBackoffFactor = 2
	// wsHostConflictMax — максимум экспоненциальной задержки при конфликте
	// имени хоста (HOST_CONFLICT, N7): конфликт не исчезает сам (чужой токен
	// на том же host) → пауза до 5 минут, а не спам переподключений раз/сек.
	wsHostConflictMax = 5 * time.Minute
	// wsReadDeadline — максимум молчания координатора (защита от
	// «мёртвого» соединения; пульс узла, команды и ping обновляют канал).
	wsReadDeadline = 2 * time.Minute
	// wsPongWriteTimeout — дедлайн записи pong-ответа на ping.
	wsPongWriteTimeout = 5 * time.Second
	// wsOutBufLen — размер буфера канала исходящих сообщений.
	wsOutBufLen = 64
	// wsScheme / wssScheme — схемы ws-адресов.
	wsScheme  = "ws://"
	wssScheme = "wss://"
	// flushBarrierMax — максимум ожидания на каждый этап барьера записи
	// перед выходом после self-update (14.2): сток out, отправка барьера,
	// дописывание кадров писателем.
	flushBarrierMax = 2 * time.Second
	// flushDrainPoll — шаг опроса стока исходящего канала (14.2).
	flushDrainPoll = 10 * time.Millisecond

	// Подтверждение (раздел 13.3 ТЗ, v2): узел переснимает панель после
	// отправки клавиш подтверждения, пока не вышла из PROMPT.
	approveSettle = 150 * time.Millisecond
	approvePoll   = 8

	// dialogSettle — пауза перед переснятием после шага диалога (ТЗ Relay §12.2).
	dialogSettle = 150 * time.Millisecond

	// binVersionTimeout — таймаут <bin> version (W12: сверка версии при self-update).
	binVersionTimeout = binVersionTimeoutSec * time.Second

	// scanCallTimeout — таймаут одного вызова tmux/ps скана (v0.3.68, ТЗ 1.6).
	scanCallTimeout = scanCallTimeoutSec * time.Second

	// Связь с оркестратором (ТЗ Relay): запасные значения, если конфиг пуст.
	// defaultScrollback / defaultAttachMaxKB дублируют defaults.go relay.*;
	// kbInBytes — КБ в байтах (read_report_file: лимит attach_max_kb).
	defaultScrollback  = 3000
	defaultAttachMaxKB = 512
	kbInBytes          = 1024

	// uninstallStopDelay — задержка перед `systemctl stop runpilot-node` в
	// uninstall (5.3): reply должен улететь координатору ДО stop (stop
	// завершает процесс узла). 500 мс достаточно для локальной ws-записи.
	uninstallStopDelay = 500 * time.Millisecond
	// uninstallStopTimeout — таймаут `systemctl stop` (не порог ТЗ).
	uninstallStopTimeout = 10 * time.Second
	// tmuxConfFilePerm — права ~/.tmux.conf при удалении блока runpilot.
	tmuxConfFilePerm = 0o644

	// captureFailMax — N=3: после N подряд неудачных capture-pane → событие
	// capture_failed (уведомление оператору).
	captureFailMax = 3

	// rights (v0.3.71, ТЗ 2.2): период проверки прав исполнителя — раз в
	// час; таймаут одной проверки (четыре команды); проба записи в каталог
	// состояния и универсальное sudoers-правило.
	rightsCheckInterval = time.Hour
	rightsProbeTimeout  = 15 * time.Second
	rightsDirPerm       = 0o755
	rightsProbePerm     = 0o644
	rightsProbeName     = ".runpilot-rights-probe"
	sudoAllRule         = "ALL"
	// rightsKickBuf — буфер сигнала повторной проверки прав (несколько
	// отказов подряд — одна повторная проверка).
	rightsKickBuf = 1
)

// vllm (фаза 1 объединения RunPilot и скрипта vllm): таймауты команд
// /usr/local/bin/vllm и потолок минут autostop. Пути скрипта/конфига —
// переменные пакета (internal/node/vllm.go): подмена в тестах.
const (
	// vllmTimeoutShort — status/autostop: быстрые команды.
	vllmTimeoutShort = 30 * time.Second
	// vllmTimeoutLong — start/stop: перезагрузка модели (docker compose up).
	vllmTimeoutLong = 240 * time.Second
	// vllmMaxAutostopMin — потолок минут autostop (сутки).
	vllmMaxAutostopMin = 1440
	// yamlPairStep — шаг обхода дерева yaml.Node (пара ключ-значение).
	yamlPairStep = 2
	// model_fact (v0.3.68, ТЗ 2.3): docker-команда состояния контейнера
	// активного профиля и проба апстрима гейта (адрес из gate.upstream).
	dockerBin              = "docker"
	dockerNamesStateFormat = "{{.Names}}\t{{.State}}"
	dockerStateRunning     = "running"
	dockerStateExited      = "exited"
	modelFactProbeTimeout  = 5 * time.Second
	modelFactURLScheme     = "http://"
	modelFactHealthPath    = "/health"
	modelFactBodyMax       = 1 << 16
	// Предложение C: телеметрия autostop — хвост access.log гейта, который
	// читаем (лог не читается целиком); раскладка строки журнала:
	// {ISO} {ip} model={алиас|-} {METHOD} {путь} {статус}; время — локальное
	// без смещения (гейт: datetime.now().isoformat).
	vllmGateLogTail   = 64 * 1024
	vllmLogFieldsMin  = 4
	vllmLogMethodIdx  = 3
	vllmLogTimeLayout = "2006-01-02T15:04:05"
)

// proxy_load (v0.3.0 этап 3 / v0.3.1): узел читает у прокси /metrics и
// access.log. proxyTailBytes — сколько байтов хвоста лога читаем за цикл;
// proxyWindowDefaultSec — окно, если node.proxy_window_sec не задано;
// proxyModelProbe — alias-маркер проб/health (не абонент);
// proxyMetricsTimeoutSec — таймаут HTTP-запроса к /metrics;
// proxyMetricsBodyMax — максимум байтов ответа /metrics.
const (
	proxyTailBytes         = 256 * 1024
	proxyWindowDefaultSec  = 60
	proxyModelProbe        = "-"
	proxyMinFields         = 2
	proxyMetricsTimeoutSec = 5
	proxyMetricsBodyMax    = 1 << 20
)
