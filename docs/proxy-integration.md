# Интеграция с прокси перед vLLM (этап 0 — только чтение)

Собрано: 2026-11-28. Прокси — **отдельный инструмент владельца** (не часть RunPilot),
код и конфиг читаются, но не правятся. Ключи в конфиге не печатаются.

Машины с прокси: **3p14-aaa (100.124.155.106)** и **vzu5-big (100.126.222.23)** —
идентичные установки. **vzu5-wall (100.95.195.40)** — только координатор, своего vLLM
и прокси **нет** (RunPilot-сервер «vzu5» обращается к прокси vzu5-big).

## 1. Юнит / бинарник / конфиг / пользователь / порты

| Компонент | Путь | Пользователь | Порт / роль |
|---|---|---|---|
| Прокси (гейт) | `/opt/vllm/vllm-gate.py` (Python, 164 стр) | **root** | слушает `0.0.0.0:8004` |
| Юнит гейта | `/etc/systemd/system/vllm-gate.service` (`Restart=always`, `RestartSec=3`) | root | — |
| Конфиг гейта | `/opt/vllm/config.yaml` (секция `gate:`) | root | — |
| vLLM (аппарат) | `vllm serve … --host 0.0.0.0 --port 8000` (root), контейнер docker | root | `127.0.0.1:8005` → контейнер `:8000` (docker-proxy) |
| Менеджер профиля vLLM | `vllm-pi.service` (`vllm-start`/`vllm-stop` = `docker compose up/stop`) | root | поднимает/останавливает контейнер vLLM |
| Авто-стоп | `vllm-autostop.service` → `/opt/club3090-local/vllm-autostop-watch.sh` | root | поллит `127.0.0.1:8004/metrics` |

Цепочка: **RunPilot → гейт `:8004` → upstream `127.0.0.1:8005` → vLLM `:8000`**.
Гейт принимает `Authorization: Bearer <external_api_key>`, переписывает модель в
`internal_model_name`, проксирует в vLLM под `internal_api_key`.

Конфиг `gate:` (значения ключей скрыты):
```
listen = 0.0.0.0:8004
upstream = 127.0.0.1:8005
internal_model_name = qwen3.8-27b
external_api_key = <скрыт>   # клиент предъявляет его (RUNPILOT_VLLM_KEY обязан им заканчиваться)
internal_api_key = <скрыт>   # гейт предъявляет vLLM
allowed_models = [openclaw, qwencoder, moxmate, botboss, propertyboss, nextlife, other]
log_dir = /var/log/vllm-gate
```

## 2. Как определяется абонент (карта «имя модели → абонент»)

Абонент = **имя модели-алиаса**, которую клиент запрашивает в `payload.model`. Гейт:
- принимает запрос, только если `model` ∈ `allowed_models` (иначе 400);
- переписывает `payload.model = internal_model_name` и проксирует;
- пишет в лог имя модели, которую запросил клиент.

**Сейчас заданы имена-абоненты:** `openclaw, qwencoder, moxmate, botboss, propertyboss,
nextlife, other`. **`runpilot` в списке НЕТ.**
**Что использует RunPilot:** на обоих серверах — `qwencoder` (агент выставил его в
этапе 4 переноса). Подтверждено по логу: `model=qwencoder` × 726, `model=runpilot` × 0.

> Этап 3, п.1: RunPilot должен обращаться под именем `runpilot`. Правка для владельца:
> добавить `runpilot` в `gate.allowed_models` в `/opt/vllm/config.yaml` + рестарт гейта.
> До применения RunPilot работает с текущим именем `qwencoder`.

## 3. Как читается лог обращений и текущие запросы в работе

**Лог** — `/var/log/vllm-gate/access.log`, строка (записывается ПОСЛЕ завершения
запроса, т.е. только завершённые):
```
{ISO-время} {client-ip} model={алиас|-} {METHOD} {path} {HTTP-статус}
# пример:
2026-11-28T19:16:21 100.95.195.40 model=qwencoder POST /v1/chat/completions 200
2026-11-28T19:15:47 100.95.195.40 model=- GET /v1/models 200
```
Абонент = поле `model=` (+ `client-ip`). Инференс = `POST /v1/chat/completions`;
служебные = `GET /v1/models`, `GET /health`, `GET /metrics` (у них `model=-`).

**Текущие запросы в работе:** гейт их **НЕ отслеживает** (ThreadingHTTPServer, лог
ведётся после завершения). Отдельного HTTP-эндпоинта `/active` или файла
«в работе» в гейте **нет**. Запросы в работе и их счётчики видны только в
`vLLM:/metrics` (`vllm:num_requests_running`, `vllm:num_requests_waiting`) — это
читает авто-стоп, но в файл/эндпоинт для внешнего потребителя гейт их не выносит.

