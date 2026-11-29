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
#   4. права на /var/log/vllm-gate/access.log:
#      - группа vllm-gate-read (создаётся при отсутствии)
#      - SUDO_USER (+ READ_USERS) добавляются в группу
#      - chown root:vllm-gate-read, chmod 640
#      - ACL: setfacl u:<user>:r (переживает copytruncate logrotate)
#      - если нет logrotate-конфига — создаётся (create 0640 root vllm-gate-read)
#   5. systemctl restart vllm-gate
#   6. проверка: runpilot в /v1/models + тест-запрос chat/completions
#
# Env: CFG (путь конфига), MODEL (по умолчанию runpilot), GATE_URL,
#   LOGDIR, READ_USERS (пробельно-разделённые доп. пользователи для read).

set -euo pipefail

CFG="${CFG:-/opt/vllm/config.yaml}"
MODEL="${MODEL:-runpilot}"
GATE_URL="${GATE_URL:-http://127.0.0.1:8004}"
LOGDIR="${LOGDIR:-/var/log/vllm-gate}"
DRY=0
[ "${1:-}" = "--dry-run" ] && DRY=1

# пользователи, получающие read на access.log
if [ -n "${SUDO_USER:-}" ]; then
  READ_USERS="${SUDO_USER} ${READ_USERS:-}"
else
  READ_USERS="${READ_USERS:-$(id -un)}"
fi
# уберём дубли и пустые
READ_USERS=$(echo "$READ_USERS" | tr ' ' '\n' | sort -u | grep -v '^$' | tr '\n' ' ')

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
is_root() { [ "$(id -u)" = "0" ]; }
needs_root() {
  if [ "$DRY" = "1" ] && ! is_root; then
    printf '  [needs root] %s\n' "$*"
    return 1
  fi
  return 0
}

# --- проверка конфига ---
if ! needs_root "чтение $CFG (доступно только root)"; then
  [ -f "$CFG" ] || fail "нет конфига гейта: $CFG"
fi

command -v python3 >/dev/null || fail "нет python3 (нужен для YAML-валидации)"

# --- идемпотентность ---
if grep -qE "^[[:space:]]*-[[:space:]]*$MODEL[[:space:]]*$" "$CFG" 2>/dev/null; then
  echo "уже есть: $MODEL в gate.allowed_models — конфиг не меняю (идемпотентно)"
  [ "$DRY" = "1" ] && { echo "=== DRY-RUN: идемпотентный выход ==="; exit 0; }
  # даже без правки проверяю, что гейт его отдаёт
  if curl -fsS -m 10 "$GATE_URL/v1/models" 2>/dev/null | grep -q "$MODEL"; then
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

# --- logrotate + ACL план ---
echo "--- план прав на access.log ---"
echo "  LOGDIR: $LOGDIR/access.log"
echo "  группа: vllm-gate-read"
echo "  пользователи (read): $READ_USERS"
echo "  метод: chown root:vllm-gate-read + chmod 640 + setfacl u:<user>:r"

if [ "$DRY" = "1" ]; then
  # показать текущее состояние если доступно
  if [ -r "$LOGDIR/access.log" ] 2>/dev/null; then
    echo "  текущие права: $(ls -la "$LOGDIR/access.log" 2>/dev/null | awk '{print $1, $3, $4}')"
    getfacl --absolute-names "$LOGDIR/access.log" 2>/dev/null | grep -v '^#' | sed 's/^/  ACL: /' || true
  else
    echo "  [needs root] текущие права на $LOGDIR/access.log"
  fi
  if [ -f /etc/logrotate.d/vllm-gate ]; then
    echo "  logrotate: /etc/logrotate.d/vllm-gate (существует)"
    grep -E 'copytruncate|create' /etc/logrotate.d/vllm-gate 2>/dev/null | sed 's/^/    /' || echo "    (без create/copytruncate)"
  else
    echo "  logrotate: /etc/logrotate.d/vllm-gate (отсутствует — будет создан)"
  fi
  echo "=== DRY-RUN завершён: на диске ничего не изменилось ==="
  exit 0
fi

# --- реальный прогон (root) ---
[ "$(id -u)" = "0" ] || fail "реальный прогон требует root (sudo ~/gate-add-runpilot.sh)"

