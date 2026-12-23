#!/usr/bin/env bash
# deploy-coordinator.sandbox-test.sh — песочные тесты deploy/deploy-coordinator.sh.
#
# Проверяет (без сети, без systemd, в изолированном каталоге):
#   A. vcs.modified=true (грязное дерево) -> скрипт ОТКАЗЫВАЕТ (exit 1,
#      целевой бинарник не тронут, печать vcs.modified=true);
#   B. vcs.modified=false (чистый HEAD)   -> PASS (атомарная замена, рестарт,
#      целевой заменён).
#
# VCS-stamping: фейковый Go-модуль в temp git-репо; cleanbin — из чистого
# коммита (vcs.modified=false), dirtybin — после незакоммиченного изменения
# (vcs.modified=true).
#
# Запуск:  bash deploy/deploy-coordinator.sandbox-test.sh
# Требование: go, git, sha256sum.

# Идиом песочных тестов репозитория (vllm-install, upgrade-node): счётчики
# ok/bad через «A && B || C» — ложное срабатывание SC2015.
# shellcheck disable=SC2015

set -u

HERE="$(cd "$(dirname "$0")" && pwd)"
SCRIPT="${HERE}/deploy-coordinator.sh"
[ -f "$SCRIPT" ] || { echo "нет $SCRIPT" >&2; exit 2; }
command -v go >/dev/null 2>&1 || { echo "нет go" >&2; exit 2; }
command -v git >/dev/null 2>&1 || { echo "нет git" >&2; exit 2; }

SB="$(mktemp -d /tmp/rp-coord-sb.XXXXXX)"
trap 'rm -rf "$SB"' EXIT

# --- фейковый Go-модуль + git-репо для VCS-stamping ---
mkdir -p "$SB/repo"
cat > "$SB/repo/go.mod" <<'EOF'
module fakecoord
go 1.21
EOF
cat > "$SB/repo/main.go" <<'GO'
package main

import (
	"fmt"
	"os"
	"time"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "doctor":
			fmt.Println("PASS coordinator doctor")
			return
		case "version":
			fmt.Println("fake coordinator")
			return
		}
	}
	for {
		time.Sleep(time.Second)
	}
}
GO
(
  cd "$SB/repo"
  git init -q
  git config user.email t@t
  git config user.name t
  git add -A
  git commit -qm init
  CGO_ENABLED=0 go build -o cleanbin .
) || { echo "не удалось собрать cleanbin" >&2; exit 2; }
# 5.1 — ожидаемая ревизия фейкового бинарника (env EXPECTED_REV переопределяет
# вывод скрипта из git-репозитория самого скрипта).
FAKE_REV="$(git -C "$SB/repo" rev-parse HEAD)"
# Грязное дерево: незакоммиченное изменение -> vcs.modified=true.
echo "// dirty" >> "$SB/repo/main.go"
( cd "$SB/repo" && CGO_ENABLED=0 go build -o dirtybin . ) \
  || { echo "не удалось собрать dirtybin" >&2; exit 2; }

COORDDIR="$SB/coordinatedir"
mkdir -p "$COORDDIR"
COORD_BIN="$COORDDIR/runpilot"
# Начальный бинарник — dirtybin (иной SHA), чтобы deploy cleanbin менял SHA.
cp -a "$SB/repo/dirtybin" "$COORD_BIN"

PASS=0; FAIL=0
ok()  { printf '  PASS: %s\n' "$1"; PASS=$((PASS+1)); }
bad() { printf '  FAIL: %s\n' "$1"; FAIL=$((FAIL+1)); }
sha() { sha256sum "$1" | awk '{print $1}'; }

run_deploy() {
  env -i PATH="$PATH" HOME="$SB" TMPDIR="$SB" \
    COORD_BIN="$COORD_BIN" COORD_SERVICE=fake \
    RESTART_CMD='true' IS_ACTIVE_CMD='true' \
    EXPECTED_REV="$FAKE_REV" \
    bash "$SCRIPT" "$1" 2>&1
  return $?
}

echo "== A. vcs.modified=true -> отказ (бинарник не тронут) =="
A_BEFORE="$(sha "$COORD_BIN")"
out_a="$(run_deploy "$SB/repo/dirtybin")"
rc=$?
A_AFTER="$(sha "$COORD_BIN")"
[ "$rc" -eq 1 ] && ok "скрипт: отказ (exit 1)" || bad "скрипт exit=$rc (ожидался 1)"
[ "$A_AFTER" = "$A_BEFORE" ] && ok "целевой не изменён (sha до==после)" || bad "целевой ИЗМЕНИЛСЯ (vcs.modified=true поставлен!)"
printf '%s\n' "$out_a" | grep -q 'vcs.modified=true' && ok "печать vcs.modified=true" || bad "нет печати vcs.modified=true"
printf '%s\n' "$out_a" | grep -q 'FAIL' && ok "печать FAIL" || bad "нет печати FAIL"

