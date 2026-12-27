#!/usr/bin/env bash
# vllm-owner.sh — скрипт владельца v0.3.71 (ТЗ v0.3.71, п.3 отчёта; В5).
#
# Запускается ВЛАДЕЛЬЦЕМ на координаторе (vzu5-wall) из репозитория
# (прод-адреса машин в код не входят — правило linthosts R2; задаются env):
#   VOWNER_SSH_VZU5=admin@<адрес> VOWNER_SSH_3P14=user@<адрес> \
#     bash deploy/vllm-owner.sh [--dry-run]
# Нужны ssh/scp-ключи до обеих машин (HANDOFF) и sudo на каждой машине
# (пароль — ssh -t; на каждой машине sudo спросит пароль один раз).
#
# Что делает (на каждой машине — 4 шага):
#   3p14-aaa (ssh-цель VOWNER_SSH_3P14, исполнитель — user):
#     1/4 deploy/vllm.sh → /usr/local/bin/vllm через deploy/vllm-install.sh
#         (sha256, стейдж, smoke, бэкап, атомарная замена, пост-проверка);
#     2/4 /etc/sudoers.d/runpilot-autostop — «user ALL=(root) NOPASSWD:
#         /opt/club3090-local/vllm-autostop» и /etc/sudoers.d/runpilot-nvidia-smi —
#         «user ALL=(root) NOPASSWD: /usr/bin/nvidia-smi» (оба права исполнителя
#         ТЗ 2.2: autostop и sudo -n nvidia-smi для мощности карт; без второго
#         правила doctor executor_rights на 3p14 не проходит и апгрейд узла
#         стоит); режим 0440, visudo -c;
#     3/4 владелец vllm-autostop → исполнитель (В5: на 3p14 уже user:user —
#         no-op; на vzu5-big chown admin — В5, вывод 1);
#     4/4 проверка: sudo -n -l содержит правило; sudo -n vllm-autostop off
#         → rc=0 (побочных файлов не создаёт — В5, вывод 4).
#   vzu5-big (ssh-цель VOWNER_SSH_VZU5, исполнитель — admin):
#     1/4 та же установка;
#     2/4 /etc/sudoers.d/runpilot-nvidia-smi — если правило ТОЛЬКО для
#         botagent (все действующие строки начинаются с botagent) → rm +
#         visudo -c; правило runpilot-admin не трогается;
#     3/4 chown admin:admin /opt/club3090-local/vllm-autostop (режим 0755
#         сохраняется; sudoers без digest — правило продолжает совпадать,
#         В5, вывод 2);
#     4/4 та же проверка.
#
# Идемпотентен: повторный запуск — установка «уже актуален», sudoers не
# перезаписывается, chown не нужен, проверки проходят.
#
# --dry-run: read-only зонды (sha256, sudo -n -l, stat, systemctl) выполняются
# по-настоящему; все изменения (scp, sudo-payload, visudo, chown) печатаются
# без выполнения. Сеть до машин при --dry-run нужна та же.
#
# Устройство (единый источник — RULES.md §2): payload — одна функция
# emit_payload; удалённый запуск (ssh -t + sudo env … bash -s) и песочный
# тест (подкоманда `payload` с VOWNER_ROOTFS) исполняют один и тот же текст.
#
# Env (песочный тест deploy/vllm-owner.sandbox-test.sh):
#   VOWNER_SSH_VZU5, VOWNER_SSH_3P14    ssh-цели обеих машин — обязательны
#                                       для оркестратора (в payload не нужны)
#   VOWNER_ROLE=vzu5|3p14               роль в payload (обязательна)
#   VOWNER_ROOTFS                       префикс путей payload (песочница)
#   VOWNER_SUDOERS_DIR                  каталог sudoers.d (по умолчанию $ROOTFS/etc/sudoers.d)
#   VOWNER_AUTOSTOP_CMD                 путь vllm-autostop (для текста sudoers
#                                       и для файла: $ROOTFS + путь)
#   VOWNER_NVIDIA_CMD                   путь nvidia-smi (текст правила
#                                       runpilot-nvidia-smi на 3p14)
#   VOWNER_EXEC_USER                    пользователь-исполнитель (обязателен)
#   VOWNER_VLLM_SRC, VOWNER_VLLM_INSTALLER,
#   VOWNER_VLLM_TARGET, VOWNER_VLLM_CONFIG
#                                       пути установки в payload
#   VOWNER_VISUDO_CMD                   команда проверки sudoers
#                                       (по умолчанию — visudo -c)
#
# Безопасность:
#   1. bash -n источника и установщика до scp.
#   2. Установка — только через deploy/vllm-install.sh (его 6 шагов с бэкапом
#      и откатом; рестарт служб не нужен — скрипт вызывается по разу).
#   3. runpilot-nvidia-smi удаляется только если все действующие строки
#      начинаются с botagent (хотя бы одна действующая строка есть).
#   4. visudo -c после каждого изменения sudoers.d.
#   5. Проверка «sudo -n vllm-autostop off» без побочных файлов: ветка off
#      делает только rm -f флага (В5, вывод 4).

