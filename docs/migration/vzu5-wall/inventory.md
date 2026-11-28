# Инвентаризация: перенос ядра RunPilot с 3p14-aaa на vzu5-wall

Собрано: 2026-11-28 (только чтение). Сырые выводы: `docs/evidence/vzu5-wall-move/raw/`.

## Топология (текущая)

| Машина | Tailscale IP | Роль сейчас |
|---|---|---|
| 3p14-aaa | 100.124.155.106 | **координатор** (serve) + встроенный узел 3p14-aaa + vLLM (порт 8000/8004) |
| vzu5-wall | 100.95.195.40 | узел (оставшийся от vzu5-claw), Go 1.27.2, Chrome+Chromium |
| vzu5-big | 100.126.222.23 | узлы admin + botagent + vLLM (8004) |

## 1. 3p14-aaa — user-юниты (полный текст)

### `~/.config/systemd/user/runpilot.service` (enabled, active)
```
[Unit]
Description=RunPilot coordinator
After=network-online.target
Wants=network-online.target

[Service]
Environment=PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin
Type=simple
KillMode=process
EnvironmentFile=%h/.config/runpilot/env
ExecStart=%h/.local/bin/runpilot serve
StandardError=append:%h/runpilot-coord.log
StandardOutput=append:%h/runpilot-coord.log
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
```

### `~/.config/systemd/user/runpilot-socks.service` (enabled, active)
SOCKS5-туннель к чешскому выходу:
```
[Unit]
Description=SOCKS5 tunnel to vzu5-claw (Czech exit)
After=network-online.target

[Service]
ExecStart=/usr/bin/ssh -N -D 127.0.0.1:1080 -o ExitOnForwardFailure=yes -o ServerAliveInterval=15 -o ServerAliveCountMax=3 -o StrictHostKeyChecking=accept-new user@vzu5-claw
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
```
Слушает `127.0.0.1:1080`. Используется как `browser.proxy` (см. п.10).

## 2. 3p14-aaa — бинарник

- Путь: `/home/user/.local/bin/runpilot` (36805552 байт, 2026-10-25)
- `go version -m`:
  - `go1.26.7 (Red Hat 1.26.7-1.el9_8)`
  - `vcs.revision=f53354d27f8e13cc9b859820e80c190dd1814c71`
  - `vcs.modified=false`
  - версия бинарника: **2026.12.44**
- HEAD репозитория: `4a0e183` (версия `cmd/runpilot/VERSION` = **2026.12.46**). Координатор на 2 версии отстает от HEAD.

## 3. 3p14-aaa — конфиг `~/.config/runpilot/config.yaml`
```yaml
browser:
    chrome_path: /opt/google/chrome/chrome
    proxy: socks5://127.0.0.1:1080
client:
    coordinator: http://100.124.155.106:8788
    token_env: RUNPILOT_TOKEN
coordinator:
    allow_cidrs:
        - 127.0.0.0/8
        - 100.64.0.0/10
    api_port: 8788
    bind: 100.124.155.106
    db_path: ~/.local/share/runpilot/runpilot.db
    gateway_port: 8787
    gateway_url: http://100.124.155.106:8787
    token_env: RUNPILOT_TOKEN
node:
    gpu: nvidia
    gpu_server: 3p14
    host: 3p14-aaa
    project_roots_default:
        - ~
        - /mdisk/myhub/test
    tmux_sockets:
        - default
web:
    bind: 127.0.0.1
    port: 8790
    public_url: https://3p14-aaa.tail46a65f.ts.net
```

### env-файл `~/.config/runpilot/env` (600, имена без содержимого)
- `RUNPILOT_VLLM_KEY`
- `RUNPILOT_TOKEN` (64 символа)

### Правила валидации, влияющие на перенос (`internal/config/config.go`)
- `coordinator.gateway_url` host **обязан** = `coordinator.bind` (строгая сверка).
- `coordinator.bind` должен входить в `allow_cidrs` (100.95.195.40 ∈ 100.64.0.0/10 — OK).
- `web.bind` **обязан быть петлевым** (`IsLoopback`): веб доступен только через `tailscale serve`.

## 4. 3p14-aaa — каталог данных `/home/user/.local/share/runpilot` (374M)
- `runpilot.db` — SQLite WAL (11 247 616 байт), `-shm`, `-wal` (4 120 032). Права 0600.
- `backups/` — 12 файлов `.db` (ежедневные, 188KB–10MB).
- `browser/` — профиль Chrome (оркестратор): `Default/` (логины), `WidevineCdm/`, `component_crx_cache/`, `GPUPersistentCache/` и др.
- `dist/runpilot` — бинарник дистрибутива для self-update узлов (36805552, = координатору).
- `node/qwen/` — данные узла.
- `coordinator.log` (+`.1`, `.2`) — логи (~25MB).

