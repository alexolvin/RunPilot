# RunPilot (runpilot) — архитектура

Единый статический бинарник на Go (CGO_ENABLED=0), три роли:
координатор (`runpilot serve`), узел (`runpilot node`), клиент (`runpilot` — TUI/CLI).

## Топология

- Кодеры (Qwen Code в tmux) ходят **только в шлюз** координатора:
  `OPENAI_BASE_URL=http://<coord>:8787/s/<sid>/v1`.
- Узел управляет **только панелями** своей машины: `exec.Command` без
  оболочки (`tmux`, `ps`, `nvidia-smi`, `rocm-smi`).
- Решения о выдаче слотов принимает **только планировщик** координатора.

| Порт | Назначение |
|---|---|
| 8787 | Шлюз `/s/<sid>/…` (SSE-прокси) |
| 8788 | REST, SSE, WebSocket узлов, `/metrics` |

## Ключевые инварианты

1. Не более N одновременных ходов на сервер, где N = его слоты
   (аренды, а не GPU-загрузка — ADR-2). Исключение (владелец
   2026-12-23): API-клиенты класса REALTIME выдаются вне заполненных
   слотов — на сервер с меньшей нагрузкой (число действующих аренд);
   номер слота — сверх настроенных (max(slots, maxLeased)+1), правило
   выдачи — «load».
2. Ожидание слота штатной постановки — **до** Enter; запрос без аренды
   удерживается в шлюзе ≤ `gateway.hold_max_sec` (раздел 6). Удержание —
   **без ответа клиенту** (silent-hold, W11): шлюз не шлёт ни один байт,
   кодер ждёт до `profiles.qwen.client_timeout_sec` и отменяет по таймауту.
   Инвариант: `client_timeout_sec ≤ hold_max_sec`.
3. Каждый переход состояния сначала пишется в SQLite, потом — побочный
   эффект (раздел 14).
4. Время в планировщике, автоматах и таймаутах — только `internal/clock`;
   тесты — на виртуальных часах (строгое правило 9).
5. Свежесть снимка панели — по `received_at` **координатора** (ADR-9).
6. Числа (пороги, таймауты, лимиты) — только из конфигурации;
   defaults — только `internal/config/defaults.go` (строгое правило 2).
   Контроль: `scripts/check-literals` по `internal/{scheduler,gateway,detect}`.
7. Полей токенов в БД нет; тела запросов не логируются (строгие правила 3, 7).
8. Обновление узлов — **только по команде оператора** (W12). Mismatch версий
   → WARN в doctor + бейдж в вебе. Self-update защищает: NOOP (та же версия),
   REFUSED (downgrade без флага, чужая версия бинарника), SHA256-сверка.
   Скрипты выката (`deploy-coordinator.sh`, `upgrade-node.sh`) сверяют
   `vcs.revision` установленного бинарника с ожидаемым HEAD — FAIL при
   расхождении (v0.3.68, 5.1).
9. Обрыв (v0.3.71, этап 1): один общий вызов прокси для всех трёх мест
   (`doAttempt`, `doAPIAttempt`, `doAPIStreamAttempt`) перехватывает
   только `http.ErrAbortHandler` — любая другая паника идёт дальше без
   изменений; учёт (`request`/`api_request`) выполняется всегда и ровно
   один раз. Причины: `CLIENT_GONE` (контекст клиента отменён),
   внутренняя причина из `context.Cause`, остальное — `UPSTREAM_LOST`;
   `api_request.result` — `499` при уходе клиента, `502` при потере
   сервера. Исход хода (`closeTurn`/`turnFinishedOK`) определяется по
   статусу **и** полю `error`: `UPSTREAM_LOST` — `ERROR_TRANSIENT` и
   продолжение, `CLIENT_GONE` — без автоматического продолжения.

## Состояние и автоматы

- **Сессия**: IDLE / QUEUED / DISPATCHING / RUNNING / DETACHED / HOLD / GONE.
  Таблица переходов — `internal/model/session_automaton.go` (32 перехода).
  GONE (v0.3.68): только «закрыл владелец» или узел успешно просканировал
  сокет и панели там нет — время отсутствия узла, ошибка tmux,
  перегрузка машины и рестарт координатора основанием не являются.
  Потеря узла: без трафика `turn.node_lost_release_sec` секунд
  (дефолт **120 с** — `internal/config/defaults.go`; порог оставлен
  решением B2) сессии узла переходят в HOLD(NODE_LOST), аренды
  снимаются; прежнее состояние пишется в `node_lost_prev_state`
  (миграция 035) и переживает рестарт координатора. Возврат узла
  запускает первый успешный полный список панелей (NodeReturn) —
  переходы по таблице ТЗ 1.3; `resume_text` — не более одного раза
  на один обрыв.
  PANE_UNKNOWN (v0.3.71, этап 4): `HOLD(PANE_UNKNOWN)` снимается
  узлом сам, когда панель распознана и состояние стабильно
  `turn.done_stable_sec`; «снимок не получен» (сбой capture) в HOLD
  не ведёт — состояние ждёт следующего снимка, уведомление
  `CAPTURE_FAILED` одно на серию подряд сбоев; узел пропал, когда
  сессия была в `HOLD(PANE_UNKNOWN)` — после возврата действует то
  же снятие; пауза владельца и другие причины HOLD не меняются.
