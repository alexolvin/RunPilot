#!/bin/bash
set -euo pipefail
export PYTHONUTF8="${PYTHONUTF8:-1}"

# Пути и порт — env-переменные для песочных тестов (deploy/vllm.sandbox-test.sh);
# на машине по умолчанию — рабочие пути vLLM.
CONFIG="${VLLM_CONFIG:-/opt/vllm/config.yaml}"
STATE="${VLLM_STATE:-/opt/vllm/state}"
# VLLM_PORT — порт vLLM (апстрим gate; defaults.port в config.yaml).
VLLM_PORT="${VLLM_PORT:-8005}"
ACTIVE_COMPOSE="$STATE/active-compose.yml"
COMPOSE_PROJECT="vllm-active"
mkdir -p "$STATE"

force_cleanup() {
  echo "Очистка порта $VLLM_PORT и контейнеров..."
  local names cfg_names
  names=$(docker ps -aq --filter "publish=$VLLM_PORT" 2>/dev/null || true)
  if [[ -n "$names" ]]; then
    docker stop $names 2>/dev/null || true
    docker rm $names 2>/dev/null || true
  fi

  cfg_names=$(python3 - "$CONFIG" <<'PY' 2>/dev/null || true
import sys, yaml
with open(sys.argv[1], encoding="utf-8") as f:
    c = yaml.safe_load(f) or {}
seen = []
for p in (c.get("profiles") or {}).values():
    if isinstance(p, dict) and p.get("container"):
        seen.append(str(p["container"]))
print(" ".join(dict.fromkeys(seen)))
PY
)

  local all_known="vllm-qwen38-27b-dual-ultrafast vllm-qwen38-27b-dual-ultrafast-huihui vllm-huihui-dual-ultrafast vllm-qwen38-27b-dual-ultramax vllm-qwen38-27b-dual-ultramax-huihui vllm-qwen38-27b-dual-ultramax-fp8 vllm-backend $cfg_names"
  docker stop $all_known 2>/dev/null || true
  docker rm $all_known 2>/dev/null || true

  fuser -k "$VLLM_PORT"/tcp 2>/dev/null || true
  sleep 1
  # ss в PATH агента узла RunPilot нет (/usr/sbin) — проверка через /dev/tcp.
  if (exec 3<>"/dev/tcp/127.0.0.1/$VLLM_PORT") 2>/dev/null; then
    echo "Предупреждение: порт $VLLM_PORT всё ещё занят"
  else
    echo "Порт $VLLM_PORT свободен"
  fi
}

# require_docker — проверка доступа к docker перед start/stop/status
# (ТЗ v0.3.68 3.3). Без доступа — ненулевой код и текст ошибки docker:
# раньше `|| true` внутри команд глотал отказ, и «vllm stop» выходил с кодом 0,
# не трогая контейнер (V6).
require_docker() {
  local err
  if ! err="$(docker info 2>&1 >/dev/null)"; then
    echo "docker недоступен: ${err:-docker не выдал текст ошибки}" >&2
    exit 1
  fi
}

cmd="${1:-help}"
shift || true

case "$cmd" in
  help|-h|--help)
    cat << HELP
vllm <command> [args]

  ls                  список профилей
  ids|models          список допустимых имён моделей (gate)
  start [profile]     запустить профиль (без аргумента — текущий дефолт)
  stop                остановить vLLM и освободить порт
  autostop <min|off>  автовыключение через N минут простоя
  log [filter]        хвост лога gate (только строки с ID модели; "all" — весь лог)
  power [W|show|reset] лимит мощности GPU в Вт (300 = 300 Вт; show — текущий; reset — заводской)
  status              статус контейнера и gate
  help                эта справка
HELP
    ;;

  ls)
    echo "Профили:"
    python3 - "$CONFIG" <<'PY'
import sys, yaml
with open(sys.argv[1], encoding="utf-8") as f:
    c = yaml.safe_load(f) or {}
for name, p in (c.get("profiles") or {}).items():
    if not isinstance(p, dict):
        continue
    print(f"  {name:20} util={str(p.get('gpu_memory_utilization', '-')):5}  spec={str(p.get('speculative', '-')):8}  model={p.get('model', '-')}")
