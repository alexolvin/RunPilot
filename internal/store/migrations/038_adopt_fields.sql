-- 038_adopt_fields: adopt (v0.3.68, ТЗ 1.9) записывал идентичность узла
-- «host:os_user» в поле host, оставляя os_user пустым; pane_id/tmux_session/
-- qwen_session_id не заполнялись. Разделить host/os_user; tmux-сессия
-- adopt-панели = имя сессии (имя adopt берётся из pane.Session). pane_id и
-- qwen_session_id существующие записи не восстанавливают — они неизвестны
-- БД и заполняются при следующей операции (restore/adopt).
UPDATE session
   SET host = substr(host, 1, instr(host, ':') - 1),
       os_user = substr(host, instr(host, ':') + 1),
       tmux_session = CASE WHEN pane_id = '' THEN name ELSE tmux_session END
 WHERE instr(host, ':') > 0 AND os_user = '';