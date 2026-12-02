-- 031: v0.3.12 — пользовательский приоритет сессии 1–9 (п.2).
-- Первичный ранг выдачи; класс выводится PriorityToClass(1–9)→0–4.

ALTER TABLE session ADD COLUMN priority INTEGER NOT NULL DEFAULT 5;
ALTER TABLE queue_entry ADD COLUMN priority INTEGER NOT NULL DEFAULT 5;
