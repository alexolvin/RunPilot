# 0 — Текущая семантика полей и кнопок страницы сессии (файл:строка)

Снимок «как есть» **до** переделки по таблице v0.3.12. Цель: зафиксировать
текущее поведение каждого поля раздела «Сведения», кнопки шапки, всех кнопок
действия, диалогов и строк списка сессий — с привязкой к коду, чтобы по
таблице пунктов 1–4 было видно, что именно меняется.

Собрано: 2026-12-02 (UTC). Веб-апп: `web/app` (Preact, i18n `ru.js`, ESM).
API-методы: `internal/api`. Модель: `internal/model`. Планировщик: `internal/scheduler`.

Строка страницы: `web/app/views/session.js` (экспорт `SessionPage`, строка 88).

---

## А. Шапка (состояние в заголовке)

| Элемент | Текущее значение | Источник | Файл:строка |
|---|---|---|---|
| Название | `sess.name` | запись сессии | session.js:230 |
| Бейдж состояния | `sessionStateLabel(meta, sess.state)` — подписи приходят из `/api/v1/meta` | `findEnum(meta.sessions, code)` | session.js:231, labels.js:17 |
| Тон бейджа | `stateColorVar(sess.state)` | CSS-токен по состоянию | session.js:232, state-style.js |

**Текущие подписи состояний** (приходят из meta, `internal/texts/texts.go:50-59`):

| Код | Подпись (сейчас) |
|---|---|
| RUNNING | Выполняется |
| DISPATCHING | Запуск |
| QUEUED | В очереди |
| DETACHED | Выполняется без слота |
| HOLD | Требует внимания |
| IDLE | Свободна |
| GONE | Закрыта |

> Пункт 4 ТЗ меняет эти подписи на слова-состояния и добавляет «Работает на
> <сервер>» / «Ждёт сервер (N-я в очереди)» / «Прерывается…».

---

## Б. Раздел «Сведения» (dl)

Строка секции: session.js:237 (`<Section title=${T.session.details}>`).

| Поле (подпись T) | Что показывает сейчас | Источник данных | Файл:строка |
|---|---|---|---|
| Узел | `sess.node_id` (= host:os_user) | запись сессии | session.js:239 |
| sid | `sess.sid` (mono) | запись сессии | session.js:240 |
| Qwen Code | `sess.agent_version` + бейдж «версия не проверена» если `sess.untested` | версия кодера + флаг untested | session.js:241-244 |
| Создана | `fmtTime(sess.created_at)` (HH:MM:SS) | запись сессии | session.js:245 |
| Попытки | `sess.attempts` (число) | запись сессии | session.js:246 |
| Класс | `classLabel(meta, sess.class)` — из meta; показывается **только если `sess.class` непусто** | `SessionRecord.Class` | session.js:247 |
| Ограничение | `constraintLabel(sess)`: `pin:<srv>` / `prefer:<srv>` / «Любой» | `SessionRecord.Constraint*` | session.js:248, 30-36 |
| Автопостановка | кнопка-переключатель: `sess.auto ? NORMAL : PAUSED`, нажата → `/auto on|off` | `SessionRecord.AutoEnqueue` | session.js:249-252, 23-28 |

Подписи (`i18n/ru.js`): `details` 355, `node` 356, `sid` 357, `version` 358,
`untested` 359, `auto` 360, `constraint` 361, `attempts` 362, `created` 401,
`class` 441. Токен «Qwen Code» = `T.session.version` (ru.js:358).

> Пункт 1 ТЗ: «Qwen Code» — только версия (убрать пометку «версия не проверена»
> кроме случая CAPTURE_FAILED/устойчивого UNKNOWN за последний час); «Класс» и
> «Ограничение» убрать из «Сведений» (переезжают в п.2); sid/создана/попытки —
> мелким шрифтом в блоке «Технические».

### Текущий источник «версия не проверена» (untested)

