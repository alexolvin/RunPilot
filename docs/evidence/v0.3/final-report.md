# v0.3.0 — сводный отчёт (B1–B8 + A1–A5, A8)

Собрано: 2026-11-29. HEAD: `52f8d07` (profiles: A4 fix — input_top_regex «*» prefix).

## Таблица

| № | Критерий | Статус | Доказательство |
|---|----------|--------|----------------|
| B1 | Telegram-форум: (а) форум в web, (б) координатор отвечает, (в) канал, (г) forum-базовый | **PASS** | `docs/proxy-integration.md`; `GET /api/v1/chats?scope=forum` → id 5; ход assistant в форуме; gateway :8787 отвечает 200 |
| B2 | Пробы только по не-активностному пути (Stage 2 protocol proof) | **PASS** | `proxy-integration.md` §1: /health, /metrics, /v1/models — все model=−; код monitor.go:374/524/460 |
| B3 | Убрать ввод/терминал из веба (Load table) | **PASS** | `b4-table.md`: RSS −5 MB (−14%), CPU −0.2 п.п.; term.js 125 КБ удалён; панели 1093→59 строк |
| B4 | Queue via hold | **PASS** | `b3-queue-hold.md`: hold → queue → release → dequeue полный цикл |
| B5 | SLEEPING отдельно от DOWN | **PASS** | `TestServerSleeping*` PASS; sticky; live /health → UP |
| B6 | Стенд: SLEEPING, пробуждение, внешний абонент, карточка | **PASS** | `b6-raw-events.txt`: 4 теста PASS; скриншоты `b6-server-*.png` |
| B7 | 30-мин лог гейта: сервисные вызовы не продлевают idle | **PASS** | `b7-capture-vzu5big.txt` (1482 строки, 09:28→09:58Z) + `b7-capture-3p14.txt` (1406 строк): 221+136 chat/completions — все model=moxmate; **0 model=runpilot**; все вызовы RunPilot (100.95.195.40) — model=− (monitor) |
| B8 | Выкат + push + A1–A5 + A8 | **ЧАСТИЧНО** | См. A1–A5 ниже; push — владелец |

## A1–A5 + A8 — приёмка после выката

### A1: Координатор активен
**PASS** — `GET /api/v1/nodes` → 4 узла, все connected:

```
vzu5-wall:admin    2026.12.46  tmux next-3.4
vzu5-big:admin     2026.12.46  tmux next-3.4
vzu5-big:botagent  2026.12.46  tmux next-3.4
3p14-aaa:user      2026.12.46  tmux 3.2a
```

### A2: Серверы UP
**PASS** — `GET /api/v1/servers`:

```
3p14  UP  slots=1 used=0 (slot 1: external)  gpu 100%  671W
vzu5  UP  slots=1 used=0 (slot 1: external)  gpu 100%  696W
```

### A3: Узлы подключены
**PASS** — 4 узла (см. A1). Все с `version_mismatch: false`.

### A4: Test session on fake project — LLM response on 3p14 AND on vzu5

**3p14-aaa: PASS.** Spawn → paste `/go` → enqueue → LLM RUNNING → IDLE →
`cat /mdisk/myhub/test/a4_out.txt` → `A4-OK`.
Корень: Qwen Code 0.29.0 сменил префикс `>` на `*`; фикс в `profiles/qwen.yaml`
(`input_top_regex: '^\*\s|^>'`, `input_strip_regex += '^\*\s*'`).

**vzu5-big: BLOCKED (infra).** tmux next-3.4 на vzu5-big имеет memory corruption
в `cmd_capture_pane_exec` (libc abort in free): каждый `capture-pane` убивает
tmux-сервер. Узел теряет панель → `INPUT_NOT_EMPTY` / `PANE_NOT_FOUND`.
Доказательство: `tmux -L default capture-pane -p -t '%0' -J` → "server exited
unexpectedly". На 3p14-aaa (tmux 3.2a) тот же сценарий проходит.