### Тип БД / миграции
- SQLite (modernc.org/sqlite), WAL, `busy_timeout=5000`, одна горутина-писатель.
- `schema_version` — последние миграции до 023 (`session.os_user`).

## 5. 3p14-aaa — слушаемые порты / привязки
- `coordinator.bind = 100.124.155.106`: API `:8788`, gateway `:8787` (прямой доступ по tailnet IP).
- `web.bind = 127.0.0.1`: `:8790` (петлевой; наружу — только `tailscale serve`).
- `runpilot-socks`: `127.0.0.1:1080`.
- Проверено: `127.0.0.1:8790` → HTTP 401 (веб работает, нужен токен); `100.124.155.106:8790` → connection refused (веб не на tailnet IP — подтверждает loopback-bind).

## 6. Адреса, которые RunPilot раздаёт наружу

| Адрес | Кто использует | Значение сейчас |
|---|---|---|
| URL координатора (API) | все узлы `client.coordinator` | `http://100.124.155.106:8788` |
| URL шлюза (gateway) | кодеры `OPENAI_BASE_URL={{.Gateway}}/s/<sid>/v1` | `http://100.124.155.106:8787` (`coordinator.gateway_url`) |
| URL веба | оператор | loopback `127.0.0.1:8790`, наружу `https://3p14-aaa.tail46a65f.ts.net` (tailscale serve) |
| Шлюз у MoxHome | `/mdisk/myhub/MoxHome/config/config.yaml` (3 профиля, строки 20/33/46) | `base_url: http://100.124.155.106:8787/v1` |
| Встроенный узел 3p14 | кодеры 3p14 ходят в шлюз через `coordinator.bind` | HostIP = `100.124.155.106` |

**MoxHome** (API-клиент `moxhome`, class 4, allow_stream=1): шлёт `POST /v1/chat/completions` с `Authorization: Bearer <ключ>`. Сессия определяется **ключом** → `sid=api:moxhome` (`store.APISessionSID`), не IP. Поэтому форвардер без правки конфига MoxHome работает.

## 7. Узлы (из БД node_token + живой список API)

Живой список `GET /api/v1/nodes` (4 узла online, `raw/3p14-live-nodes.json`):

| host:os_user | HostIP | верс. бинарника | mismatch | где запущен | конфиг с адресом координатора |
|---|---|---|---|---|---|
| 3p14-aaa:user | 100.124.155.106 | 2026.12.44 | нет | **встроенный** в координатор (serve), без токена | `node.host: 3p14-aaa` в конфиге координатора |
| vzu5-wall:user | 100.95.195.40 | 2026.12.38 | **да** | `runpilot-node.service` на vzu5-wall | `/home/user/.config/runpilot/config.yaml` → `http://100.124.155.106:8788` |
| vzu5-big:admin | 100.126.222.23 | 2026.12.38 | **да** | node под `admin` на vzu5-big | `/home/admin/.config/runpilot/config.yaml` → `http://100.124.155.106:8788` |
| vzu5-big:botagent | 100.126.222.23 | 2026.12.44 | нет | node под `botagent` на vzu5-big | `/home/botagent/.config/runpilot/config.yaml` → `http://100.124.155.106:8788` |

**Механизм автообновления узлов** (W12):
- `deploy-coordinator.sh` при выкате обновляет `dist_dir` (`~/.local/share/runpilot/dist/runpilot`) = бинарнику координатора.
- Узлы self-update при рестарте до версии координатора; явная строка — `make node-upgrade-line` → `upgrade-node.sh <sha256> <coord_host>` (scp + сверка SHA256 + doctor + атомарная замена + рестарт `runpilot-node`).
- Встроенный узел 3p14 обновляется вместе с бинарником координатора.

**node_token** (БД): `vzu5-big:` (пустой os_user, 10-22), `vzu5-claw:` (пустой os_user, 09-30 — остаток от старого имени), `selftest:` (revoked), `vzu5-big:botagent` (10-25). Токены узлов — в `secrets.env` каждого узла (`RUNPILOT_NODE_TOKEN`).

## 8. Сессии / аренды / внешние кодеры (3p14, live)
- Сессии по состояниям: **IDLE=4, GONE=2** (active leases = **0**).
  - IDLE: `api:moxhome`, `api:deploycheck`, `CHPCCGN73S` (3p14-aaa), `VQWEXPF7YH` (3p14-aaa)
  - GONE: `C6C1DDV93T`, `XM43ZGWAYW` (3p14-aaa:user)
- Активные аренды: **0** (условие переключения «0 активных аренд» сейчас выполнено).
- Внешние кодеры (external_process): все в GONE; активных нет.
- tmux на 3p14 сейчас: сокет `default` не поднят (кодеров не запущено), vLLM serve на 8000.