PY
    [[ -f $STATE/default ]] && echo "Дефолт: $(cat "$STATE/default")"
    ;;

  ids|models)
    python3 - "$CONFIG" <<'PY'
import sys, yaml
with open(sys.argv[1], encoding="utf-8") as f:
    c = yaml.safe_load(f) or {}
models = (c.get("gate") or {}).get("allowed_models") or []
if not models:
    print("allowed_models не заданы")
else:
    print("Допустимые модели:")
    for m in models:
        print(f"  {m}")
PY
    ;;

  start)
    require_docker
    profile="${1:-}"
    if [[ -z "$profile" ]]; then
      profile=$(cat "$STATE/default" 2>/dev/null || true)
      [[ -z "$profile" ]] && { echo "Нет дефолтного профиля"; exit 1; }
    fi

    # ТЗ v0.3.68 3.3: start сначала готовит compose — при ошибке подготовки
    # (в т.ч. падении python) скрипт выходит ДО записи state/default и
    # state/internal_model: работающая модель не останавливается, состояние
    # не меняется.
    PREP="$(python3 - "$CONFIG" "$profile" "$ACTIVE_COMPOSE" <<'PY'
import json
import os
import re
import shlex
import sys
from pathlib import Path
import yaml

config_path, profile_name, out_compose_path = sys.argv[1], sys.argv[2], sys.argv[3]

with open(config_path, encoding="utf-8") as f:
    cfg = yaml.safe_load(f) or {}

profiles = cfg.get("profiles") or {}
if profile_name not in profiles:
    print(f"echo {shlex.quote(f'Ошибка: профиль {profile_name!r} не найден в {config_path}')} >&2; exit 1")
    sys.exit(0)

p = profiles[profile_name] or {}
compose_raw = p.get("compose")
model_raw = p.get("model")
container = p.get("container")
util = p.get("gpu_memory_utilization", 0.90)
spec = str(p.get("speculative") or "")
# Served model name this profile's container exposes. The gate forwards
# client requests under this name, so it must track the active profile.
served_model = p.get("served_model_name") or (cfg.get("gate") or {}).get("internal_model_name") or ""

if not compose_raw:
    print(f"echo {shlex.quote(f'Ошибка: в профиле {profile_name!r} не задано поле compose')} >&2; exit 1")
    sys.exit(0)

compose_path = Path(compose_raw).resolve()
if not compose_path.is_file():
    print(f"echo {shlex.quote(f'Ошибка: compose-файл не найден: {compose_path}')} >&2; exit 1")
    sys.exit(0)

if not model_raw:
    print(f"echo {shlex.quote(f'Ошибка: в профиле {profile_name!r} не задано поле model')} >&2; exit 1")
    sys.exit(0)

model_path = Path(model_raw).resolve()
if not model_path.is_dir():
    print(f"echo {shlex.quote(f'Ошибка: каталог модели не найден: {model_path}')} >&2; exit 1")
    sys.exit(0)

if not container:
    print(f"echo {shlex.quote(f'Ошибка: в профиле {profile_name!r} не задано поле container')} >&2; exit 1")
    sys.exit(0)

# Определение метода квантизации из config.yaml или config.json модели
quant_override = p.get("quantization")
model_type = None
hf_cfg_file = model_path / "config.json"
if hf_cfg_file.is_file():
    try:
        hf_cfg = json.loads(hf_cfg_file.read_text(encoding="utf-8"))
        model_type = hf_cfg.get("model_type")
        if quant_override is None:
            qc = hf_cfg.get("quantization_config") or {}
            qm = qc.get("quant_method")
            if qm == "auto-round":
                quant_override = "auto_round"
            elif qm:
                quant_override = str(qm)
    except Exception:
        pass

with open(compose_path, encoding="utf-8") as f:
    comp = yaml.safe_load(f) or {}

compose_dir = compose_path.parent
ENV_DEFAULT_RE = re.compile(r"^(\$\{[^}:]+:-)([^}]+)(\})$")

def resolve_source(src: str) -> str:
    m = ENV_DEFAULT_RE.match(src)
    if m:
        prefix, default_val, suffix = m.groups()
        if default_val.startswith("."):
            abs_def = str((compose_dir / default_val).resolve())
            return f"{prefix}{abs_def}{suffix}"
        return src
    if src.startswith("."):
        return str((compose_dir / src).resolve())
    return src