set -u

HERE="$(cd "$(dirname "$0")" && pwd)"
REPO="$(dirname "$HERE")"

VLLM_SRC="${REPO}/deploy/vllm.sh"
VLLM_INSTALLER="${REPO}/deploy/vllm-install.sh"

# Прод-адреса в код не входят (правило linthosts R2) — только через env;
# проверка обязательности — в оркестраторе (подкоманду payload не касаются).
SSH_VZU5="${VOWNER_SSH_VZU5:-}"
SSH_3P14="${VOWNER_SSH_3P14:-}"

# Реальный путь vllm-autostop на машине (абсолютный — для текста sudoers).
AUTOSTOP_CMD="${VOWNER_AUTOSTOP_CMD:-/opt/club3090-local/vllm-autostop}"
VLLM_TARGET_CMD="/usr/local/bin/vllm"

say()  { printf '%s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

# ---------------------------------------------------------------------------
# Payload — выполняется от root на GPU-машине (sudo env … bash -s) и в
# песочнице (подкоманда `payload`). Читает только VOWNER_* env.
# ---------------------------------------------------------------------------
emit_payload() {
  cat <<'PAYLOAD'
# payload vllm-owner — от root на GPU-машине (или в песочнице с VOWNER_ROOTFS)
set -u
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
say()  { printf '%s\n' "$*"; }

ROLE="${VOWNER_ROLE:?VOWNER_ROLE не задан (vzu5|3p14)}"
ROOTFS="${VOWNER_ROOTFS:-}"
SDIR="${VOWNER_SUDOERS_DIR:-${ROOTFS}/etc/sudoers.d}"
AUTOSTOP_CMD="${VOWNER_AUTOSTOP_CMD:-/opt/club3090-local/vllm-autostop}"
NVIDIA_CMD="${VOWNER_NVIDIA_CMD:-/usr/bin/nvidia-smi}"
AUTOSTOP="${ROOTFS}${AUTOSTOP_CMD}"
EXEC_USER="${VOWNER_EXEC_USER:?VOWNER_EXEC_USER не задан}"
VLLM_SRC_R="${VOWNER_VLLM_SRC:-/tmp/vllm.sh}"
VLLM_INSTALLER_R="${VOWNER_VLLM_INSTALLER:-/tmp/vllm-install.sh}"
VLLM_TARGET_R="${VOWNER_VLLM_TARGET:-/usr/local/bin/vllm}"
VLLM_CONFIG_R="${VOWNER_VLLM_CONFIG:-/opt/vllm/config.yaml}"
# Намеренное словоразбиение: команда с аргументами из env (в песочнице —
# visudo -cf <файл>, в проде — visudo -c).
# shellcheck disable=SC2086
VISUDO="${VOWNER_VISUDO_CMD:-visudo -c}"

case "$ROLE" in
  vzu5|3p14) ;;
  *) fail "VOWNER_ROLE=$ROLE — ожидалось vzu5 или 3p14" ;;
esac

say "== payload 1/4: установка $VLLM_TARGET_R из $VLLM_SRC_R"
[ -f "$VLLM_SRC_R" ] || fail "источник $VLLM_SRC_R не найден"
[ -f "$VLLM_INSTALLER_R" ] || fail "установщик $VLLM_INSTALLER_R не найден"
VLLM_TARGET="$VLLM_TARGET_R" VLLM_CONFIG="$VLLM_CONFIG_R" \
  bash "$VLLM_INSTALLER_R" "$VLLM_SRC_R" || fail "установка vllm провалена"

