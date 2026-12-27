#!/usr/bin/env bash
# vllm-owner.sandbox-test.sh — песочные тесты payload'а deploy/vllm-owner.sh
# (подкоманда `payload` с VOWNER_ROOTFS — тот же текст, что и удалённый запуск).
#
# Проверяют (без sudo, без ssh, в изолированном каталоге):
#   A. vzu5: runpilot-nvidia-smi только для botagent → удалён, visudo -cf
#      проходит, runpilot-admin сохранён; установка vllm — sha целевого = sha
#      источника;
#   B. vzu5: runpilot-nvidia-smi смешанный (botagent + admin) → сохранён;
#   C. vzu5: runpilot-nvidia-smi нет → «делать нечего», ИТОГ PASS;
#   D. 3p14: runpilot-autostop и runpilot-nvidia-smi создаются точным текстом,
#      режим 0440;
#   E. 3p14 повторный запуск — «уже актуален», оба файла не тронуты;
#   F. 3p14: устаревший текст → перезаписан точным текстом;
#   H. режим 0644 у vllm-autostop → chmod 0755; владелец == исполнитель →
#      «владелец уже верен» (ветка chown проверяется только от root — на
#      прод-машине payload выполняется под sudo);
#   I. неверный VOWNER_ROLE → FAIL exit 1;
#   J. нет файла vllm-autostop → FAIL exit 1 «нет файла».
#
# Запуск:  bash deploy/vllm-owner.sandbox-test.sh
# Требования: sha256sum, visudo.

# Тестовый идиом `условие && ok ... || bad ...`: ok/bad — несгораемые счётчики,
# SC2015 (A&&B||C) здесь не влияет на результат.
# shellcheck disable=SC2015

set -u

HERE="$(cd "$(dirname "$0")" && pwd)"
SCRIPT="${HERE}/vllm-owner.sh"
SRC_REAL="${HERE}/vllm.sh"
INSTALLER="${HERE}/vllm-install.sh"
[ -f "$SCRIPT" ] || { echo "нет $SCRIPT" >&2; exit 2; }
[ -f "$SRC_REAL" ] || { echo "нет $SRC_REAL" >&2; exit 2; }
[ -f "$INSTALLER" ] || { echo "нет $INSTALLER" >&2; exit 2; }
command -v sha256sum >/dev/null 2>&1 || { echo "нет sha256sum" >&2; exit 2; }
command -v visudo >/dev/null 2>&1 || { echo "нет visudo" >&2; exit 2; }

SB="$(mktemp -d /tmp/rp-vllm-owner-sb.XXXXXX)"
trap 'rm -rf "$SB"' EXIT

PASS=0; FAIL=0
ok()  { printf '  PASS: %s\n' "$1"; PASS=$((PASS+1)); }
bad() { printf '  FAIL: %s\n' "$1"; FAIL=$((FAIL+1)); }
sha() { sha256sum "$1" | awk '{print $1}'; }
EXEC_USER="$(id -un)"

# prep <каталог-песочницы> — базовое дерево: фейковый /etc/sudoers с
# @includedir, vllm-autostop 0755, каталоги установки.
prep() {
  local sb="$1"
  mkdir -p "$sb/etc/sudoers.d" "$sb/opt/club3090-local" "$sb/usr/local/bin"
  printf '@includedir %s/etc/sudoers.d\n' "$sb" > "$sb/etc/sudoers"
  chmod 0440 "$sb/etc/sudoers"
  printf '#!/usr/bin/env bash\nexit 0\n' > "$sb/opt/club3090-local/vllm-autostop"
  chmod 0755 "$sb/opt/club3090-local/vllm-autostop"
}

# run_payload <роль> <каталог-песочницы> — payload в песочнице (тот же текст,
# что и удалённый запуск; VOWNER_ROOTFS префиксует пути). Печатает вывод.
run_payload() {
  local role="$1" sb="$2"
  VOWNER_ROLE="$role" \
  VOWNER_ROOTFS="$sb" \
  VOWNER_SUDOERS_DIR="$sb/etc/sudoers.d" \
  VOWNER_AUTOSTOP_CMD="/opt/club3090-local/vllm-autostop" \
  VOWNER_EXEC_USER="$EXEC_USER" \
  VOWNER_VLLM_SRC="$SRC_REAL" \
  VOWNER_VLLM_INSTALLER="$INSTALLER" \
  VOWNER_VLLM_TARGET="$sb/usr/local/bin/vllm" \
  VOWNER_VLLM_CONFIG="$sb/no-config.yaml" \
  VOWNER_VISUDO_CMD="visudo -cf $sb/etc/sudoers" \
  bash "$SCRIPT" payload 2>&1
}