# бэкап + запись конфига
cp -a "$CFG" "${CFG}.bak-$TS"
echo "бэкап: ${CFG}.bak-$TS"
python3 -c "import yaml,sys; yaml.safe_load(open('$TMP'))" || { rm -f "$TMP"; fail "YAML-ошибка — старый конфиг на месте"; }
mv "$TMP" "$CFG"; trap - EXIT
echo "конфиг обновлён: $CFG"

# --- права на access.log: группа + ACL ---
mkdir -p "$LOGDIR"
touch "$LOGDIR/access.log"

# группа
if ! getent group vllm-gate-read >/dev/null 2>&1; then
  groupadd vllm-gate-read
  echo "группа vllm-gate-read создана"
fi

# пользователи → группа
for u in $READ_USERS; do
  if id "$u" >/dev/null 2>&1; then
    usermod -aG vllm-gate-read "$u"
    echo "  $u → vllm-gate-read"
  else
    echo "  предупреждение: пользователь $u не найден"
  fi
done

chown root:vllm-gate-read "$LOGDIR/access.log"
chmod 640 "$LOGDIR/access.log"

# ACL: индивидуальный read (переживает copytruncate)
for u in $READ_USERS; do
  if id "$u" >/dev/null 2>&1; then
    setfacl -m u:"$u":r "$LOGDIR/access.log"
  fi
done
echo "access.log: $LOGDIR/access.log (root:vllm-gate-read 640 + ACL)"

# logrotate: если нет конфига — создаём (create с правильной группой)
if [ ! -f /etc/logrotate.d/vllm-gate ]; then
  cat > /etc/logrotate.d/vllm-gate <<'LOGROTATE'
/var/log/vllm-gate/access.log {
    daily
    rotate 14
    compress
    delaycompress
    missingok
    notifempty
    create 0640 root vllm-gate-read
}
LOGROTATE
  echo "logrotate: /etc/logrotate.d/vllm-gate создан (create 0640 root vllm-gate-read)"
else
  # существующий конфиг: если copytruncate — ACL переживёт; если create — проверим группу
  if grep -q 'copytruncate' /etc/logrotate.d/vllm-gate; then
    echo "logrotate: copytruncate (ACL и права сохраняются)"
  elif grep -q 'create' /etc/logrotate.d/vllm-gate; then
    # записываем правильную группу
    sed -i 's/create [0-7]*[0-7] [^ ]* [^ ]*/create 0640 root vllm-gate-read/' /etc/logrotate.d/vllm-gate
    echo "logrotate: create обновлён (root vllm-gate-read)"
  else
    # добавляем create
    sed -i '/^{/a\    create 0640 root vllm-gate-read' /etc/logrotate.d/vllm-gate
    echo "logrotate: create добавлен (root vllm-gate-read)"
  fi
fi

# --- рестарт vllm-gate ---
systemctl restart vllm-gate
sleep 2
systemctl is-active vllm-gate >/dev/null || fail "vllm-gate не запущен после рестарта"

# --- проверка /v1/models ---
if curl -fsS -m 10 "$GATE_URL/v1/models" | grep -q "$MODEL"; then
  echo "PASS: $MODEL виден в $GATE_URL/v1/models"
else
  fail "$MODEL не в /v1/models после рестарта"
fi

# --- тест-запрос chat/completions ---
echo "--- тест-запрос (model=$MODEL) ---"
RESP=$(curl -fsS -m 30 "$GATE_URL/v1/chat/completions" \
  -H 'Content-Type: application/json' \
  -d "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"ping\"}],\"max_tokens\":5}" \
  2>&1) || {
  echo "тест-запрос не прошёл: $RESP"
  exit 1
}
echo "PASS: тест-запрос ответил (model=$MODEL)"
echo "$RESP" | python3 -c "import json,sys; d=json.load(sys.stdin); print('  model:', d.get('model','?'), '| choices:', len(d.get('choices',[])))" 2>/dev/null || echo "  (raw ответ получен)"

echo "=== ИТОГ: $MODEL добавлен, гейт перезапущен, access.log доступен: $READ_USERS ==="
