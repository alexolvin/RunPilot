#!/usr/bin/env bash
# gate-add-runpilot.sh — добавить model `runpilot` в gate.allowed_models
# (/opt/vllm/config.yaml, vllm-gate). Идемпотентно: если `runpilot` уже в
# списке — конфиг не трогает, просто проверяет /v1/models.
#
# Использование (НА ЦЕЛЕВОЙ машине, с sudo — vllm-gate это системный сервис
# root):
#   sudo scripts/owner/gate-add-runpilot.sh            # реально добавить + рестарт
#   sudo scripts/owner/gate-add-runpilot.sh --dry-run  # только diff + YAML-чек, ничего не менять
#
# Что делает (реальный прогон):
#   1. бэкап /opt/vllm/config.yaml -> config.yaml.bak-<ts>
#   2. вставка `- runpilot` в конец списка gate.allowed_models (awk, по буферу
#      последнего элемента — не зависит от порядка/последнего имени)
#   3. валидация YAML (python3 + pyyaml — тот же парсер, что использует гейт)
#   4. mv на место, права на access.log (root:root 640)
#   5. systemctl restart vllm-gate
#   6. проверка: runpilot виден в /v1/models гейта
#
# Env: CFG (путь конфига, по умолчанию /opt/vllm/config.yaml), MODEL (по
# умолчанию runpilot). Tailscale-адресации в скрипте нет (вызывается на месте).

set -euo pipefail

CFG="${CFG:-/opt/vllm/config.yaml}"
MODEL="${MODEL:-runpilot}"
GATE_URL="${GATE_URL:-http://127.0.0.1:8004}"
LOGDIR="${LOGDIR:-/var/log/vllm-gate}"
DRY=0
[ "${1:-}" = "--dry-run" ] && DRY=1

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
[ -f "$CFG" ] || fail "нет конфига гейта: $CFG"
command -v python3 >/dev/null || fail "нет python3 (нужен для YAML-валидации)"

# --- идемпотентность: runpilot уже в allowed_models ---
if grep -qE "^[[:space:]]*-[[:space:]]*$MODEL[[:space:]]*$" "$CFG"; then
  echo "уже есть: $MODEL в gate.allowed_models — конфиг не меняю (идемпотентно)"
  [ "$DRY" = "1" ] && exit 0
  # даже без правки проверяю, что гейт его отдаёт
  curl -fsS -m 10 "$GATE_URL/v1/models" 2>/dev/null | grep -q "$MODEL" \
    && echo "PASS: $MODEL в /v1/models" \
    || echo "предупреждение: $MODEL в конфиге, но не в /v1/models (возможно гейт не перезапущен)"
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

echo "=== $MODEL в gate.allowed_models ($CFG) $( [ "$DRY" = 1 ] && echo '[dry-run]' || echo '[real]' ) ==="

if [ "$DRY" = "1" ]; then
  echo "--- diff (старое -> новое), ничего не записано ---"
  diff -u "$CFG" "$TMP" || true
  echo "--- YAML-валидация нового конфига ---"
  python3 -c "import yaml,sys; yaml.safe_load(open('$TMP'))" && echo "YAML OK"
  echo "=== DRY-RUN завершён: на диске ничего не изменилось ==="
  exit 0
fi

# --- реальный прогон ---
cp -a "$CFG" "${CFG}.bak-$TS"
echo "бэкап: ${CFG}.bak-$TS"
python3 -c "import yaml,sys; yaml.safe_load(open('$TMP'))" || { mv "$TMP" /dev/null 2>/dev/null || true; fail "YAML-ошибка в новом конфиге — старый на месте"; }
mv "$TMP" "$CFG"; trap - EXIT
echo "конфиг обновлён: $CFG"

# --- права на access.log ---
mkdir -p "$LOGDIR"
touch "$LOGDIR/access.log"
chown root:root "$LOGDIR/access.log" 2>/dev/null || true
chmod 640 "$LOGDIR/access.log" 2>/dev/null || true
echo "access.log: $LOGDIR/access.log (root:root 640)"

# --- рестарт vllm-gate (системный сервис) ---
systemctl restart vllm-gate
sleep 2
systemctl is-active vllm-gate >/dev/null || fail "vllm-gate не запущен после рестарта"

# --- проверка /v1/models ---
if curl -fsS -m 10 "$GATE_URL/v1/models" | grep -q "$MODEL"; then
  echo "PASS: $MODEL виден в $GATE_URL/v1/models"
else
  fail "$MODEL не в /v1/models после рестарта"
fi
echo "=== ИТОГ: $MODEL добавлен в gate.allowed_models, гейт перезапущен ==="