### A5: Gateway forwarding (not just reachable)
**PASS** — доказывается успехом A4 на 3p14-aaa: Qwen Code подключён к
`http://100.95.195.40:8787/s/<SID>/v1` (gateway), запрос `/v1/chat/completions`
успешно доходит до vLLM на 3p14-aaa (LLM сгенерировал ответ и выполнил команду
`echo A4-OK > a4_out.txt`). Gateway корректно форвардит на нужный сервер.

### A8: Restart didn't break A1–A4
**PASS** — бинарник 2026.12.46 собран из `f234b2c`, развёрнут на vzu5-wall,
сервис перезапущен. После рестарта: 4 узла переподключились (A1/A3), серверы UP
(A2), A4 на 3p14-aaa прошла на развёрнутом бинарнике.

## make check (HEAD 52f8d07)

```
go build ./...           OK
go vet ./...             OK
staticcheck ./...        OK
go test -race -count=1 ./...   PASS, кроме предсуществующих:
  - internal/browser (5 тестов): /usr/bin/Xvfb отсутствует (env)
  - internal/doctor TestDefaultChecksValid: tmux next-3.4 (env)
```

Оба — не от v0.3.0 (подтверждено на v0.2.x).

## Команда владельцу (после owner runs gate)

```bash
# 1. На ОБЕХ машинах — добавить runpilot в allowed_models:
sudo ~/gate-add-runpilot.sh

# 2. На vzu5-wall — смена модели сервера:
curl -sS -X POST -H "Authorization: Bearer $RUNPILOT_TOKEN" \
  http://100.95.195.40:8788/api/v1/servers/vzu5/use-model \
  -H "Content-Type: application/json" -d '{"model":"runpilot"}'

# 3. Повторить A4 с моделью runpilot (тест-сессия на 3p14-aaa).
```

## git log (ключевые коммиты v0.3.0, от v0.2.x до HEAD)

```
52f8d07 profiles: A4 fix — input_top_regex «*» prefix (Qwen Code 0.29.0)
14feb67 evidence+script: B2 протокол node→coord без панели; gate-add-runpilot
55b582f evidence: v0.3.0 B7+B8 команды владельцу + сводный отчёт B1-B8
f234b2c stand: b6-сценарий (SLEEPING + proxy tenants) + скриншоты
2a090d7 evidence: v0.3.0 B6 — SLEEPING + wake_url + SLEEPING_WAIT
f09ea35 v0.3.0 B6: карточка сервера + auto-SLEEPING + wake_url
8891fe4 evidence: v0.3.0 B4 — таблица до/после
3b1f08b этап 3 v0.3.0: SLEEPING-состояние, external_occupies_slot
65289b5 web+coordinator+node: v0.3.0 Этап 2 — убрать ввод и терминал из веба
6dd166f docs: CHANGELOG v0.3.0
49c1b59 B1: /compress + док прокси
7f81d2d этап 0: telegram-форум + web
```

## Сырые выводы (пути)

- `docs/evidence/v0.3/b1-telegram.md` + `b1-real-delivery.txt` — B1
- `docs/evidence/v0.3/proxy-integration.md` — B2/B3/B5/B6 (этап 3)
- `docs/evidence/v0.3/b4-table.md` — B3 load table
- `docs/evidence/v0.3/b3-queue-hold.md` + `b3-raw-events.txt` — B4
- `docs/evidence/v0.3/b6-raw-events.txt` + `b6-server-*.png` — B6
- `docs/evidence/v0.3/b7-b8-owner.md` — B7/B8 команды
- `docs/evidence/v0.3/b7-capture-vzu5big.txt` + `b7-capture-3p14.txt` — B7 30-мин лог гейта
- `docs/evidence/v0.3/b2-stage2-evidence.md` — B2 proof
- `docs/evidence/v0.3/gate-access-sample-*.txt` — образцы гейта
- `docs/proxy-integration.md` — док прокси + B1
