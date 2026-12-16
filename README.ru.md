# RunPilot

**Языки:** [English](README.md) | Русский

[![Go](https://img.shields.io/badge/Go-1.26-00ADD8)](https://go.dev)
[![License: MIT](https://img.shields.io/badge/License-MIT-70b000.svg)](LICENSE)
[![ci](https://github.com/alexolvin/RunPilot/actions/workflows/ci.yml/badge.svg)](https://github.com/alexolvin/RunPilot/actions/workflows/ci.yml)

**RunPilot** — self-hosted контрольная панель для AI-кодеров. Планирует,
проксирует, мониторит и визуализирует сессии кодинг-агентов (Qwen Code в tmux)
на одной или нескольких машинах, за одним статическим бинарником на Go.

- Один статический бинарник (`CGO_ENABLED=0`), три роли: координатор, узел, клиент
- Слотовое планирование с аренами, очередью и миграцией на лету
- Прозрачный LLM-шлюз — кодеру достаточно указать `OPENAI_BASE_URL`
- Живой web UI: сессии, очередь, серверы, узлы, журнал, мониторинг, инлайн-терминал
- Режимы оператора: `NORMAL` / `PAUSED` / `EMERGENCY` / `SAFE_MODE`
- Встроенный мониторинг (health, метрики vLLM, GPU) и карантин отказов
- Уведомления в Telegram, retention и бэкапы
- Многомашинный режим поверх частной сети-оверлея (например, Tailscale)

## Что это

RunPilot координирует кодинг-агентов, живущих в tmux-панелях. **Координатор**
принимает все решения (планирование, аренды, мониторинг); **узлы** работают на
машинах, где живут сессии, и управляют только локальными tmux-панелями; единый
**шлюз** стоит перед LLM-серверами, чтобы кодеры обращались к одному URL. Отдельной
сборки фронтенда нет — web UI встроен в бинарник.

| Роль        | Команда          | Где работает                            |
| ----------- | ---------------- | --------------------------------------- |
| Координатор | `runpilot serve` | на хаб-машине                           |
| Узел        | `runpilot node`  | на каждой рабочей машине                |
| Клиент      | `runpilot`       | с любой машины, достигающей координатор |

```
                 ┌────────────────────────── хаб ──────────────────────────┐
                 │                                                         │
 кодер ─────────►│  шлюз :8787  ──►  LLM-сервер A / B (vLLM)               │
 (в tmux-панели) │      │                                                  │
                 │      ▼                                                  │
                 │  координатор :8788  ──  планировщик · монитор · store   │
                 │      ▲  WebSocket                                       │
                 └──────┼──────────────────────────────────────────────────┘
                        │
                 ┌──────┴──────┐
                 │   узел      │   управляет tmux-панелями своей машины
                 └─────────────┘
```

- Кодеры общаются **только со шлюзом** (`OPENAI_BASE_URL=http://<coord>:8787/s/<sid>/v1`).
- Узлы общаются **только с tmux** своей машины (`tmux`, `ps`, `nvidia-smi`, `rocm-smi`).
- **Планировщик** — единственная компонента, решающая, когда сессия получает слот.

## Возможности

- **Жизненный цикл сессии** — старт, resume, run, attach, peek, закрытие; очередь
  с приоритетом, pin/hold; автоматический requeue при сбое.
- **Шлюз** — прозрачный reverse-прокси LLM-трафика с маршрутизацией по сессии,
  лимитом тела, удержанием слота и одноразовой миграцией при отказе апстрима
  до первого байта.
- **Планирование** — аренды слотов (не сырая GPU-загрузка), aging, affinity,
  cooldown, детекция внешних слотов, recovery-окно.
- **Мониторинг** — периодические health-проверки, `/metrics` vLLM и GPU,
  окна отказов с карантином упавшего сервера, детекция флэппинга.
- **Режимы оператора** — `NORMAL`, `PAUSED`, `EMERGENCY` (отмена всей идущей
  генерации), `SAFE_MODE` (новых аренд нет, идущие завершаются).
- **Web UI** — список и карточки сессий, очередь, серверы, узлы, журнал,
  мониторинг, уведомления, настройки; живой экран панели и инлайн-терминал;
  приём (adopt) существующих tmux-панелей; светлая/тёмная тема; вход по токену.
- **Уведомления** — Telegram-алерты по отказам, OOM, аварийному режиму, bind,
  БД и внешним процессам (коалесценция, rate-limit).
- **Данные** — SQLite (WAL), автоматический retention, ежедневный бэкап с
  rollback/restore.
- **Adopt** — принять существующую tmux-панель (где уже работает агент) под
  управление.

## Требования

- Go `1.26` для сборки из исходников.
- `tmux` на каждом узле (хостит сессии агентов).
- Частная сеть между хабом и узлами (референсный вариант — Tailscale).
  Для одной машины достаточно loopback.

## Аппаратные требования

Сам RunPilot лёгкий: координатору и узлам **не нужен** GPU. GPU-зависимая
часть — модельные серверы, на которые он указывает. Каждый элемент `servers`
целится в модельный сервер (обычно **vLLM**), работающий на GPU, подогнанном
под модель: например, модели класса 27B нужен GPU (или пул GPU) с VRAM,
достаточным для весов и памяти активаций. RunPilot читает health, `/metrics` и
GPU-нагрузку каждого сервера, но сам инференс не выполняет.

## Установка

Собираем единый бинарник:

```sh
go build -o runpilot ./cmd/runpilot
```

Устанавливаем службы (systemd на Linux; launchd-заглушка на macOS):

```sh
./runpilot service install serve   # координатор на хабе
./runpilot service install node    # узел на каждой рабочей машине
```

Каждая команда генерирует юнит, кладёт его и включает + запускает. Координатор
читает конфиг из `~/.config/runpilot/config.yaml` и секреты из
`~/.config/runpilot/env`. Узел читает свой `config.yaml` и `secrets.env`
(там токен узла).

> Бинарник полностью статический (`CGO_ENABLED=0`). Одинаковый артефакт
> можно разложить на все машины.

## Быстрый старт

1. Создайте конфиг координатора `~/.config/runpilot/config.yaml`
   (см. [Конфигурация](#конфигурация)).
2. Положите операторский токен в `~/.config/runpilot/env`:
   `RUNPILOT_TOKEN=...`.
3. `./runpilot serve` (или через установленную службу).
4. На каждом рабочем узле: `./runpilot node --config ~/.config/runpilot/config.yaml`.
5. Откройте web UI на координаторе (порт по умолчанию `8790`) и войдите по токену.
6. Запустите сессию — из web UI или:

   ```sh
   ./runpilot run --agent qwen --name mytask --dir ~/proj
   ```

Кодер внутри сессии настроен на шлюз, поэтому его LLM-запросы планируются,
учитываются и мониторятся RunPilot.

## Конфигурация

Строгий YAML (неизвестные ключи отклоняются). Полный референс и пример — в
[`testdata/config.example.yaml`](testdata/config.example.yaml); значения по
умолчанию — в [`internal/config/defaults.go`](internal/config/defaults.go).

Минимальный конфиг координатора:

```yaml
coordinator:
  bind: 127.0.0.1
  allow_cidrs: ["127.0.0.0/8", "203.0.113.99/10"]
  gateway_port: 8787
  api_port: 8788
  token_env: RUNPILOT_TOKEN
  db_path: ~/.local/share/runpilot/runpilot.db

servers:
  - name: srv1
    priority: 100
    slots: 1
    accept: [resume, high, normal, low]
    health_url: http://192.0.2.21:8004/health
    metrics_url: http://192.0.2.21:8004/metrics
    upstreams:
      openai:
        url: http://192.0.2.21:8004
        model: qwen3.6-27b
        key_env: RUNPILOT_KEY_VLLM

profiles:
  qwen: {model_alias: qwen3.6-27b}
```

### Переменные окружения

| Переменная          | Назначение                                                                  | Пример (не секрет)             | Обязательно |
| ------------------- | --------------------------------------------------------------------------- | ------------------------------ | ----------- |
| `RUNPILOT_TOKEN`    | Операторский токен (API + вход в web UI)                                    | любая длинная случайная строка | да          |
| `RUNPILOT_KEY_VLLM` | API-ключ, передаваемый LLM-серверу (имя задаётся на сервер через `key_env`) | ваш ключ провайдера            | на сервер   |
| `RUNPILOT_TG_TOKEN` | Токен Telegram-бота для алертов                                             | ваш токен бота                 | нет         |

Токен узла хранится в `secrets.env` узла (подключается установленным unit
`node` через `EnvironmentFile`). Значения читаются только из окружения и никогда
не хранятся в репозитории.

Все пороги, таймауты и лимиты читаются из конфигурации — в «горячем» коде нет
захардкоженных чисел.

## Командная строка

`runpilot` — клиент. Основные команды:

| Группа   | Команды                                                                                  |
| -------- | ---------------------------------------------------------------------------------------- |
| Роли     | `serve`, `node`, `doctor`, `selftest`, `version`                                         |
| Сессии   | `run`, `exec`, `ls`, `q`, `peek <t>`, `attach <t>`, `why <t>`                            |
| Очередь  | `queue enqueue/dequeue/requeue/prio/pin/prefer/unpin/hold/unhold/set/cancel`             |
| Серверы  | `servers`, `server drain/undrain <s>`, `pause`, `resume`                                 |
| Операции | `events`, `stats`, `backup restore/rollback`, `service install`, `upgrade`, `tmux-setup` |

Флаги — `runpilot <cmd> --help`. Коды выхода: `0` успех, `1` runtime-ошибка или
любой FAIL в `doctor`, `2` нарушение схемы/семантики конфигурации.

## Web UI

Секции: **Сессии**, **Очередь**, **Серверы**, **Узлы**, **Журнал**,
**Мониторинг**, **Уведомления**, **Настройки**. В карточке сессии — живой
экран панели (чтение), статус, активная аренда и команда подключения к
панели; интерактивный терминал в UI пока не реализован.
UI раздаёт координатор и защищён операторским токеном; рассчитан на доступ из
частной сети (например, через `tailscale serve`).

## API-контракт для внешнего клиента

API координатора слушает `:8788` (bind — `coordinator.bind`; доступ
ограничен `coordinator.allow_cidrs`, например петля и CGNAT tailscale
`100.64.0.0/10`). Аутентификация — заголовок
`Authorization: Bearer $RUNPILOT_TOKEN` (операторский токен выдаётся
внешне, эндпоинта выдачи/проверки токена нет); неверный или отсутствующий
токен — `401`. Веб-UI (:8790) принимает тот же токен только на входе
(`POST /web/login`), далее — cookie.

### Чтение

- `GET /api/v1/state` — полный срез: `mode`, `sessions[]`, `panes`,
  `nodes`, `servers`, `gateway`, `unmanaged`, `active_leases`.
  - `sessions[]` — `SID`, `Name`, `State` (`IDLE`, `RUNNING`, `QUEUED`,
    `DISPATCHING`, `DETACHED`, `HOLD`, `GONE`), `StateChangedAt`,
    `LastTurnEnd` (нулевое значение = хода ещё не было), `Model`,
    `queue_position`, `server`, `rule`, `actions[]` (`{id, enabled, reason}`);
  - `panes` — снимки панелей: `{Pane: {pane_id, sid, state, hash,
    stable_since, input_empty, agent_version, tmux_session, socket},
    Host, ReceivedAt}`; `Pane.state === "PROMPT"` = неотвеченный вопрос
    агента (`ask_user_question`);
- `GET /api/v1/sessions` (+ `?all=true`) — список сессий.
- `GET /api/v1/sessions/{t}/peek?n=40` — хвост экрана панели агента,
  `text/plain` (только чтение).
- `GET /api/v1/sessions/{t}/why` — почему сессия в текущем состоянии.
- `GET /api/v1/queue` — очередь;
  `GET /api/v1/journal?kind=events|turns|audit&cursor=&limit=&format=csv`
  — журнал по id-курору (`kind` по умолчанию `events`, `format=csv` —
  выгрузка); ответ `{kind, rows[], next_cursor, page_size}`, `next_cursor`
  `0` = страниц больше нет; строка события: `{id, ts, kind, sid, server,
  payload}` (ход: `{id, ts, session, servers, outcome, dur_sec, requests}`);
  `GET /api/v1/events` — SSE-поток событий: кадр `{kind, sid, server, ts,
  payload}`, без поля `event:` (kind читается из JSON-тела); досылка —
  заголовок `Last-Event-ID`, при отставании клиента — событие `RESYNC`
  (клиент заново берёт `GET /api/v1/state`).
- `GET /api/v1/notifications` (+ `?all=true`, `POST …/{id}/read`,
  `POST …/read-all`) — центр уведомлений, выводимый из текущего состояния
  (дедупликация по `key`, авто-закрытие при исчезновении условия); виды:
  `server_down`, `server_quarantine`, `server_model`, `server_key`,
  `server_drain`, `server_disabled`, `server_removing`, `session_hold`,
  `prompt` (панель ждёт разрешения); важность `severity`: `CRIT`, `WARN`,
  `INFO`. Строка: `{id, key, severity, kind, sid, server, host, title,
  count, first_ts, last_ts, read_at, resolved_at}`. Верхнерегистровый
  список видов (`PROMPT`, `QUEUE_WAIT`, `CRIT`…) — это `NotifyKinds` для
  валидации конфигурации Telegram-алертов, не центр уведомлений.
- `GET /api/v1/doctor`, `GET /api/v1/meta` — проверки и метаданные.

### Запись — единственный канал: команды

`POST /api/v1/command`, тело `{"line": "/<команда> <аргументы…>"}`; ведущий
слеш обязателен (без него `400 BAD_COMMAND`), неизвестная команда —
`404 UNKNOWN_COMMAND`; ответ — `Outcome {code, text, details}`. Полный
список команд и подсказки —
`GET /api/v1/command/complete?line=…`; среди них `approve <t> <variant>` —
ответ на вопрос агента, `hold`/`unhold`/`cancel`/`close` — управление
сессией. Свободный многострочный текст сессиям через API не отправляется:
аварийный канал — `tmux send-keys` на узле.

```bash
curl -H "Authorization: Bearer $RUNPILOT_TOKEN" http://<host>:8788/api/v1/state
curl -H "Authorization: Bearer $RUNPILOT_TOKEN" \
  "http://<host>:8788/api/v1/sessions/<sid>/peek?n=40"
curl -X POST -H "Authorization: Bearer $RUNPILOT_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"line": "/approve <sid> <variant>"}' http://<host>:8788/api/v1/command
```

### Живой пример: цикл моста (peek → approve)

Привязан к реальной сессии BotBoss-B (SID `ET0R3JZ4T2`): на момент
документирования контракта она находилась в `PROMPT` — `Pane.state ===
"PROMPT"` в `/state` (2026-12-14 02:52 UTC) и уведомление вида `prompt`.
Вариант для `approve` берётся из карточки вопроса в хвосте peek на момент
ответа: значения меняются от вопроса к вопросу, фиксируется форма.

```bash
# хвост экрана (n=40): отчёт мосту + карточка AskUserQuestion
curl -s -H "Authorization: Bearer $RUNPILOT_TOKEN" \
  "http://<host>:8788/api/v1/sessions/ET0R3JZ4T2/peek?n=40"

# ответ токеном варианта из карточки:
curl -X POST -H "Authorization: Bearer $RUNPILOT_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"line": "/approve ET0R3JZ4T2 <variant из peek>"}' \
  http://<host>:8788/api/v1/command
```

`peek` отдаёт `text/plain` — хвост экрана панели; карточка вопроса в хвосте —
блок `AskUserQuestion` (вопрос и пронумерованные варианты). После успешного
`approve` (`Outcome.code = "OK"`) `Pane.state` покидает `PROMPT`. Снимок на
момент коммита этой секции: вопрос BotBoss-B уже отвечен и сессия в `RUNNING`
— пример формы цикла, а не текущее состояние.

### Цикл внешнего клиента (heartbeat)

Порядок чтения на один цикл моста:

1. `GET /api/v1/state` — общий срез: `mode`, `sessions[]`, `active_leases`;
2. поиск PROMPT-панелей — `panes[].Pane.state === "PROMPT"`: сессии,
   ожидающие ответа агента (`ask_user_question`);
3. `GET /api/v1/sessions/{t}/peek?n=40` — хвост целевой сессии: карточка
   вопроса (`AskUserQuestion` с пронумерованными вариантами) или состояние
   для отчёта;
4. курсор — `GET /api/v1/journal?kind=events&cursor=<next_cursor>` (или SSE
   `/api/v1/events` с заголовком `Last-Event-ID`): события с прошлого цикла;
5. `GET /api/v1/notifications` — центр уведомлений (виды `prompt`,
   `session_hold`, `server_*`); отметка о прочтении — `POST …/{id}/read`.

Единственная запись — `POST /api/v1/command` (`{"line": "/…"}`), включая
`approve <t> <variant>` как ответ на вопрос; прочих каналов записи у API нет.

Свободный многострочный текст сессиям остаётся за `tmux send-keys` на узле —
аварийный канал вне API (мост tmux на узле не держит).

Эскалация владельцу — вне полномочий моста: выкатка координатора/узлов
(смена бинарника перезапускает serve), лимиты vLLM и `model_aliases` серверов,
любые правки механизмов и конфигурации. Мост задаёт вопросы в pane (читает
capture/peek; ответы — `approve` или текст в tmux), выкатка — только по
«да/нет» владельца.

### Публичные имена модели

`model_aliases` серверов — публичные имена модели для LLM-запросов;
`GET /v1/models` шлюза отдаёт объединение списков пула. Имя вне списков на
проходе шлюза не отклоняется: подменяется внутренней моделью сервера и даёт
одноразовый WARN + событие `MODEL_MISMATCH` в журнале (на sid+сервер+имя).
Сессия с пустым `Model` работает под глобальным алиасом
(`gateway.model_alias`).

## Шлюз :8787

Шлюз координатора (`coordinator.gateway_port`, bind — `coordinator.bind`) —
прозрачный OpenAI-прокси; два пути: API-клиенты (безсессионные) и путь
сессий. Ключи и модели: имя запроса вне `model_aliases` сервера не
отклоняется — подменяется внутренней моделью апстрима (см. «Публичные имена
модели» выше и `MODEL_MISMATCH` в журнале).

### API-клиенты (без сессии)

Аутентификация — `Authorization: Bearer <ключ>` API-клиента; ключ выдаётся
один раз (создание/перевыпуск в API-клиентах координатора), в БД хранится
только хэш.

- `POST /v1/chat/completions` — один запрос = один ход псевдо-сессии
  `api:<name>`; тело проксируется с подменой модели внутренней моделью
  арендованного сервера; `stream: true` — только у клиентов с
  `allow_stream` (иначе `400 stream_not_enabled`); ожидание слота — до
  `max(client.max_hold_sec, gateway.hold_max_sec)` (не короче сессионного),
  потом `503` + `Retry-After` — запись очереди сохраняется (`mode=resume`),
  клиент повторяет; липкая аренда
  `sticky_idle_sec` (если в очереди ждёт кодер — снимается немедленно);
  имя модели вне `allowed_models` клиента — `400 model_not_found` со
  списком допустимых.
- `GET /v1/models` и `GET /v1/models/{id}` — список моделей: без ключа —
  объединение `model_aliases` пула (если пул без имён — глобальный алиас);
  с ключом — `allowed_models` клиента (пусто = то же объединение);
  недействительный ключ — `401 invalid_api_key`. У каждой модели поле
  `modalities` — пересечение `input_modalities` серверов пула (клиенты
  сверяют поддержку image/video до первого запроса).

### Путь сессий

`/s/<sid>/v1/…` — `OPENAI_BASE_URL` кодера. Sid обязан существовать и не
быть `GONE` (иначе `404`); IP источника обязан равняться `host_ip` сессии
(иначе `403`). Генерирующие пути (`v1/chat/completions`, `v1/completions`,
`v1/responses`) участвуют в арендах; прочие пути — passthrough на сервер
аренды (без аренды — UP-сервер с наибольшим `priority`), без удержания.

### Аренды, приоритеты, отказы

- Серверы в порядке `priority` (по убыванию); выдача аренды учитывает
  `servers[].accept` (класс очереди; `BATCH` принимают все серверы) и слот
  — первый непокрытый действующими арендами.
- Удержание: кодер — до `gateway.hold_max_sec`, API-клиент — до
  `max(client.max_hold_sec, gateway.hold_max_sec)` (не короче сессионного);
  по истечении `503 runpilot_no_slot` + `Retry-After` — запись очереди
  сохраняется (`mode=resume`), клиент повторяет с исходной позицией.
- Ёмкость: `gateway.max_inflight` → `503 runpilot_no_slot`; тело
  `gateway.max_body_mb` → `413`; сумма тел в памяти
  `gateway.max_buffered_mb` → `503 runpilot_gateway_busy`.
- Режимы: `EMERGENCY` → `503 runpilot_emergency` (идущая генерация
  отменяется); `SAFE_MODE` → новые аренды `503 runpilot_safe_mode`, идущие
  с арендой обслуживаются.
- Апстрим — vLLM/vllm-gate узла (`servers[].upstreams.openai.url`, порт из
  конфигурации сервера, в примере — `8004`); ключ апстрима — `key_env`;
  отказ `502/503/504` до первого байта — одноразовая миграция на другой
  сервер пула.

### Зондирование шлюза внешним клиентом

```bash
# список моделей и модальности (ключ не обязателен):
curl -s http://<host>:8787/v1/models
# запрос ключом API-клиента (формат OpenAI):
curl -s -H "Authorization: Bearer <ключ api-клиента>" \
  -H 'Content-Type: application/json' \
  -d '{"model": "<имя из /v1/models>", "messages": [{"role": "user", "content": "..."}]}' \
  http://<host>:8787/v1/chat/completions
```

Ожидаемая форма: `200` — chat completion OpenAI (`choices[]`, `usage`);
ошибки — OpenAI-формат `{"error": {"message", "type", "code"}}`:
`401 invalid_api_key`, `400 stream_not_enabled` / `model_not_found`,
`404 model_not_found` (неизвестный `/v1/models/{id}`), `413
body_too_large`, `503` с кодами `runpilot_no_slot` / `runpilot_emergency` /
`runpilot_safe_mode` / `runpilot_gateway_busy` и заголовком `Retry-After`.

## Архитектура

RunPilot — один Go-модуль со строгим набором пакетов:

- `internal/config` — строгая схема, единственное место defaults, валидация.
- `internal/model` — сущности и автоматы состояний как чистые функции.
- `internal/store` — SQLite (WAL), миграции, retention.
- `internal/clock` — реальные/виртуальные часы (всё время — через них).
- `internal/gateway` — прокси, удержание слота, миграция.
- `internal/scheduler` — тик, ранги, допустимость, выбор сервера.
- `internal/monitor` — health, метрики vLLM, GPU, карантин отказов.
- `internal/api` — REST + SSE + WebSocket узлов.
- `internal/node`, `internal/tmux` — узловой демон и tmux-вызовы.
- `internal/detect` — классификация панелей и извлечение ввода.

Ключевые инварианты: не более N идущих ходов на сервер (N = его слоты); каждый
переход состояния сначала пишется в SQLite, потом — побочный эффект; значения
токенов и тела запросов никогда не логируются. Детали — в
[`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) и
[`docs/api.md`](docs/api.md).

## Структура проекта

```text
runpilot/
├── cmd/runpilot          # единый бинарник: роли координатор / узел / клиент
├── cmd/runpilot-stand    # офлайн-стенд для тестов (фикстуры, скриншоты)
├── internal/             # config, model, store, clock, gateway, scheduler, monitor, api, ...
├── web/                  # встроенный web UI (ESM-модули, без сборки)
├── profiles/             # профили агентов (qwen)
├── testdata/             # фикстуры + config.example.yaml
├── tools/                # линтеры и генераторы проекта
├── docs/                 # ARCHITECTURE.md, api.md
├── Makefile
└── go.mod
```

## Разработка

```sh
go build ./...        # сборка
go vet ./...          # vet
make lint             # линтеры проекта (литералы / web / хосты)
go test -race ./...   # полный набор тестов
```

Все четыре проверки должны проходить. Линтеры обеспечивают гигиену кода,
включая запрет реальных имён машин и частных CGNAT-адресов.

## Документация

- [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) — компоненты, инварианты, автоматы
- [`docs/api.md`](docs/api.md) — референс HTTP/WS/SSE
- [`testdata/config.example.yaml`](testdata/config.example.yaml) — полный пример конфигурации

## Вклад

См. [CONTRIBUTING.md](CONTRIBUTING.md). Держите изменения сфокусированными и
четыре проверки зелёными.

## Безопасность

См. [SECURITY.md](SECURITY.md). Уязвимости сообщайте в частном порядке — не
открывайте публичное issue.

## Кодекс поведения

Проект придерживается [Кодекса поведения](CODE_OF_CONDUCT.md).

## Лицензия

[MIT](LICENSE) © Alex Olvin.
