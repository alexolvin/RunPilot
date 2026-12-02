# Item 4 — «Подключиться снаружи» с connect_user: стендовые проверки

Дата: 2026-12-02 00:44 UTC (vzu5-wall)
Бинарник стенда: /tmp/rp-stand/runpilot (commit 56ca970, version 2026.12.46)

## Конфигурация стенда (изоляция на сокете rp-test)
- Координатор стенда: pid 2531880, `serve --config /tmp/tgstand/config.yaml`,
  127.0.0.1:18093, RUNPILOT_TOKEN=standtok-0123456789.
- Узел стенда: pid 2534153, `node --config /tmp/tgstand/node.yaml`,
  зарегистрирован как `vzu5-wall:user`, Sockets=[rp-test], tmux_bin=/usr/bin/tmux.
  Конфиг узла: `tmux_sockets: [rp-test]`, `tests.allowed_dirs: [/home/user/myhub/test]`.
- Тестовая сессия: имя `test-connect`, sid TRR0XV2JS4, узел vzu5-wall:user,
  os_user=user, host=vzu5-wall, сокет=rp-test, tmux_session=test-connect.
  `tmux -L rp-test ls` → "test-connect: 1 windows". Каталог ~/myhub/test,
  агент qwen3.6-27b (живой кодер в панели).
- Продакшн НЕ тронут: координатор pid 3188666 (:8787/:8788/:8790) и
  продакшн-узел pid 3428955 (сокет "default") работают отдельно.

## 1. Настройка connect_user/tmux_bin через новый API (PATCH) + слияние в /state

Команда:
    PATCH /api/v1/nodes/vzu5-wall:user/connect
    body: {"connect_user":"user","tmux_bin":""}
Ответ:
    {"connect_user":"user","host":"vzu5-wall","os_user":"user","tmux_bin":""}

/state после PATCH (узел vzu5-wall:user):
    connect_user = "user"
    tmux_bin     = "/usr/bin/tmux"   # пустой PATCH → fallback на значение из hello узла

Проверено:
- connect_user — аддитивное поле (узел его не сообщает), попадает в /state.
- tmux_bin: пустое значение в PATCH НЕ сбрасывает override — /state берёт
  node_settings.tmux_bin если непусто, иначе значение из hello узла (fallback).

## 2. Команда, которую генерирует веб (web/app/connect-cmd.js → buildConnectCmd)

Значения тестовой сессии: host=vzu5-wall, os_user=user, connect_user=user,
tmux_bin=/usr/bin/tmux, socket=rp-test, session=test-connect.

buildConnectCmd → (connect_user == os_user → ветка БЕЗ sudo):
    ssh -t user@vzu5-wall "/usr/bin/tmux -L rp-test attach -t 'test-connect'"

## 3. Check 2 — фактическое подключение к тестовой сессии через этот путь

Подготовлено passwordless self-ssh (vzu5-wall = этот хост): pubkey добавлен в
~/.ssh/authorized_keys (обратимо; свой ключ).

(a) Подтверждение passwordless: `ssh -o BatchMode=yes user@vzu5-wall` → SELF_SSH_OK.

(b) Команда подключения запущена в фоне:
        ssh -tt user@vzu5-wall "/usr/bin/tmux -L rp-test attach -t 'test-connect'"
    Через 2 с — `tmux -L rp-test list-clients -t test-connect`:
        /dev/pts/12: test-connect [80x24 xterm] (attached,focused)
    → команда подключения СОЗДАЛА клиента tmux и ПРИКРЕПИЛАСЬ к test-connect
      на сокете rp-test. После детача (kill): список клиентов пуст (чистый детач).

(c) Содержимое панели (живой кодер), `tmux -L rp-test capture-pane -p -t test-connect`:
        │ API Key | qwen3.6-27b (/model to change)                                 │
        │ ~/myhub/test                                                             │
        *   Type your message or @path/to/file
          ➜ test · qwen3.6-27b
          YOLO mode (shift + tab to cycle)

ВЫВОД: команда «Подключиться снаружи» (без sudo, connect_user = os_user) работает
конец-в-конец — ssh + tmux -L rp-test attach подключается к тестовой сессии.

## 4. Sudo-ветка (connect_user != os_user)

Внутренняя команда (read-only проверка):
    sudo -n -u user /usr/bin/tmux -L rp-test has-session -t test-connect  → rc=0 (SUDO_INNER_OK)
Форма полной команды для этого узла (connect_user=root, os_user=user):
    ssh -t root@vzu5-wall "sudo -u user /usr/bin/tmux -L rp-test attach -t 'test-connect'"
(совпадает с паттерном sudo-ветки buildConnectCmd)

## 5. Проверка точной команды для BotBoss-B (продакшн-цель) — node-repl

vzu5-big:botagent, connect_user=admin, os_user=botagent,
tmux_bin=/usr/local/bin/tmux, socket=default, session=BotBoss-B:
    ssh -t admin@vzu5-big "sudo -u botagent /usr/local/bin/tmux -L default attach -t 'BotBoss-B'"
Проверено строковым равенством (equal: true) в node-repl. Контрольные случаи:
- без connect_user → без sudo; connect_user == os_user → без sudo.

## Итог
Обе ветки (без sudo / со sudo) верны; путь подключения к тестовой сессии на
сокете rp-test работает (реальный клиент tmux прикреплён). Check 1 (BotBoss-B
точная команда) и Check 2 (подключение на стенде) — пройдены.
