#!/usr/bin/env bash
# vllm.sandbox-test.sh — песочный тест deploy/vllm.sh (ТЗ v0.3.68 3.3, пункт
# Т10). Изолированный каталог + фейковый docker: без sudo, без настоящего
# vLLM и без сети.
#
# Проверяет:
#   A. нет доступа к docker: stop, start, status — ненулевой код и текст
#      ошибки docker, файлы состояния не изменены (Т10); ls — работает
#      (docker-проверка ему не нужна);
#   B. start с ошибкой подготовки (неизвестный профиль): ненулевой код,
#      состояние не меняется (работающая модель не останавливается);
#   C. stop с работающим контейнером активного профиля: ненулевой код;
#   D. stop с занятым портом апстрима: ненулевой код;
#   E. stop успешен: контейнер не работает и порт свободен — код 0;
#   F. start успешен: state/default и state/internal_model записаны, код 0.
#
# Запуск:  bash deploy/vllm.sandbox-test.sh
# Требования: python3 + PyYAML, bash, (fuser опционально).
set -u
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT="${HERE}/vllm.sh"
PORT="${VLLM_TEST_PORT:-18005}"

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
[ -f "$SCRIPT" ] || fail "нет $SCRIPT"
bash -n "$SCRIPT" || fail "bash -n $SCRIPT не удался"
command -v python3 >/dev/null 2>&1 || fail "python3 не найден"
python3 -c 'import yaml' 2>/dev/null || fail "PyYAML не найден"

SB="$(mktemp -d /tmp/rp-vllm-sh-sb.XXXXXX)"
# shellcheck disable=SC2317
trap 'rm -rf "$SB"' EXIT

mkdir -p "$SB/state" "$SB/models/p1" "$SB/bin"
cat > "$SB/config.yaml" <<EOF
server:
  name: test
defaults:
  port: $PORT
profiles:
  p1:
    compose: $SB/p1.yml
    container: vllm-p1
    model: $SB/models/p1
    served_model_name: sm1
    gpu_memory_utilization: 0.90
EOF
cat > "$SB/p1.yml" <<EOF
services:
  vllm:
    image: fake:latest
    command: ["vllm", "serve"]
EOF

# Фейковый docker: FAKE_DOCKER_MODE — nodocker (daemon недоступен) | ok
# (контейнеров нет) | running (inspect активного контейнера — true).
cat > "$SB/bin/docker" <<'EOF'
#!/usr/bin/env bash
mode="${FAKE_DOCKER_MODE:-nodocker}"
cmd="${1:-}"
case "$cmd" in
  info)
    if [ "$mode" = "nodocker" ]; then
      echo "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?" >&2
      exit 1
    fi
    exit 0 ;;
  inspect)
    if [ "$mode" = "running" ]; then echo "true"; exit 0; fi
    echo "Error: No such object: $2" >&2
    exit 1 ;;
  *)
    exit 0 ;;
esac
EOF
chmod +x "$SB/bin/docker"

# Фейковый fuser: держателя порта не трогает — тогда проверка факта в ветке
# stop честная (реальный fuser убил бы слушателя до проверки, Т3).
printf '#!/usr/bin/env bash\nexit 1\n' > "$SB/bin/fuser"
chmod +x "$SB/bin/fuser"

# run_vllm <режим> <аргументы vllm.sh> — объединённый вывод; rc — код скрипта.
run_vllm() {
  local mode="$1"
  shift
  FAKE_DOCKER_MODE="$mode" VLLM_CONFIG="$SB/config.yaml" VLLM_STATE="$SB/state" \
    VLLM_PORT="$PORT" PATH="$SB/bin:$PATH" bash "$SCRIPT" "$@" 2>&1
}

echo "==> подготовка: состояние «p1/sm1» до всех команд"
echo "p1" > "$SB/state/default"
echo "sm1" > "$SB/state/internal_model"
# Тестовый идиом `A && B || fail`: ok/bad-ветки несгораемы, SC2015 на результат
# не влияет (как в vllm-install.sandbox-test.sh).
# shellcheck disable=SC2015
state_unchanged() { # <метка>
  local d i
  d="$(cat "$SB/state/default" 2>/dev/null || echo '')"
  i="$(cat "$SB/state/internal_model" 2>/dev/null || echo '')"
  [ "$d" = "p1" ] && [ "$i" = "sm1" ] || fail "$1: состояние изменилось (default='$d', internal_model='$i')"
}

