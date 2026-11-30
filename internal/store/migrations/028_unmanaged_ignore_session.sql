-- 028_unmanaged_ignore_session: v0.3.8 (задачи 1b + 5b).
--
-- (1) ignore_rule.session — отдельный класс правил «Скрыть» UNMANAGED-панели
--     (8.3 X1): ключ host (идентичность узла host:os_user) + session (имя
--     tmux-сессии). Пустое значение — правило 8.2 /proc-кодеров
--     (host + exe + flags); оба класса сосуществуют в одной таблице.
ALTER TABLE ignore_rule ADD COLUMN session TEXT NOT NULL DEFAULT '';

-- (2) orphan API-псевдо-сессии (задача 5b): псевдо-сессия api:<name> без
--     клиента (клиент удалён, запись сессии осталась) — «Клиент не найден».
--     Убираем сирот: псевдо-сессия живёт только пока жив её клиент.
DELETE FROM session
 WHERE kind = 'API'
   AND substr(sid, 5) NOT IN (SELECT name FROM api_client);
