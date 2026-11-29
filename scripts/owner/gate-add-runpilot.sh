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