echo "== B. vcs.modified=false -> PASS (замена + рестарт) =="
B_BEFORE="$(sha "$COORD_BIN")"
out_b="$(run_deploy "$SB/repo/cleanbin")"
rc=$?
B_AFTER="$(sha "$COORD_BIN")"
[ "$rc" -eq 0 ] && ok "скрипт: PASS (exit 0)" || bad "скрипт exit=$rc (ожидался 0): $(printf '%s' "$out_b" | tail -n3 | tr '\n' ' ')"
[ "$B_AFTER" != "$B_BEFORE" ] && ok "целевой заменён (sha)" || bad "целевой НЕ заменён"
printf '%s\n' "$out_b" | grep -q 'ИТОГ: PASS' && ok "печать «ИТОГ: PASS»" || bad "нет печати «ИТОГ: PASS»"
printf '%s\n' "$out_b" | grep -q 'сверка ревизии' && ok "печать сверки ревизии (5.1)" || bad "нет печати сверки ревизии (5.1)"

echo "== C. dist_dir/runpilot = бинарник координатора (W12, ТЗ 14) =="
DIST_BIN="$SB/.local/share/runpilot/dist/runpilot"
[ -f "$DIST_BIN" ] && ok "dist_dir/runpilot создан" || bad "dist_dir/runpilot отсутствует"
if [ -f "$DIST_BIN" ]; then
  [ "$(sha "$DIST_BIN")" = "$(sha "$COORD_BIN")" ] \
    && ok "dist sha256 = координатор sha256" \
    || bad "dist sha256 != координатор sha256"
  # версионная защита: dist отчитывается той же версией, что и координатор.
  [ "$("$DIST_BIN" version)" = "$("$COORD_BIN" version)" ] \
    && ok "dist version = координатор version" \
    || bad "dist version != координатор version"
fi

echo "== D. COORD_BIN по умолчанию — резолвится в \$HOME (регресс тильды) =="
# env -i БЕЗ COORD_BIN: цель по дефолту должна лечь в $HOME/.local/bin/runpilot
# (регресс: литеральный «~» в кавычках не раскрывается — cp падал бы).
D_TARGET="$SB/.local/bin/runpilot"
out_d="$(env -i PATH="$PATH" HOME="$SB" TMPDIR="$SB" \
  COORD_SERVICE=fake RESTART_CMD='true' IS_ACTIVE_CMD='true' \
  EXPECTED_REV="$FAKE_REV" \
  bash "$SCRIPT" "$SB/repo/cleanbin" 2>&1)"
rc=$?
[ "$rc" -eq 0 ] && ok "скрипт: PASS с дефолтным COORD_BIN (exit 0)" \
  || bad "скрипт exit=$rc (ожидался 0): $(printf '%s' "$out_d" | tail -n3 | tr '\n' ' ')"
[ "$(sha "$D_TARGET" 2>/dev/null)" = "$(sha "$SB/repo/cleanbin")" ] \
  && ok "цель \$HOME/.local/bin/runpilot = cleanbin (дефолт резолвится в HOME)" \
  || bad "цель по дефолту не создана / sha не совпал"
printf '%s\n' "$out_d" | grep -q 'ИТОГ: PASS' \
  && ok "печать «ИТОГ: PASS»" || bad "нет печати «ИТОГ: PASS»"

echo "== E. EXPECTED_REV != vcs.revision -> отказ (5.1, цель не тронута) =="
E_BEFORE="$(sha "$COORD_BIN")"
out_e="$(env -i PATH="$PATH" HOME="$SB" TMPDIR="$SB" \
  COORD_BIN="$COORD_BIN" COORD_SERVICE=fake \
  RESTART_CMD='true' IS_ACTIVE_CMD='true' \
  EXPECTED_REV="0000000000000000000000000000000000000000" \
  bash "$SCRIPT" "$SB/repo/cleanbin" 2>&1)"
rc=$?
E_AFTER="$(sha "$COORD_BIN")"
[ "$rc" -eq 1 ] && ok "скрипт: отказ (exit 1)" || bad "скрипт exit=$rc (ожидался 1)"
[ "$E_AFTER" = "$E_BEFORE" ] && ok "целевой не изменён (sha до==после)" || bad "целевой ИЗМЕНИЛСЯ"
printf '%s\n' "$out_e" | grep -q 'ожидаемой ревизии' && ok "печать причины (ревизия)" || bad "нет печати причины"

echo
printf 'ИТОГ sandbox: PASS=%d FAIL=%d\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ] && exit 0 || exit 1
