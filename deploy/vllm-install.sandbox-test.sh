#!/usr/bin/env bash
# vllm-install.sandbox-test.sh — песочные тесты deploy/vllm-install.sh
# (предложение B плана объединения: источник скрипта vllm в репозитории).
#
# Проверяют (без sudo, без настоящего vLLM, в изолированном каталоге):
#   A. свежая установка, конфиг отсутствует — smoke пропускается с явной
#      печатью, ИТОГ PASS, целевой создан с sha источника;
#   B. повторный запуск — «уже актуален», целевой не тронут, бэкапа нет;
#   C. предпроверка FAIL (исходник с exit 3, конфиг есть) — целевой НЕ создан;
#   D. замена существующего целевого — бэкап .bak-* со старым sha, целевой
#      равен sha нового источника;
#   E. не-writable каталог целевого — FAIL с sudo-подсказкой;
#   F. источник не указан / не найден — FAIL.
#
# Запуск:  bash deploy/vllm-install.sandbox-test.sh
# Требование: sha256sum.

# Тестовый идиом `условие && ok ... || bad ...`: ok/bad — несгораемые счётчики,
# SC2015 (A&&B||C) здесь не влияет на результат.
# shellcheck disable=SC2015

set -u

HERE="$(cd "$(dirname "$0")" && pwd)"
SCRIPT="${HERE}/vllm-install.sh"
SRC_REAL="${HERE}/vllm.sh"
[ -f "$SCRIPT" ] || { echo "нет $SCRIPT" >&2; exit 2; }
[ -f "$SRC_REAL" ] || { echo "нет $SRC_REAL" >&2; exit 2; }
command -v sha256sum >/dev/null 2>&1 || { echo "нет sha256sum" >&2; exit 2; }

SB="$(mktemp -d /tmp/rp-vllm-sb.XXXXXX)"
trap 'chmod 700 "$SB/rodir" 2>/dev/null; rm -rf "$SB"' EXIT

PASS=0; FAIL=0
ok()  { printf '  PASS: %s\n' "$1"; PASS=$((PASS+1)); }
bad() { printf '  FAIL: %s\n' "$1"; FAIL=$((FAIL+1)); }
sha() { sha256sum "$1" | awk '{print $1}'; }

# run_install <target> <source-argv...> — запуск в песочнице, печатает вывод
run_install() {
  local tgt="$1"; shift
  VLLM_TARGET="$tgt" bash "$SCRIPT" "$@" 2>&1
}

# Фейковый «старый»/«новый» скрипт: принимает любые аргументы, exit 0 —
# smoke (status, ls) проходит при наличии конфига.
make_fake() { printf '#!/usr/bin/env bash\nexit 0\n' > "$1"; }

echo "== A. свежая установка, конфиг отсутствует: smoke пропущен, PASS =="
TGT_A="$SB/a/bin/vllm"
out_a="$(run_install "$TGT_A" "$SRC_REAL")"; rc=$?
[ "$rc" -eq 0 ] && ok "A: ИТОГ PASS (exit 0)" || bad "A: exit=$rc: $(tail -n2 "$out_a" | tr '\n' ' ')"
printf '%s\n' "$out_a" | grep -q 'smoke пропущен' \
  && ok "A: явная печать «smoke пропущен» (конфига нет)" || bad "A: нет печати «smoke пропущен»"
[ "$(sha "$TGT_A" 2>/dev/null)" = "$(sha "$SRC_REAL")" ] \
  && ok "A: целевой создан, sha = sha источника" || bad "A: целевой не создан или sha не равен"

echo "== B. повторный запуск: «уже актуален», целевой не тронут =="
before_b="$(sha "$TGT_A")"
out_b="$(run_install "$TGT_A" "$SRC_REAL")"; rc=$?
after_b="$(sha "$TGT_A")"
[ "$rc" -eq 0 ] && ok "B: exit 0" || bad "B: exit=$rc"
printf '%s\n' "$out_b" | grep -q 'уже актуален' \
  && ok "B: печать «уже актуален»" || bad "B: нет печати «уже актуален»"
[ "$before_b" = "$after_b" ] && ok "B: целевой не тронут (sha до==после)" || bad "B: целевой ИЗМЕНИЛСЯ"
if find "$SB/a/bin" -maxdepth 1 -name 'vllm.bak-*' 2>/dev/null | grep -q .; then
  bad "B: бэкап создан (не нужен)"