say "== payload 2/4: sudoers.d ($ROLE)"
if [ "$ROLE" = "vzu5" ]; then
  F="$SDIR/runpilot-nvidia-smi"
  if [ -f "$F" ]; then
    EFF="$(grep -Ev '^[[:space:]]*(#|$)' "$F" || true)"
    USERS="$(printf '%s\n' "$EFF" | awk '{print $1}' | sort -u)"
    if [ -n "$EFF" ] && [ "$USERS" = "botagent" ]; then
      rm -f "$F"
      $VISUDO || fail "visudo после удаления runpilot-nvidia-smi"
      say "runpilot-nvidia-smi: правило только для botagent — удалён; $VISUDO прошёл"
    else
      say "runpilot-nvidia-smi: не «только botagent» (или пусто) — сохранён"
    fi
  else
    say "runpilot-nvidia-smi: файла нет — делать нечего"
  fi
else
  F="$SDIR/runpilot-autostop"
  LINE="$EXEC_USER ALL=(root) NOPASSWD: $AUTOSTOP_CMD"
  if [ -f "$F" ]; then
    CUR="$(cat "$F")"
    if [ "$CUR" = "$LINE" ]; then
      say "runpilot-autostop: уже актуален — не тронут"
    else
      printf '%s\n' "$LINE" > "$F"
      chmod 0440 "$F" || fail "chmod 0440 $F"
      $VISUDO || fail "visudo после записи runpilot-autostop"
      say "runpilot-autostop: перезаписан точным текстом, режим 0440, $VISUDO прошёл"
    fi
  else
    printf '%s\n' "$LINE" > "$F"
    chmod 0440 "$F" || fail "chmod 0440 $F"
    $VISUDO || fail "visudo после записи runpilot-autostop"
    say "runpilot-autostop: создан, режим 0440, $VISUDO прошёл"
  fi
  # Права исполнителя ТЗ 2.2, второе правило: sudo -n nvidia-smi (мощность
  # карт). На 3p14 его нет — без него doctor executor_rights не проходит.
  F="$SDIR/runpilot-nvidia-smi"
  LINE="$EXEC_USER ALL=(root) NOPASSWD: $NVIDIA_CMD"
  if [ -f "$F" ]; then
    CUR="$(cat "$F")"
    if [ "$CUR" = "$LINE" ]; then
      say "runpilot-nvidia-smi: уже актуален — не тронут"
    else
      printf '%s\n' "$LINE" > "$F"
      chmod 0440 "$F" || fail "chmod 0440 $F"
      $VISUDO || fail "visudo после записи runpilot-nvidia-smi"
      say "runpilot-nvidia-smi: перезаписан точным текстом, режим 0440, $VISUDO прошёл"
    fi
  else
    printf '%s\n' "$LINE" > "$F"
    chmod 0440 "$F" || fail "chmod 0440 $F"
    $VISUDO || fail "visudo после записи runpilot-nvidia-smi"
    say "runpilot-nvidia-smi: создан, режим 0440, $VISUDO прошёл"
  fi
fi

say "== payload 3/4: vllm-autostop — владелец и режим"
[ -f "$AUTOSTOP" ] || fail "нет файла $AUTOSTOP"
CUR_OWNER="$(stat -c '%U:%G' "$AUTOSTOP")"
CUR_MODE="$(stat -c '%a' "$AUTOSTOP")"
if [ "$CUR_OWNER" != "$EXEC_USER:$EXEC_USER" ]; then
  chown "$EXEC_USER:$EXEC_USER" "$AUTOSTOP" || fail "chown $AUTOSTOP"
  say "vllm-autostop: chown $EXEC_USER:$EXEC_USER — было $CUR_OWNER (В5, вывод 1)"
else
  say "vllm-autostop: владелец уже верен — $CUR_OWNER"
fi
if [ "$CUR_MODE" != "755" ]; then
  chmod 0755 "$AUTOSTOP" || fail "chmod 0755 $AUTOSTOP"
  say "vllm-autostop: chmod 0755 — был режим $CUR_MODE"
fi

say "== payload 4/4: итоговое состояние"
ls -l "$AUTOSTOP"
for f in "$SDIR"/runpilot-*; do
  [ -e "$f" ] && ls -l "$f" || true
done
say "payload ИТОГ: PASS ($ROLE)"
PAYLOAD
}

payload_main() {
  emit_payload | bash
}

# Подкоманда payload (для песочного теста): без логики оркестратора.
if [ "${1:-}" = "payload" ]; then
  payload_main
  exit $?
fi

