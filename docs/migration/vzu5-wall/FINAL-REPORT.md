# Перенос ядра RunPilot 3p14-aaa → vzu5-wall — ФИНАЛЬНЫЙ ОТЧЁТ

Дата: 2026-11-28. Агента-хост: **vzu5-wall (100.95.195.40)**.

## Итог

Ядро миграции **сделано и стабильно**. Координатор (API :8788 + шлюз :8787 + веб
:8790 + планировщик + БД + встроенный узел) живёт на vzu5-wall. 3p14-aaa — теперь
только узел + vLLM (координатор остановлен/выключен). Все узлы (4/4) онлайн на
2026.12.46. LLM-выход через 3p14 работоспособен. MoxHome и кодеры 3p14 ходят в
шлюз через socat-форвардер без правки их конфигов. Рестарт координатора не ломает
критические пути (A8).

**Осталось только A6 (owner-задача, ядро не блокирует):** токен Telegram-бота
(его нет в системе — см. A6). Владелец: `tailscale serve` уже поднят (A3 PASS),
данные 3p14 переименованы в `runpilot.moved-to-vzu5-wall` (item 7, файлы не
удалены), A1/A5 повторно подтверждены.

## A1–A9

| # | Критерий | Статус | Сырой вывод |
|---|---|---|---|
| A1 | Координатор поднят на vzu5-wall (serve, API+шлюз+веб) | **PASS** | `docs/evidence/vzu5-wall-move/stage4-before.txt` |
| A2 | Узлы подключены 4/4 online, верс. 2026.12.46, mismatch=false | **PASS** | `stage4-before.txt`, `stage4-node-selfupdate.txt` |
| A3 | Веб доступен (loopback + tailscale serve 443, Tailscale-User-Login) | **PASS** | `stage4-a3-web.txt` |
| A4 | LLM-выход работоспособен (кодер дописал a4_out.txt="A4-OK") | **PASS** | `stage4-a4-llm-e2e.txt`, `stage4-lease-vzu5.txt` |
| A5 | MoxHome + кодеры 3p14 → шлюз (socat-форвардер 8787) | **PASS** | `stage4-3p14-node-gwforward.txt`, `stage6-item7-data-rename.txt` |
| A6 | Telegram-уведомления | **owner-задача** (нет токена бота в системе) | `stage4-a6-telegram-search.txt` |
| A7 | Оркестратор: браузер без прокси, чешский выход (89.176.30.20 CZ) | **PASS** | `stage4-a7-orchestrator-browser.txt` + `a7-browser-ifconfig.png` |
| A8 | Рестарт координатора не ломает A1–A4 | **PASS** | `stage4-a8-restart.txt` |
| A9 | 3p14 координатор stopped/disabled, данные не удалены | **PASS** | `stage4-3p14-disable.txt` |

### A3 (деталь)
Веб-сервер поднят на loopback 127.0.0.1:8790, cookie-auth (логин /web/login,
заголовок Tailscale-User-Login), без аута отвечает 401 «нужен вход». Удалённый
доступ с tailnet требует собственный `tailscale serve` — единственный текущий
обработчик (`:8443 → 127.0.0.1:23000`) чужой сервис, веб наружу не подан.
Добавление serve требует root (serve-config denied для не-root).

### A6 (деталь)
Ни в config.yaml, ни в env, ни в процессах нет ни `notify:`, ни `RUNPILOT_TG_TOKEN`.
Существующий `/home/user/tg-bot/bot.py` — чужой SimBridge (Telethon user-session,
не бот-токен, не runpilot-notify). Токен бота отсутствует в системе → A6 требует
владельца: создать бота + выдать токен + chat_id.

## Что изменено

### vzu5-wall (новый координатор)
- `~/.config/systemd/user/runpilot.service` — создан (enabled, active), KillMode=process.
- `~/.config/runpilot/config.yaml` — конфиг координатора (bind 100.95.195.40,
  gateway_url на 100.95.195.40:8787, web.loopback, browser.proxy пусто).
- `~/.config/runpilot/env` (600) — RUNPILOT_TOKEN + RUNPILOT_VLLM_KEY.
- `~/.local/share/runpilot/` — runpilot.db (+ -wal/-shm, sha256 сверен), browser/,
  dist/, backups/ — скопированы с 3p14.