`untested` вычисляется сервером при сборке `SessionView` и означает: версия
кодера не входит в `testedQwenVersions` (`internal/api/agentversion.go`).
Сейчас показывается **всегда**, когда версия не в списке проверенных — независимо
от событий панели за последний час.

---

## В. Раздел «Связь с проектом» (relay)

- Строка секции: session.js:~255-290 (ветка `sess.orch_url && relay`).
- Показывает: бейдж состояния цикла (`relay.state`), ссылку `orch_url`,
  `cycle_seq`, `sent_at`, `answer_at`, `delivered_at`.
- Кнопки: «Открыть просмотр», «Отправить сейчас» (`send`), «Доставить ответ
  сейчас» (`deliver`), «Пропустить цикл» (`skip`), «Продолжить» (`resume`),
  «Выключена» (unlink).
- API: `GET /sessions/{sid}/relay`, `POST /sessions/{sid}/relay/{action}`,
  `PATCH /sessions/{sid}` (`orch_url`, `relay_enabled`).
- Если связь не установлена — одна кнопка «Связать с проектом» (открывает
  диалог со ссылкой на чат).

Не меняется в v0.3.12 (пункты 1–4 не касаются relay).

---

## Г. «Почему ждёт» и подсказка паузы

| Элемент | Условие показа | Текст | Файл:строка |
|---|---|---|---|
| «Почему ждёт» секция | `sess.state === 'HOLD'` | `whyText(meta,'hold', hold_reason)` | session.js:291-293 |
| Подсказка паузы | `sess.state === 'HOLD'` | `T.session.pauseHint` = «Сессия не получит сервер, пока пауза включена» | session.js:295, ru.js:390 |

---

## Д. Кнопки действий (текущая логика видимости)

**Веб пересчитывает кнопки сам** — функция `actionGroups(sess, onRestart,
onConnect)`, session.js:53-78. Она **не читает** API-поле `sess.actions`;
состояние берётся из `sess.state` напрямую. Это **первое из двух** мест
видимости (второе — серверное `model.SessionActions`, см. раздел И).

Текущая таблица видимости (по `st = sess.state`):

| Кнопка (T) | Команда | Показывается при | Файл:строка |
|---|---|---|---|
| Поставить в очередь (`a.enqueue`) | `/enqueue` | IDLE, HOLD | session.js:59 |
| Снять с очереди (`a.dequeue`) | `/dequeue` | QUEUED | session.js:61 |
| Вернуть в очередь (`a.requeue`) | `/requeue` | QUEUED | session.js:62 |
| Пауза (`a.hold`) | `/hold` | всё, кроме HOLD и GONE (т.е. IDLE/QUEUED/DISPATCHING/RUNNING/DETACHED) | session.js:64 |
| Продолжить (`a.unhold`) | `/unhold` | HOLD | session.js:65 |
| Перезапустить кодер (`a.restart`) | диалог `restartOpen` | IDLE, HOLD, RUNNING | session.js:68 |
| Подключиться снаружи (`connectOutside`) | диалог `connectOpen` | всё, кроме GONE (если есть cmd) | session.js:69 |
| Отменить ход (`a.cancel`) | `/cancel` | RUNNING, DISPATCHING, DETACHED, QUEUED | session.js:73 |
| Отозвать (`withdraw`) | `POST /sessions/{sid}/dequeue` | QUEUED (отдельно, вне групп) | session.js:305-308 |

Группировка: «Очередь» (`grpQueue`), «Кодер» (`grpCoder`), «Отмена»
(`grpCancel`) — session.js:57-76, ru.js:397-399.

Отдельные (вне групп):
- **Закрыть** (`a.close`, danger) — всё, кроме GONE: session.js:311-316,
  команда `/close` (doClose, session.js:~196).
- **Удалить запись** (`a.delete`, danger) — только GONE: session.js:318-323
  (`DELETE /sessions/{sid}`, doDelete).

### Подтверждения (диалоги)

