# v0.3.0 — единый отчёт (этап 0–4)

ТЗ: Telegram-форум, отказ от ввода и терминала в вебе, интеграция с прокси серверов.
Правила переноса соблюдены: адресация по Tailscale IP; systemd — только через
user-менеджер (busctl --user); тесты — только на фейковых проектах; реальные
проекты не тронуты; токены не печатались; vLLM и docker не трогались.

Коммиты: 6dd166f (CHANGELOG v0.3.0, тег v0.3.0), 3b1f08b (этап 3), 8891fe4 + 65289b5
(этап 2), 49c1b59 (B1: /compress + док прокси), 7f81d2d (этап 0). Выкат: бинарник
2026.12.46 (тег v0.3.0) развёрнут и запущен, оба сервера UP, 4 узла подключены.

## B1 — Telegram-форум (этап 1)
Сырой вывод: docs/proxy-integration.md (форум зарегистрирован в web) + B1-проверка
этого сессии (после этапа 1, до этапов 2/3).
- Форум `/` в web: `GET /api/v1/chats?scope=forum` → id 5, name «Координатор».
- Координатор отвечает в форуме: `GET /api/v1/chats/5/turns` → ход, assistant,
  «привет, координатор на связи». Gateway :8787 отвечает (200).
Код: internal/api/telegram.go (форум+каналы) + web/app/views/chat.js (вкладки
Форум|Каналы).

## B2 — Пробы только по не-активностному пути (этап 3)
Сырой вывод: docs/evidence/v0.3/proxy-integration.md §1.
Координатор ходит к прокси лишь на /health, /metrics, /v1/models (monitor/monitor.go
374/524/460) — все model=-, не /v1/chat/completions. Новый читатель прокси
(internal/node/proxy_load.go) — только чтение файла access.log, HTTP к прокси не ходит.

## B3 — Узел читает u прокси запросы в работе + абонентов (этап 3)
Сырой вывод: proxy-integration.md §4–5. `proto.KindProxyLoad` (node→coordinator),
поля InFlight + Tenants. `node.RunProxyLoad` читает хвост `node.proxy_access_log`,
alias из `model=`, `model=-` (пробы) исключён, InFlight = запросы за окно,
Tenants = разные alias'ы. Координатор: hub.SetProxyLoad/ProxyLoad; оба транспорта
(WS + embedded) обрабатывают KindProxyLoad. Карточка сервера: monCurrent.Proxy +
web/app/views/monitoring.js («Прокси: N в работе · абоненты: a, b»).
Бэнч на фейковом прокси: TestRunProxyLoadLoop (proxy_load_test.go) → узел шлёт
KindProxyLoad{server=vzu5, in_flight=2, tenants=[botboss qwencoder]}. HTTP прокси
бэнч не трогал.

## B4 — Убрать ввод и терминал из веба (этап 2)
Сырой вывод: docs/evidence/v0.3/b4-table.md + b4-coordinator.txt + b4-*.sample.
- Панель кодера (coder.html) — 33 строки: только чтение (профиль+репо+prompt),
  tmux-указание «управление на узле», без терминала и без старта.
- Панель промта (prompt.html) — 26 строк: только чат, без очереди/стартового
  промпта, без xterm.
- Терминальный стек удалён: components/terminal.js + lib/panels-bridge.js,
  web/vendor/{term.js,xterm.css}, панель web.terminal_* из web.html (migration 027).
- Точка входа: web.html + app.js (без import terminal).
Перед (8891fe4): 9019 строк в web.html; терминальная секция 288 строк; vendor
term.js 125 КБ; панели coder/prompt 1093 строк.
После (3b1f08b): 8731 строк (−288); терминальная секция 0; vendor term.js удалён
(−125 КБ); панели coder/prompt 59 строк (−1034).
Кнопки «Собрать prompt»/«Очистить и запустить» — нет (grep 0).

