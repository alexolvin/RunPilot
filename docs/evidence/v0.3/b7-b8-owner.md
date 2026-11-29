# B7 + B8 — команды владельцу

Собрано: 2026-11-29. Бинарник собран из чистого HEAD `f234b2c` (vcs.modified=false).

## B7 — 30-мин лог гейта (обе машины)

Цель: доказать, что сервисные вызовы RunPilot (/health, /metrics, /v1/models,
model=−) НЕ продлевают idle-таймер гейта.

На vzu5-big (100.126.222.23) и 3p14-aaa (100.124.155.106), 0 кодеров:

```bash
# Снять 30-мин хвост access.log гейта (путь из config.yaml vllm-gate)
sudo tail -f /var/log/vllm-gate/access.log > /tmp/b7-gate-30min.log &
TAIL_PID=$!
sleep 1800
kill $TAIL_PID

# Проверка: только model=- (пробы), нет /v1/chat/completions с model=runpilot
grep -c 'model=-' /tmp/b7-gate-30min.log
grep -c 'chat/completions.*model=runpilot' /tmp/b7-gate-30min.log  # ожидаем 0
```

Ожидаемый результат: `model=-` > 0 (пробы monitor), `model=runpilot` = 0.
Следовательно, idle-таймер гейта не продлевается сервисными вызовами.

## B8 — выкат + push

### 1. Выкат координатора на vzu5-wall (100.95.195.40)

```bash
# Скопировать бинарник (собран из HEAD f234b2c, vcs.modified=false)
scp /tmp/runpilot-b8 100.95.195.40:/tmp/runpilot-new

# На vzu5-wall:
ssh 100.95.195.40
~/myhub/RunPilot/deploy/deploy-coordinator.sh /tmp/runpilot-new
```

Ожидаемый вывод: `ИТОГ: PASS`, vcs.revision=f234b2c..., сервис active.

### 2. Push в GitHub (alexolvin/RunPilot)

```bash
cd ~/myhub/RunPilot
git push origin main
git tag v0.3.0-b6  # или поверх v0.3.0, если тег уже существует
git push origin v0.3.0-b6
```

### 3. Проверка A1–A5 + A8 после выката

```bash
TOKEN=*** -n 's/^RUNPILOT_TOKEN=//p' ~/.config/runpilot/env | head -1)
BASE=http://100.95.195.40:8788

# A1: координатор активен
curl -sfS -H "Authorization: Bearer $TOKEN" $BASE/api/v1/state | python3 -m json.tool | head -5

# A2: серверы UP
curl -sfS -H "Authorization: Bearer $TOKEN" $BASE/api/v1/monitoring | python3 -c "
import sys,json; d=json.load(sys.stdin)
for s in d['servers']: print(s['name'], s['state'])"

# A3: узлы подключены
curl -sfS -H "Authorization: Bearer $TOKEN" $BASE/api/v1/nodes | python3 -c "
import sys,json; d=json.load(sys.stdin)
for n in d: print(n['host'], n['state'])"

# A4: форум Telegram
curl -sfS -H "Authorization: Bearer $TOKEN" $BASE/api/v1/chats?scope=forum

# A5: гейт :8787 отвечает
curl -sfS http://100.95.195.40:8787/health

# A8: SLEEPING-переход (оператор sleep → monitor подтверждает)
curl -sfS -X POST -H "Authorization: Bearer $TOKEN" \
  $BASE/api/v1/servers/<name>/sleep
```
