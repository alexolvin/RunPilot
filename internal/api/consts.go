// Package api — константы (таблица R2): SSE, ping, порты и размеры.
package api

import "time"

const (
	// httpScheme — схема URL дистрибутива узла (14.2): API координатора
	// слушает на http (наружу только через tailscale serve/VPN).
	httpScheme = "http://"
	// askPassPerm — права askpass-скрипта (enroll password): исполняемый,
	// только владельцу (скрипт выводит $SSHPASS, не содержит пароль сам).
	askPassPerm = 0o700
	// decimalBase / int64Bits — основание и разрядность strconv.ParseInt.
	decimalBase = 10
	int64Bits   = 64
	// sseInitialEvents — сколько последних событий вернуть при after=0.
	sseInitialEvents = 200
	// ssePollMS — период опроса хранилища событий (мс).
	ssePollMS = 100
	// sseKeepAliveSec — период SSE keep-alive (сек).
	sseKeepAliveSec = 15
	// sseBatchSize — размер пачки в store.EventList.
	sseBatchSize = 500
	// pingWriteDeadlineSec — дедлайн записи WS ping-кадра (сек).
	pingWriteDeadlineSec = 5
	// nodeReadTimeoutPeriods — во сколько периодов nodePingInterval равен
	// дедлайн чтения координатор→узел (ТЗ 1.4): три периода, продлевается
	// pong и любым сообщением узла.
	nodeReadTimeoutPeriods = 3
	// p95Percent / percentWhole — процентиль p95: n * p95 / whole.
	p95Percent   = 95
	percentWhole = 100
	// hoursPerDay — часов в сутках (дни → часы для retention).
	hoursPerDay = 24
	// statsDefaultHours — окно stats по умолчанию (часов).
	statsDefaultHours = 24
	// peekDefault — количество записей по умолчанию в /peek.
	peekDefault = 40
	// tgTokenTail — сколько последних символов токена показывать в
	// /notifications/telegram/status (v0.3.10, п.3).
	tgTokenTail = 4
	// settingsRevisionsLimit — сколько ревизий настроек вернуть списком.
	settingsRevisionsLimit = 100
	// journalDefaultPageSize — страница журнала при unset web.page_size.
	journalDefaultPageSize = 50
	// kbInBytes — килобайт в байте (web.paste_max_kb → байты).
	kbInBytes = 1024

	// Дефолты API-клиентов (POST /api/v1/api-clients), сек.
	apiClientDefaultMaxHoldSec   = 100
	apiClientDefaultStickyIdleSec = 20
	apiClientDefaultAgingSec     = 600

	// idemCacheTTL — время жизни записи Idempotency-Key (O2): достаточно
	// покрыть окно повторного нажатия / повторного запроса сетью (не порог ТЗ).
	idemCacheTTL = 10 * time.Minute
	// idemCacheMax — потолок кэша идемпотентности (записей).
	idemCacheMax = 1000

	// jobWaitPollMS — период опроса аренды в /jobs/{sid}/wait (long-poll,
	// раздел 8.1): не порог ТЗ, достаточно кратно меньше тика планировщика.
	jobWaitPollMS = 200
	// jobWaitDefaultSec — удержание long-poll при отсутствии wait_sec (не
	// порог ТЗ: меньше типовых таймаутов прокси).
	jobWaitDefaultSec = 15
	// jobWaitMaxSec — потолок удержания одного long-poll.
	jobWaitMaxSec = 25

	// nodeCmdTimeout — таймаут команды координатор→узел (8.2: kill_process).
	nodeCmdTimeout = 5 * time.Second

	// paneCaptureFailMax — N подряд сбоев capture-pane → событие
	// capture_failed (уведомление CAPTURE_FAILED): ОДНО на серию, на
	// N-м сбое. Зеркало узлового порога (internal/node/consts.go
	// captureFailMax): с ТЗ v0.3.71 4.1 причина сбоя несётся на каждом
	// снимке, а порог N остаётся за координатором (анти-спам).
	paneCaptureFailMax = 3

	// gpuPowerTimeout — таймаут команды nvidia-smi -pl (ограничение мощности GPU).
	gpuPowerTimeout = 5 * time.Second

	// vllmTimeoutShort / vllmTimeoutLong — таймауты команд vllm-управления
	// (фаза 1 объединения): status/autostop — быстрые; start/stop —
	// перезагрузка модели (docker compose up), узел держит до 240 с
	// (internal/node/vllm.go) — координатор ждёт дольше узла.
	vllmTimeoutShort = 40 * time.Second
	vllmTimeoutLong  = 250 * time.Second
	// vllmMaxAutostopMin — потолок минут autostop (сутки): зеркало узлового
	// потолка (internal/node/consts.go), граница проверяется на API (400).
	vllmMaxAutostopMin = 1440

	// Темпы наблюдения готовности после switch (фаза 4): `vllm start`
	// отдаёт управление до загрузки модели (compose up -d detached), drain
	// снимается только когда /health гейта healthy; по таймауту сервер
	// остаётся в DRAINING (drain снимает оператор вручную).
	vllmSwitchPollInterval = 5 * time.Second
	vllmSwitchWatchTimeout = 10 * time.Minute
	vllmSwitchProbeTimeout = 5 * time.Second

	// adoptOpTimeout — ожидание adopt (8.3 X1): таймаут выхода кодера на
	// узле (20 с) + запас на respawn-pane и set-option.
	adoptOpTimeout = 60 * time.Second
	// retentionLoopTick — период очистки хранилища (retention.*, раздел 14).
	retentionLoopTick = time.Hour

	// status2xxLo / status2xxHi — диапазон «успех» 2xx (O2: кэш идемпотентности
	// кэширует только успешные ответы первого запроса).
	status2xxLo = 200
	status2xxHi = 300

	// browserStartTimeout — запуск Xvfb + Chrome (первый раз, холодный профиль).
	browserStartTimeout = 90 * time.Second

	// defFlapsSince — окно flaps по умолчанию (10 мин).
	defFlapsSince = 10 * time.Minute

	// distVersionTimeout — таймаут `<dist> version` (W12: защита от stale dist).
	distVersionTimeout = 10 * time.Second

	// enrollInstallTimeout — таймаут ssh-установки узла (auto_install):
	// скачивание бинарника + install + systemd. 5 мин достаточно для tailnet.
	enrollInstallTimeout = 5 * time.Minute

	// hostConflictWarnInterval — период повторного WARN при конфликте имени
	// хоста (N7): не чаще раза за это время на пару (host, token_host);
	// промежуточные конфликты лишь увеличивают счётчик suppressed (анти-спам).
	hostConflictWarnInterval = 5 * time.Minute

	// Медиа-пробы (цикл W15, этап 2). Генерация — ffmpeg drawtext; шрифт
	// для чисел на кадре — mediaProbeFonts (кандидаты в media_probe.go:
	// набор системных шрифтов различается по дистрибутиву).
	// mediaProbeNum6Min / mediaProbeNum6Range — 6-значное число в P-image
	// (100000..999999).
	mediaProbeNum6Min    = 100000
	mediaProbeNum6Range  = 900000
	// mediaProbeNum2Min / mediaProbeNum2Range — 2-значное число в P-video
	// (10..99), три числа по 2 с.
	mediaProbeNum2Min   = 10
	mediaProbeNum2Range = 90
	// mediaProbeNumSegs / mediaProbeSegSec — число сегментов в mp4 и длительность
	// каждого (3 × 2 с = 6 с): сегмент i занимает [i*SegSec, (i+1)*SegSec).
	mediaProbeNumSegs = 3
	mediaProbeSegSec  = 2
	// mediaProbePNGW / mediaProbePNGH / mediaProbeFontSize — кадр PNG/кадр mp4.
	mediaProbePNGW   = 400
	mediaProbePNGH   = 200
	mediaProbeFontSize = 100
	// mediaProbeMP4Sec / mediaProbeMP4FPS — длительность и fps mp4 (6 с, 5 fps).
	mediaProbeMP4Sec = 6
	mediaProbeMP4FPS = 5
	// mediaProbeTimeout — таймаут генерирующего запроса пробы (модель читает
	// медиа и отвечает; запас на 20 картинок / 2 видео).
	mediaProbeTimeout = 120 * time.Second
	// mediaProbeMaxTokens — потолок ответа пробы: модель-raisoner пишет
	// рассуждение + ответ; запас, чтобы ответ не обрезался по max_tokens.
	mediaProbeMaxTokens = 512
)

// vllmWake* — предложение D (завязка WoL в сценарий, владелец 2026-12-15):
// бюджет и темп опроса состояния выключенной машины перед start/switch vllm
// (WoL-пакет + загрузка машины с подключением узла). Переменные, не константы
// — тесты перехватывают темп на своих значениях.
var (
	vllmWakeBootTimeout  = 5 * time.Minute
	vllmWakePollInterval = 5 * time.Second
)

// nodePingInterval — период ping координатор→узел (Э6): держит канал
// живым при простое — read deadline узла (2 мин) не истекает.
// v0.3.68 (ТЗ 1.4): от него же производен дедлайн чтения координатора
// (три периода; продлевается pong и любым сообщением узла). Переменная,
// не константа — тесты укорачивают период вместе с дедлайном.
var nodePingInterval = 15 * time.Second
