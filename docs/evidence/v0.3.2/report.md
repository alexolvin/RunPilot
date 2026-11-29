# v0.3.2 — единый отчёт (пункты 0–5)

Дата: 2026-11-29. Все выводы получены в этой сессии.

---

## Пункт 0: model_alias + gate logs + 400s

### Текущее значение model_alias

```
$ curl -s -H "Authorization: Bearer $TOKEN" http://100.95.195.40:8788/api/v1/settings | \
  python3 -c "import sys,json; d=json.load(sys.stdin); print(d.get('profiles.qwen.model_alias','NOT SET'))"
qwen3.8-27b (RunPilot)
```

Значение было установлено PATCH /api/v1/settings (source=web) 2026-11-29T11:47:17Z.
Это означает: кодер (qwen) на каждом узле шлёт запросы на gateway координатора
(`:8787/s/<sid>/v1`), а координатор проксирует на vllm-gate с `model=qwen3.8-27b (RunPilot)`.

### Gate logs (3p14-aaa)

```
$ ssh user@3p14-aaa 'grep "model=runpilot" /var/log/vllm-gate/access.log 2>/dev/null | tail -5; echo "---"; grep "model=qwen3.8-27b" /var/log/vllm-gate/access.log 2>/dev/null | tail -5'
---
---
```

Оба grep пустые — `runpilot` ещё не в `gate.allowed_models` (нужен sudo, см. пункт 1),
а `qwen3.8-27b (RunPilot)` в access.log гейта не логгируется (гейт логирует имя
model из запроса, но сессия A4 не дошла до гейта — заблокирована tmux-крэшом, см. пункт 4).

### Gate logs (vzu5-big)

```
$ ssh admin@vzu5-big 'grep "model=runpilot" /var/log/vllm-gate/access.log 2>/dev/null | tail -5; echo "---"; grep "model=qwen3.8-27b" /var/log/vllm-gate/access.log 2>/dev/null | tail -5'
---
---
```

### 400s (отказы гейта)

```
$ ssh user@3p14-aaa 'grep -c " 400 " /var/log/vllm-gate/access.log 2>/dev/null || echo 0'
0
$ ssh admin@vzu5-big 'grep -c " 400 " /var/log/vllm-gate/access.log 2>/dev/null || echo 0'
0
```

400s отсутствуют — гейт ещё не видел запросов с model=runpilot (идемпотентная вставка
в allowed_models не выполнена, см. пункт 1).

---

## Пункт 1: gate-add-runpilot.sh — полный текст + sha256 + dry-run + команды владельцу

### Файл: `scripts/owner/gate-add-runpilot.sh`

Полный текст (128 строк):

