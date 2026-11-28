-- 027_remove_terminal_settings: v0.3.0 Этап 2 — терминал и ввод убраны из
-- веба, рабочие настройки web.terminal_idle_min и web.terminals_per_node_max
-- удалены из схемы (config.WorkingLeafPaths их больше не содержит). Строки в
-- setting остаются из старых версий и ломают старт (ApplyWorking падает на
-- неизвестном ключе). Удаляем устаревшие ключи; значения не используются.
DELETE FROM setting WHERE path IN ('web.terminal_idle_min', 'web.terminals_per_node_max');