- **Сервер**: UP / DOWN / OVERLOADED / PAUSED / MODEL_OFF / SLEEPING /
  QUARANTINED / KEY_MISSING / MODEL_PROBLEM. Серии health — чистая
  функция `ServerHealth.Observe` (downAfter/upAfter из конфига).
  Три рабочих состояния
  (v0.3.68, ТЗ 2.1): «Работает» (UP — модель загружена, паузы нет),
  «Пауза» (PAUSED — заменяет DRAINING; идущие ходы доделываются) и
  «Модель не загружена» (MODEL_OFF — заменяет прежний PAUSED
  «модель остановлена»). Выгрузка модели на паузе снимает паузу;
  после загрузки или смены модели сервер всегда UP. MODEL_OFF ставит
  **факт с узла** (ModelFact, ТЗ 2.3: контейнер активного профиля и
  ответ апстрима; проверка мимо гейта, таймер автостопа не
  продлевает; UNKNOWN состояние не меняет). PAUSED и MODEL_OFF —
  прилипающие: их меняет только монитор, поэтому пауза переживает
  рестарт координатора, обрыв узла и временную недоступность
  сервера (цикл DOWN→UP её не снимает).
  Решения Э0: старт в UP до первой проверки; из DOWN health-отказ
  ведёт в DOWN, восстановление из DOWN возвращает в UP (намерение
  оператора сохраняется при повторном drain/undrain).
  OVERLOADED («Перегружен», v0.3.59): успешный /health медленнее
  `monitor.health_slow_sec` — переход через `ServerHealth.ObserveSlow`;
  участвует в выдаче (`ServerState.Assignable`), идущие ходы не отцепляются,
  DOWN-алерт не шлётся; в UP возвращается после upAfter быстрых проб подряд.
- **Слот**: FREE / LEASED / COOLDOWN / EXTERNAL; EXTERNAL — после
  непрерывного ext>0 в течение `scheduler.external_confirm_sec`
  (чистые функции `Slot.ExternalReady/ExternalCleared`).
- **Аренда**: PENDING / ACTIVE / RELEASED / RECOVERING;
  origin DISPATCH / IMPLICIT / Migrated.

## Пакеты

| Пакет | Этап | Назначение |
|---|---|---|
| `internal/config` | Э0 | строгий YAML (KnownFields), defaults.go, валидация |
| `internal/model` | Э0 | сущности, автоматы как чистые функции |
| `internal/store` | Э0 | SQLite (modernc, WAL, одна горутина-писатель), миграции, retention |
| `internal/clock` | Э0 | Real/Virtual часы |
| `internal/doctor` | Э0+ | построчные PASS/WARN/FAIL |
| `internal/detect` | Э1 | классификатор панелей, извлечение ввода |
| `internal/node`, `internal/tmux` | Э2 | узловой демон, tmux-вызовы; права исполнителя `gpu_server` (v0.3.71: `rights.go` — docker, state-dir, `sudo -n nvidia-smi`, NOPASSWD-правило `vllm-autostop`) |
| `internal/gateway` | Э3 | прокси, удержание, миграция |
| `internal/testutil/fakellm`, `cmd/runpilot-mockcoder` | Э1/Э3 | тестовые двойники |
| `internal/scheduler` | Э4 | тик, ранги, допустимость, выбор сервера |
| `internal/api`, `internal/tui` | Э2/Э5 | REST+SSE, TUI |
| `internal/monitor` | Э6 | health, метрики vLLM, GPU |
| `internal/notify` | Э7 | Telegram |

## Коды выхода CLI

- 0 — успех;
- 1 — runtime-ошибка или любой FAIL в `runpilot doctor`;
- 2 — нарушение схемы/семантики конфигурации (включая неизвестный ключ).

## Хранилище

SQLite WAL, `busy_timeout=5000`, одна горутина-писатель
(`Store.DoWrite`/`QueueWrite`), параллельное чтение. Миграции —
`internal/store/migrations/NNN_*.sql` + `schema_version`.
Файл БД — 0600. Времена — фиксированный RFC3339-UTC с 9 знаками дробной
части (порядок строк = порядок времени, `model.FormatTime`).
`server_runtime` хранится в памяти координатора и восстанавливается
монитором при старте (раздел 14: персистентны очередь и аренды).