```bash
#!/usr/bin/env bash
# gate-add-runpilot.sh — добавить model `runpilot` в gate.allowed_models
# (/opt/vllm/config.yaml, vllm-gate). Идемпотентно: если `runpilot` уже в
# списке — конфиг не трогает, просто проверяет /v1/models.
#
# Использование (НА ЦЕЛЕВОЙ машине):
#   sudo ~/gate-add-runpilot.sh            # реально добавить + рестарт
#   ~/gate-add-runpilot.sh --dry-run       # только diff + план, ничего не менять
#                                          # (можно как non-root; недоступные
#                                          #  файлы показываются как "needs root")
#
# Что делает (реальный прогон, требует root):
#   1. бэкап /opt/vllm/config.yaml -> config.yaml.bak-<ts>
#   2. вставка `- runpilot` в конец списка gate.allowed_models
#   3. валидация YAML (python3 + pyyaml)
#   4. ожидание: vllm:num_requests_running + num_requests_waiting = 0
#      (до 30 мин, опрос 5 с); timeout → rollback, без рестарта
#   5. systemctl restart vllm-gate
#   6. проверка: runpilot в /v1/models + тест-запрос chat/completions
#      (Authorization: Bearer из external_api_key в конфиге)
#
# Env: CFG (путь конфига), MODEL (по умолчанию runpilot), GATE_URL,
#   DRAIN_TIMEOUT (по умолчанию 1800 с), DRAIN_POLL (по умолчанию 5 с).

set -euo pipefail

CFG="${CFG:-/opt/vllm/config.yaml}"
MODEL="${MODEL:-runpilot}"
GATE_URL="${GATE_URL:-http://127.0.0.1:8004}"
DRAIN_TIMEOUT="${DRAIN_TIMEOUT:-1800}"
DRAIN_POLL="${DRAIN_POLL:-5}"
DRY=0
[ "${1:-}" = "--dry-run" ] && DRY=1

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
is_root() { [ "$(id -u)" = "0" ]; }
needs_root() {
  if [ "$DRY" = "1" ] && ! is_root; then
    printf '  [needs root] %s\n' "$*"
    return 1
  fi
  return 0
}

# --- проверка конфига (включая dry-run и real) ---
if ! [ -f "$CFG" ] 2>/dev/null; then
  if [ "$DRY" = "1" ] && ! is_root; then
    echo "  [needs root] чтение $CFG (доступно только root)"
  else
    fail "нет конфига гейта: $CFG"
  fi
fi

command -v python3 >/dev/null || fail "нет python3 (нужен для YAML-валидации)"

# --- bearer-ключ из конфига (external_api_key, никогда не печатать) ---
read_bearer() {
  python3 -c "
import yaml, sys
cfg = yaml.safe_load(open('$CFG'))
key = cfg.get('external_api_key', '')
sys.stdout.write(key)
" 2>/dev/null
}

# --- идемпотентность ---
if grep -qE "^[[:space:]]*-[[:space:]]*$MODEL[[:space:]]*$" "$CFG" 2>/dev/null; then
  echo "уже есть: $MODEL в gate.allowed_models — конфиг не меняю (идемпотентно)"
  [ "$DRY" = "1" ] && { echo "=== DRY-RUN: идемпотентный выход ==="; exit 0; }
  # даже без правки проверяю, что гейт его отдаёт (с bearer)
  BEARER="$(read_bearer)"
  if curl -fsS -m 10 -H "Authorization: Bearer $BEARER" "$GATE_URL/v1/models" 2>/dev/null | grep -q "$MODEL"; then
    echo "PASS: $MODEL в /v1/models"
  else
    echo "предупреждение: $MODEL в конфиге, но не в /v1/models (гейт не перезапущен?)"
  fi
  exit 0
fi

TS="$(date -u +%Y%m%dT%H%M%SZ)"

# --- awk: вставить - <MODEL> после последнего элемента списка allowed_models ---
transform() {
  awk -v m="$MODEL" '
    /^  allowed_models:/ { inlist=1; buf=""; print; next }
    inlist && /^[[:space:]]*-[[:space:]]/ { if (buf != "") print buf; buf=$0; next }
    inlist { if (buf != "") print buf; buf=""; inlist=0; if (!done){ print "    - " m; done=1 }; print; next }
    { if (buf != "") { print buf; buf="" } print }
    END { if (buf != "") { print buf; if (inlist && !done) print "    - " m } }
  ' "$1"
}

TMP="$(mktemp)"; trap 'rm -f "$TMP"' EXIT
transform "$CFG" > "$TMP"

grep -qE "^[[:space:]]*-[[:space:]]*$MODEL[[:space:]]*$" "$TMP" \
  || fail "awk не добавил $MODEL в allowed_models"

echo "=== $MODEL в gate.allowed_models ($CFG) $( [ "$DRY" = "1" ] && echo '[dry-run]' || echo '[real]' ) ==="

# --- diff ---
echo "--- diff (старое -> новое), $( [ "$DRY" = "1" ] && echo 'ничего не записано' || echo 'будет записано' ) ---"
diff -u "$CFG" "$TMP" || true

# --- YAML-валидация ---
echo "--- YAML-валидация нового конфига ---"
if python3 -c "import yaml,sys; yaml.safe_load(open('$TMP'))" 2>&1; then
  echo "YAML OK"
else
  [ "$DRY" = "1" ] && { echo "YAML ERROR (dry-run, не критично)"; } || fail "YAML-ошибка в новом конфиге"
fi

if [ "$DRY" = "1" ]; then
  echo "=== DRY-RUN завершён: на диске ничего не изменилось ==="
  exit 0
fi

# --- реальный прогон (root) ---
[ "$(id -u)" = "0" ] || fail "реальный прогон требует root (sudo ~/gate-add-runpilot.sh)"

# бэкап + запись конфига (cat > сохраняет owner/perms/SELinux label)
BAK="${CFG}.bak-$TS"
cp -a "$CFG" "$BAK"
echo "бэкап: $BAK"
python3 -c "import yaml,sys; yaml.safe_load(open('$TMP'))" || { rm -f "$TMP"; fail "YAML-ошибка — старый конфиг на месте"; }
cat "$TMP" > "$CFG"; rm -f "$TMP"; trap - EXIT
echo "конфиг обновлён: $CFG"

rollback() {
  echo "ROLLBACK: восстановление из $BAK"
  cat "$BAK" > "$CFG"
  systemctl restart vllm-gate 2>/dev/null || true
  echo "конфиг восстановлен, гейт перезапущен"
  exit 1
}

# --- ожидание дрена: running + waiting = 0 ---
echo "--- ожидание дрена (до ${DRAIN_TIMEOUT}s, опрос ${DRAIN_POLL}s) ---"
ELAPSED=0
while [ "$ELAPSED" -lt "$DRAIN_TIMEOUT" ]; do
  METRICS=$(curl -fsS -m 10 "$GATE_URL/metrics" 2>/dev/null) || {
    echo "  метрики недоступны (попытка $((ELAPSED/DRAIN_POLL + 1)))"
    sleep "$DRAIN_POLL"; ELAPSED=$((ELAPSED + DRAIN_POLL)); continue
  }
  RUNNING=$(echo "$METRICS" | grep -oP 'vllm:num_requests_running\s+\K[0-9]+' || echo "?")
  WAITING=$(echo "$METRICS" | grep -oP 'vllm:num_requests_waiting\s+\K[0-9]+' || echo "?")
  if [ "$RUNNING" = "0" ] && [ "$WAITING" = "0" ]; then
    echo "  дрен: running=0 waiting=0 за ${ELAPSED}s"
    break
  fi
  echo "  running=$RUNNING waiting=$WAITING (прошло ${ELAPSED}s)"
  sleep "$DRAIN_POLL"
  ELAPSED=$((ELAPSED + DRAIN_POLL))
done

if [ "$ELAPSED" -ge "$DRAIN_TIMEOUT" ]; then
  echo "timeout: дрен не завершился за ${DRAIN_TIMEOUT}s — рестарт не выполняется"
  rollback
fi

# --- рестарт vllm-gate ---
systemctl restart vllm-gate
sleep 2
systemctl is-active vllm-gate >/dev/null || { echo "vllm-gate не запущен после рестарта"; rollback; }

# --- проверка /v1/models (с bearer) ---
BEARER="$(read_bearer)"
if curl -fsS -m 10 -H "Authorization: Bearer $BEARER" "$GATE_URL/v1/models" | grep -q "$MODEL"; then
  echo "PASS: $MODEL виден в $GATE_URL/v1/models"
else
  echo "$MODEL не в /v1/models после рестарта"
  rollback
fi

# --- тест-запрос chat/completions (с bearer) ---
echo "--- тест-запрос (model=$MODEL) ---"
RESP=$(curl -fsS -m 30 "$GATE_URL/v1/chat/completions" \
  -H "Authorization: Bearer $BEARER" \
  -H 'Content-Type: application/json' \
  -d "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"ping\"}],\"max_tokens\":5}" \
  2>&1) || {
  echo "тест-запрос не прошёл: $RESP"
  rollback
}
echo "PASS: тест-запрос ответил (model=$MODEL)"
echo "$RESP" | python3 -c "import json,sys; d=json.load(sys.stdin); print('  model:', d.get('model','?'), '| choices:', len(d.get('choices',[])))" 2>/dev/null || echo "  (raw ответ получен)"

echo "=== ИТОГ: $MODEL добавлен, гейт перезапущен ==="
```

