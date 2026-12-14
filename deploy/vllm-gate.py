#!/usr/bin/env python3
# vllm-gate — тонкий шим vLLM-гейта (фаза 3 объединения RunPilot и скрипта
# vllm, решение владельца 2026-12-14 «Шим»).
#
# Ядро шима (остаётся): LAN-bind :8004 (vLLM слушает только 127.0.0.1),
# авторизация внешним ключом, подмена внешнего ключа внутренним для
# апстрима, переименование модели external→internal.
# Снято в пользу passthrough (дубли RunPilot-шлюза :8787): whitelist
# allowed_models и генерация /v1/models из него — гейт пропускает запрос и
# список моделей как есть. Журнал access.log сохранён (без него не работает
# `vllm log` на узле).
#
# Переименование динамическое (фаза 4): активная модель берётся из
# /opt/vllm/state/internal_model — файл пишет `vllm start <profile>` при
# каждом запуске (SERVED_MODEL профиля); кэш по mtime, перечитывание дёшево.
# Файла нет (скрипт ещё не запускался) — имя из config.yaml gate section.
#
# Деплой (на каждой GPU-сервере, от владельца — юнит системный):
#   scp deploy/vllm-gate.py user@<server>:/opt/vllm/vllm-gate.py
#   sudo systemctl restart vllm-gate.service
# Конфиг (/opt/vllm/config.yaml, gate:) читается один раз при старте:
# listen, upstream, ключи, internal_model_name (fallback), log_dir.

import http.client
import json
import os
import sys
from datetime import datetime
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import yaml

CONFIG_PATH = "/opt/vllm/config.yaml"
# Активное внутреннее имя модели: пишет `vllm start` (SERVED_MODEL профиля).
INTERNAL_MODEL_STATE = os.path.join(
    os.path.dirname(CONFIG_PATH), "state", "internal_model")

with open(CONFIG_PATH) as f:
    cfg = yaml.safe_load(f)

GATE = cfg["gate"]
LISTEN_HOST, LISTEN_PORT = GATE["listen"].split(":")
LISTEN_PORT = int(LISTEN_PORT)
UP_HOST, UP_PORT = GATE["upstream"].split(":")
UP_PORT = int(UP_PORT)
INTERNAL_MODEL = GATE["internal_model_name"]
INTERNAL_KEY = GATE["internal_api_key"]
EXTERNAL_KEY = GATE["external_api_key"]
LOG_DIR = GATE["log_dir"]
LOG_FILE = os.path.join(LOG_DIR, "access.log")

os.makedirs(LOG_DIR, exist_ok=True)

# Кэш активного имени: mtime файла internal_model (перечитываем только при
# смене — `vllm start` перезаписывает файл на каждом запуске).
_internal_cache = {"mtime": None, "name": INTERNAL_MODEL}


def current_internal_model():
    """Активное внутреннее имя модели для переименования запроса.

    Источник — state/internal_model (пишет `vllm start`); отсутствующий или
    пустой файл — fallback на internal_model_name из config.yaml (скрипт
    на машине сервера ещё не запускался)."""
    try:
        st = os.stat(INTERNAL_MODEL_STATE)
        if _internal_cache["mtime"] != st.st_mtime:
            with open(INTERNAL_MODEL_STATE) as f:
                name = f.read().strip()
            if name:
                _internal_cache["mtime"] = st.st_mtime
                _internal_cache["name"] = name
    except OSError:
        # Файла нет или он нечитаем — работаем на имени из config.yaml.
        pass
    return _internal_cache["name"]


