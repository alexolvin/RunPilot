#!/usr/bin/env bash
# vllm-install.sh — установка скрипта /usr/local/bin/vllm с репозиторного
# источника (предложение B плана объединения, владелец 2026-12-14 «начни с
# предложения B»). Запускается НА КАЖДОМ GPU-сервере (3p14-aaa, vzu5-big):
# источник — копия deploy/vllm.sh на этой машине.
#
# Использование:
#   vllm-install.sh <SOURCE>
#
# Аргументы:
#   SOURCE  путь к копии deploy/vllm.sh на этой машине.
#
# Env:
#   VLLM_TARGET  целевой скрипт (по умолчанию /usr/local/bin/vllm)
#   VLLM_CONFIG  конфиг узла для предпроверки (по умолчанию /opt/vllm/config.yaml)
#
# Безопасность:
#   1. bash -n источника и стейджей-копии до установки.
#   2. sha256: если целевой уже равен источнику — «уже актуален», целевой
#      не трогается.
#   3. Предпроверка стейджей-копии (mktemp в каталоге ЦЕЛЕВОГО, не в /tmp):
#      команды status и ls (только чтение); если VLLM_CONFIG отсутствует —
#      пропуск с явной печатью (на машине нет vLLM, например координатор).
#   4. Бэкап текущего целевого; атомарная замена mv -f (ETXTBSY-безопасно:
#      запись поверх целевого не делается).
#   5. Пост-проверка: sha256 целевого == sha256 источника; smoke на целевом.
#      Провал smoke после замены — откат mv -f из бэкапа с явной печатью.
#   6. Каталог целевого root-owned: без прав на запись скрипт FAIL-ит с
#      подсказкой запустить под sudo (сам sudo не вызывает).
#
# Рестарт служб не нужен: скрипт вызывается по одному разу (исполнителем
# узла internal/node/vllm.go и владельцем); активного процесса нет.

set -u

SOURCE="${1:-}"
VLLM_TARGET="${VLLM_TARGET:-/usr/local/bin/vllm}"
VLLM_CONFIG="${VLLM_CONFIG:-/opt/vllm/config.yaml}"
STAGE=""
# вызывается только через trap EXIT (SC2317 — ложное срабатывание)
# shellcheck disable=SC2317
cleanup() { [ -n "$STAGE" ] && rm -f "$STAGE"; }
trap cleanup EXIT
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

command -v sha256sum >/dev/null 2>&1 || fail "sha256sum не найден"
[ -n "$SOURCE" ] || fail "укажите путь к источнику deploy/vllm.sh (1-й аргумент)"
[ -f "$SOURCE" ] || fail "источник $SOURCE не найден"
bash -n "$SOURCE" || fail "bash -n источника $SOURCE не удался"

TARGET_DIR="$(dirname "$VLLM_TARGET")"
# mkdir -p ДО проверки записи: каталога ещё может не существовать (чистая
# машина) — тогда честная причина отказа «создать не удалось» + sudo-подсказка;
# для существующего root-owned каталога mkdir -p молчалив, а -w ловит права.
mkdir -p "$TARGET_DIR" 2>/dev/null \
  || fail "не удалось создать каталог $TARGET_DIR — запустите под sudo: sudo bash $0 $SOURCE"
[ -w "$TARGET_DIR" ] \
  || fail "нет права записи в $TARGET_DIR — запустите под sudo: sudo bash $0 $SOURCE"

echo "==> 1/6 источник и sha256"
SRC_SHA="$(sha256sum "$SOURCE" | awk '{print $1}')"
printf '    источник: %s\n' "$SRC_SHA"
CUR_SHA=""
if [ -f "$VLLM_TARGET" ]; then
  CUR_SHA="$(sha256sum "$VLLM_TARGET" | awk '{print $1}')"
  printf '    целевой : %s\n' "$CUR_SHA"
  if [ "$SRC_SHA" = "$CUR_SHA" ]; then
    printf '\n==================================================\n'
    printf 'ИТОГ: уже актуален — целевой не тронут\n'
    printf '  целевой : %s\n' "$VLLM_TARGET"
    printf '  sha256  : %s\n' "$CUR_SHA"
    printf '==================================================\n'
    exit 0
  fi