## B5 — SLEEPING отдельно от DOWN (этап 3)
Сырой вывод: proxy-integration.md §2. `model.ServerSleeping`; оператор sleep/wake;
липко к падениям health (sticky), живой /health сам возвращает UP. Во сне аренды не
выдаются, flap-алерты не гасят. Тесты: internal/model/server_sleeping_test.go.

## B6 — Имя модели runpilot (этап 3) + смена — НА ВЛАДЕЛЬЦА
Сырой вывод: proxy-integration.md §6. Наблюдение-противоречие: в момент проверки
vzu5 ЗАНЯТ (gpu 100%, gen_tok_s 57, ext=1, слот external) — против ТЗ «кодеров 0».
Гейт: `runpilot` ещё НЕ в allowed_models на обеих машинах. Поэтому смена модели —
владельцу, в правильном порядке (см. ниже), пока vzu5 занят.
Эндпоинт смены: `POST /api/v1/servers/vzu5/use-model` body `{"model":"runpilot"}`
(internal/api/servers_ops.go:267/322).

## B7 — external_occupies_slot по умолчанию true (этап 3)
Сырой вывод: proxy-integration.md §3. `config.Server.ExternalOccupiesSlot *bool`
(nil→true) + OccupiesSlot(); scheduler.SetExternal затирает ext=0, если
!OccupiesSlot. Тесты: internal/scheduler/occupies_slot_test.go.

## B8 — Панель кодера (без промпта) + панель промта (без кодера) (этап 2)
Сырой вывод: docs/evidence/v0.3/b4-coder-reading.sample + b4-prompt-only.sample
(скриншоты, после этапа 2). B8-1: панель кодера без терминала — только чтение.
B8-2: панель промта без терминала — только чат.

## Команды гейтов
go build ./... OK. go vet + staticcheck OK. go test -race ./... — PASS везде, кроме
предсуществующих environment-сбоев (не от этапов 2/3): internal/browser (нет
/usr/bin/Xvfb, 5 тестов) + internal/doctor TestDefaultChecksValid (tmux «next-3.4»).
make lint-web lint-literals lint-hosts OK (R2). gitleaks не установлен → secret-scan
grep по diff (bearer/sk-/AKIA/ghp_/xox/private-key) — чистый.

## Команды владельцу (по машинам, порядок)

### 1. Гейт allowed_models — ОБЕ машины, root/владелец, ПЕРЕД тем как кодер пойдёт
Машин 3p14-aaa (100.124.155.106) и vzu5-big (100.126.222.23). `runpilot` ещё не в
allowed_models (/opt/vllm/config.yaml). Добавить `runpilot` в allowed_models и:
```
sudo systemctl restart vllm-gate.service
```
Добавить runpilot в allowed_models ДО того, как запустится любой кодер с моделью
runpilot, иначе гейт отдаст 400.

### 2. Смена модели сервера vzu5 на runpilot (координатор, после пункта 1)
```
curl -sS -X POST -H "Authorization: Bearer $RUNPILOT_TOKEN" \
  http://100.95.195.40:8788/api/v1/servers/vzu5/use-model \
  -H "Content-Type: application/json" -d '{"model":"runpilot"}'
```
Отклик: {"server":"vzu5","model":"runpilot"}. (Правило: токены не печатать —
$RUNPILOT_TOKEN из /home/user/.config/runpilot/env.)

### 3. proxy_load на узле vzu5 (3p14-aaa) — чтобы карточка сервера заполнилась
В конфиге узла (node.* ) задать:
```
node.proxy_access_log: /var/log/vllm-gate/access.log
node.proxy_server:     vzu5
node.proxy_window_sec: 60
```
Тогда узел начнёт шлать KindProxyLoad и в карточке vzu5 появится строка
«Прокси: N в работе · абоненты: ...». До этого карточка есть, а данные нет.

### 4. Push в GitHub владельца (alexolvin)
```
git push origin v0.3.0 && git push origin HEAD
```
