-- 029_mask_secret_revisions: v0.3.11 (п.0) — замаскировать секретные значения
-- в СУЩЕСТВУЮЩИХ ревизиях. В v0.3.10 токен Telegram-бота попадал в
-- setting_revision сырым (diff и snapshot; утечка найдена в ревизии
-- source=migration и в docs/evidence/v0.3.10/4-migration-raw.txt). Владельцу
-- сообщено, токен в ротации.
--
-- notify.telegram.token — единственный секретный путь на дату миграции
-- (schema.Secret). Новые записи ревизий маскируются в Go
-- (config.MaskSecretSnapshot / maskSettingDiff).
--
-- Идемпотентность: уже замаскированные значения («задан, …XXXX», «не задан»)
-- и пустые строки не меняются (substr(«задан, …Z68c», -4) = «Z68c» → та же
-- маска, поэтому повторный прогон безвреден).

-- (1) snapshot: {"notify.telegram.token": "сырой", …} → маскированное.
UPDATE setting_revision
   SET snapshot = json_set(snapshot, '$."notify.telegram.token"',
                           'задан, …' || substr(json_extract(snapshot, '$."notify.telegram.token"'), -4))
 WHERE json_type(snapshot, '$."notify.telegram.token"') = 'text'
   AND json_extract(snapshot, '$."notify.telegram.token"') NOT IN ('', 'не задан')
   AND instr(json_extract(snapshot, '$."notify.telegram.token"'), 'задан, …') = 0;

-- (2) diff: массив {path, old, new} — маскируем old/new секретного пути.
-- Остальные элементы и old=new=null проходят без изменения (json_each
-- перечисляет элементы массива в исходном порядке; json_group_array
-- собирает их обратно).
--
-- ВАЖНО: читаем значения через json_extract (обычный текст), а не через
-- `->` (он возвращает JSON-строку в кавычках — сравнение с литералом и
-- substr(…,-4) дали бы бы «c» с кавычкой).
UPDATE setting_revision AS rev
   SET diff = (
     SELECT json_group_array(
       CASE
         WHEN json_extract(je.value, '$.path') = 'notify.telegram.token'
         THEN json_set(je.value,
              '$.old', CASE WHEN json_type(je.value, '$.old') = 'text'
                             AND json_extract(je.value, '$.old') NOT IN ('', 'не задан')
                             AND instr(json_extract(je.value, '$.old'), 'задан, …') = 0
                        THEN 'задан, …' || substr(json_extract(je.value, '$.old'), -4)
                        ELSE json_extract(je.value, '$.old') END,
              '$.new', CASE WHEN json_type(je.value, '$.new') = 'text'
                             AND json_extract(je.value, '$.new') NOT IN ('', 'не задан')
                             AND instr(json_extract(je.value, '$.new'), 'задан, …') = 0
                        THEN 'задан, …' || substr(json_extract(je.value, '$.new'), -4)
                        ELSE json_extract(je.value, '$.new') END)
         ELSE je.value
       END)
     FROM json_each(rev.diff) je
   )
 WHERE instr(diff, '"notify.telegram.token"') > 0;