## 9. vzu5-wall — что уже стоит
- **Юнит:** `runpilot-node.service` (enabled, active) — узел, `KillMode=process`. Координатора (`runpilot.service`) **нет** — создавать в этапе 1.
- **Бинарник:** `/home/user/.local/bin/runpilot` (36597604, `vcs.revision=b6bf682`, `vcs.modified=false`, верс. **2026.12.38**) — не HEAD, пересобрать.
- **Данные:** `~/.local/share/runpilot/node/qwen` только; `runpilot.db`/`browser`/`dist` — **нет** (создадутся при первом serve).
- **Конфиг узла:** `node.host: vzu5-wall`, `client.coordinator: http://100.124.155.106:8788`, `secrets.env` (600) с `RUNPILOT_NODE_TOKEN`.
- **Go:** `go1.27.2` в PATH (go.mod требует ≥1.26.0 — совместимо; ставлю нужную в `~/.local/go`).
- **Браузер:** `/usr/bin/google-chrome` → `/etc/alternatives/google-chrome`, `/usr/bin/chromium-browser` (есть).
- **tailscale serve:** сейчас `https://vzu5-wall.tail46a65f.ts.net:8443 → 127.0.0.1:23000` (чужой сервис). Для веба RunPilot настроить отдельное serve.
- **SSH-доступ на vzu5-big с vzu5-wall:** сейчас **отказ** (ключ vzu5-wall `user` не в authorized_keys botagent/admin). Рабочий путь — **прыжок через 3p14** (`ssh user@100.124.155.106` → `ssh botagent@100.126.222.23`), подтверждено.

## 10. runpilot-socks и browser.proxy
- `runpilot-socks.service` (3p14): **enabled, active**, SOCKS5 на `127.0.0.1:1080` → `user@vzu5-claw`.
- `browser.proxy` (3p14 конфиг): `socks5://127.0.0.1:1080` (чешский выход для браузера оркестратора).
- На vzu5-wall прокси **не нужен** (прямой выход с чешского IP) → `browser.proxy` оставить пустым.

## Блокираторы / замечания для плана
1. **vzu5-big ssh с vzu5-wall** — ключ не авторизован. Обход: прыжок через 3p14 (работает). Либо владелец добавит публичный ключ vzu5-wall в authorized_keys botagent+admin (одна команда).
2. **Веб (A3)** — `web.bind` петлевой; для `http://100.95.195.40:<port>` нужен `tailscale serve` (отдельный порт) на vzu5-wall.
3. **3p14 → отдельный узел** — встроенный узел исчезает с координатором; нужен `runpilot-node.service` + токен узла (enroll) на 3p14.
4. **Форвардер шлюза (A5)** — `socat` есть на 3p14 (без новых пакетов): `TCP-LISTEN:8787,bind=100.124.155.106 → 100.95.195.40:8787`. Идентификация: MoxHome — по ключу; кодеры 3p14 — по source-IP (=100.124.155.106, совпадает с HostIP узла).
5. **Версия** — HEAD=2026.12.46; узлы vzu5-wall (38) и vzu5-big:admin (38) отстают → после выката подтянуть до 46 (self-update / upgrade-node).

## Статус переноса (2026-11-28) — A1–A9

| # | Критерий | Статус | Доказательство |
|---|---|---|---|
| A1 | Координатор поднят на vzu5-wall | PASS | stage4-before.txt, stage4-a8-restart.txt |
| A2 | Узлы подключены (4/4 online, верс. 2026.12.46) | PASS | stage4-before.txt, stage4-node-selfupdate.txt |
| A3 | Веб доступен | ядро PASS / удалённый BLOCKED (owner-sudo) | stage4-a3-web.txt |
| A4 | LLM-выход работоспособен (3p14) | PASS | stage4-a4-llm-e2e.txt |
| A5 | MoxHome + кодеры 3p14 ходят в шлюз (форвардер) | PASS | stage4-3p14-node-gwforward.txt |
| A6 | Telegram-уведомления | BLOCKED (нет токена бота) | stage4-a6-telegram.txt |
| A7 | Оркестратор: браузер без прокси, чешский выход | PASS | stage4-a7-orchestrator-browser.txt |
| A8 | Рестарт координатора не ломает A1–A4 | PASS | stage4-a8-restart.txt |
| A9 | 3p14 координатор остановлен, данные не удалены | PASS | stage4-3p14-disable.txt |

Ядро миграции (A1, A2, A4, A5, A7, A8, A9) — PASS и стабильно (A8). A3-удалённый и
A6 — на владельце (tailscale serve sudo; токен Telegram-бота). Переименование
каталога данных 3p14 в `runpilot.moved-to-vzu5-wall` — только после PASS всех A1–A9.
