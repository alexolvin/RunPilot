-- 034_class_realtime_rename: единая шкала уровней v0.3.63
-- (realtime > high > normal > low > batch). Числовые значения классов
-- НЕ меняются (0–4) — переименование только в строках; нужна миграция
-- ДАННЫХ (решение владельца 2026-12-18): действующие API-клиенты
-- переводятся с нижнего уровня BATCH (4) на верхний REALTIME (0) —
-- запрос шлюза идёт к LLM без ожидания сессий; псевдосессии api:<name>
-- и их записи очереди синхронизируются с классом клиента.
UPDATE api_client SET class = 0 WHERE class = 4;
UPDATE session SET class = 0 WHERE kind = 'API' AND sid LIKE 'api:%';
UPDATE queue_entry SET class = 0 WHERE sid LIKE 'api:%';