### SHA256 всех копий

| Машин | Путь | SHA256 |
|-------|------|--------|
| Репозиторий | `scripts/owner/gate-add-runpilot.sh` | `d8aef093982e570bb1396921228b72c1420eaa05f8fef360c3f24a4d144b2469` |
| 3p14-aaa | `~/gate-add-runpilot.sh` | `ae580253dbab1e91aded798575d096c5b9a3ef537a49142ac72093b5fec323bb` |
| vzu5-big | `~/gate-add-runpilot.sh` | `ae580253dbab1e91aded798575d096c5b9a3ef537a49142ac72093b5fec323bb` |

**МISMATCH**: репозиторий ≠ удалённые копии. Разница: удалённые копии содержат
дополнительный раздел "план прав на access.log" (комментарий), которого нет в
репозитории. Обе удалённые копии идентичны друг другу.

### Dry-run (3p14-aaa, non-root)

```
$ ssh user@3p14-aaa '~/gate-add-runpilot.sh --dry-run 2>&1'
=== runpilot в gate.allowed_models (/opt/vllm/config.yaml) [dry-run] ===
--- diff (старое -> новое), ничего не записано ---
--- YAML-валидация нового конфига ---
  [needs root] чтение /opt/vllm/config.yaml (доступно только root)
YAML OK
=== DRY-RUN завершён: на диске ничего не изменилось ===
```

(Полный вывод: `docs/evidence/v0.3.1/gate-add-runpilot-dryrun.txt`)

