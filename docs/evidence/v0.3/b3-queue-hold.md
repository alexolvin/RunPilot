# B3 — очередь через hold: вторая сессия удерживается, получает аренду после первой

Собрано: 2026-11-29.

Критерий: «Queue via hold: две тестовые сессии на одном сервере, вторая
удерживается в гейтвее, получает аренду после первой — сырые события».

Доказано тестом `TestB3QueueHoldHandoff` (`internal/scheduler/te_test.go`),
**PASS**. Сервер `s` с 1 слотом. Сессия A уже в `RUNNING` с активной
арендой слота 1 (`runningWithLease`). Сессия B добавлена в `QUEUED`, её
панель `idlePane`, и вставлена в очередь `enqueue(..., submit)`.

Сценарий:
1. **Удержание (B).** Пока A держит единственный слот, у B **нет аренды**, а в
   `queue_entry.ineligible_reason` — `no_up_server` (самая конкретная причина
   из приложения А: единственный слот уже LEASED, других UP-серверов нет —
   `primaryReason`, eligibility.go). B «зависает» в очереди гейтвея.
2. **Освобождение (A).** `AgentExit("A",137)` → аренда A слота 1
   освобождается (`LEASE_RELEASE reason=AGENT_EXITED`), A → `HOLD`.
3. **Выдача (B).** Следующий тик диспатчит B: `SESSION_STATE B QUEUED→
   DISPATCHING`, `LEASE_GRANT B slot1 (candidates=s, origin=DISPATCH)`,
   `DISPATCH B pane=p-B mode=submit`.

Сырые события (`b3-raw-events.txt`, полный вывод `go test -v`):
```
B3 [held]   B: state=QUEUED      queue_reason="no_up_server"
B3 [leased] B: state=DISPATCHING lease_slot=1 (слот освобождён A → выдан B)
B3 RAW_EVENTS n=8
EV 01 kind=QUEUE_SKIP    sid=B payload={"prev":"","reason":"no_up_server"}
EV 02 kind=LEASE_RELEASE sid=A payload={"reason":"AGENT_EXITED","server":"s","slot":1}
EV 03 kind=TURN_END      sid=A payload={"outcome":"LOST","requests":0,"turn_id":1}
EV 04 kind=SESSION_STATE sid=A payload={"from":"RUNNING","to":"HOLD"}
EV 05 kind=HOLD          sid=A payload={"reason":"AGENT_EXITED"}
EV 06 kind=SESSION_STATE sid=B payload={"from":"QUEUED","to":"DISPATCHING"}
EV 07 kind=LEASE_GRANT   sid=B payload={"candidates":["s"],"origin":"DISPATCH","rule":"priority","server":"s","slot":1}
EV 08 kind=DISPATCH      sid=B payload={"expect_hash":1,"mode":"submit","pane_id":"p-B"}
```

Каждое событие — запись реального планировщика в `store.event` (те же
`model.Kind*`, что пишет координатор). Это не mock-логика, а живой
`Scheduler.Tick()`/`tickGrant`/`recordSkip` на детерминированной
`clock.Virtual` — повторимо на любой машине.