echo "==> A. нет доступа к docker (Т10)"
out="$(run_vllm nodocker stop)";   rc=$?
[ "$rc" -ne 0 ] || fail "A/stop: код 0 при недоступном docker"
printf '%s' "$out" | grep -q "docker недоступен" || fail "A/stop: нет текста «docker недоступен»"
printf '%s' "$out" | grep -q "Cannot connect to the Docker daemon" || fail "A/stop: нет текста ошибки docker"
state_unchanged "A/stop"
out="$(run_vllm nodocker start p1)"; rc=$?
[ "$rc" -ne 0 ] || fail "A/start: код 0 при недоступном docker"
printf '%s' "$out" | grep -q "docker недоступен" || fail "A/start: нет текста «docker недоступен»"
state_unchanged "A/start"
out="$(run_vllm nodocker status)"; rc=$?
[ "$rc" -ne 0 ] || fail "A/status: код 0 при недоступном docker"
printf '%s' "$out" | grep -q "docker недоступен" || fail "A/status: нет текста «docker недоступен»"
state_unchanged "A/status"
out="$(run_vllm nodocker ls)"; rc=$?
[ "$rc" -eq 0 ] || fail "A/ls: ненулевой код без docker (ls его не требует): $out"
printf '%s' "$out" | grep -q "p1" || fail "A/ls: профиль p1 не перечислен"
echo "    OK: stop/start/status — код≠0 + текст docker; состояние не тронуто; ls — 0"

echo "==> B. start: ошибка подготовки (неизвестный профиль)"
out="$(run_vllm ok start missing)"; rc=$?
[ "$rc" -ne 0 ] || fail "B: код 0 при неизвестном профиле"
printf '%s' "$out" | grep -q "не найден" || fail "B: нет текста «не найден»"
state_unchanged "B"
echo "    OK: код≠0, состояние не тронуто (модель не останавливалась)"

echo "==> C. stop: контейнер активного профиля ещё работает"
out="$(run_vllm running stop)"; rc=$?
[ "$rc" -ne 0 ] || fail "C: код 0 при работающем контейнере"
printf '%s' "$out" | grep -q "vllm-p1 ещё работает" || fail "C: нет текста «vllm-p1 ещё работает»"
state_unchanged "C"
echo "    OK: код≠0, причина — работающий контейнер"

echo "==> D. stop: порт апстрима занят"
python3 -c "
import socket, time
s = socket.socket()
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(('127.0.0.1', $PORT)); s.listen(1); time.sleep(20)
" &
LISTENER=$!
sleep 1
out="$(run_vllm ok stop)"; rc=$?
kill "$LISTENER" 2>/dev/null || true
wait "$LISTENER" 2>/dev/null || true
[ "$rc" -ne 0 ] || fail "D: код 0 при занятом порте"
printf '%s' "$out" | grep -q "порт $PORT ещё занят" || fail "D: нет текста «порт ещё занят»"
state_unchanged "D"
echo "    OK: код≠0, причина — занятый порт"

echo "==> E. stop успешен (контейнер не работает, порт свободен)"
out="$(run_vllm ok stop)"; rc=$?
[ "$rc" -eq 0 ] || fail "E: ненулевой код: $out"
printf '%s' "$out" | grep -q "vLLM остановлен, порт освобождён" || fail "E: нет текста успеха"
state_unchanged "E"
out="$(run_vllm ok status)"; rc=$?
[ "$rc" -eq 0 ] || fail "E/status: ненулевой код: $out"
printf '%s' "$out" | grep -q "container: stopped" || fail "E/status: нет «container: stopped»"
printf '%s' "$out" | grep -q "port $PORT: free" || fail "E/status: нет «port free»"
echo "    OK: stop — код 0; status — код 0 и честный текст"

echo "==> F. start успешен: запись состояния"
out="$(run_vllm ok start p1)"; rc=$?
[ "$rc" -eq 0 ] || fail "F: ненулевой код: $out"
printf '%s' "$out" | grep -q "Контейнер: vllm-p1" || fail "F: нет текста «Контейнер: vllm-p1»"
d="$(cat "$SB/state/default")"
i="$(cat "$SB/state/internal_model")"
[ "$d" = "p1" ] || fail "F: state/default = '$d', ожидалось p1"
[ "$i" = "sm1" ] || fail "F: state/internal_model = '$i', ожидалось sm1"
echo "    OK: код 0, state/default=p1, state/internal_model=sm1"

echo
printf '%s\n' "=================================================="
printf '%s\n' "ИТОГ: PASS"
printf '%s\n' "=================================================="