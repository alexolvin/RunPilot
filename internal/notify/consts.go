package notify

// Константы Telegram-форума (R2: URL и числовые тайминги живут здесь,
// forum.go не содержит запретных литералов).

// tgBase — базовый URL Bot API Telegram.
const tgBase = "https://api.telegram.org"

const (
	// defaultCoalesceSec — окно коалесценции по умолчанию (сек): повтор того
	// же события редактирует предыдущее сообщение, а не создаёт новое.
	defaultCoalesceSec = 60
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
