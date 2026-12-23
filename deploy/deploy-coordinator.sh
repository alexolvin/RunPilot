#!/usr/bin/env bash
# deploy-coordinator.sh — выкат КООРДИНАТОРА: проверка vcs.modified, бэкап,
# атомарная замена (mv -f, ETXTBSY-безопасно), рестарт, проверка.
#
# ОТКАЗЫВАЕТ, если бинарник собран из грязного дерева (vcs.modified=true) —
# выкат только из чистого HEAD (версия без суффикса «-dirty»).
#
# Использование:
#   deploy-coordinator.sh <NEW_BIN>
#
# Аргументы:
#   NEW_BIN  путь к новому бинарнику (собран из чистого HEAD, vcs.modified=false).
#
# Env:
#   COORD_BIN     бинарник координатора (по умолчанию ~/.local/bin/runpilot)
#   COORD_SERVICE user-сервис координатора (по умолчанию runpilot)
#   RESTART_CMD   [test-hook] рестарт = `bash -c RESTART_CMD` (вместо systemctl)
#   IS_ACTIVE_CMD [test-hook] проверка активности = `bash -c IS_ACTIVE_CMD`
#
# Безопасность:
#   1. Ворота: 0 ACTIVE аренд и 0 сессий RUNNING/DISPATCHING/DETACHED
#      (v0.3.9 п.7.2, инвариант 1.3). Тест-хук RESTART_CMD пропускает ворота.
#   2. vcs.modified=true -> FAIL, бинарник не трогается.
#   3. Атомарная замена: `cp -a NEW_BIN <dest>.new.$$ && chmod 755 && mv -f`
#      (temp в каталоге целевого, rename в пределах одного ФС; запись поверх
#      запущенного ELF не делается — ETXTBSY).
#   4. Бэкап до замены: runpilot.bak-<ts>.

set -u

NEW_BIN="${1:-}"
# Тильда в значении по умолчанию НЕ раскрывается (COORD_BIN далее используется
# в кавычках) — поэтому $HOME; иначе cp/mv пишут в буквальный каталог «~».
COORD_BIN="${COORD_BIN:-$HOME/.local/bin/runpilot}"
COORD_SERVICE="${COORD_SERVICE:-runpilot}"
# DIST_DIR — каталог дистрибутива узла (coordinator.dist_dir): после выката
# координатора обновляется на его бинарник (W12: иначе self-update узлов
# разворачивает устаревший dist). Пусто — шаг пропускается.
DIST_DIR="${DIST_DIR:-$HOME/.local/share/runpilot/dist}"
RESTART_CMD="${RESTART_CMD:-}"
IS_ACTIVE_CMD="${IS_ACTIVE_CMD:-}"
STAGE=""

# вызывается только через trap EXIT (SC2317 — ложное срабатывание)
# shellcheck disable=SC2317
cleanup() { [ -n "$STAGE" ] && rm -f "$STAGE"; }
trap cleanup EXIT
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

[ -n "$NEW_BIN" ] || fail "укажите путь к новому бинарнику (1-й аргумент)"
[ -f "$NEW_BIN" ] || fail "бинарник $NEW_BIN не найден"
command -v go >/dev/null 2>&1 || fail "go не найден"
command -v sha256sum >/dev/null 2>&1 || fail "sha256sum не найден"

# --- 0/5 pre-flight: ворота «0 активных аренд и 0 RUNNING/DISPATCHING/DETACHED» ---
# Считывает active_leases и сессии RUNNING/DISPATCHING/DETACHED из /api/v1/state
# действующего координатора. >0 — выкат отложен. Пропуск: тест-хук
# (RESTART_CMD). Токен не попадает в командную строку (заголовок в 0600-файле).
if [ -n "$RESTART_CMD" ]; then
  echo "(гейт: пропущен — тест-хук RESTART_CMD)"