else
  ok "B: бэкапа нет"
fi

echo "== C. предпроверка FAIL: целевой НЕ создан =="
TGT_C="$SB/c/bin/vllm"
printf '#!/usr/bin/env bash\nexit 3\n' > "$SB/c-bad.sh"
touch "$SB/c-config.yaml"
out_c="$(VLLM_CONFIG="$SB/c-config.yaml" VLLM_TARGET="$TGT_C" bash "$SCRIPT" "$SB/c-bad.sh" 2>&1)"; rc=$?
[ "$rc" -eq 1 ] && ok "C: exit 1 (предпроверка FAIL)" || bad "C: exit=$rc (ожидался 1)"
printf '%s\n' "$out_c" | grep -q 'целевой НЕ изменён' \
  && ok "C: печать «целевой НЕ изменён»" || bad "C: нет печати «целевой НЕ изменён»"
[ -e "$TGT_C" ] && bad "C: целевой создан (не должен)" || ok "C: целевой не создан"
if ls "$SB/c/bin"/vllm.install.new.* >/dev/null 2>&1; then bad "C: стейдж не убран"; else ok "C: стейдж убран (trap)"; fi

echo "== D. замена существующего целевого: бэкап со старым sha =="
TGT_D="$SB/d/bin/vllm"
make_fake "$SB/d-old.sh"; make_fake "$SB/d-new.sh"; echo "# new" >> "$SB/d-new.sh"
touch "$SB/d-config.yaml"
run_install "$TGT_D" "$SB/d-old.sh" >/dev/null 2>&1; rc1=$?
OLD_SHA="$(sha "$SB/d-old.sh")"
out_d="$(VLLM_CONFIG="$SB/d-config.yaml" VLLM_TARGET="$TGT_D" bash "$SCRIPT" "$SB/d-new.sh" 2>&1)"; rc2=$?
[ "$rc1" -eq 0 ] && [ "$rc2" -eq 0 ] && ok "D: обе установки exit 0" || bad "D: rc=$rc1/$rc2 $(tail -n2 "$out_d" | tr '\n' ' ')"
[ "$(sha "$TGT_D")" = "$(sha "$SB/d-new.sh")" ] \
  && ok "D: целевой равен sha нового источника" || bad "D: sha целевого != нового источника"
# бэкап создаётся РЯДОМ с целевым: ${VLLM_TARGET}.bak-<UTC ts>
BAK_D="$(find "$SB/d/bin" -maxdepth 1 -name 'vllm.bak-*' 2>/dev/null | head -n1)"
[ -n "$BAK_D" ] && [ "$(sha "$BAK_D")" = "$OLD_SHA" ] \
  && ok "D: бэкап $BAK_D со старым sha" || bad "D: бэкап отсутствует или sha не равен старому"

echo "== E. не-writable каталог целевого: FAIL с sudo-подсказкой =="
TGT_E="$SB/rodir/vllm"
mkdir -p "$SB/rodir"; chmod 500 "$SB/rodir"
out_e="$(run_install "$TGT_E" "$SRC_REAL")"; rc=$?
chmod 700 "$SB/rodir"
[ "$rc" -eq 1 ] && ok "E: exit 1" || bad "E: exit=$rc (ожидался 1)"
printf '%s\n' "$out_e" | grep -q 'sudo bash' \
  && ok "E: печать sudo-подсказки" || bad "E: нет sudo-подсказки"

echo "== F. источник не указан / не найден =="
out_f1="$(VLLM_TARGET="$SB/f/vllm" bash "$SCRIPT" 2>&1)"; rc1=$?
out_f2="$(VLLM_TARGET="$SB/f/vllm" bash "$SCRIPT" "$SB/no-such.sh" 2>&1)"; rc2=$?
[ "$rc1" -eq 1 ] && printf '%s\n' "$out_f1" | grep -q '1-й аргумент' \
  && ok "F: без аргумента — FAIL «1-й аргумент»" || bad "F: rc=$rc1 без подсказки"
[ "$rc2" -eq 1 ] && printf '%s\n' "$out_f2" | grep -q 'не найден' \
  && ok "F: отсутствующий источник — FAIL «не найден»" || bad "F: rc=$rc2 без «не найден»"

echo
printf 'ИТОГ sandbox: PASS=%d FAIL=%d\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ] && exit 0 || exit 1