else
  echo "    целевой : (отсутствует)"
fi

echo "==> 2/6 стейдж в каталоге целевого + bash -n"
# Стейдж в каталоге ЦЕЛЕВОГО: mv -f на место — атомарный rename в пределах
# одного ФС; предпроверка ниже запускает именно этот файл.
STAGE="$(mktemp -p "$TARGET_DIR" vllm.install.new.XXXXXX)" \
  || fail "не удалось создать временный файл в каталоге $TARGET_DIR"
cp -a "$SOURCE" "$STAGE" || fail "cp -a $SOURCE $STAGE не удался"
chmod 0755 "$STAGE" || fail "chmod 0755 $STAGE не удался"
bash -n "$STAGE" || fail "bash -n стейджей-копии $STAGE не удался"

# smoke <скрипт> — только read-only команды узла (status, ls).
smoke() {
  local s="$1" out
  if [ ! -f "$VLLM_CONFIG" ]; then
    echo "    smoke пропущен: $VLLM_CONFIG отсутствует (на машине нет vLLM)"
    return 0
  fi
  out="$(bash "$s" status 2>&1)" || { printf '%s\n' "$out" >&2; return 1; }
  out="$(bash "$s" ls 2>&1)" || { printf '%s\n' "$out" >&2; return 1; }
}

echo "==> 3/6 предпроверка стейджей-копии (status, ls)"
smoke "$STAGE" || fail "предпроверка провалена — целевой НЕ изменён"

echo "==> 4/6 бэкап + атомарная замена: $VLLM_TARGET"
BACKUP=""
if [ -f "$VLLM_TARGET" ]; then
  BACKUP="${VLLM_TARGET}.bak-$(date -u +%Y%m%dT%H%M%SZ)"
  cp -a "$VLLM_TARGET" "$BACKUP" || fail "не удалось создать бэкап $BACKUP"
  printf '    бэкап: %s\n' "$BACKUP"
else
  echo "    (прежнего скрипта нет — бэкап не нужен)"
fi
mv -f "$STAGE" "$VLLM_TARGET" \
  || fail "атомарная замена (mv -f) не удалась (целевой не изменён)"
STAGE=""

echo "==> 5/6 пост-проверка: sha256 + smoke на целевом"
GOT_SHA="$(sha256sum "$VLLM_TARGET" | awk '{print $1}')"
printf '    sha256 целевого: %s\n' "$GOT_SHA"
[ "$GOT_SHA" = "$SRC_SHA" ] \
  || fail "sha256 целевого после замены ($GOT_SHA) != источника ($SRC_SHA); бэкап: ${BACKUP:-отсутствует}"
if ! smoke "$VLLM_TARGET"; then
  printf 'smoke после замены провален — откат из бэкапа\n' >&2
  if [ -n "$BACKUP" ]; then
    if mv -f "$BACKUP" "$VLLM_TARGET"; then
      printf '    откат выполнен: %s -> %s\n' "$BACKUP" "$VLLM_TARGET" >&2
    else
      printf '    ОТКАТ НЕ УДАЛСЯ — восстановите %s вручную из %s\n' "$VLLM_TARGET" "$BACKUP" >&2
    fi
  else
    printf '    бэкап отсутствует — восстановите %s вручную\n' "$VLLM_TARGET" >&2
  fi
  fail "smoke после замены провален"
fi

echo "==> 6/6 готово"
printf '\n==================================================\n'
printf 'ИТОГ: PASS\n'
printf '  целевой : %s\n' "$VLLM_TARGET"
printf '  sha256  : %s\n' "$GOT_SHA"
[ -n "$BACKUP" ] && printf '  бэкап   : %s\n' "$BACKUP"
printf '==================================================\n'
exit 0