AUTOSTOP_LINE="$EXEC_USER ALL=(root) NOPASSWD: /opt/club3090-local/vllm-autostop"

echo "== A. vzu5: runpilot-nvidia-smi только для botagent → удалён =="
prep "$SB/a"
printf 'botagent ALL=(root) NOPASSWD: /usr/bin/nvidia-smi\n' \
  > "$SB/a/etc/sudoers.d/runpilot-nvidia-smi"
printf 'admin ALL=(root) NOPASSWD: /usr/bin/nvidia-smi, /opt/club3090-local/vllm-autostop\n' \
  > "$SB/a/etc/sudoers.d/runpilot-admin"
out_a="$(run_payload vzu5 "$SB/a")"; rc=$?
[ "$rc" -eq 0 ] && printf '%s\n' "$out_a" | grep -q 'payload ИТОГ: PASS (vzu5)' \
  && ok "A: ИТОГ PASS (exit 0)" || bad "A: rc=$rc $(printf '%s\n' "$out_a" | tail -n1)"
[ ! -e "$SB/a/etc/sudoers.d/runpilot-nvidia-smi" ] \
  && ok "A: runpilot-nvidia-smi удалён" || bad "A: runpilot-nvidia-smi на месте"
[ -f "$SB/a/etc/sudoers.d/runpilot-admin" ] \
  && ok "A: runpilot-admin сохранён" || bad "A: runpilot-admin пропал"
[ "$(sha "$SB/a/usr/local/bin/vllm" 2>/dev/null)" = "$(sha "$SRC_REAL")" ] \
  && ok "A: установка — sha целевого = sha источника" || bad "A: целевой не равен источнику"

echo "== B. vzu5: смешанный runpilot-nvidia-smi → сохранён =="
prep "$SB/b"
printf 'botagent ALL=(root) NOPASSWD: /usr/bin/nvidia-smi\nadmin ALL=(root) NOPASSWD: /usr/bin/nvidia-smi\n' \
  > "$SB/b/etc/sudoers.d/runpilot-nvidia-smi"
out_b="$(run_payload vzu5 "$SB/b")"; rc=$?
[ "$rc" -eq 0 ] && printf '%s\n' "$out_b" | grep -q 'сохранён' \
  && ok "B: печать «сохранён», exit 0" || bad "B: rc=$rc $(printf '%s\n' "$out_b" | tail -n1)"
grep -q '^admin ' "$SB/b/etc/sudoers.d/runpilot-nvidia-smi" \
  && ok "B: файл на месте, строки не тронуты" || bad "B: файл изменён/пропал"

echo "== C. vzu5: runpilot-nvidia-smi нет → «делать нечего» =="
prep "$SB/c"
out_c="$(run_payload vzu5 "$SB/c")"; rc=$?
[ "$rc" -eq 0 ] && printf '%s\n' "$out_c" | grep -q 'файла нет — делать нечего' \
  && ok "C: печать «делать нечего», exit 0" || bad "C: rc=$rc $(printf '%s\n' "$out_c" | tail -n1)"

echo "== D. 3p14: runpilot-autostop создан точным текстом, 0440 =="
prep "$SB/d"
out_d="$(run_payload 3p14 "$SB/d")"; rc=$?
D_FILE="$SB/d/etc/sudoers.d/runpilot-autostop"
[ "$rc" -eq 0 ] && printf '%s\n' "$out_d" | grep -q 'runpilot-autostop: создан' \
  && ok "D: печать «создан», exit 0" || bad "D: rc=$rc $(printf '%s\n' "$out_d" | tail -n1)"
[ "$(cat "$D_FILE" 2>/dev/null)" = "$AUTOSTOP_LINE" ] \
  && ok "D: точный текст правила" || bad "D: текст != «$AUTOSTOP_LINE»"
[ "$(stat -c '%a' "$D_FILE" 2>/dev/null)" = "440" ] \
  && ok "D: режим 0440" || bad "D: режим != 440"
NVIDIA_LINE="$EXEC_USER ALL=(root) NOPASSWD: /usr/bin/nvidia-smi"
N_FILE="$SB/d/etc/sudoers.d/runpilot-nvidia-smi"
[ "$(cat "$N_FILE" 2>/dev/null)" = "$NVIDIA_LINE" ] \
  && ok "D: runpilot-nvidia-smi — точный текст" || bad "D: nvidia-smi текст != «$NVIDIA_LINE»"
[ "$(stat -c '%a' "$N_FILE" 2>/dev/null)" = "440" ] \
  && ok "D: runpilot-nvidia-smi — режим 0440" || bad "D: nvidia-smi режим != 440"