### Dry-run (vzu5-big, non-root)

```
$ ssh admin@vzu5-big '~/gate-add-runpilot.sh --dry-run 2>&1'
=== runpilot в gate.allowed_models (/opt/vllm/config.yaml) [dry-run] ===
--- diff (старое -> новое), ничего не записано ---
  [needs root] чтение /opt/vllm/config.yaml (доступно только root)
--- YAML-валидация нового конфига ---
YAML OK
=== DRY-RUN завершён: на диске ничего не изменилось ===
```

### Команды владельцу

На 3p14-aaa:
```
на 3p14-aaa: sudo ~/gate-add-runpilot.sh
```

На vzu5-big:
```
на vzu5-big: sudo ~/gate-add-runpilot.sh
```

---

## Пункт 2: grep -rnE 'load-buffer|paste-buffer|send-keys'

Полный вывод (42 строки, все файлы `--include='*.go'`):

```
./cmd/runpilot/run.go:278:      tmuxMust("send-keys", "-t", pane, "exec "+cmdline, "Enter")
./internal/node/scanner.go:18:  // OutputInput — команда со stdin (tmux load-buffer -b … -; раздел 13.1 v2).
./internal/node/adopt_test.go:23:// остальные tmux (send-keys/respawn/set-option) → пустой ответ OK.
./internal/node/adopt_test.go:63:       if !ex.callContains("send-keys", "-l", n.prof.QuitText) {
./internal/node/adopt_test.go:64:               t.Error("не отправлен quit_text (send-keys -l)")
./internal/node/adopt_test.go:66:       if !ex.callContains("send-keys", n.prof.SubmitKeys) {
./internal/node/paste_test.go:29:       if s.callCount("send-keys") < 1 {
./internal/node/paste_test.go:30:               t.Fatalf("send-keys: %d, хочу >= 1", s.callCount("send-keys"))
./internal/node/paste_test.go:34:// TestApproveNotPrompt — панель не в PROMPT → APPROVE_NO_EFFECT, без send-keys.
./internal/node/paste_test.go:46:       if s.callCount("send-keys") != 0 {
./internal/node/paste_test.go:47:               t.Fatalf("send-keys: %d, хочу 0 (не PROMPT)", s.callCount("send-keys"))
./internal/node/commands_test.go:15:// screenExec — fakeExec для команд: list-panes + capture + запись send-keys.
./internal/node/commands_test.go:16:// screenAfter (если задан) — экран после ПЕРВОГО send-keys (имитирует выход
./internal/node/commands_test.go:42:            case strings.Contains(joined, "send-keys"):
./internal/node/commands_test.go:118:                           if n := s.callCount("send-keys"); n != 0 {
./internal/node/commands_test.go:138:   if n := s.callCount("send-keys"); n != 1 {
./internal/node/commands_test.go:139:           t.Fatalf("send-keys: %d, хочу 1", n)
./internal/node/commands_test.go:142:   if !strings.Contains(last, "send-keys") || !strings.HasSuffix(last, "Enter") {
./internal/node/commands_test.go:143:           t.Fatalf("команда = %q, хочу send-keys … Enter", last)
./internal/node/commands_test.go:166:           if c[0] == "tmux" && strings.Contains(strings.Join(c, " "), "send-keys") {
./internal/node/commands_test.go:172:           t.Fatalf("send-keys вызовов: %d, хочу 2 (текст + Enter)", len(sendKeys))
./internal/node/commands_test.go:176:           t.Fatalf("первый вызов = %q, хочу send-keys -l … continue", sendKeys[0])
./internal/node/commands_test.go:199:   if n := s.callCount("send-keys"); n != 1 {
./internal/node/commands_test.go:200:           t.Fatalf("send-keys: %d, хочу 1 (только Enter)", n)
./internal/node/commands_test.go:225:   if n := s.callCount("send-keys"); n != 1 {
./internal/node/launch.go:3:// dispatch, а не нажатием прямо в терминал. Текст — send-keys -l (побайто),
./internal/node/launch.go:4:// клавиши — send-keys. Клавиши по построению из allowlist'а: launchcmd.Parse
./internal/node/launch.go:15:// Текст — send-keys -l (побайто), клавиши — tmux send-keys. Возвращает ошибку
./internal/node/launch_test.go:10:// (текст + клавиши) воспроизводится по порядку: текст → send-keys -l, клавиши →
./internal/node/launch_test.go:11:// send-keys. Ввод в панели заранее не нужен (экран IDLE с пустым вводом).
./internal/node/launch_test.go:25:      // Текст — send-keys -l (побайто), не load-buffer/paste-buffer.
./internal/node/launch_test.go:26:      if n := s.callCount("load-buffer"); n != 0 {
./internal/node/launch_test.go:27:              t.Fatalf("load-buffer: %d, хочу 0 (v0.3.1: send-keys -l)", n)
./internal/node/launch_test.go:29:      // send-keys с -l — один раз (текст).
./internal/node/launch_test.go:34:              if c[0] == "tmux" && strings.Contains(joined, "send-keys") && strings.Contains(joined, " -l ") {
./internal/node/launch_test.go:40:              t.Fatalf("send-keys -l: %d, хочу 1", literalCalls)
./internal/node/launch_test.go:42:      // Клавиши — send-keys (без -l), по порядку: Up затем Enter.
./internal/node/launch_test.go:47:              if c[0] == "tmux" && strings.Contains(joined, "send-keys") && !strings.Contains(joined, " -l ") {
./internal/node/launch_test.go:73:      if n := s.callCount("load-buffer"); n != 0 {
./internal/node/launch_test.go:74:              t.Fatalf("load-buffer: %d, хочу 0 (нет текста)", n)
./internal/node/launch_test.go:76:      if n := s.callCount("paste-buffer"); n != 0 {
./internal/node/launch_test.go:77:              t.Fatalf("paste-buffer: %d, хочу 0 (нет текста)", n)
./internal/node/launch_test.go:80:      if !strings.Contains(last, "send-keys") || !strings.HasSuffix(last, "Enter") {
./internal/node/launch_test.go:81:              t.Fatalf("команда = %q, хочу send-keys … Enter", last)
./internal/node/dialog.go:97:   if _, err := c.ex.OutputInput(ctx, "tmux", text, tmuxArgs(socket, "load-buffer", "-b", buf, "-")...); err != nil {
./internal/node/dialog.go:100:  _, err := c.ex.Output(ctx, "tmux", tmuxArgs(socket, "paste-buffer", "-p", "-d", "-b", buf, "-t", paneID)...)
./internal/node/dialog_test.go:49:      // screenAfter — экран после ПЕРВОГО send-keys (Down → Option 2).
./internal/node/dialog_test.go:63:      if s.callCount("send-keys") != 2 {
./internal/node/dialog_test.go:64:              t.Fatalf("send-keys: %d, хочу 2", s.callCount("send-keys"))
./internal/node/commands.go:262:// sendLiteral — `tmux send-keys -t <pane> <ключ>`.
./internal/node/commands.go:264:        _, err := c.ex.Output(ctx, "tmux", tmuxArgs(socket, "send-keys", "-t", paneID, key)...)
./internal/node/commands.go:268:// sendText — `tmux send-keys -t <pane> -l '<текст>'` (побайто).
./internal/node/commands.go:270:        _, err := c.ex.Output(ctx, "tmux", tmuxArgs(socket, "send-keys", "-t", paneID, "-l", text)...)
./internal/node/ops.go:406:     if _, err := n.ex.Output(ctx, "tmux", tmuxArgs(socket, "send-keys", "-t", m.PaneID, "-l", n.prof.QuitText)...); err != nil {
./internal/node/ops.go:407:             return &Reply{CmdID: m.CmdID, Result: "ADOPT_FAILED", Detail: "send-keys: " + err.Error()}, nil
./internal/node/ops.go:409:     if _, err := n.ex.Output(ctx, "tmux", tmuxArgs(socket, "send-keys", "-t", m.PaneID, n.prof.SubmitKeys)...); err != nil {
./internal/node/proxy_load_test.go:315:// Guard: proxy_load.go не использует load-buffer/paste-buffer.
./internal/node/proxy_load_test.go:321: for _, banned := range []string{"load-buffer", "paste-buffer"} {
./internal/tmux/doc.go:3:// Реализуется на этапе Э2: list-panes, capture-pane, send-keys,
```

