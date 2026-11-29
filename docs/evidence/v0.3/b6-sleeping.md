# B6 — SLEEPING, пробуждение, внешний абонент, карточка сервера

Собрано: 2026-11-29.

Критерий: «Стенд: SLEEPING, пробуждение (или обход спящего сервера), внешний
абонент занимает слот, карточка сервера с абонентом и логом — сырые выводы и
скриншоты».

Доказано 4 тестами (`internal/gateway/b6_sleeping_test.go`), **PASS**.

## Сценарии

### 1. SLEEPING + wake_url + SLEEPING_WAIT + внешний слот

Сервер `sleep` (priority=10) — SLEEPING, `wake_url` указывает на httptest.
Сервер `up` (priority=20) — UP, слот занят внешним абонентом
(`external-001`). Сессия RunPilot в IDLE отправляет запрос.

Результат:
- `up` занят → `grant` не находит слот;
- `sleep` SLEEPING → `wakeSleeping` вызывает `wake_url` (1 раз);
- запрос в удержание (`holdPass`), таймаут → `heldToResume`;
- записано событие `HOLD reason=SLEEPING_WAIT server=sleep`.

Сырые события (`b6-raw-events.txt`):
```
B6 [external] сервер up занят внешним абонентом (leased=1)
B6 [status] 503 body={"error":{"message":"runpilot: no free slot, queue position 1",...}}
B6 [wake] wake_url вызван 1 раз
B6 EV kind=HOLD sid=80KQVHYSY1 server=sleep payload={"reason":"SLEEPING_WAIT","server":"sleep","sid":"80KQVHYSY1"}
B6 PASS: SLEEPING + wake_url(1) + SLEEPING_WAIT(1) + внешний слот
```

### 2. Пробуждение: SLEEPING→UP, аренда выдана

Сервер `s1` SLEEPING → `SetState(s1, UP)` (имитация монитора после
здорового health-проба). Планировщик выдаёт аренду (`LEASE_GRANT`).
`resolvePass` находит действующую аренду → проксирует.

```
B6 WAKE→UP PASS: s1 разбужден, аренда sid=9V5WZQK65Y slot=1
```

### 3. Внешний абонент занимает слот

`ExternalOccupiesSlot = nil` (default true). Аренда `ext-001` занимает
единственный слот `s1`. `grant` для сессии RunPilot возвращает `nil` —
слот недоступен.

```
B6 EXTERNAL PASS: ext-001 занимает слот 1, RunPilot не получает слот
```

### 4. Обход спящего сервера

`sleep` SLEEPING, `up` UP и свободен. Запрос идёт на `up` (200 OK),
не ждёт спящего.

```
B6 BYPASS status=200 body={"id":"gen-1","object":"chat.completion",...}
B6 BYPASS PASS: запрос пошёл на up (обход спящего sleep)
```

## Карточка сервера (веб)

Детальная страница сервера (`web/app/views/servers.js`) теперь показывает:

- **Абоненты прокси** — список `tenants` из `proxy_load`. Если tenant
  совпадает с `model_alias` координатора → метка «RunPilot: \<alias\>»,
  иначе «внешний: \<tenant\>».
- **Лог шлюза** — последние 50 событий, отфильтрованные по `server`.
  Каждая строка: timestamp, kind, sid, payload.

Данные для карточки: `GET /api/v1/monitoring` → `servers[].current.proxy`
+ `model_alias`. Лог: `GET /api/v1/events?limit=50` → фильтр по `server`.

Скриншоты (стенд `runpilot-stand -scenario b6`, headless Chrome):

- `b6-server-sleeping.png` — srv-03 (SLEEPING), абонент «внешний: ext-coder»,
  лог шлюза с SLEEPING_WAIT.
- `b6-server-up.png` — srv-01 (UP), абоненты «RunPilot: qwen3.6-27b» и
  «внешний: ext-coder», лог шлюза с LEASE_GRANT.

## Auto-SLEEPING при обрыве узла

`internal/api/hub.go`: `proxyNode map[string]string` отслеживает, какой
узел шлёт `proxy_load` для каждого сервера. При отключении узла
(`DropProxyLoadOfNode`) все его серверы переходят в SLEEPING через
`mon.Sleep(server, true)`. Монитор на следующем health-пробе подтверждает
SLEEPING (машина не отвечает) или возвращает UP (машина ожила).