> Для этапа 3 (п.4–5: «узел читает у прокси запросы в работе и их абонентов») нужен
> либо эндпоинт/файл в гейте (правка владельца), либо RunPilot выводит это из
> `vLLM:/metrics` (общие счётчики, без привязки к абоненту) + из `access.log`
> (завершённые, с абонентом). Точная привязка «какой абонент держит слот СЕЙЧАС»
> из существующего гейта не читается — см. блок правок владельцу.

## 4. Автовыключение (авто-стоп)

`vllm-autostop-watch.sh` (root): поллит `http://127.0.0.1:8004/metrics` каждые
**15 с** (`POLL=15`).
- **Включается** только если существует флаг-файл `/run/vllm-autostop/enabled`;
  лимит простоя — из `/run/vllm-autostop/idle_limit` (по умолчанию **3600 с**).
- **Активность** = изменение счётчиков из `/metrics`:
  `vllm:num_requests_running`, `vllm:num_requests_waiting`,
  `vllm:request_success_total`, `vllm:prompt_tokens_total`,
  `vllm:generation_tokens_total`.
- Если счётчики не менялись дольше `idle_limit` → `logger "vLLM idle for Xm"`,
  `rm -f /run/vllm-autostop/enabled`, **`shutdown -h now`** — гасит **ВСЮ МАШИНУ**.
- Если `/metrics` пуст (vLLM уже упал) — таймер простои сбрасывается (повторно
  не гасит).

**Что выключается:** не контейнер/машина по отдельности — **вся машина**
(`shutdown -h now`), не только vLLM.
**Таймер:** `idle_limit` (по умолч. 3600 с), файл `/run/vllm-autostop/idle_limit`.
**Какие запросы = активность:** только реальный инференс (`POST /v1/chat/completions`
меняет `*_tokens_total`/`num_requests_running`). **`GET /v1/models`, `GET /health`,
`GET /metrics` счётчики НЕ меняют → пробы RunPilot НЕ продлевают таймер и НЕ будят**
(этап 3, п.2 — текущее поведение RunPilot уже корректно: он полирует `/metrics`+`/health`).
**Пробуждение:** **по сети (WoL) НЕТ** (поиск `wakeonlan/wakeup/poweron` по
`/opt/club3090-local` + `/etc/systemd` — пусто). После `shutdown -h now` машина
пробуждается только внешним включением питания; затем `vllm-pi.service` поднимает
vLLM-контейнер (`vllm-start` = `docker compose up -d`). Уровень «только контейнер
остановлен» (машина жива) поднимается `systemctl start vllm-pi.service`.
**Сколько длится:** до следующего `idle_limit` простоя (по умолч. 1 ч).

**Состояние сейчас (2026-11-28):** `/run/vllm-autostop/` на обеих машинах **отсутствует**
→ авто-стоп **выключен** (флаг не задан), vLLM работает без самогашения.

## Блок правок для владельца (этап 3)

1. **Имя `runpilot`** — на **каждой** машине (3p14-aaa, vzu5-big) в `/opt/vllm/config.yaml`:
   добавить `runpilot` в `gate.allowed_models`, затем `systemctl restart vllm-gate.service`.
2. **Привязка «абонент держит слот сейчас»** — гейт не выносит текущие запросы.
   Для этапа 3 (п.4–5) либо добавить в гейт эндпоинт/файл в-работе (с абонентом),
   либо RunPilot сводит это из `vLLM:/metrics` (счётчики) + `access.log` (абоненты).
   Решение фиксируется в этапе 3.

## 5. Пункт B5 — по каждой машине, со ссылками на строки кода/конфига

Собрано: **2026-11-29** (B5). Исходники гейта и авто-стопа вычитаны на обеих машинах
(`cat -n`): **`vllm-gate.py` (164 стр) и `vllm-autostop-watch.sh` (35 стр) побайтово
идентичны на 3p14-aaa и vzu5-big** — один набор ссылок по строкам покрывает обе. Сырые
копии с номерами строк — в `docs/evidence/v0.3/vllm-*.txt`.

Путь гейта и авто-стопа на обеих машинах: гейт `/opt/vllm/vllm-gate.py`, конфиг
`/opt/vllm/config.yaml`, авто-стоп `/opt/club3090-local/vllm-autostop-watch.sh`
(юнит `/etc/systemd/system/vllm-autostop.service`). Пользователь чтения: 3p14-aaa —
`user@100.124.155.106`, vzu5-big — `botagent@100.126.222.23` (файлы root, но world-readable).

### 5.1. Цепочка и алиас (обе машины)

- Гейт слушает `0.0.0.0:8004`, upstream `127.0.0.1:8005` — `config.yaml:8-9`;
  `vllm-gate.py:16-19` (разбор `listen`/`upstream`), `:162` (bind).
- Алиас→внутренняя модель: `vllm-gate.py:20` (`INTERNAL_MODEL`), `:129`
  (`payload["model"] = INTERNAL_MODEL`), `config.yaml:10` (`qwen3.8-27b`).