- `~/.local/bin/runpilot` — пересобран на HEAD 2026.12.46.
- Встроенный узел vzu5-wall (node.host: vzu5-wall).

### 3p14-aaa (теперь узел)
- `runpilot.service` + `runpilot-socks.service` — **disabled + inactive** (координатор и SOCKS-туннель остановлены).
- Данные `~/.local/share/runpilot` — **НЕ удалены** (каталог переименовать в
  `runpilot.moved-to-vzu5-wall` — только после PASS всех A1–A9).
- `runpilot-node.service` (KillMode=process, узел 3p14-aaa:user) — enabled, active.
- `runpilot-gw-forward.service` (socat 8787 → 100.95.195.40:8787) — enabled, active.
- Конфиг узла: client.coordinator = http://100.95.195.40:8788.

### vzu5-big (узлы)
- Узлы `admin` + `botagent`: client.coordinator переведён на http://100.95.195.40:8788
  (стандартное автообновление, без ручной замены бинарника).

## Команды владельцу (то, что не делает агента)

1. **A3 — удалённый веб** (на vzu5-wall, одна команда):
   ```
   sudo tailscale serve --https 8444 http://127.0.0.1:8790
   ```
   затем в `~/.config/runpilot/config.yaml`: `web.public_url: https://vzu5-wall.tail46a65f.ts.net:8444`
   и `systemctl --user restart runpilot.service`.
   (Альтернатива без root: один раз `sudo tailscale set --operator=$USER`.)

2. **A6 — Telegram** (владельцу):
   - Создать бота у @BotFather, взять токен.
   - В `~/.config/runpilot/env` (600): `RUNPILOT_TG_TOKEN=<токен>`.
   - В `~/.config/runpilot/config.yaml` добавить:
     ```yaml
     notify:
       telegram:
         bot_token_env: RUNPILOT_TG_TOKEN
         chat_ids: ["187636719"]
     ```
   - `systemctl --user restart runpilot.service`.

3. **vzu5 — vLLM-гейт** (server vzu5 = MODEL_PROBLEM): владельцу выдать вгейт
   vzu5 `external_api_key` + allowed-alias модели, иначе server vzu5 не участвует
   в выдаче (3p14 покрывает LLM-выдачу — A4 не блокируется).

4. **ssh vzu5-wall → vzu5-big — решено**: публичный ключ vzu5-wall добавлен в
   authorized_keys botagent+admin; прямой ssh по 100.126.222.23 работает
   (подтверждено 2026-11-28). Прыжок через 3p14 не нужен.

5. **После PASS всех A1–A9 — переименование данных 3p14** (сейчас отложено):
   ```
   mv ~/.local/share/runpilot ~/.local/share/runpilot.moved-to-vzu5-wall
   ```
   (файлы не удалять — оставить для отката).

## Коммиты + тег

- Коммит миграции: **8d906b6** (main) — evidence + docs (HANDOFF.md,
  inventory.md, FINAL-REPORT.md + evidence п.1–6).
- Тег **v0.2.0** → `8d906b6` (= main = локальный HEAD).
- Push: `git push origin main && git push origin v0.2.0` — **за владельцем**
  (ssh-ключ vzu5-wall не в GitHub → `git ls-remote` = Permission denied). После
  пуша `git ls-remote origin` покажет main = 8d906b6 = v0.2.0.

### Этап 5 (item 6) — подтверждено сырыми выводами (2026-11-28)
- **Репо 3p14:** `/mdisk/myhub/RunPilot` → **`RunPilot.moved-to-vzu5-wall`** +
  `MOVED.md` (файлы не удалены; ничего в рантайме на этот путь не ссылается).
- **QWEN.md:** в репо **нет** — handoff-роль выполняет `docs/HANDOFF.md`
  (обновлён: топология vzu5-wall + vzu5-big ssh напрямую).
- **compress-failure** (`internal/api/commands.go`, `compress-failure-
  investigation.md`, `internal/api/compress_test.go`) — **НЕ в коммите**,
  остался в рабочем дереве.

Сырые выводы Этапа 5: `docs/evidence/vzu5-wall-move/stage5-item6-etap5.txt`.
