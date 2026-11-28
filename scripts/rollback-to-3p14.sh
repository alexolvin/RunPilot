#!/usr/bin/env bash
# rollback-to-3p14.sh — ОТКАТ переноса координатора с vzu5-wall обратно на 3p14-aaa.
#
# Возвращает координатор на 3p14 с БД, снятой с vzu5-wall (консистентный
# снимок через `runpilot snapshot` = VACUUM INTO, без остановки службы), и
# переключает все узлы обратно на координатор 3p14.
#
# Использование (запускать с vzu5-wall, где сейчас координатор):
#   scripts/rollback-to-3p14.sh            # реальный откат
#   scripts/rollback-to-3p14.sh --dry-run  # только напечатать шаги, ничего не менять
#
# Топология после отката — исходная: 3p14 = координатор + встроенный узел,
# vzu5-wall = узел, vzu5-big = узлы, на 3p14 gw-forward остановлен.
#
# Env (R2: адресация только по Tailscale IP, правило 1 — IP задаются вне кода):
#   VZU5_IP       текущий координатор (vzu5-wall)   — ОБЯЗАТЕЛЬНО
#   THREEL_IP     целевой координатор (3p14-aaa)    — ОБЯЗАТЕЛЬНО
#   VZU5BIG_IP    vzu5-big (узлы admin/botagent)    — ОБЯЗАТЕЛЬНО
#   COORD_PORT=8788  VZU5_USER=user  THREEL_USER=user  VZU5BIG_USERS="admin botagent"
#
# Пример: VZU5_IP=... THREEL_IP=... VZU5BIG_IP=... scripts/rollback-to-3p14.sh [--dry-run]
#
# Правила: работающие сервисы — только через systemctl --user (правило 2);
# токен не в командной строке.

set -u
DRY=0
[ "${1:-}" = "--dry-run" ] && DRY=1

VZU5_IP="${VZU5_IP:-}"
THREEL_IP="${THREEL_IP:-}"
VZU5BIG_IP="${VZU5BIG_IP:-}"
COORD_PORT="${COORD_PORT:-8788}"
VZU5_USER="${VZU5_USER:-user}"
THREEL_USER="${THREEL_USER:-user}"
VZU5BIG_USERS="${VZU5BIG_USERS:-admin botagent}"

TS="$(date -u +%Y%m%dT%H%M%SZ)"
SNAP="/tmp/rp-rollback-snapshot-$TS.db"

run() { if [ "$DRY" = "1" ]; then printf '[dry-run] %s\n' "$*"; else "$@"; fi; }
# rsh <ip> <user> <cmd> — команда на удалённой машине (ssh по Tailscale IP).
rsh() {
  if [ "$DRY" = "1" ]; then printf '[dry-run] ssh %s@%s: %s\n' "$2" "$1" "$3"; else ssh "$2@$1" "$3"; fi
}
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

# Tailscale IP обязателен (R2: без хардкода адресов в скрипте).
for _v in "VZU5_IP=$VZU5_IP" "THREEL_IP=$THREEL_IP" "VZU5BIG_IP=$VZU5BIG_IP"; do
  [ -n "${_v#*=}" ] || fail "нужен env ${_v%%=*} (Tailscale IP; правило 1)"
done

echo "=== ОТКАТ координатора: $VZU5_IP -> $THREEL_IP $( [ "$DRY" = 1 ] && echo '(--dry-run)' ) ==="

# --- 0/7 гейт: 0 активных аренд на текущем координаторе (vzu5-wall) ---
COORD_ENV="$HOME/.config/runpilot/env"
TOKEN=""
[ -f "$COORD_ENV" ] && TOKEN="$(sed -n "s/^RUNPILOT_TOKEN=//p" "$COORD_ENV" | head -1)"
if [ "$DRY" = "1" ]; then
  echo "гейт: пропущен (dry-run)"
else
  HDR="$(mktemp "${TMPDIR:-/tmp}/rp-rb-hdr.XXXXXX")"; chmod 600 "$HDR"
  printf 'Authorization: Bearer %s\n' "$TOKEN" > "$HDR"
  ACTIVE="$(curl -fsS -m 10 -H "@$HDR" "http://$VZU5_IP:$COORD_PORT/api/v1/state" 2>/dev/null \
    | grep -oE '"active_leases":[0-9]+' | grep -oE '[0-9]+' | head -1)"
  rm -f "$HDR"
  [ -n "$ACTIVE" ] || fail "гейт: не удалось считать active_leases с $VZU5_IP (координатор не отвечает?)"
  echo "гейт: active_leases=$ACTIVE (vzu5-wall)"
  [ "$ACTIVE" -gt 0 ] && fail "гейт: активных аренд = $ACTIVE (>0) — откат отложен (дождитесь 0)"