# ---------------------------------------------------------------------------
# Оркестратор (на координаторе)
# ---------------------------------------------------------------------------
DRY=0
case "${1:-}" in
  --dry-run) DRY=1 ;;
  "") ;;
  *) fail "неизвестный аргумент: $1 (ожидается --dry-run)" ;;
esac

[ -n "$SSH_VZU5" ] || fail "VOWNER_SSH_VZU5 не задан (ssh-цель vzu5-big, формат user@host)"
[ -n "$SSH_3P14" ] || fail "VOWNER_SSH_3P14 не задан (ssh-цель 3p14-aaa, формат user@host)"
command -v sha256sum >/dev/null 2>&1 || fail "sha256sum не найден"
if [ "$DRY" -eq 0 ]; then
  command -v ssh >/dev/null 2>&1 || fail "ssh не найден"
  command -v scp >/dev/null 2>&1 || fail "scp не найден"
fi
[ -f "$VLLM_SRC" ] || fail "нет $VLLM_SRC"
[ -f "$VLLM_INSTALLER" ] || fail "нет $VLLM_INSTALLER"
bash -n "$VLLM_SRC" || fail "bash -n источника $VLLM_SRC не удался"
bash -n "$VLLM_INSTALLER" || fail "bash -n установщика $VLLM_INSTALLER не удался"

SRC_SHA="$(sha256sum "$VLLM_SRC" | awk '{print $1}')"
MFAIL=0

# run <описание> <команда…> — выполнить или напечатать под --dry-run.
run() {
  local desc="$1"; shift
  if [ "$DRY" -eq 1 ]; then
    printf 'DRY-RUN: %s\n' "$desc"
  else
    printf '== %s\n' "$desc"
    "$@" || fail "$desc"
  fi
}

# probe <ssh-цель> — read-only зонды текущего состояния (до изменений).
probe() {
  local h="$1" out
  say "-- зонды (до)"
  out="$(ssh -o ConnectTimeout=8 "$h" "sha256sum '$VLLM_TARGET_CMD' 2>/dev/null" 2>&1)" || out=""
  say "   vllm sha256 (удалённый): ${out%% *}"
  say "   vllm sha256 (репозиторий): $SRC_SHA"
  out="$(ssh -o ConnectTimeout=8 "$h" "sudo -n -l 2>/dev/null" 2>&1)" || out=""
  if printf '%s\n' "$out" | grep -qF "$AUTOSTOP_CMD"; then
    say "   sudo -n -l: NOPASSWD-правило для vllm-autostop — есть"
  else
    say "   sudo -n -l: NOPASSWD-правило для vllm-autostop — НЕТ"
  fi
  out="$(ssh -o ConnectTimeout=8 "$h" "stat -c '%U:%G %a' '$AUTOSTOP_CMD' 2>/dev/null" 2>&1)" || out="(файла нет)"
  say "   vllm-autostop владелец/режим: $out"
  out="$(ssh -o ConnectTimeout=8 "$h" "systemctl is-active vllm-autostop.service 2>/dev/null; ls -d /run/vllm-autostop 2>/dev/null || echo 'нет /run/vllm-autostop'" 2>&1)" || out="(ssh отказал)"
  say "   vllm-autostop.service / каталог /run: $(printf '%s' "$out" | tr '\n' ';')"
}

