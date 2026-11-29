# v0.3.1 Final Report

Собрано: 2026-11-29. Tag: `v0.3.1` → `d12d1da` (annotated). Push: main + tag.
`git ls-remote origin` → `docs/evidence/v0.3.1/ls-remote-origin.txt`

---

## Item 1: Prod on dirty build → rebuild clean HEAD, deploy at 0 leases

| Шаг | Результат |
|-----|-----------|
| `make build` (vcs.modified=false) | ✅ revision `7ffa45fc`, vcs.time 2026-11-29T11:08:54Z |
| `go version -m` | ✅ `docs/evidence/v0.3.1/go-version-m-deployed.txt` |
| Гейт «0 активных аренд» | ✅ `active_leases=0` |
| `deploy-coordinator.sh` | ✅ PASS, бинарник `fef97ee2...`, dist_dir сверен |
| Node versions | ✅ `docs/evidence/v0.3.1/node-versions.txt` (4 nodes, все ver=2026.12.46) |

---

## Item 2: gate-add-runpilot.sh rewrite

DONE (prior session). Script at `scripts/owner/gate-add-runpilot.sh`.

---

## Item 3: Server occupancy — proxy_load rework

| Шаг | Результат |
|-----|-----------|
| `proxy_load.go` rewrite (in_flight/external from /metrics, tenants from access.log) | ✅ |
| `monitor.ParseVLLMMetrics` (vllm:num_requests_running/waiting) | ✅ |
| `hub.SetProxyLoad(nodeID, server, inFlight, external, tenants)` | ✅ |
| `monProxy{External int}` in monitoring API | ✅ |
| Fake HTTP proxy test (`httptest.NewServer` → Prometheus text) | ✅ `TestRunProxyLoadLoop` |
| `node.proxy_metrics_url` in schema (working key) | ✅ |
| `make check` (all tests -race, lint, staticcheck, vet) | ✅ |

---

## Item 4: Panel input removal (no text-insertion except relay)

DONE (prior session). Grep proof: no paste/load-buffer in production code. Tests converted to fake project.

---

## Item 5: vzu5-big, tmux next-3.4

| Шаг | Результат |
|-----|-----------|
| Minimal repro script | ✅ `docs/evidence/v0.3.1/repro-tmux-next34.sh` |
| Safe keys script | ✅ `docs/evidence/v0.3.1/safe-keys-tmux-next34.sh` |
| Doctor parseTmuxVersion fix | ✅ (prior session) |
| Run on vzu5-big (admin) | ✅ `docs/evidence/v0.3.1/tmux-next34-vzu5-big-output.txt` |
| A4 на vzu5 | ⏳ нужен root на гейте (см. Item 8) |

**Результат:** `capture-pane -p` **убивает tmux-сервер** на next-3.4 (не только `-J`).
Первая же команда capture-pane → «server exited unexpectedly». Все последующие команды FAIL
(сервер мёртв). `list-panes` / `list-sessions` работают до первого capture-pane.

---

## Item 6: Embedded node identity vzu5-wall:admin vs vzu5-wall:user

DONE (prior session). Explanation at `docs/evidence/v0.3.1/identity-vzu5-wall.md`.
Not a bug — by design (host:os_user key).

---

## Item 7: internal/browser tests skip without Xvfb + headless test

| Тест | Результат |
|------|-----------|
| `TestBrowserStartStop` | SKIP: "Xvfb не найден по пути /usr/bin/Xvfb" |
| `TestBrowserWatchdogRestore` | SKIP: "Xvfb не найден по пути /usr/bin/Xvfb" |
| `TestBrowserHeadless` | **PASS (1.26s)** — оркестраторный браузер в headless без Xvfb |

---

## Item 8: Post-owner supplement (use-model runpilot + A4 + gate logs)

| Шаг | Статус |
|-----|--------|
| `profiles.qwen.model_alias=runpilot` via API | ✅ (PATCH /api/v1/settings, verified) |
| Gate 3p14: `runpilot` in allowed_models | ⏳ **нужен `sudo`** — dry-run PASS |
| Gate vzu5-big: `runpilot` in allowed_models | ⏳ **нужен `sudo`** — dry-run PASS |
| A4 on 3p14 + vzu5 | ⏳ зависит от гейта |
| Gate logs show model=runpilot | ⏳ зависит от A4 |

Команды владельцу: `docs/evidence/v0.3.1/owner-supplement-item8.md`

---

## Версионирование и push

| | |
|---|---|
| Tag | `v0.3.1` (annotated) |
| `refs/tags/v0.3.1^{}` | `d12d1dac63b61f8d0ad17511d044b0c6503fac91` |
| `refs/heads/main` | `65aba07` (evidence commit after tag) |
| `git ls-remote origin` | ✅ `docs/evidence/v0.3.1/ls-remote-origin.txt` |