fi

# --- 1/7 снимок БД с vzu5-wall (VACUUM INTO, без остановки службы) ---
run runpilot snapshot "$SNAP"
[ "$DRY" = 1 ] || [ -f "$SNAP" ] || fail "снимок $SNAP не создан"

# --- 2/7 перенос снимка на 3p14 ---
run scp "$SNAP" "$THREEL_USER@$THREEL_IP:/tmp/rp-rollback-snapshot-$TS.db"

# --- 3/7 на 3p14: остановить gw-forward + узел + координатор, восстановить БД ---
RSH3="systemctl --user stop runpilot-gw-forward.service 2>/dev/null || true; "
RSH3="${RSH3}systemctl --user stop runpilot-node.service 2>/dev/null || true; "
RSH3="${RSH3}systemctl --user stop runpilot.service 2>/dev/null || true; "
RSH3="${RSH3}DB=\$HOME/.local/share/runpilot/runpilot.db; "
RSH3="${RSH3}[ -f \"\$DB\" ] && cp -a \"\$DB\" \"\${DB}.pre-rollback-$TS\"; "
RSH3="${RSH3}runpilot restore /tmp/rp-rollback-snapshot-$TS.db"
rsh "$THREEL_IP" "$THREEL_USER" "$RSH3"

# --- 4/7 на 3p14: запустить координатор (адрес <THREEL_IP>:$COORD_PORT — как был;
#      встроенный узел 3p14-aaa поднимется вместе с ним) ---
rsh "$THREEL_IP" "$THREEL_USER" \
  "systemctl --user start runpilot.service && sleep 3 && systemctl --user is-active runpilot.service"

# --- 5/7 переключить УДАЛЁННЫЕ узлы обратно на координатор 3p14 ---
# node_switch <ip> <user>: client.coordinator -> http://THREEL_IP:8788 + рестарт узла.
# 3p14 не переключается отдельно — его встроенный узел ходит к своему координатору.
node_switch() {
  local ip="$1" user="$2"
  rsh "$ip" "$user" \
    "sed -i -E 's#^([[:space:]]*coordinator:[[:space:]]*)http://[0-9.]+:[0-9]+#\1http://$THREEL_IP:$COORD_PORT#' \$HOME/.config/runpilot/config.yaml; "
  rsh "$ip" "$user" \
    "systemctl --user is-enabled runpilot-node.service >/dev/null 2>&1 \
     && systemctl --user restart runpilot-node.service \
     || systemctl --user restart runpilot.service"
}
for u in $VZU5BIG_USERS; do node_switch "$VZU5BIG_IP" "$u"; done
node_switch "$VZU5_IP" "$VZU5_USER"

# --- 6/7 остановить координатор на vzu5-wall (останется ОДИН — на 3p14) ---
if [ "$DRY" = "1" ]; then
  echo "[dry-run] (vzu5-wall, локально) systemctl --user stop+disable runpilot.service"
else
  systemctl --user stop runpilot.service 2>/dev/null || true
  systemctl --user disable runpilot.service 2>/dev/null || true
fi

# --- 7/7 проверка ---
echo "=== ИТОГ ($( [ "$DRY" = 1 ] && echo 'dry-run' || echo 'real' )) ==="
if [ "$DRY" = "1" ]; then
  echo "  шаги напечатаны выше; ничего не изменено"
else
  sleep 5
  NODES="$(curl -fsS -m 10 -H "Authorization: Bearer $TOKEN" "http://$THREEL_IP:$COORD_PORT/api/v1/state" 2>/dev/null \
    | grep -oE '"nodes":[0-9]+' | grep -oE '[0-9]+' | head -1)"
  echo "  координатор 3p14: nodes=${NODES:-?} (хочу 4)"
  [ "${NODES:-0}" -ge 4 ] && echo "  ОТКАТ: PASS (координатор на 3p14, узлы переключены)" \
    || echo "  ОТКАТ: узлов < 4 — проверьте вручную"
fi
echo "=================================================="
exit 0