| Действие | Есть подтверждение сейчас? |
|---|---|
| Закрыть | да — диалог `confirmClose` (session.js:~329-341) |
| Удалить запись | да — диалог `confirmDelete` (session.js:~343-355) |
| Перезапустить кодер | да — диалог `restartOpen` (контекст/заново, session.js:~357-376) |
| Подключиться снаружи | да — диалог `connectOpen` (копирование ssh-команды, session.js:~378-390) |
| Пауза / Продолжить | **нет** — мгновенная команда |
| Отменить ход | **нет** — мгновенная команда |
| Поставить в очередь / Снять / Вернуть / Отозвать | **нет** — мгновенно |

> Пункт 3 ТЗ: набор действий зависит от состояния и описывается **одной
> таблицей-единым местом** + тест; «Пауза» и «Прервать запрос» — с
> подтверждением-пояснением одной фразой; «Поставить в очередь» убрать из веба
> (API оставить); «Перезапустить кодер» отсент. в «В работе» (RUNNING).

---

## Е. Диалоги (список)

| Диалог | Открывается | Содержимое | Файл:строка |
|---|---|---|---|
| Связать с проектом | кнопка relay | URL чата, предупреждение, ошибки | session.js:~287-301 |
| Закрыть | «Закрыть» | пояснение с именем, OK/Закрыть | session.js:~329-341 |
| Удалить запись | «Удалить запись» | пояснение, OK/Закрыть | session.js:~343-355 |
| Перезапустить кодер | «Перезапустить кодер» | qwen_session_id, «Сохранить контекст»/«Начать заново» | session.js:~357-376 |
| Подключение снаружи | «Подключиться снаружи» | ssh-команда + копирование | session.js:~378-390 |

---

## Ж. Строка сессии в списке (для контекста п.2 и 7.4)

Список: `web/app/views/sessions.js` (группировка по ORDER, строка ~10); строка
`web/app/components/session-row.js`. В строке сейчас отображаются:
- имя + бейдж-маркер паузы (HOLD),
- `node_id`,
- чип «сервер + правило» (`s.server` + `T.queue.rules[s.rule]`) — **внутреннее
  имя правила (priority/warm_cache) сейчас видно** (п.7.4 — скрыть),
- чип ограничения (pin/prefer),
- `StateIcon`,
- иконки действий (из `actionGroups`), unpin, delete.

> П.2: пометка «только <сервер>» при выбранном сервере. П.7.4: скрыть имена
> правил выдачи, справа — приоритет (1–9).

---

## З. Два источника видимости действий (расхождение)

| Местоположение | Что делает |
|---|---|
| `internal/model/actions.go:21` `SessionActions(st)` | **сервер** считает `actions` в ответе API (`enqueue/dequeue/cancel/hold/release/close`) |
| `web/app/views/session.js:53` `actionGroups()` | **веб** пересчитывает кнопки из `sess.state` (не читает `sess.actions`) |

Текущее расхождение (примеры):
- `SessionActions.hold` — только IDLE; веб показывает «Пауза» при IDLE/QUEUED/
  DISPATCHING/RUNNING/DETACHED.
- `SessionActions.cancel` — RUNNING/DISPATCHING/DETACHED; веб добавляет QUEUED.
- `SessionActions.enqueque` — IDLE/HOLD; совпадает.

> П.3 ТЗ: нужна **одна** каноническая таблица в одном месте + тест. Кандидат —
> `model.SessionActions` (сервер), веб потребляет `sess.actions` вместо
> пересчёта.

---

## И. Текущие подписи, влияющие на п.1/4 (тексты)

- Классы (meta.classes, texts.go:73-80): resume=Продолжение, high=Высокий,
  normal=Обычный, low=Низкий. (`SessionRecord.Class` — `QueueClass` 0–4.)
- Режимы (T.mode, ru.js:97-101): NORMAL=Работает, PAUSED=Пауза,
  EMERGENCY=Аварийная остановка, SAFE_MODE=Безопасный режим.
- «Автопостановка» (T.session.auto / a.auto, ru.js:360/457) — переименовывается
  в п.2 в «Автоотправка набранного промпта».