# post_check <ssh-цель> <имя> <исполнитель> — пост-проверки и вердикт машины.
post_check() {
  local h="$1" name="$2" exec_user="$3"
  local fails=0 out remote_sha
  say "-- пост-проверки"
  out="$(ssh -o ConnectTimeout=8 "$h" "sha256sum '$VLLM_TARGET_CMD' 2>/dev/null" 2>&1)" || out=""
  remote_sha="${out%% *}"
  if [ -n "$remote_sha" ] && [ "$remote_sha" = "$SRC_SHA" ]; then
    say "   PASS: vllm установлен — sha256 целевого = sha256 репозиторного источника"
  else
    say "   FAIL: sha256 целевого (${remote_sha:-пусто}) != источника ($SRC_SHA)"
    fails=$((fails + 1))
  fi
  out="$(ssh -o ConnectTimeout=8 "$h" "sudo -n -l 2>/dev/null" 2>&1)" || out=""
  if printf '%s\n' "$out" | grep -qF "$AUTOSTOP_CMD"; then
    say "   PASS: sudo -n -l — NOPASSWD-правило для vllm-autostop есть"
  else
    say "   FAIL: sudo -n -l — нет NOPASSWD-правила для vllm-autostop"
    fails=$((fails + 1))
  fi
  out="$(ssh -o ConnectTimeout=8 "$h" "stat -c '%U' '$AUTOSTOP_CMD' 2>/dev/null" 2>&1)" || out=""
  if [ "$out" = "$exec_user" ]; then
    say "   PASS: vllm-autostop принадлежит исполнителю ($exec_user)"
  else
    say "   FAIL: vllm-autostop владелец '$out' (хочу $exec_user)"
    fails=$((fails + 1))
  fi
  out="$(ssh -o ConnectTimeout=8 "$h" "sudo -n '$AUTOSTOP_CMD' off >/dev/null 2>&1; echo \$?" 2>&1)" || out=""
  if [ "$out" = "0" ]; then
    say "   PASS: цепочка sudo -n vllm-autostop off — rc=0"
  else
    say "   FAIL: sudo -n vllm-autostop off — rc=$out"
    fails=$((fails + 1))
  fi
  if [ "$fails" -eq 0 ]; then
    say "ИТОГ $name: PASS"
  else
    say "ИТОГ $name: FAIL (провалено проверок: $fails)"
  fi
  [ "$fails" -eq 0 ]
}

# machine <имя> <ssh-цель> <роль payload> <исполнитель>
machine() {
  local name="$1" h="$2" role="$3" exec_user="$4"
  local ptext rcmd
  say ""
  say "=============================================================="
  say "== $name — $h (исполнитель: $exec_user)"
  say "=============================================================="
  if ! ssh -o ConnectTimeout=8 "$h" true 2>/dev/null; then
    say "FAIL: машина недоступна по ssh"
    MFAIL=$((MFAIL + 1))
    return
  fi
  probe "$h"
  run "scp deploy/vllm.sh → $h:/tmp/vllm.sh" \
    scp -q "$VLLM_SRC" "$h:/tmp/vllm.sh"
  run "scp deploy/vllm-install.sh → $h:/tmp/vllm-install.sh" \
    scp -q "$VLLM_INSTALLER" "$h:/tmp/vllm-install.sh"
  ptext="$(emit_payload)"
  rcmd="sudo env VOWNER_ROLE=$role VOWNER_EXEC_USER=$exec_user VOWNER_AUTOSTOP_CMD=$AUTOSTOP_CMD VOWNER_VLLM_SRC=/tmp/vllm.sh VOWNER_VLLM_INSTALLER=/tmp/vllm-install.sh bash -s"
  if [ "$DRY" -eq 1 ]; then
    printf 'DRY-RUN: ssh -t %s — sudo (спросит пароль) → payload:\n' "$h"
    printf '%s\n' "$ptext" | sed 's/^/    | /'
  else
    printf '== payload (%s): ssh -t %s — sudo спросит пароль\n' "$name" "$h"
    printf '%s\n' "$ptext" | ssh -t "$h" "$rcmd" || say "FAIL: payload $name — ненулевой код"
  fi
  if [ "$DRY" -eq 1 ]; then
    say "-- пост-проверки: DRY-RUN (после выполнения покажут: sha=репозиторий, правило — есть, владелец — $exec_user, off rc=0)"
  else
    post_check "$h" "$name" "$exec_user" || MFAIL=$((MFAIL + 1))
  fi
}

say "=============================================================="
if [ "$DRY" -eq 1 ]; then
  say "vllm-owner v0.3.71 — DRY-RUN (изменения печатаются, не выполняются)"
else
  say "vllm-owner v0.3.71 — выполнение"
fi
say "источник: $VLLM_SRC (sha256 $SRC_SHA)"
say "=============================================================="

machine "vzu5-big" "$SSH_VZU5" "vzu5" "admin"
machine "3p14-aaa" "$SSH_3P14" "3p14" "user"

say ""
say "=============================================================="
if [ "$DRY" -eq 1 ]; then
  say "ИТОГ dry-run: план напечатан (2 машины × 4 шага); изменений нет"
elif [ "$MFAIL" -eq 0 ]; then
  say "ИТОГ: PASS — vzu5-big и 3p14-aaa"
else
  say "ИТОГ: FAIL — машин с ошибками: $MFAIL (запуск идемпотентен — повторите)"
fi
say "=============================================================="
if [ "$MFAIL" -eq 0 ]; then
  exit 0
else
  exit 1
fi