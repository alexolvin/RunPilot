# v0.3.1 Item 8: Post-owner supplement

## Что уже сделано (агент)

- Координатор обновлён до `7ffa45fc` (vcs.modified=false), `profiles.qwen.model_alias=runpilot`
  (PATCH /api/v1/settings, 2026-11-29T11:12Z).
- Dry-run `gate-add-runpilot.sh` на обеих машинах: diff корректен, YAML валиден.
  Вывод: `docs/evidence/v0.3.1/gate-add-runpilot-dryrun.txt`

## Команды владельцу (root)

### 1. Добавить `runpilot` в гейт 3p14-aaa

```bash
ssh user@3p14-aaa 'sudo bash -s' < scripts/owner/gate-add-runpilot.sh
```

### 2. Добавить `runpilot` в гейт vzu5-big

```bash
ssh admin@vzu5-big 'sudo bash -s' < scripts/owner/gate-add-runpilot.sh
```

Обе команды: бэкап конфига → вставка `- runpilot` → дрен (running+waiting=0, до 30 мин) →
рестарт vllm-gate → проверка /v1/models → тест-запрос model=runpilot.

### 3. A4 на 3p14-aaa (тест-сессия через гейт с model=runpilot)

```bash
# Создать тестовую сессию на 3p14 через координатор и проверить a4_out.txt
TOKEN="bbbee994d29ea755df6098efdfedea55e737c8923e9f51c176eed1ef64171507"
NODE="3p14-aaa:user"
SRV="3p14-aaa"
# Создать сессию (fake project → a4_out.txt)
curl -fsS -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d "{\"node\":\"$NODE\",\"server\":\"$SRV\",\"task\":\"echo A4-OK > /mdisk/myhub/test/a4_out.txt\",\"project\":\"/mdisk/myhub/test\"}" \
  http://100.95.195.40:8788/api/v1/sessions
# Дождаться завершения и проверить:
ssh user@3p14-aaa 'cat /mdisk/myhub/test/a4_out.txt'
# Ожидаемый вывод: A4-OK
```

### 4. A4 на vzu5-big

```bash
ssh admin@vzu5-big 'mkdir -p /mdisk/myhub/test && cat /mdisk/myhub/test/a4_out.txt 2>/dev/null || echo "not yet"'
# После запуска сессии: A4-OK
```

### 5. Gate logs — проверка model=runpilot

```bash
ssh user@3p14-aaa 'grep "model=runpilot" /var/log/vllm-gate/access.log | tail -5'
ssh admin@vzu5-big 'grep "model=runpilot" /var/log/vllm-gate/access.log | tail -5'
```

Ожидаемое: строки с `model=runpilot` после запуска A4-сессий.

## Текущий статус (без root)

| Шаг | Статус |
|-----|--------|
| Координатор: model_alias=runpilot | ✅ (API PATCH, проверено) |
| Gate 3p14: runpilot in allowed_models | ⏳ нужен `sudo` |
| Gate vzu5-big: runpilot in allowed_models | ⏳ нужен `sudo` |
| A4 3p14 | ⏳ зависит от гейта |
| A4 vzu5 | ⏳ зависит от гейта |
| Gate logs model=runpilot | ⏳ зависит от A4 |
