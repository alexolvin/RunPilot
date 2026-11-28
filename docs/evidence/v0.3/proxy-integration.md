# Этап 3 — интеграция с прокси: сырые выводы (2026-11-28)

ТЗ: «узел читает у прокси запросы в работе и их абонентов → карточка сервера»,
пробы — по пути, не смещающему счётчики активности; SLEEPING отдельно от DOWN;
external_occupies_slot по умолчанию true; имя модели runpilot.

## 1. Пробы — только не-активностный путь

Координатор ходит к прокси лишь на:
- `GET /health` (monitor/monitor.go:374)
- `GET /metrics` (monitor/monitor.go:524) — vLLM-метрики, model=-
- `GET /v1/models` (monitor/monitor.go:460) — список моделей, model=-

Ни один из путей не `/v1/chat/completions` → не двигают `vllm:num_requests_running/waiting`.
Подтверждено: пробы уже по не-активностному пути (docs/proxy-integration.md, «Probes»).

Новый читатель прокси (`internal/node/proxy_load.go`) — только чтение файла
`node.proxy_access_log` (хвост), HTTP к прокси НЕ ходит. Активность не смещает.

## 2. SLEEPING ≠ DOWN

`model.ServerSleeping` (internal/model/model.go): оператор ставит `sleep` (UP/DOWN→SLEEPING),
`wake` (SLEEPING→UP). Липко к падениям health (sticky): один живой `/health` сам возвращает UP.
Во время SLEEPING аренды не выдаются и не сбрасываются flap-алерты (scheduler.ServerState
сбрасывает аренды только для st != ServerDraining, так что SLEEPING отпускает текущие аренды).
Тесты: internal/model/server_sleeping_test.go (SetSleeping/Wake/sticky/Down-незатронут) — PASS.

## 3. external_occupies_slot (по умолчанию true)

`config.Server.ExternalOccupiesSlot *bool` (nil → true) + `OccupiesSlot()`.
`scheduler.SetExternal` затирает ext=0, если `!sv.OccupiesSlot` (внешний клиент не
занимает слот). Проведено через `scheduler.ServerView.OccupiesSlot` + прод-адаптер
(cmd/runpilot/serve.go gwServers.List). Тесты: internal/scheduler/occupies_slot_test.go — PASS.

## 4. Узел читает у прокси (KindProxyLoad)

`proto.KindProxyLoad` (node→coordinator), поля `InFlight` + `Tenants`.
`node.RunProxyLoad` (internal/node/proxy_load.go): каждые scan_interval_sec читает хвост
`node.proxy_access_log`, строки `{time} {ip} model=<alias> {METHOD} {path} {status}`;
alias из `model=`, `model=-` (пробы/health) исключён; InFlight = число запросов за окно
(proxy_window_sec, по времени строки), Tenants = разные alias'ы. `node.ProxyLoadEnabled()`
требует и лог, и server.

Координатор: `hub.SetProxyLoad(server, inFlight, tenants)` (internal/api/hub.go) +
`hub.ProxyLoad(server)`. Оба транспорта (WS + embedded ApplyNodeMsg) обрабатывают
KindProxyLoad. Карточка сервера: `monCurrent.Proxy` (internal/api/monitoring.go) +
web/app/views/monitoring.js (строка «Прокси: N в работе · абоненты: a, b»).

## 5. Бэнч на фейковом прокси

`TestRunProxyLoadLoop` (internal/node/proxy_load_test.go): файл-лог фейкового прокси
(2 свежих запроса qwencoder+botboss, 1 проба model=-, 1 запрос вне окна) → узел шлёт
KindProxyLoad{server=vzu5, in_flight=2, tenants=[botboss qwencoder]}. PASS.
Разбор (TestParseProxyAccessLog*) — PASS. HTTP прокси бэнч не трогал (активность не смещена).

## 6. Выкат модели runpilot — на владельца (порядок)

Наблюдение (противоречие с ТЗ «кодеров 0»): в момент проверки vzu5 ЗАНЯТ —
gpu 100%, gen_tok_s 57, ext=1, слот в `external` (GET /api/v1/servers). Модель сервера —
`s.Upstreams.OpenAI.Model` (сейчас qwencoder), не выведена в /api/v1/servers-вид.
Гейт: `runpilot` ещё НЕ в allowed_models (/opt/vllm/config.yaml, root) на обеих машинах.
Поэтому смену модели на владельца в правильном порядке (см. отчёт), не самовольно, пока vzu5 занят.

## Команды гейтов

`go build ./...` — OK. `go vet ./...` + staticcheck — OK. `go test -race ./...` — PASS везде,
кроме предсуществующих environment-сбоев (не от этапа 2/3):
- internal/browser: 5 тестов (нет /usr/bin/Xvfb);
- internal/doctor: TestDefaultChecksValid (tmux «next-3.4» не парсится).
`make lint-web lint-literals lint-hosts` — OK (R2).
