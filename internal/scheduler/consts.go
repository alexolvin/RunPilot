package scheduler

// Числовые константы планировщика (R2: литералы только в consts.go).
const (
	// signalCodeBase — в exit-коде > signalCodeBase число означает сигнал
	// (номер = код − signalCodeBase); 7.3 C1.
	signalCodeBase = 128
	// sigKill — SIGKILL (OOM-killer); 7.3 C1.
	sigKill = 9
	// secPerMinute — секунд в минуте (уведомление «ждёт в очереди N мин»).
	secPerMinute = 60
	// watchdogIntervalSec — период проверки сторожа (15 с, v0.3.9).
	watchdogIntervalSec = 15
	// defaultStuckSec — порог stuck_sec по умолчанию (120 с), если не задан.
	defaultStuckSec = 120
)