def rewrite_volume(vol):
    if isinstance(vol, str):
        parts = vol.split(":")
        if len(parts) >= 2:
            parts[0] = resolve_source(parts[0])
            return ":".join(parts)
        return vol
    if isinstance(vol, dict) and "source" in vol:
        vol = dict(vol)
        vol["source"] = resolve_source(str(vol["source"]))
        return vol
    return vol

CONTAINER_MODEL_DIR = "/opt/vllm-model"

services = comp.get("services") or {}
main_svc_name = None
for sname, svc in services.items():
    if isinstance(svc, dict) and "command" in svc:
        main_svc_name = sname
        break

if not main_svc_name:
    print(f"echo {shlex.quote(f'Ошибка: в {compose_path} не найден сервис с command:')} >&2; exit 1")
    sys.exit(0)

for sname, svc in services.items():
    if not isinstance(svc, dict):
        continue
    if "volumes" in svc and isinstance(svc["volumes"], list):
        svc["volumes"] = [rewrite_volume(v) for v in svc["volumes"]]

main_svc = services[main_svc_name]
main_svc["container_name"] = f"${{ESTATE_CONTAINER:-{container}}}"

# Монтируем каталог модели из config.yaml напрямую в /opt/vllm-model
has_preprocessor = (model_path / "preprocessor_config.json").is_file()
new_vols = [f"{model_path}:{CONTAINER_MODEL_DIR}:ro"]
for v in main_svc.get("volumes") or []:
    if isinstance(v, str):
        parts = v.split(":")
        if len(parts) >= 2 and parts[1] == CONTAINER_MODEL_DIR:
            continue
        if (
            len(parts) >= 2
            and "qwen38-reasoning-effort-template" in parts[0]
            and parts[1].endswith("/chat_template.jinja")
            and model_type == "qwen3_5"
        ):
            parts[1] = f"{CONTAINER_MODEL_DIR}/chat_template.jinja"
            v = ":".join(parts)
    new_vols.append(v)

main_svc["volumes"] = new_vols

# Правим аргументы команды: --model, --quantization, --gpu-memory-utilization (убираем жёсткий --kv-cache-memory-bytes)
raw_cmd = list(main_svc.get("command") or [])
new_cmd = []
i = 0
seen_model = False
seen_quant = False
seen_util = False
seen_lang_only = False
seen_limit_mm = False

while i < len(raw_cmd):
    tok = str(raw_cmd[i])
    if tok == "--model" and i + 1 < len(raw_cmd):
        new_cmd.extend(["--model", CONTAINER_MODEL_DIR])
        seen_model = True
        i += 2
        continue
    if tok.startswith("--model="):
        new_cmd.append(f"--model={CONTAINER_MODEL_DIR}")
        seen_model = True
        i += 1
        continue
    if tok == "--quantization" and i + 1 < len(raw_cmd):
        if quant_override:
            new_cmd.extend(["--quantization", str(quant_override)])
        seen_quant = True
        i += 2
        continue
    if tok.startswith("--quantization="):
        if quant_override:
            new_cmd.append(f"--quantization={quant_override}")
        seen_quant = True
        i += 1
        continue
    if tok == "--kv-cache-memory-bytes" and i + 1 < len(raw_cmd):
        i += 2
        continue
    if tok.startswith("--kv-cache-memory-bytes="):
        i += 1
        continue
    if tok == "--gpu-memory-utilization" and i + 1 < len(raw_cmd):
        new_cmd.extend(["--gpu-memory-utilization", f"${{GPU_MEMORY_UTILIZATION:-{util}}}"])
        seen_util = True
        i += 2
        continue
    if tok.startswith("--gpu-memory-utilization="):
        new_cmd.append(f"--gpu-memory-utilization=${{GPU_MEMORY_UTILIZATION:-{util}}}")
        seen_util = True
        i += 1
        continue
    if not has_preprocessor and model_type == "qwen3_5":
        if tok in ("--limit-mm-per-prompt", "--mm-processor-kwargs") and i + 1 < len(raw_cmd):
            i += 2
            continue
        if tok.startswith("--limit-mm-per-prompt=") or tok.startswith("--mm-processor-kwargs="):
            i += 1
            continue
    if has_preprocessor and model_type == "qwen3_5":
        if tok == "--limit-mm-per-prompt" and i + 1 < len(raw_cmd):
            new_cmd.extend(["--limit-mm-per-prompt", '{"image": 20, "video": 4}'])
            seen_limit_mm = True
            i += 2
            continue
        if tok.startswith("--limit-mm-per-prompt="):
            new_cmd.append('--limit-mm-per-prompt={"image": 20, "video": 4}')
            seen_limit_mm = True
            i += 1
            continue
    if tok == "--language-model-only":
        seen_lang_only = True
    new_cmd.append(raw_cmd[i])
    i += 1