else
  LEASE_GATE_ADDR="${LEASE_GATE_ADDR:-http://$(tailscale ip -4 2>/dev/null || hostname -i 2>/dev/null | awk '{print $1}'):8788}"
  COORD_ENV_FILE="${COORD_ENV_FILE:-$HOME/.config/runpilot/env}"
  TOKEN=""
  [ -f "$COORD_ENV_FILE" ] && TOKEN="$(sed -n "s/^RUNPILOT_TOKEN=//p" "$COORD_ENV_FILE" | head -1)"
  HDR="$(mktemp "${TMPDIR:-/tmp}/runpilot-leasegate.XXXXXX")"
  printf 'Authorization: Bearer %s\n' "$TOKEN" > "$HDR"
  chmod 600 "$HDR"
  STATE_JSON="$(curl -fsS -m 10 -H "@$HDR" "$LEASE_GATE_ADDR/api/v1/state" 2>/dev/null)"
  rm -f "$HDR"
  [ -n "$STATE_JSON" ] || fail "гейт: не удалось получить /api/v1/state с $LEASE_GATE_ADDR (координатор не отвечает?)"
  ACTIVE="$(printf '%s' "$STATE_JSON" | grep -oE '"active_leases":[0-9]+' | grep -oE '[0-9]+' | head -1)"
  [ -n "$ACTIVE" ] || fail "гейт: не удалось считать active_leases из /api/v1/state"
  echo "гейт: active_leases=$ACTIVE ($LEASE_GATE_ADDR)"
  BLOCKING=0
  if [ "$ACTIVE" -gt 0 ]; then
    BLOCKING=1
  fi
  # Сессии RUNNING/DISPATCHING/DETACHED — блокируют выкат (перезапуск при
  # живом ходе / удержанной сессии). v0.3.9 п.7.2: + DETACHED (инвариант 1.3).
  BLOCKING_SESSIONS="$(printf '%s' "$STATE_JSON" | python3 -c "