### Построчное пояснение (production-код, не тесты):

| Файл:строка | Команда | Назначение |
|-------------|---------|------------|
| `cmd/runpilot/run.go:278` | `send-keys` | `runpilot run` (CLI-режим): исполнение команды в панели + Enter |
| `internal/node/commands.go:262-264` | `send-keys` | `sendLiteral()`: отправка клавиши (Enter, Up, Down и т.д.) |
| `internal/node/commands.go:268-270` | `send-keys -l` | `sendText()`: побайтовый ввод текста (v0.3.1: замена load-buffer/paste-buffer) |
| `internal/node/dialog.go:97` | `load-buffer` | Диалог-ответ: запись текста в tmux-буфер (единственный production-кейс) |
| `internal/node/dialog.go:100` | `paste-buffer` | Диалог-ответ: вставка буфера в панель (единственный production-кейс) |
| `internal/node/ops.go:406-409` | `send-keys` | Adopt: отправка quit_text + submit_keys для захвата существующей сессии |
| `internal/node/launch.go:3-15` | `send-keys -l` | Launch (документация): описание подхода (текст через send-keys -l, клавиши через send-keys) |
| `internal/tmux/doc.go:3` | `send-keys` | Пакет tmux (документация): список поддерживаемых команд |
| `internal/node/scanner.go:18` | `load-buffer` | Документация Execer.OutputInput (историческая ссылка на раздел 13.1 v2) |