echo "== E. 3p14 повторный запуск: «уже актуален», файлы не тронуты =="
before_e="$(sha "$D_FILE")"; mode_e="$(stat -c '%a' "$D_FILE")"
before_n="$(sha "$N_FILE")"
out_e="$(run_payload 3p14 "$SB/d")"; rc=$?
after_e="$(sha "$D_FILE")"; after_n="$(sha "$N_FILE")"
[ "$rc" -eq 0 ] && printf '%s\n' "$out_e" | grep -q 'уже актуален — не тронут' \
  && ok "E: печать «уже актуален — не тронут», exit 0" || bad "E: rc=$rc $(printf '%s\n' "$out_e" | tail -n1)"
printf '%s\n' "$out_e" | grep -q 'уже актуален' \
  && ok "E: установка — «уже актуален»" || bad "E: нет «уже актуален» от установщика"
[ "$before_e" = "$after_e" ] && [ "$mode_e" = "$(stat -c '%a' "$D_FILE")" ] \
  && ok "E: файл не тронут (sha и режим)" || bad "E: файл ИЗМЕНИЛСЯ"
[ "$before_n" = "$after_n" ] \
  && ok "E: runpilot-nvidia-smi не тронут (sha)" || bad "E: nvidia-smi ИЗМЕНИЛСЯ"
printf '%s\n' "$out_e" | grep -q 'runpilot-nvidia-smi: уже актуален' \
  && ok "E: печать «уже актуален» для nvidia-smi" || bad "E: нет печати «уже актуален» для nvidia-smi"
if ls "$SB/d/etc/sudoers.d"/runpilot-autostop.new.* >/dev/null 2>&1; then
  bad "E: стейдж-остаток не убран"
else
  ok "E: стейдж-остатков нет"
fi

echo "== F. 3p14: устаревший текст → перезаписан =="
prep "$SB/f"
printf 'user ALL=(root) NOPASSWD: /usr/bin/old-script\n' \
  > "$SB/f/etc/sudoers.d/runpilot-autostop"
out_f="$(run_payload 3p14 "$SB/f")"; rc=$?
[ "$rc" -eq 0 ] && printf '%s\n' "$out_f" | grep -q 'перезаписан точным текстом' \
  && ok "F: печать «перезаписан», exit 0" || bad "F: rc=$rc $(printf '%s\n' "$out_f" | tail -n1)"
[ "$(cat "$SB/f/etc/sudoers.d/runpilot-autostop")" = "$AUTOSTOP_LINE" ] \
  && ok "F: текст == точному правилу" || bad "F: текст != точному правилу"

echo "== H. режим 0644 → 0755; владелец верен → no-op =="
prep "$SB/h"
chmod 0644 "$SB/h/opt/club3090-local/vllm-autostop"
out_h="$(run_payload 3p14 "$SB/h")"; rc=$?
[ "$rc" -eq 0 ] && printf '%s\n' "$out_h" | grep -q 'chmod 0755 — был режим 644' \
  && ok "H: печать «chmod 0755 — был режим 644»" || bad "H: нет печати chmod $(printf '%s\n' "$out_h" | tail -n1)"
[ "$(stat -c '%a' "$SB/h/opt/club3090-local/vllm-autostop")" = "755" ] \
  && ok "H: режим 0755 применён" || bad "H: режим != 755"
printf '%s\n' "$out_h" | grep -q 'владелец уже верен' \
  && ok "H: «владелец уже верен» (chown — no-op)" || bad "H: нет «владелец уже верен»"

echo "== I. неверный VOWNER_ROLE → FAIL exit 1 =="
out_i="$(VOWNER_ROLE=bogus VOWNER_ROOTFS="$SB/i" VOWNER_EXEC_USER="$EXEC_USER" \
  VOWNER_VLLM_SRC="$SRC_REAL" VOWNER_VLLM_INSTALLER="$INSTALLER" \
  bash "$SCRIPT" payload 2>&1)"; rc=$?
[ "$rc" -eq 1 ] && printf '%s\n' "$out_i" | grep -q 'ожидалось vzu5 или 3p14' \
  && ok "I: exit 1 + «ожидалось vzu5 или 3p14»" || bad "I: rc=$rc без подсказки"

echo "== J. нет файла vllm-autostop → FAIL exit 1 =="
prep "$SB/j"
rm -f "$SB/j/opt/club3090-local/vllm-autostop"
out_j="$(run_payload 3p14 "$SB/j")"; rc=$?
[ "$rc" -eq 1 ] && printf '%s\n' "$out_j" | grep -q 'нет файла' \
  && ok "J: exit 1 + «нет файла»" || bad "J: rc=$rc без «нет файла»"

echo
printf 'ИТОГ sandbox owner: PASS=%d FAIL=%d\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ] && exit 0 || exit 1