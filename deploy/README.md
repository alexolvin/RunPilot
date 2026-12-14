# deploy/ — выкат координатора и обновление узлов

## `vllm-gate.py` — тонкий шим vLLM-гейта (фаза 3 объединения)

Источник гейта `/opt/vllm/vllm-gate.py` на GPU-серверах (юнит
`vllm-gate.service`, системный — рестарт от владельца). Шим: LAN-bind,
авторизация внешним ключом, подмена ключа внутреннему, динамическое
переименование модели на активную (`/opt/vllm/state/internal_model`, пишет
`vllm start`); whitelist и генерация `/v1/models` сняты в пользу
passthrough, журнал `access.log` сохранён. Выкат — на каждой GPU-сервере:

```
scp deploy/vllm-gate.py user@<gpu-server>:/opt/vllm/vllm-gate.py
sudo systemctl restart vllm-gate.service
```

Проверка после рестарта: `GET /v1/models` с внешним ключом отдаёт список
апстрима vLLM (активная модель), POST с произвольным именем модели
проходит с переименованием; записи в `/var/log/vllm-gate/access.log`
появляются как раньше.

## Процедура выката (W12 п.3)

Полный цикл: от изменения кода до актуальных узлов. Порядок фиксирован.

1. **Ворота** — все 0 (иначе выкат запрещён):
   - `go test -race ./...`
   - `make staticcheck`
   - `make lint`
2. **Сборка из чистого HEAD** — `CGO_ENABLED=0 go build -o /tmp/runpilot-new ./cmd/runpilot`.
   Бинарник несёт VCS-stamp (`vcs.revision` = HEAD, `vcs.modified=false`).
   Из грязного дерева (`vcs.modified=true`) координатор НЕ выкатывается —
   `deploy-coordinator.sh` отказывает.
3. **Выкат координатора** — `bash deploy/deploy-coordinator.sh /tmp/runpilot-new`
   (бэкап, атомарная замена, рестарт, проверка активности). После рестарта узлы
   сами переподключаются (≤30с, W12 п.1) и self-update до версии координатора.
4. **Обновление узлов** — для каждого ONLINE-узла (tailscale ssh):
   `upgrade-node.sh <sha> node-a` (строка — `make node-upgrade-line`).
   Узлы уже self-update при рестарте, но явная строка — гарантия и для узлов,
   которые не self-updated. **OFFLINE-узлы** — НЕ трогаем; список передаём
   оператору с одной строкой обновления на узел.
5. **Таблица узлов** — до/после рестарта со временем переподключения
   (артефакт в `docs/evidence/W*-accept/node-table.txt`, требование ≤30с).
6. **HANDOFF** — отметить закрытый цикл в `.agent/docs/HANDOFF.md`.

## `deploy-coordinator.sh` — выкат КООРДИНАТОРА

Проверка `vcs.modified`, бэкап, атомарная замена (`mv -f`, ETXTBSY-безопасно),
рестарт, проверка активности. **ОТКАЗЫВАЕТ** при `vcs.modified=true`
(бинарник из грязного дерева) — выкат только из чистого HEAD.

```
deploy-coordinator.sh <NEW_BIN>
```

| env | значение по умолчанию |
|-----|----------------------|
| `COORD_BIN` | `~/.local/bin/runpilot` |
| `COORD_SERVICE` | `runpilot` |
| `RESTART_CMD` / `IS_ACTIVE_CMD` | [test-hook] подмена systemctl (песочница) |

- Тест: `bash deploy/deploy-coordinator.sandbox-test.sh` — 7/7 (отказ при
  `vcs.modified=true`, PASS при `false`).

## `upgrade-node.sh` — обновить бинарник УЗЛА с координатора

Одна команда на машине узла: скачивает бинарник с координатора (node-a,
tailscale), сверяет SHA256, делает предпроверку doctor, бэкапит, атомарно
заменяет (`mv -f`, ETXTBSY-безопасно), перезапускает `runpilot-node` и
проверяет doctor (при FAIL — атомарный откат `mv -f`).

### Самодостаточная строка оператора (на машине узла, чистая машина)

Скрипт берётся с координатора (`scp`), запуск — с **SHA256** бинарника и
**хостом** координатора. Запускается как есть, дополнительных шагов нет:

```
scp node-a:/mdisk/myhub/RunPilot/deploy/upgrade-node.sh /tmp/upgrade-node.sh \
  && bash /tmp/upgrade-node.sh 02b4079000fe6c0334b247b1e31ecae1e69495b07631a76c0b7333684c914c12 node-a
```

- Строка печатается командой **`make node-upgrade-line`** (на координаторе):
  читает `sha256sum` установленного бинарника координатора, проверяет 64 hex
  (иначе FAIL, строка не печатается). Ручной перенос SHA запрещён.
  `02b40790…` — SHA256 бинарника текущего координатора
  (`~/.local/bin/runpilot` на node-a, = HEAD `3ba63ef`,
  `vcs.modified=false`). **Проверить на координаторе:**
  `sha256sum ~/.local/bin/runpilot`.
- `node-a` — хост координатора (по умолчанию скрипта, указан явно).
- Строка `upgrade-node.sh <sha> node-a` **без** ведущего `scp … /tmp/…` —
  **дефект**: скрипт ещё не на узле. Полная строка — с `scp`.

Бинарник ставится **ТОЛЬКО при совпадении SHA256** (иначе FAIL, узел не
трогается). Временный файл бинарника — в каталоге целевого (`mktemp -p`), не в
/tmp; сразу после сверки `chmod 0755`; предпроверка запускает именно его; при
PASS тот же файл `mv -f` на место; `trap EXIT` удаляет временные файлы.

### Аргументы и env

```
upgrade-node.sh <EXPECTED_SHA256> [COORD_HOST]
```

| env | значение по умолчанию |
|-----|----------------------|
| `COORD_BIN` | `~/.local/bin/runpilot` (бинарник на координаторе) |
| `NODE_BIN` | `$HOME/.local/bin/runpilot` (бинарник узла) |
| `NODE_SERVICE` | `runpilot-node` |
| `NODE_ENV` | `$HOME/.config/runpilot/env` (doctor берёт конфиг+секреты) |
| `LOCAL_BIN` | [test-hook] cp из локального пути вместо scp (песочница) |
| `RESTART_CMD` / `IS_ACTIVE_CMD` | [test-hook] подмена systemctl (песочница) |

### Проверки

- `shellcheck deploy/upgrade-node.sh` — 0 замечаний.
- `bash deploy/upgrade-node.sandbox-test.sh` — полный проход шагов 1–6 на
  PASS-пути (включая `umask 077`), 16/16.

Артефакты: `docs/evidence/upgrade-node-v3-2026-10-07/upgrade-node.md`
(п.1), `docs/evidence/coordinator-redeploy-execrule-2026-10-07/deploy.md`
(выкат c467ef4, SHA `8717199e…` — текущий), `docs/evidence/coordinator-redeploy-2026-10-07/deploy.md`
(выкат 2bca630, SHA `2d4e09e9…`), `docs/evidence/coordinator-deploy-2026-10-07/deploy.md` (первый выкат 5dd21db).