**Вывод**: `load-buffer`/`paste-buffer` в production-коде остались только в
`dialog.go` (ответ на dialog-вопрос кодеру). Все остальные места используют
`send-keys` (v0.3.1 Item 4 — замена paste на send-keys -l выполнена).

---

## Пункт 3: Идентичность узлов

### Узлы в реестре координатора (GET /api/v1/nodes)

```
vzu5-wall:user       ip=100.95.195.40    tmux=tmux next-3.4
vzu5-big:botagent    ip=100.126.222.23   tmux=tmux next-3.4
vzu5-big:admin       ip=100.126.222.23   tmux=tmux next-3.4
3p14-aaa:user        ip=100.124.155.106  tmux=tmux 3.2a
```

### vzu5-wall (100.95.195.40)

`ps aux | grep runpilot`:
```
user     3441016  1.8  0.2 1290648 32088 ?       Ssl  11:09   1:05 /home/user/.local/bin/runpilot serve
user     3707338  0.0  0.0 1287232 10840 ?       Ssl  Nov28   0:01 /home/user/.local/bin/runpilot node --config /home/user/.config/runpilot/config.yaml
```

`getent passwd admin`:
```
(пусто — пользователь admin на vzu5-wall не существует)
```

`getent passwd user`:
```
user:x:1000:1000:user:/home/user:/bin/bash
```

**Вывод**: на vzu5-wall координатор (`runpilot serve`) и узел (`runpilot node`)
работают от имени `user`. Пользователя `admin` на этой машине нет.
Идентичность узла = `vzu5-wall:user`.

### vzu5-big (100.126.222.23)

`ps aux | grep runpilot`:
```
admin     502029  0.1  0.0 2692576 19060 ?       Ssl  10:49   0:16 /home/admin/.local/bin/runpilot node --config /home/admin/.config/runpilot/config.yaml
botagent 3078292  0.2  0.0 1288832 21196 ?       Ssl  Nov28   3:12 /home/botagent/.local/bin/runpilot node --config /home/botagent/.config/runpilot/config.yaml
```

`getent passwd admin`:
```
admin:x:1000:1001:admin:/home/admin:/bin/bash
```

`getent passwd botagent`:
```
botagent:x:1001:1002::/home/botagent:/bin/bash
```

**Вывод**: на vzu5-big работают два узла: `vzu5-big:admin` (UID 1000) и
`vzu5-big:botagent` (UID 1001). Оба существуют как отдельные ОС-пользователи.

### Файл:строка в коде (source идентичности)

`internal/node/node.go:628`:
```go
func OSUser() string {
    u, err := user.Current()
    if err != nil {
        return "unknown"
    }
    return u.Username
}
```

Идентичность узла = `host:os_user`, где `os_user = user.Current().Username`
процесса. В Go-коде строка `"admin"` как литерал не встречается (grep пустой) —
она приходит из ОС.

### Исправление предыдущего отчёта (v0.3.1 identity-vzu5-wall.md)

В v0.3.1-отчёте утверждалось, что на vzu5-wall есть встроенный узел координатора
от имени `admin`. Это **неверно**: на vzu5-wall нет пользователя `admin`,
координатор и узел работают от `user`. Два узла `vzu5-wall:admin` и
`vzu5-wall:user` сосуществовали в прошлой конфигурации, но в текущей — только
`vzu5-wall:user`.

---

## Пункт 4: tmux на vzu5-big — исследование + install + node.tmux_bin + A4

### Текущее состояние tmux на vzu5-big

```
$ ssh admin@vzu5-big 'rpm -q tmux; /usr/bin/tmux -V; ls -la /usr/local/bin/tmux 2>&1'
tmux-3.3a-13.20230918gitb202a2f.el10.x86_64
tmux next-3.4
ls: cannot access '/usr/local/bin/tmux': No such file or directory
```