- Разрешённые алиасы: `vllm-gate.py:23` (`ALLOWED = set(GATE["allowed_models"])`),
  `:126` (проверка `model in ALLOWED`), `config.yaml:13-20`.
- **`runpilot` в `allowed_models` НЕТ** (`config.yaml:13-20`): сейчас RunPilot ходит
  как `qwencoder` (`config.yaml:15`). Правка владельца — добавить `runpilot` (см. §2,
  п.1 и `scripts/owner/gate-add-runpilot.sh`).

### 5.2. Определения (авто-стоп) — по строкам `vllm-autostop-watch.sh`

| Понятие | Строки | Что |
|---|---|---|
| **Цель авто-выключения** | `:31` | `shutdown -h now` — гасит **всю машину** (не контейнер vLLM). |
| **Таймер** | `:4` `LIMIT_FILE`, `:12` | файл `/run/vllm-autostop/idle_limit`, по умолчанию **3600 с**. |
| **Условие срабатывания** | `:11` | цикл жив, пока существует флаг `/run/vllm-autostop/enabled`. |
| **Определение активности** | `:21-23` | сигнатура = 5 счётчиков vLLM из `/metrics`: `num_requests_running`, `num_requests_waiting`, `request_success_total`, `prompt_tokens_total`, `generation_tokens_total`. |
| **Сброс таймера** | `:24-27` | смена сигнатуры → `idle_since` обновляется. |
| **Гашение** | `:27-32` | простоя ≥ `idle_limit` → `logger`, `rm -f enabled`, `shutdown -h now`. |
| **Поллинг** | `:5` `URL=…:8004/metrics`, `:6` `POLL=15` | читает **гейт** `:8004/metrics` (прокси vLLM `:8000`), каждые 15 с. |

### 5.3. Механизм пробуждения + длительность

- **Пробуждение по сети (WoL): НЕТ.** После `shutdown -h now` (`watch.sh:31`) машина
  включается только **внешним включением питания**; затем `vllm-pi.service` поднимает
  vLLM-контейнер (`vllm-start` = `docker compose up -d`). (Поиск `wakeonlan/wakeup`
  по `/opt/club3090-local`+`/etc/systemd` — пусто.)
- **Длительность работы:** до следующего простоя ≥ `idle_limit` (по умолч. 1 ч,
  `watch.sh:12,27-31`).
- Авто-стоп активен, только пока существует флаг `/run/vllm-autostop/enabled`
  (`watch.sh:11`); без флага скрипт выходит из цикла и сервис «inactive».

### 5.4. Почему служебные вызовы RunPilot не продлевают таймер

- Служебные GET-вызовы RunPilot (`GET /metrics`, `GET /health`, `GET /v1/models`)
  гейт логирует как `model=-` (`vllm-gate.py:156` — `/v1/models`; `:159` — прочий GET,
  включая `/metrics`/`/health`) и проксирует read-only (`:158`).
- Сигнатура авто-стопа (`watch.sh:21-23`) — только 5 счётчиков vLLM; read-only GET
  счётчики **не меняет** → сигнатура не меняется → `idle_since` не сбрасывается
  (`watch.sh:24-27`). **Пробы RunPilot не продлевают таймер и не будят машину.**
- Продлить таймер может только реальный инференс: `POST /v1/chat/completions`
  (`vllm-gate.py:114-132`) меняет `prompt/generation_tokens_total`, `request_success_total`,
  `num_requests_running` → смена сигнатуры (`watch.sh:21-27`).

Подтверждено по live-логу гейта (2026-11-29): координатор `100.95.195.40` шлёт
`GET /metrics`, `GET /health` (`model=-`) + реальный инференс другого абонента
`POST … model=moxmate` — см. сырой лог в `docs/evidence/v0.3/`.

### 5.5. Что различается по машинам

| Аспект | 3p14-aaa | vzu5-big |
|---|---|---|
| Гейт `vllm-gate.py` | идентичен | идентичен |
| Авто-стоп `watch.sh` | идентичен | идентичен |
| Конфиг `gate:` | идентичен (`config.yaml:7-21`) | идентичен |
| Пути моделей `profiles:` | `/mdisk/models/…` (`config.yaml:29,36,43,50,55`) | `/opt/models/…` (те же строки) |
| Юнит `vllm-autostop.service` | `After=network-online.target docker.service vllm-gate.service` (юнит `:3`) | `After=vllm-pi.service` + `Requires=vllm-pi.service` (юнит `:3-4`) |

### 5.6. Текущее состояние (2026-11-29)

- `/run/vllm-autostop/` на обеих машинах **отсутствует** → авто-стоп **выключен**
  (флаг `watch.sh:3` не задан, цикл `:11` не заходит).
- `systemctl is-active`: `vllm-gate.service` = **active**, `vllm-autostop.service` = **inactive** — на обеих.
