// Package model — константы (таблица R2): классы записей очереди, приоритет.
package model

// Классы записей очереди (раздел 5 ТЗ).
const (
	ClassResume QueueClass = 0
	ClassHigh   QueueClass = 1
	ClassNormal QueueClass = 2
	ClassLow    QueueClass = 3
	// ClassBatch — безсессионные API-клиенты (ниже кодерных ходов).
	ClassBatch QueueClass = 4
)

// Приоритет сессии 1–9 (v0.3.12): первичный ранг выдачи.
const (
	MinPriority           = 1
	MaxPriority           = 9
	DefaultPriority       = 5
	PriorityHighThreshold = 7 // ≥ 7 → ClassHigh
	PriorityNormThreshold = 4 // ≥ 4 → ClassNormal
)
