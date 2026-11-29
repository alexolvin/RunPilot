# B1 — Telegram-форум: PROMPT в тему 1, коалесценция, отказ чужому user_id

Собрано: 2026-11-29. (а) доставка в тему 1 уже подтверждена владельцем (не
доказываем повторно). Доказаны (б), (в), (г) ниже.

## (б) Реальный PROMPT от тестовой сессии на фейковом проекте → тема 1

`TestForum_RealPromptDelivery` (`internal/notify/b1_real_test.go`,
`RUNPILOT_B1_REAL=1`) создаёт фейковый одноразовый проект
(`/tmp/b1prompt-fakeproj-*`), записывает события ровно как планировщик
(`scheduler.go:727,733`: `KindSessionState` + `KindHold{reason:APPROVAL_TIMEOUT}`),
поднимает РЕАЛЬНЫЙ форум-нотификатор (`NewForum`, токен из `RUNPILOT_TG_TOKEN`,
цель `chat_id=-1004292530645, thread_id=1` из конфига) и один `tickEvents` →
`handleEvent` → `mapEvent`→PROMPT → `coalesceSend` → `sendAll` → **реальный
`sendMessage`**.

Сырой вывод (`b1-real-delivery.txt`):
```
b1_real_test.go:40: B1-б: фейковый проект /tmp/b1prompt-fakeproj-2519581470
b1_real_test.go:75: B1-б: реальный PROMPT sendMessage message_id=681 (чат -1004292530645, тема 1)
B1_PROMPT_MESSAGE_ID=681
```
**message_id=681** — реальное сообщение в теме 1 (General).

## (в) Повтор события редактирует ТОТ ЖЕ сообщение

Два доказательства:

1. **Оффлайн-тест** `TestForum_CoalesceEditsSameMessage` (`forum_test.go`,
   добавлен в v0.3.0) — два `coalesceSend` с одним ключом `PROMPT|S1|`: первый
   → `sendMessage`, второй → `editMessageText` на **тот же** message_id с
   обновлённым текстом. **PASS.**
2. **Реальный канал** — в том же запуске (б) повтор `KindHold(APPROVAL_TIMEOUT)`
   в окне coalesce → `editMessageText`, message_id **не меняется**:
   ```
   b1_real_test.go:88: B1-в: повтор редактирует то же сообщение message_id=681 (editMessageText)
   B1_COALESCE_EDIT_MESSAGE_ID=681
   ```

Механизм: `coalesceSend` (`forum.go:150`) хранит `lastMsg[ключ]=message_id`;
в окне `coalesce_sec` повтор идёт в `editAll` (`forum.go:251`), не в `sendAll`.

## (г) Callback от чужого user_id отклонён

`TestForum_CallbackAllowedAndRefused` (`forum_test.go`) — **PASS.**
- Допущенный user_id (187636719) → `callback_ok` в аудит, без `callback_refused`.
- Чужой user_id (999) → `answerCallbackQuery` с «не разрешено» + событие
  `callback_refused` в аудит.

Логика: `handleCallback` (`forum.go:310`): `!f.allowed[cb.From.ID]` →
`answerCallbackQuery{text:"не разрешено",show_alert:true}` + `EventRecord
{action:"callback_refused"}`.

## Механизм «forum/chats» веба — где в коде (не удаляется)

Веб-настройка **Форумы (цели)** (`internal/config/schema.go:215`
`notify.telegram.targets`, поле `config.Targets` — `config.go:358`) задаёт список
целей-форумов `{chat_id, thread_id}` — супергруппы-форумы Telegram. Форум-
нотификатор (`internal/notify/forum.go`, `type Forum`) наблюдает за событиями
координатора (EventList), коалесцирует и шлёт в темы (`sendAll`/`editAll`,
`forum.go:229/251`); `thread_id` 0/1 → `message_thread_id` не отправляется
(General). Кнопки-действия приходят обратно long-poll `getUpdates` →
`callback_query` (`pollButtons`/`handleCallback`, `forum.go:263/310`),
выполняются только для user_id из `allowed_user_ids`. Разбор команд Telegram не
дублируется — общий `internal/command` (тест `TestWebTelegramParity`, 30 строк).
Правка: канал не удаляется, остаётся активным (`config.yaml: notify.telegram`).