def log_access(ip, model, method, path, status):
    line = f"{datetime.now().isoformat(timespec='seconds')} {ip} model={model or '-'} {method} {path} {status}\n"
    with open(LOG_FILE, "a") as f:
        f.write(line)


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    timeout = 600

    def log_message(self, fmt, *args):
        pass

    def _reject(self, code, msg):
        body = json.dumps({"error": msg}).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
        log_access(self.client_address[0], None, self.command, self.path, code)

    def _read_request_body(self):
        te = self.headers.get("Transfer-Encoding", "").lower()
        if "chunked" in te:
            chunks = []
            while True:
                line = self.rfile.readline().strip()
                if not line:
                    break
                size = int(line.split(b";")[0], 16)
                if size == 0:
                    while True:
                        trailer = self.rfile.readline()
                        if not trailer or trailer in (b"\r\n", b"\n"):
                            break
                    break
                chunks.append(self.rfile.read(size))
                self.rfile.readline()
            return b"".join(chunks)
        length = int(self.headers.get("Content-Length", 0))
        return self.rfile.read(length) if length else b""

    def _proxy(self, body):
        headers = {k: v for k, v in self.headers.items()
                   if k.lower() not in ("host", "connection", "authorization", "content-length", "transfer-encoding")}
        headers["Host"] = f"{UP_HOST}:{UP_PORT}"
        headers["Authorization"] = f"Bearer {INTERNAL_KEY}"
        if body is not None:
            headers["Content-Length"] = str(len(body))
        try:
            conn = http.client.HTTPConnection(UP_HOST, UP_PORT, timeout=600)
            conn.request(self.command, self.path, body=body, headers=headers)
            resp = conn.getresponse()
            ctype = resp.getheader("Content-Type", "")
            te = resp.getheader("Transfer-Encoding", "")
            is_stream = "text/event-stream" in ctype.lower() or "chunked" in te.lower()
            if is_stream:
                self.send_response(resp.status)
                for k, v in resp.getheaders():
                    if k.lower() not in ("transfer-encoding", "connection", "content-length"):
                        self.send_header(k, v)
                self.send_header("Transfer-Encoding", "chunked")
                self.end_headers()
                while True:
                    chunk = resp.read(4096)
                    if not chunk:
                        break
                    self.wfile.write(f"{len(chunk):x}\r\n".encode("ascii") + chunk + b"\r\n")
                    self.wfile.flush()
                self.wfile.write(b"0\r\n\r\n")
                self.wfile.flush()
                return resp.status
            data = resp.read()
            self.send_response(resp.status)
            for k, v in resp.getheaders():
                if k.lower() not in ("transfer-encoding", "connection", "content-length"):
                    self.send_header(k, v)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return resp.status
        except Exception as e:
            self._reject(502, f"upstream error: {e}")
            return 502

    def do_POST(self):
        auth = self.headers.get("Authorization", "")
        if not auth.endswith(EXTERNAL_KEY):
            self._reject(401, "invalid api key")
            return
        raw = self._read_request_body()
        try:
            payload = json.loads(raw) if raw else {}
        except Exception:
            self._reject(400, "invalid json")
            return
        # Whitelist снят (фаза 3): имя модели любое, переименование — на
        # активную модель (state/internal_model); имя в журнале — как
        # received от клиента.
        model = str(payload.get("model", "")).strip()
        if not model:
            self._reject(400, "model name required")
            return
        payload["model"] = current_internal_model()
        new_body = json.dumps(payload).encode("utf-8")
        status = self._proxy(new_body)
        log_access(self.client_address[0], model, "POST", self.path, status)

    def do_GET(self):
        auth = self.headers.get("Authorization", "")
        if self.path.startswith("/v1/") and not auth.endswith(EXTERNAL_KEY):
            self._reject(401, "invalid api key")
            return
        # /v1/models — passthrough (фаза 3): список отдаёт апстрим vLLM
        # (активная модель), генерация из whitelist снята.
        status = self._proxy(None)
        log_access(self.client_address[0], None, "GET", self.path, status)


if __name__ == "__main__":
    server = ThreadingHTTPServer((LISTEN_HOST, LISTEN_PORT), Handler)
    print(f"vllm-gate listening on {LISTEN_HOST}:{LISTEN_PORT}", flush=True)
    server.serve_forever()