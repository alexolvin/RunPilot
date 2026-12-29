package notify

// Константы Telegram-форума (R2: URL и числовые тайминги живут здесь,
// forum.go не содержит запретных литералов).

// tgBase — базовый URL Bot API Telegram.
const tgBase = "https://api.telegram.org"

const (
	// defaultRemindEveryMin — напоминание по активному условию по умолчанию
	// (мин): ответ на первое сообщение «Всё ещё: …, уже N мин».
	defaultRemindEveryMin = 15
	// remindCap SERVER_DOWN — максимум сообщений на один эпизод: первое +
	// (cap-1) напоминания (владелец 2026-12-29: «три сообщения максимум.
	// Дальше сообщать не нужно»). Остальные виды — без капа (напоминания
	// до решения условия).
	serverDownRemindCap = 3
	// httpTimeoutSec — таймаут одного запроса к Bot API (сек).
	httpTimeoutSec = 35
	// eventTickSec — период опроса событий координатора (сек).
	eventTickSec = 2
	// queueWaitTickSec — период проверки очереди на застревшие запросы (сек).
	queueWaitTickSec = 15
	// externalHoldTickSec — период проверки внешних процессов (сек).
	externalHoldTickSec = 30
	// eventBatch — сколько событий за один снимок EventList.
	eventBatch = 200
	// getUpdatesTimeoutSec — long-poll getUpdates (сек).
	getUpdatesTimeoutSec = 30
	// pollBackoffSec — пауза между getUpdates после ошибки (сек).
	pollBackoffSec = 5
)
