#!/usr/bin/env bash
# tmux-install-vzu5-big.sh — установка tmux 3.5a из исходников в /usr/local/bin/tmux.
# /usr/bin/tmux НЕ трогается.
#
# Использование (НА ЦЕЛЕВОЙ машине, vzu5-big):
#   sudo ~/tmux-install-vzu5-big.sh          # реальная установка
#   ~/tmux-install-vzu5-big.sh --dry-run     # только план + sha256, ничего не менять
#
# Что делает:
#   1. Проверка: если /usr/local/bin/tmux уже 3.5a — выход (идемпотентно).
#   2. Установка зависимостей: dnf (gcc, make, libevent-devel, ncurses-devel).
#   3. Скачивание tarball tmux 3.5a (github.com/tmux/tmux/releases).
#   4. sha256-сверка.
#   5. configure + make -j$(nproc) + make install (prefix=/usr/local).
#   6. Проверка: /usr/local/bin/tmux -V → "tmux 3.5a".
#
# После установки: RunPilot node config → node.tmux_bin=/usr/local/bin/tmux.
# Уже запущенные tmux-серверы НЕ трогать (новый бинарник используется для
# новых сессий; старые продолжат работать на старом /usr/bin/tmux).

set -euo pipefail

VERSION="3.5a"
TARBALL_URL="https://github.com/tmux/tmux/releases/download/${VERSION}/tmux-${VERSION}.tar.gz"
EXPECTED_SHA256="16216bd0877170dfcc64157085ba9013610b12b082548c7c9542cc0103198951"
PREFIX="/usr/local"
TARGET_BIN="${PREFIX}/bin/tmux"
DRY=0
[ "${1:-}" = "--dry-run" ] && DRY=1

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
is_root() { [ "$(id -u)" = "0" ]; }

# --- идемпотентность ---
if [ -x "$TARGET_BIN" ]; then
  CUR="$("$TARGET_BIN" -V 2>/dev/null || echo unknown)"
  if echo "$CUR" | grep -q "tmux ${VERSION}$"; then
    echo "уже установлен: $TARGET_BIN ($CUR) — идемпотентный выход"
    exit 0
  fi
fi

echo "=== tmux ${VERSION} → ${TARGET_BIN} $([ "$DRY" = "1" ] && echo '[dry-run]' || echo '[real]') ==="

# --- зависимости (dnf) ---
echo "--- зависимости (dnf) ---"
if [ "$DRY" = "1" ]; then
  echo "  (dry-run: dnf install gcc make libevent-devel ncurses-devel)"
else
  is_root || fail "реальная установка требует root (sudo ~/tmux-install-vzu5-big.sh)"
  dnf install -y gcc make libevent-devel ncurses-devel
fi

# --- скачивание + sha256 ---
echo "--- скачивание tarball ---"
WORKDIR="$(mktemp -d /tmp/tmux-build.XXXXXX)"
trap 'rm -rf "$WORKDIR"' EXIT

TARBALL="${WORKDIR}/tmux-${VERSION}.tar.gz"
if [ "$DRY" = "1" ]; then
  echo "  (dry-run: curl -fsSL -o $TARBALL $TARBALL_URL)"
  echo "  (dry-run: sha256sum сверка с $EXPECTED_SHA256)"
else
  curl -fsSL -o "$TARBALL" "$TARBALL_URL" || fail "скачивание не удалось: $TARBALL_URL"
  ACTUAL_SHA="$(sha256sum "$TARBALL" | awk '{print $1}')"
  if [ "$ACTUAL_SHA" != "$EXPECTED_SHA256" ]; then
    fail "sha256 не совпадает: ожидается $EXPECTED_SHA256, получен $ACTUAL_SHA"
  fi
  echo "  sha256 OK: $ACTUAL_SHA"
fi

# --- сборка ---
echo "--- сборка ---"
if [ "$DRY" = "1" ]; then
  echo "  (dry-run: tar xzf + ./configure --prefix=$PREFIX + make -j + make install)"
else
  tar xzf "$TARBALL" -C "$WORKDIR"
  cd "$WORKDIR/tmux-${VERSION}"
  ./configure --prefix="$PREFIX" --with-openssl
  make -j"$(nproc)"
  make install
fi

# --- проверка ---
echo "--- проверка ---"
if [ "$DRY" = "1" ]; then
  echo "  (dry-run: $TARGET_BIN -V → ожидаемо 'tmux ${VERSION}')"
  echo "  (dry-run: /usr/bin/tmux НЕ трогается)"
  echo "=== DRY-RUN завершён: на диске ничего не изменилось ==="
  exit 0
fi

if [ -x "$TARGET_BIN" ]; then
  VER="$("$TARGET_BIN" -V 2>/dev/null)"
  echo "PASS: $TARGET_BIN → $VER"
  if echo "$VER" | grep -q "tmux ${VERSION}$"; then
    echo "=== ИТОГ: tmux ${VERSION} установлен в ${TARGET_BIN} ==="
    echo "Команда владельцу для RunPilot config: node.tmux_bin=${TARGET_BIN}"
    exit 0
  fi
  fail "версия не совпадает: $VER"
else
  fail "$TARGET_BIN не найден после make install"
fi