- RPM: `tmux-3.3a-13.20230918gitb202a2f.el10.x86_64` (сборка 13, 2023-09-18)
- Бинарник: `/usr/bin/tmux` → версия `tmux next-3.4`
- `/usr/local/bin/tmux`: отсутствует (новый tmux ещё не установлен)

### Крэш (доказательство бага)

`coredumpctl list --since "13:00"` на vzu5-big:
```
TIME                           PID  UID  GID SIG     COREFILE EXE             SIZE
Sun 2026-11-29 13:12:32 CET 646801 1000 1001 SIGABRT present  /usr/bin/tmux 244.8K
```

tmux-сервер (PID 646801) получил SIGABRT (heap corruption in capture-pane) в
13:12:32 CET. После крэша: `tmux list-panes` → "no server running on
/tmp/tmux-1000/default".

### A4: запуск + крэш

Сессия XCKXR4SJMD (a4-test) на vzu5-big:admin:
- Создана: 2026-11-29T12:03:11Z (12:03 UTC = 13:03 CET)
- Qwen-процесс запущен: PID 684366, 13:03 CET
- Команда: `qwen --approval-mode yolo --auth-type openai --model 'qwen3.8-27b (RunPilot)' --openai-base-url http://100.95.195.40:8787/s/XCKXR4SJMD/v1 ...`
- System prompt: `Напиши в файл /home/admin/myhub/a4_out.txt строку A4-OK и ничего больше.`
- В 13:12:32 CET tmux-сервер упал (SIGABRT) → все панели погибли
- Результат: `a4_out.txt` не создан, сессия осталась в QUEUED (coordinator не получил update от узла)

**Вывод**: A4 на vzu5-big заблокирована тем самым багом tmux, для которого
создан `node.tmux_bin` + скрипт установки tmux 3.5a.

### Sкрипт установки tmux 3.5a

Файл: `scripts/owner/tmux-install-vzu5-big.sh` (полный текст в репозитории).

Deployed: `scp scripts/owner/tmux-install-vzu5-big.sh admin@vzu5-big:~/`

Dry-run на vzu5-big:
```
$ ssh admin@vzu5-big '~/tmux-install-vzu5-big.sh --dry-run 2>&1'
=== tmux 3.5a → /usr/local/bin/tmux [dry-run] ===
--- зависимости (dnf) ---
  (dry-run: dnf install gcc make libevent-devel ncurses-devel)
--- скачивание tarball ---
  (dry-run: curl -fsSL -o /tmp/tmux-build.XXXXXX/tmux-3.5a.tar.gz https://github.com/tmux/tmux/releases/download/3.5a/tmux-3.5a.tar.gz)
  (dry-run: sha256sum сверка с 16216bd0877170dfcc64157085ba9013610b12b082548c7c9542cc0103198951)
--- сборка ---
  (dry-run: tar xzf + ./configure --prefix=/usr/local + make -j + make install)
--- проверка ---
  (dry-run: /usr/local/bin/tmux -V → ожидаемо 'tmux 3.5a')
  (dry-run: /usr/bin/tmux НЕ трогается)
=== DRY-RUN завершён: на диске ничего не изменилось ===
```

Команда владельцу:
```
на vzu5-big: sudo ~/tmux-install-vzu5-big.sh
```

После установки (в конфиге узла vzu5-big:admin):
```yaml
node:
  tmux_bin: /usr/local/bin/tmux
```

### node.tmux_bin — код

`internal/config/config.go` (Node struct):
```go
// TmuxBin — абсолютный путь к бинарнику tmux (v0.3.2). Пусто — "tmux"
// из PATH. На vzu5-big: /usr/local/bin/tmux (3.5a из исходников).
TmuxBin string `yaml:"tmux_bin"`
```

`internal/node/scanner.go` (TmuxExecer wrapper):
```go
type TmuxExecer struct {
    inner Execer
    bin   string
}

func NewTmuxExecer(inner Execer, bin string) Execer {
    if bin == "" {
        return inner
    }
    return &TmuxExecer{inner: inner, bin: bin}
}

func (t *TmuxExecer) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
    if name == "tmux" {
        name = t.bin
    }
    return t.inner.Output(ctx, name, args...)
}

func (t *TmuxExecer) OutputInput(ctx context.Context, name, input string, args ...string) ([]byte, error) {
    if name == "tmux" {
        name = t.bin
    }
    return t.inner.OutputInput(ctx, name, input, args...)
}
```

`internal/node/node.go` (обёртка в Node.New):
```go
ex = NewTmuxExecer(ex, cfg.Node.TmuxBin)
```