import json,sys
d=json.load(sys.stdin)
for s in d.get('sessions',[]):
    if s.get('State') in ('RUNNING','DISPATCHING','DETACHED'):
        print(f\"  {s['SID']} {s.get('Name','')} {s['State']}\")
" 2>/dev/null)"
  # grep -c печатает счётчик (0..N) и возвращает 1 при 0 совпадений — поэтому
  # БЕЗ «|| echo 0» (он добавлял второй 0 → «0\n0» → integer expression expected).
  BLOCKING_SESSIONS_COUNT="$(printf '%s' "$BLOCKING_SESSIONS" | grep -c . 2>/dev/null)"
  BLOCKING_SESSIONS_COUNT="${BLOCKING_SESSIONS_COUNT:-0}"
  if [ "$BLOCKING_SESSIONS_COUNT" -gt 0 ]; then
    BLOCKING=1
    echo "гейт: сессии RUNNING/DISPATCHING/DETACHED:"
    printf '%s\n' "$BLOCKING_SESSIONS"
  fi
  if [ "$BLOCKING" -gt 0 ]; then
    fail "гейт: активных аренд = $ACTIVE, блокирующих сессий = $BLOCKING_SESSIONS_COUNT — выкат отложен"
  fi
fi

# --- 1/5 проверка vcs.modified: выкат только из чистого HEAD ---
VCS_REV="$(go version -m "$NEW_BIN" 2>/dev/null | awk -F'vcs.revision=' '/vcs.revision=/{print $2; exit}' || true)"
VCS_MOD="$(go version -m "$NEW_BIN" 2>/dev/null | awk -F'vcs.modified=' '/vcs.modified=/{print $2; exit}' || true)"
printf 'vcs.revision: %s\n' "${VCS_REV:-unknown}"
printf 'vcs.modified: %s\n' "${VCS_MOD:-unknown}"
[ "$VCS_MOD" != "true" ] || fail "vcs.modified=true — бинарник из грязного дерева; выкат только из чистого HEAD (закоммить/состейджить и пересобрать)"
# 5.1 — сверка vcs.revision с ожидаемой ревизией (env EXPECTED_REV или
# git-репозиторий скрипта); расхождение — отказ. Ожидаемая ревизия
# неизвестна (нет env и нет git) — пометка и пропуск.
EXPECTED_REV="${EXPECTED_REV:-$(git -C "$(cd "$(dirname "$0")/.." && pwd)" rev-parse HEAD 2>/dev/null || true)}"
if [ -n "$EXPECTED_REV" ]; then
  [ "$VCS_REV" = "$EXPECTED_REV" ] || fail "vcs.revision нового бинарника (${VCS_REV:-unknown}) != ожидаемой ревизии ($EXPECTED_REV)"
  printf 'сверка ревизии: %s = ожидаемая — ок\n' "$VCS_REV"
else
  echo "пометка: ожидаемая ревизия неизвестна (нет EXPECTED_REV и git-репозитория) — сверка ревизии пропущена" >&2
fi

# --- 2/5 бэкап ---
COORD_DIR="$(dirname "$COORD_BIN")"
# mkdir -p ДО [-f "$COORD_BIN"]: на чистой машине каталога ещё нет — иначе
# cp в шаг 3/5 падал бы с «No such file or directory» вместо честной причины.
mkdir -p "$COORD_DIR" 2>/dev/null \
  || fail "не удалось создать каталог $COORD_DIR — проверьте HOME/права"
BACKUP=""
if [ -f "$COORD_BIN" ]; then
  BACKUP="${COORD_DIR}/runpilot.bak-$(date -u +%Y%m%dT%H%M%SZ)"
  cp -a "$COORD_BIN" "$BACKUP" || fail "не удалось создать бэкап $BACKUP"
  printf 'бэкап: %s\n' "$BACKUP"
else
  echo "(прежнего бинарника нет — бэкап не нужен)"
fi

# --- 3/5 атомарная замена (mv -f, без ETXTBSY) ---
STAGE="${COORD_BIN}.new.$$"
cp -a "$NEW_BIN" "$STAGE" || fail "cp -a $NEW_BIN $STAGE не удался"
chmod 755 "$STAGE" || fail "chmod 755 $STAGE не удался"
mv -f "$STAGE" "$COORD_BIN" || fail "mv -f не удался (целевой не изменён)"
STAGE=""
printf 'бинарник: %s\n' "$(sha256sum "$COORD_BIN" | awk '{print $1}')"

# --- 4/5 dist_dir: бинарник дистрибутива = бинарник координатора ---
# W12 (ТЗ 14): без этого self-update узлов разворачивает устаревший dist
# (цикл: версия dist != версия координатора). Атомарно + сверка SHA256.
DIST_BIN=""
if [ -n "$DIST_DIR" ]; then
  DIST_BIN="${DIST_DIR}/runpilot"
  mkdir -p "$DIST_DIR" || fail "mkdir -p $DIST_DIR не удался"
  STAGE="${DIST_BIN}.new.$$"
  cp -a "$COORD_BIN" "$STAGE" || fail "cp -a $COORD_BIN $STAGE не удался"
  chmod 755 "$STAGE" || fail "chmod 755 $STAGE не удался"
  mv -f "$STAGE" "$DIST_BIN" || fail "mv -f в dist_dir не удался"
  STAGE=""
  # Сверка SHA256: dist = установленный бинарник координатора.
  WANT_SHA="$(sha256sum "$COORD_BIN" | awk '{print $1}')"
  GOT_SHA="$(sha256sum "$DIST_BIN" | awk '{print $1}')"
  [ "$WANT_SHA" = "$GOT_SHA" ] || fail "SHA256 dist_dir не совпадает с координатором (dist=$GOT_SHA coord=$WANT_SHA)"
  printf 'dist_dir : %s (sha256 %s)\n' "$DIST_BIN" "$GOT_SHA"
else
  echo "(DIST_DIR пуст — dist_dir не обновляется)"
fi

# --- 5/5 рестарт + проверка активности ---
if [ -n "$RESTART_CMD" ]; then
  # shellcheck disable=SC2086 # команда-хук, намеренно без кавычек
  bash -c "$RESTART_CMD" || fail "рестарт не удался"
else
  systemctl --user restart "$COORD_SERVICE" || fail "рестарт $COORD_SERVICE не удался"
fi
sleep 3
if [ -n "$IS_ACTIVE_CMD" ]; then
  # shellcheck disable=SC2086 # команда-хук, намеренно без кавычек
  bash -c "$IS_ACTIVE_CMD" || fail "$COORD_SERVICE не active после рестарта"
else
  systemctl --user is-active "$COORD_SERVICE" >/dev/null 2>&1 || fail "$COORD_SERVICE не active после рестарта"
fi

RUN_REV="$(go version -m "$COORD_BIN" 2>/dev/null | awk -F'vcs.revision=' '/vcs.revision=/{print $2; exit}' || true)"
printf '\n==================================================\n'
printf 'ИТОГ: PASS\n'
printf '  vcs.revision: %s\n' "${RUN_REV:-unknown}"
printf '  бинарник    : %s\n' "$COORD_BIN"
[ -n "$DIST_BIN" ] && printf '  dist_dir    : %s\n' "$DIST_BIN"
[ -n "$BACKUP" ] && printf '  бэкап       : %s\n' "$BACKUP"
printf '==================================================\n'
exit 0
