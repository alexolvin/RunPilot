-- 039_server_paused_rename: v0.3.68 (ТЗ 2.7) — «Пауза» заменяет DRAINING,
-- прежний PAUSED («модель остановлена») — больше не состояние сервера.
-- Одна транзакция (applyOneMigration):
--   1) прежние записи server_paused удалить — состояние модели определит
--      узел (model_fact, ТЗ 2.3), а не последняя команда;
--   2) записи server_drain переименовать в server_paused — пауза переживает
--      рестарт координатора (ТЗ 2.2).
DELETE FROM operator_state WHERE kind = 'server_paused';
UPDATE operator_state SET kind = 'server_paused' WHERE kind = 'server_drain';