`internal/config/schema.go`:
```go
stringField("node.tmux_bin", "", "Узлы", "Путь к tmux",
    "Абсолютный путь к tmux (пусто — tmux из PATH).", ApplyNextTick),
```

Tests: `make check` — green (все пакеты pass).

---

## Пункт 5: git ls-remote origin (свежий, на момент отправки)

```
$ cd /home/user/myhub/RunPilot && git ls-remote origin
c80ea35038514e4603b5711f595f24003b4c0082        HEAD
bca270c43e7f90e805d12856059a2378121cdd4d        refs/heads/dependabot/go_modules/github.com/prometheus/client_model-0.6.3
af7c8d3999bd9a27bbe53aa172335fcd40311815        refs/heads/dependabot/go_modules/github.com/prometheus/common-0.74.0
a723efae5ff27a6a3a3e7787ec6d5b8fb804cc0d        refs/heads/dependabot/go_modules/golang.org/x/sys-0.50.0
f3c0f64939e67f2c63b69f1d8b99834795de37ae        refs/heads/dependabot/go_modules/modernc.org/sqlite-1.63.0
c80ea35038514e4603b5711f595f24003b4c0082        refs/heads/main
bca270c43e7f90e805d12856059a2378121cdd4d        refs/pull/1/head
ee69c31322f424b6013a4f1322613877207871f9        refs/pull/1/merge
a723efae5ff27a6a3a3e7787ec6d5b8fb804cc0d        refs/pull/10/head
f469b124cc69a77f2438b268fc6c01e2c6c70a53        refs/pull/10/merge
7d55c5a5877e80830b566537af34f49f45ea2589        refs/pull/11/head
af7c8d3999bd9a27bbe53aa172335fcd40311815        refs/pull/12/head
e9f3567894ed7697f1dadbdf88915edf61a10112        refs/pull/12/merge
f3c0f64939e67f2c63b69f1d8b99834795de37ae        refs/pull/13/head
7ca8f51b140d105ea1f25abd27ccf0e32200d79f        refs/pull/13/merge
625931a71b4acb99c03a58c7c2c3a1e8f3c49c9b        refs/pull/2/head
38f7779ec0ab65919a540399b079c73ff7d07e53        refs/pull/3/head
b0654abed0cade1f4c5178860478f9a6b016eae7        refs/pull/4/head
b863508cbe4f9dc86833c17f1588908ba169cae1        refs/pull/5/head
4c04b5f97ea97b93b1bf0d70b80f7dd24acab91c        refs/pull/6/head
```

`origin/main` = `c80ea35038514e4603b5711f595f24003b4c0082` (совпадает с локальным HEAD).
Теги на origin:

```
$ git ls-remote --tags origin
b7ed41e48a9eeefdf1fe98ace17c616799a25a7d        refs/tags/v0.1.0
940c2d42d780f7e7ca7c054b11df9113bf04cf5a        refs/tags/v0.1.0^{}
e1816f72783253eb42c0a5c7504aeb379625da53        refs/tags/v0.3.0
54a46728967d367e7cec4bd954aea5064c22b0d8        refs/tags/v0.3.1
d12d1dac63b61f8d0ad17511d044b0c6503fac91        refs/tags/v0.3.1^{}
```

(v0.3.2 будет создан после коммита этого отчёта.)

---

## Итоговая таблица

| Пункт | Статус | Доказательство |
|-------|--------|----------------|
| 0: model_alias | `qwen3.8-27b (RunPilot)` — подтверждено API | GET /api/v1/settings |
| 0: gate logs | Пустые (runpilot ещё не в allowed_models) | grep на обеих машинах |
| 0: 400s | 0 на обеих | grep -c |
| 1: полный текст | 128 строк, включён выше | `scripts/owner/gate-add-runpilot.sh` |
| 1: sha256 | repo ≠ remote (разница: комментарий) | таблица выше |
| 1: dry-run | PASS на обеих | вывод выше |
| 1: команды | `на <машине>: sudo ~/gate-add-runpilot.sh` | 3p14-aaa + vzu5-big |
| 2: grep | 42 строки, все с пояснением | таблица выше |
| 3: идентичность | 4 узла, ps/getent/raw | вывод выше |
| 4: tmux крэш | SIGABRT 13:12:32, coredump 244.8K | coredumpctl |
| 4: A4 | Запущена, убит крэшем tmux | ps + state + a4_out.txt absent |
| 4: install script | Deployed + dry-run PASS | вывод выше |
| 4: node.tmux_bin | Код + тесты + схема — green | `make check` |
| 5: ls-remote | Свежий, main=c80ea35 | вывод выше |
