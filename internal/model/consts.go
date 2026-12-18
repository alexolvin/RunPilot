// Package model — константы (таблица R2): классы записей очереди, приоритет.
package model

// Классы записей очереди (раздел 5 ТЗ). Шкала v0.3.63 — по убыванию:
// realtime > high > normal > low > batch. УРОВЕНЬ — первичный ключ ранга
// выдачи; внутри уровня порядок задаёт priority, затем enqueued_at.
const (
	ClassRealtime QueueClass = 0
	ClassHigh     QueueClass = 1
	ClassNormal   QueueClass = 2
	ClassLow      QueueClass = 3
	// ClassBatch — низший (фоновый) уровень: безсессионные API-клиенты по
	// умолчанию. Ветка batch в ранжировании не выделяется — уровень уже
	// последний в шкале.
	ClassBatch QueueClass = 4
)

// Приоритет сессии 1–9 (v0.3.12): вторичный ранг выдачи внутри уровня класса.
const (
	MinPriority           = 1
	MaxPriority           = 9
	DefaultPriority       = 5
	PriorityHighThreshold = 7 // ≥ 7 → ClassHigh
	PriorityNormThreshold = 4 // ≥ 4 → ClassNormal
)
