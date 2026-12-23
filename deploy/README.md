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

## `vllm.sh` — источник скрипта vllm (предложение B плана объединения)

Источник `/usr/local/bin/vllm` на GPU-серверах (решение владельца 2026-12-14
«начни с предложения B»). Копия репозитория побайтово совпадает с прод-скриптом
3p14-aaa на момент добавления (sha256 `7daba5d2d66eac44cc18f3d8da46fd189de71f9745ee68bfa23da41cf7f59c44`).
До добавления источника прод-скрипты серверов различались: 3p14-aaa — с
переписыванием источников volumes compose (md5 `05efca74…`), vzu5-big — без
него, с запретом относительных путей в профилях (md5 `0f8b958f…`). В качестве
источника репозитория взят вариант-суперет: переписывание для абсолютных
путей — идентичность, установка сходится оба сервера к одному источнику.

С v0.3.60 копия репозитория расходится с прод-скриптами намеренно: проверка
порта 8005 в `status` и `force_cleanup` — через bash `/dev/tcp` вместо `ss`
(в PATH агента узла RunPilot `/usr/sbin` нет — прод-скрипт всегда печатал
«port 8005: free» и «Порт 8005 свободен» при занятом порту). Побайтовая
идентичность с 3p14-aaa сохранена до v0.3.59; выкат — `vllm-install.sh`
на каждом GPU-сервере.

Установка — НА каждой GPU-сервере (каталог целевого root-owned — под sudo):

```
scp deploy/vllm.sh deploy/vllm-install.sh user@<gpu-server>:/tmp/
sudo bash /tmp/vllm-install.sh /tmp/vllm.sh
```

`vllm-install.sh`: `bash -n` источника и стейджа; предпроверка стейджей-копии
(`status`, `ls` — только чтение; при отсутствии `/opt/vllm/config.yaml` —
пропуск с явной печатью); бэкап текущего целевого; атомарная замена `mv -f`;
пост-проверка sha256 и smoke (провал — откат из бэкапа). Если целевой равен
источнику — «уже актуален», целевой не трогается. Рестарт служб не нужен:
скрипт вызывается по одному разу (исполнителем узла и владельцем).

### Проверки

- `shellcheck deploy/vllm-install.sh` — 0 замечаний (у `deploy/vllm.sh` —
  4 info SC2086: намеренно не правятся — word splitting в `docker stop/rm
  $names`/`$all_known` осознан: имена контейнеров без пробелов).
- `bash deploy/vllm-install.sandbox-test.sh` — 18/18 (свежая установка с
  пропуска smoke, «уже актуален», предпроверка FAIL без изменения целевого,
  бэкап со старым sha, не-writable каталог с sudo-подсказкой, отсутствие
  источника).
- `bash deploy/vllm.sandbox-test.sh` — A–F (ТЗ v0.3.68 3.3): docker-проверка
  перед start/stop/status (нет доступа — код≠0 + текст ошибки docker);
  start с ошибкой подготовки состояние не меняет; stop успешен только когда
  контейнер активного профиля остановлен и порт свободен; успешный start
  пишет `state/default` и `state/internal_model`. Фейковые docker/fuser,
  изолированный каталог — без sudo и настоящего vLLM.
- Песочный прогон на прод-серверах 2026-12-14 (без sudo, целевой в /tmp):
  3p14-aaa и vzu5-big — PASS с реальным smoke (`status`, `ls`), прод-скрипты
  не тронуты (md5 `05efca74…` / `0f8b958f…` до и после).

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
   `upgrade-node.sh <sha> node-a <rev>` (строка — `make node-upgrade-line`;
   она включает ожидаемую ревизию — 5.1).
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

**Сверка ревизии (5.1).** `vcs.revision` нового бинарника сверяется с
ожидаемой ревизией — `EXPECTED_REV` (env) или `git rev-parse HEAD`
репозитория, где лежит скрипт; расхождение — отказ ДО касания цели.
Ожидаемая ревизия неизвестна (нет env и нет git) — пометка и пропуск.

```
deploy-coordinator.sh <NEW_BIN>
```

| env | значение по умолчанию |
|-----|----------------------|
| `COORD_BIN` | `$HOME/.local/bin/runpilot` |
| `COORD_SERVICE` | `runpilot` |
| `RESTART_CMD` / `IS_ACTIVE_CMD` | [test-hook] подмена systemctl (песочница) |
| `EXPECTED_REV` | `git rev-parse HEAD` репозитория скрипта (5.1); вне репозитория — пусто (пропуск с пометкой) |

- Тест: `bash deploy/deploy-coordinator.sandbox-test.sh` — 17/17 (отказ при
  `vcs.modified=true`; PASS при `false` с атомарной заменой; `dist_dir` =
  бинарник координатора; дефолтный `COORD_BIN` резолвится в `$HOME` —
  регресс литеральной тильды; E — отказ при расхождении `EXPECTED_REV`
  с `vcs.revision`, цель не тронута).
- `shellcheck deploy/deploy-coordinator.sh deploy/deploy-coordinator.sandbox-test.sh` —
  0 замечаний.

## `upgrade-node.sh` — обновить бинарник УЗЛА с координатора

Одна команда на машине узла: скачивает бинарник с координатора (node-a,
tailscale), сверяет SHA256, делает предпроверку doctor, бэкапит, атомарно
заменяет (`mv -f`, ETXTBSY-безопасно), перезапускает `runpilot-node` и
проверяет doctor (при FAIL — атомарный откат `mv -f`).

**Сверка ревизии (5.1).** При заданной `EXPECTED_REV` (третий аргумент или
env; при `LOCAL_BIN` и двух аргументах второй аргумент — ревизия) скрипт
сверяет `vcs.revision` бинарника до замены: `go version -m`, а если на узле
нет go — сам бинарник (`runpilot version`, вторая строка — vcs.revision).
Расхождение — FAIL до замены (целевой не тронут); ревизия не задана —
пометка и пропуск.

### Самодостаточная строка оператора (на машине узла, чистая машина)

Скрипт берётся с координатора (`scp`), запуск — с **SHA256** бинарника и
**хостом** координатора. Запускается как есть, дополнительных шагов нет:

```
scp node-a:/mdisk/myhub/RunPilot/deploy/upgrade-node.sh /tmp/upgrade-node.sh \
  && bash /tmp/upgrade-node.sh 02b4079000fe6c0334b247b1e31ecae1e69495b07631a76c0b7333684c914c12 node-a
```

- Строка печатается командой **`make node-upgrade-line`** (на координаторе):
  читает `sha256sum` установленного бинарника координатора, проверяет 64 hex
  (иначе FAIL, строка не печатается), добавляет ожидаемую ревизию (вторая
  строка `runpilot version` установленного бинарника — 5.1; если ревизию
  не прочесть — строка без неё). Ручной перенос SHA запрещён.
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
upgrade-node.sh <EXPECTED_SHA256> [COORD_HOST] [EXPECTED_REV]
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
  PASS-пути (включая `umask 077`), 24/24 (F — совпала ревизия; G —
  расхождение, FAIL до замены; H — без go на узле ревизию читает бинарник).

Артефакты: `docs/evidence/upgrade-node-v3-2026-10-07/upgrade-node.md`
(п.1), `docs/evidence/coordinator-redeploy-execrule-2026-10-07/deploy.md`
(выкат c467ef4, SHA `8717199e…` — текущий), `docs/evidence/coordinator-redeploy-2026-10-07/deploy.md`
(выкат 2bca630, SHA `2d4e09e9…`), `docs/evidence/coordinator-deploy-2026-10-07/deploy.md` (первый выкат 5dd21db).