if not seen_model:
    new_cmd.extend(["--model", CONTAINER_MODEL_DIR])
if not seen_quant and quant_override:
    new_cmd.extend(["--quantization", str(quant_override)])
if not seen_util:
    new_cmd.extend(["--gpu-memory-utilization", f"${{GPU_MEMORY_UTILIZATION:-{util}}}"])
if has_preprocessor and model_type == "qwen3_5" and not seen_limit_mm:
    new_cmd.extend(["--limit-mm-per-prompt", '{"image": 20, "video": 4}'])
if not has_preprocessor and model_type == "qwen3_5" and not seen_lang_only:
    new_cmd.append("--language-model-only")

main_svc["command"] = new_cmd

tmp_out = out_compose_path + ".tmp"
with open(tmp_out, "w", encoding="utf-8") as f:
    yaml.safe_dump(comp, f, sort_keys=False, allow_unicode=True)
os.replace(tmp_out, out_compose_path)

print("COMPOSE=" + shlex.quote(str(compose_path)))
print("CONTAINER=" + shlex.quote(str(container)))
print("MODEL_PATH=" + shlex.quote(str(model_path)))
print("MODEL_DIR_HOST=" + shlex.quote(str(model_path.parent if (model_path.parent / 'qwen3.8-27b-dflash2-w4a16').is_dir() else '/opt/models')))
print("UTIL=" + shlex.quote(str(util)))
print("SPEC=" + shlex.quote(spec))
print("QUANT=" + shlex.quote(str(quant_override or "")))
print("SERVED_MODEL=" + shlex.quote(str(served_model)))
PY
)"
    eval "$PREP"

    echo "$profile" > "$STATE/default"
    if [[ -n "${SERVED_MODEL:-}" ]]; then
      printf '%s' "$SERVED_MODEL" > "$STATE/internal_model"
    fi
    force_cleanup

    echo "Запуск: $profile (model=$MODEL_PATH, util=$UTIL, spec=${SPEC:-off}, quant=${QUANT:-auto})"

    export MODEL_DIR="$MODEL_DIR_HOST"
    export PORT="$VLLM_PORT"
    export BIND_HOST=127.0.0.1
    export GPU_MEMORY_UTILIZATION="$UTIL"
    export ESTATE_CONTAINER="$CONTAINER"
    export ESTATE_GPUS=all
    export NVIDIA_VISIBLE_DEVICES=all
    export CUDA_VISIBLE_DEVICES=0,1

    if [[ "$SPEC" == "dflash" ]]; then
      export SPEC=on
      export SPEC_N=7
    else
      export SPEC=off
      export SPEC_N=0
    fi

    docker compose -f "$ACTIVE_COMPOSE" -p "$COMPOSE_PROJECT" up -d --remove-orphans

    echo "Готово. Контейнер: $CONTAINER"
    ;;

  stop)
    require_docker
    force_cleanup
    # Проверка факта (ТЗ v0.3.68 3.3): stop успешен только если контейнер
    # активного профиля остановлен и порт апстрима свободен.
    stop_profile=$(cat "$STATE/default" 2>/dev/null || true)
    if [[ -n "$stop_profile" ]]; then
      stop_container=$(python3 - "$CONFIG" "$stop_profile" <<'PY' 2>/dev/null || true
import sys, yaml
with open(sys.argv[1], encoding="utf-8") as f:
    c = yaml.safe_load(f) or {}
p = (c.get("profiles") or {}).get(sys.argv[2]) or {}
srv = (c.get("server") or {}).get("name") or ""
print(p.get("container") or sys.argv[2] or srv)
PY
)
      if [[ -n "$stop_container" ]] \
        && [[ "$(docker inspect -f '{{.State.Running}}' "$stop_container" 2>/dev/null || true)" == "true" ]]; then
        echo "stop: контейнер $stop_container ещё работает" >&2
        exit 1
      fi
    fi
    if (exec 3<>"/dev/tcp/127.0.0.1/$VLLM_PORT") 2>/dev/null; then
      echo "stop: порт $VLLM_PORT ещё занят" >&2
      exit 1
    fi
    echo "vLLM остановлен, порт освобождён"
    ;;

  autostop)
    arg="${1:-60}"
    if [[ "$arg" == "off" || "$arg" == "0" ]]; then
      sudo rm -f /run/vllm-autostop/enabled
      echo "автовыключение выключено"
    else
      # ТЗ v0.3.71 2.6: возвращать код и текст ошибки — раньше
      # `2>/dev/null || echo` глотал отказ vllm-autostop (код всегда 0,
      # а «autostop: N мин» печатался даже при отказе).
      autostop_rc=0
      autostop_err="$(/opt/club3090-local/vllm-autostop "$arg" 2>&1 >/dev/null)" || autostop_rc=$?
      if [[ $autostop_rc -ne 0 ]]; then
        echo "autostop: ${autostop_err:-vllm-autostop не выдал текст ошибки (код $autostop_rc)}" >&2
        exit "$autostop_rc"
      fi
    fi
    ;;

  log)
    filter="${1:-}"
    LOG=/var/log/vllm-gate/access.log
    # По умолчанию — только строки с реальным ID модели (model=<x>);
    # шум model=- (/metrics, /health, /v1/models) не показываем.
    model_re='model=[^ -]'
    if [[ "$filter" == "all" ]]; then
      tail -f "$LOG"
    elif [[ -n "$filter" ]]; then
      tail -f "$LOG" | grep --line-buffered -E "$model_re" | grep --line-buffered -- "$filter"
    else
      tail -f "$LOG" | grep --line-buffered -E "$model_re"
    fi
    ;;

  power)
    arg="${1:-}"
    if [[ -z "$arg" || "$arg" == "show" ]]; then
      nvidia-smi --query-gpu=index,name,power.limit,power.draw --format=csv
    elif [[ "$arg" == "reset" ]]; then
      if [[ "$(id -u)" -eq 0 ]]; then
        nvidia-smi -rgpl
      else
        sudo nvidia-smi -rgpl
      fi
      echo "Лимит мощности сброшен к заводскому"
      nvidia-smi --query-gpu=index,name,power.limit --format=csv
    elif [[ "$arg" =~ ^[0-9]+$ ]]; then
      if [[ "$(id -u)" -eq 0 ]]; then
        nvidia-smi -pl "$arg"
      else
        sudo nvidia-smi -pl "$arg"
      fi
      echo "Лимит мощности: ${arg} Вт"
      nvidia-smi --query-gpu=index,name,power.limit --format=csv
    else
      echo "Использование: vllm power <ватты> | vllm power show | vllm power reset"
      exit 1
    fi
    ;;

  status)
    require_docker
    running=$(docker ps --filter name=vllm --format '{{.Names}}' 2>/dev/null || true)
    if [[ -n "$running" ]]; then
      echo "container: running"
      docker ps --filter name=vllm --format 'name: {{.Names}}  ports: {{.Ports}}'
    else
      echo "container: stopped"
    fi
    systemctl is-active --quiet vllm-gate && echo "gate: active" || echo "gate: inactive"
    [[ -f $STATE/default ]] && echo "profile: $(cat "$STATE/default")"
    # ss в PATH агента узла RunPilot нет (/usr/sbin) — проверка через /dev/tcp.
    if (exec 3<>"/dev/tcp/127.0.0.1/$VLLM_PORT") 2>/dev/null; then
      echo "port $VLLM_PORT: busy"
    else
      echo "port $VLLM_PORT: free"
    fi
    ;;

  *)
    echo "Неизвестная команда: $cmd"
    exit 1
    ;;
esac
