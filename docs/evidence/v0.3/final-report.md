# v0.3.0 — сводный отчёт B1–B8

Собрано: 2026-11-29. HEAD: `f234b2c`.

## Таблица

| № | Критерий | Статус | Доказательство |
|---|----------|--------|----------------|
| B1 | Telegram-форум | **PASS** | `docs/proxy-integration.md` + `/api/v1/chats?scope=forum` → id 5 |
| B2 | Пробы только model=− | **PASS** | `proxy-integration.md` §1: /health, /metrics, /v1/models — все model=− |
| B3 | Узел читает proxy_load | **PASS** | `TestRunProxyLoadLoop` PASS; KindProxyLoad{in_flight, tenants} |
| B4 | Убрать ввод/терминал из веба | **PASS** | `b4-table.md`: RSS −5 MB (−14%), CPU −0.2 п.п.; терм. стек удалён |
| B5 | SLEEPING отдельно от DOWN | **PASS** | `internal/model/server_sleeping_test.go` PASS; sticky, live /health → UP |
| B6 | Стенд: SLEEPING, пробуждение, внешний абонент, карточка | **PASS** | `TestB6Sleeping/WakeThenUp/ExternalOccupiesSlot/BypassSleeping` PASS; скриншоты `b6-server-*.png`; `b6-raw-events.txt` |
| B7 | 30-мин лог гейта: сервисные вызовы не продлевают idle | **ВЛАДЕЛЕЦ** | `b7-b8-owner.md` §B7: `grep model=runpilot` → 0 за 30 мин |
| B8 | Выкат + push + A1–A5+A8 | **ВЛАДЕЛЕЦ** | `b7-b8-owner.md` §B8: deploy-coordinator.sh + push + curl проверки |

## Сырые выводы (пути)

- `docs/evidence/v0.3/b4-table.md` — до/после нагрузка
- `docs/evidence/v0.3/b6-raw-events.txt` — go test -race -v -run TestB6
- `docs/evidence/v0.3/b6-server-sleeping.png` — srv-03 SLEEPING + ext-coder
- `docs/evidence/v0.3/b6-server-up.png` — srv-01 UP + RunPilot + ext-coder
- `docs/evidence/v0.3/b7-b8-owner.md` — команды владельцу
- `docs/proxy-integration.md` — B2/B3/B5/B6 (этап 3)
- `docs/evidence/v0.3/report.md` — детальный отчёт по этапам

## Команда владельцу (единая, обе машины)

```bash
sudo ~/gate-add-runpilot.sh
```

Добавляет `runpilot` в `allowed_models` в `/opt/vllm/config.yaml` и рестартует
`vllm-gate.service`. Выполнить на 3p14-aaa (100.124.155.106) и vzu5-big
(100.126.222.23) ДО того, как запустится кодер с моделью runpilot.

## git diff (кратко)

24 коммита поверх v0.2.x. Ключевые:
- `65289b5` web+coordinator+node: v0.3.0 Этап 2 — убрать ввод и терминал из веба
- `3b1f08b` этап 3: SLEEPING, external_occupies_slot, узел читает у прокси
- `49c1b59` B1: /compress + док прокси
- `f09ea35` B6: карточка сервера + auto-SLEEPING + wake_url + SLEEPING_WAIT
- `2a090d7` B6: тесты + сырые события
- `f234b2c` stand: b6-сценарий + скриншоты

## make check

```
go build ./...           OK
go vet ./...             OK
staticcheck ./...        OK
go test -race -count=1 ./...   PASS везде, кроме:
  - internal/browser (5 тестов): /usr/bin/Xvfb отсутствует (env)
  - internal/doctor TestDefaultChecksValid: tmux next-3.4 (env)
Оба — предсуществующие, не от этапов 2/3/B6.
```
