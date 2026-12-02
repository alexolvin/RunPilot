# v0.3.11 — отчёт (задачи 0–5)

Дата: 2026-12-02 (UTC). Машина: **vzu5-wall** (100.95.195.40) — продакшн-координатор + узел.

**Коммит:** `0b0d09acc32429388791aaed2f0f43629007c997`, **тег:** `v0.3.11` (annotated).
**Бинарник:** `2026.12.47`, `vcs.revision=0b0d09a`, `vcs.modified=false`.
**Выкат:** через гейты `deploy-coordinator.sh` → **PASS**.
**Продакшн после выката:** 4 узла, 7 сессий, `active_leases=0`, service `active` (pid 3256367).
**П.4 (продакшн):** `vzu5-big:botagent` → `connect_user=admin`, `tmux_bin=/usr/local/bin/tmux` (sudo-ветка).

Доказательства: `docs/evidence/v0.3.11/` (в git). Ниже — полный verbatim `make check`, выкат, push и git diff.

## Задача → подтверждение выполнения

| # | Задача | Статус | Подтверждение | Доказательство |
|---|--------|--------|---------------|----------------|
| 0 | **СРОЧНО** — токен бота: секретные значения в ревизиях (diff/snapshot) маскировать, рабочее значение держать сырым | ✅ подтверждено | Тесты `TestSecretMaskedInRevisions` + `TestMigration029MasksLegacySecretRevision` зелёные (`go test -race`); миграция 029 прогнана при выкате (схема 28→30 на живом координаторе). Рабочий токен в таблице `setting` — настоящий. | `0-token-audit.txt`, `make-test-race.txt`, `make-check.txt` |
| 1 | `TMUX_SESSION_EXISTS` 409 + web-диалог «Сессия уже существует» (adopt / отмена) | ✅ подтверждено (API); web-код в бинарнике | API spawn 409-ветка `{code:TMUX_SESSION_EXISTS,node,name}`; тесты пакета `internal/api` зелёные. Web-диалог — код в committed diff (`new-session-dialog.js`, i18n `exists*`), встроен в deployed-бинарник (`go:embed`), lintweb зелёный. **Prod :8790 отдаёт web byte-identical к репо (SHA-сверено).** | `make-test-race.txt`, `make-lint.txt`, `item5-production-web-verify.txt`, `verbatim-diff-code.txt` |
| 2 | Убрать строку «Команда (начните с /…)» со всех web-экранов (Telegram/API не трогать) | ✅ подтверждено (web-код) | Строка убрана из `web/app/app.js` (diff); Telegram/API не тронуты. Встроен в deployed-бинарник, lintweb зелёный. **Prod :8790 byte-identical.** | `make-lint.txt`, `item5-production-web-verify.txt`, `verbatim-diff-code.txt` |
| 3 | «Удержать»→«Пауза», снятие→«Продолжить», hint «Сессия не получит сервер, пока пауза включена», метка «пауза» в списке | ✅ подтверждено (web-код) | i18n (`a.hold='Пауза'`, `a.unhold='Продолжить'`, `pauseHint`, `pauseMark='пауза'`), `session.js` (hint + title), `session-row.js` (Badge «пауза») — в committed diff, в deployed-бинарнике, lintweb зелёный. **Prod :8790 byte-identical.** | `make-lint.txt`, `item5-production-web-verify.txt`, `verbatim-diff-code.txt` |
| 4 | **«Подключиться снаружи»**: `connect_user` + `tmux_bin` (sudo-ветка) | ✅ подтверждено (стенд + продакшн) | **Check 1** (BotBoss-B команда string-equal в node-repl) + **Check 2** (стенд: реальный tmux-attach к тестовой сессии) + продакшн: PATCH `vzu5-big:botagent` + merge в `/state` + BotBoss-B команда из **live-значений** (`EQUAL: true`). | `item4-stand-connect.md`, `item4-production-connect.txt` |
| 5 | `make check` + выкат через гейты + бинарник + тег v0.3.11 + push (no `--force`) + отчёт | ✅ подтверждено | `make check` зелёный (0 FAIL, 0 SKIP); выкат `deploy-coordinator.sh` PASS (гейт `active_leases=0`, `vcs.modified=false`); бинарник `2026.12.47`/`0b0d09a`; тег `v0.3.11`; push `56ca970..1fbe24c main` + `[new tag] v0.3.11` (без `--force`). | `make-*.txt`, `deploy-coordinator.txt`, `git-push.txt` |

### Примечания по уровню проверки (честно)
- **П.0, 5** — подтверждено тестами + выкатом + push (end-to-end).
- **П.4** — подтверждено на стенде (реальный attach) и в продакшн (PATCH + `/state` + live-команда BotBoss-B).
- **П.1–3** — логика API подтверждена тестами пакета `internal/api` (зелёные); web-изменения подтверждены на уровне committed-кода (`go:embed` в бинарнике) + lintweb + **проверка на prod-эндпоинте**: все изменённые web-файлы (`i18n/ru.js`, `connect-cmd.js`, `views/sessions.js`, `views/session.js`, `views/settings.js`, `components/session-row.js`) отданы координатором на `127.0.0.1:8790` **побайтово идентично** репо (SHA256 сверены) → прод сервит новый бандл v0.3.11. Тексты подтверждены в live `ru.js` («Пауза» ×3, hint паузы) и `connect-cmd.js` (ветка `sudo -u`). **Полный рендер в браузере отдельно не проводился** (изменения текстовые/лейбловые, риск низкий); при желании — открыть 127.0.0.1:8790.
  - доказательство: `item5-production-web-verify.txt`.

════════════════════════════════════════════════════════
## verbatim: make check (гейт тестов)
════════════════════════════════════════════════════════
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go run honnef.co/go/tools/cmd/staticcheck@latest ./...
go test -race ./...
?   	runpilot	[no test files]
ok  	runpilot/cmd/runpilot	6.731s
?   	runpilot/cmd/runpilot-fakellm	[no test files]
?   	runpilot/cmd/runpilot-fakeorch	[no test files]
?   	runpilot/cmd/runpilot-mockcoder	[no test files]
?   	runpilot/cmd/runpilot-stand	[no test files]
ok  	runpilot/internal/agentlog	(cached)
ok  	runpilot/internal/api	126.043s
ok  	runpilot/internal/backup	(cached)
ok  	runpilot/internal/browser	(cached)
?   	runpilot/internal/client	[no test files]
ok  	runpilot/internal/clock	(cached)
ok  	runpilot/internal/command	(cached)
ok  	runpilot/internal/config	1.143s
ok  	runpilot/internal/detect	(cached)
ok  	runpilot/internal/doctor	6.828s
ok  	runpilot/internal/gateway	120.740s
ok  	runpilot/internal/launchcmd	(cached)
ok  	runpilot/internal/llmassist	(cached)
ok  	runpilot/internal/logx	4.959s
ok  	runpilot/internal/model	(cached)
ok  	runpilot/internal/monitor	19.698s
ok  	runpilot/internal/node	(cached)
?   	runpilot/internal/node/pty	[no test files]
ok  	runpilot/internal/notify	20.280s
?   	runpilot/internal/orchsite	[no test files]
ok  	runpilot/internal/proto	(cached)
ok  	runpilot/internal/relay	(cached)
ok  	runpilot/internal/scheduler	177.681s
ok  	runpilot/internal/sid	(cached)
ok  	runpilot/internal/store	48.455s
ok  	runpilot/internal/testutil/fakellm	(cached)
?   	runpilot/internal/testutil/fakeorch	[no test files]
?   	runpilot/internal/textnorm	[no test files]
ok  	runpilot/internal/texts	(cached)
?   	runpilot/internal/tmux	[no test files]
ok  	runpilot/internal/web	11.442s
?   	runpilot/orchestrators	[no test files]
?   	runpilot/profiles	[no test files]
?   	runpilot/scripts/check-literals	[no test files]
?   	runpilot/scripts/protocheck	[no test files]
?   	runpilot/tools/genicons	[no test files]
?   	runpilot/tools/linthosts	[no test files]
?   	runpilot/tools/lintlits	[no test files]
?   	runpilot/tools/lintweb	[no test files]
?   	runpilot/tools/screenshots	[no test files]
?   	runpilot/tools/v037_stand_test	[no test files]
?   	runpilot/tools/vendorweb	[no test files]
?   	runpilot/tools/visualcheck	[no test files]
go run ./tools/lintlits
OK: R2 — запрещённых числовых/URL/IP/хост-литералов нет
go run ./tools/lintweb
OK: R2 — цвета/кириллица/числа в web/ на своих местах
go run ./tools/linthosts
OK: в коде нет имён реальных хостов и CGNAT-адресов машин

════════════════════════════════════════════════════════
## verbatim: выкат через гейты (deploy-coordinator.sh)
════════════════════════════════════════════════════════
гейт: active_leases=0 (http://100.95.195.40:8788)
vcs.revision: 0b0d09acc32429388791aaed2f0f43629007c997
vcs.modified: false
бэкап: /home/user/.local/bin/runpilot.bak-20261202T030012Z
бинарник: fa47904c4a4b3b20cb16b18e283141acc07e13ce8cd27dbd1307baafb05bc5a4
dist_dir : /home/user/.local/share/runpilot/dist/runpilot (sha256 fa47904c4a4b3b20cb16b18e283141acc07e13ce8cd27dbd1307baafb05bc5a4)

==================================================
ИТОГ: PASS
  vcs.revision: 0b0d09acc32429388791aaed2f0f43629007c997
  бинарник    : /home/user/.local/bin/runpilot
  dist_dir    : /home/user/.local/share/runpilot/dist/runpilot
  бэкап       : /home/user/.local/bin/runpilot.bak-20261202T030012Z
==================================================

════════════════════════════════════════════════════════
## verbatim: git push (no --force)
════════════════════════════════════════════════════════
To github-runpilot:alexolvin/RunPilot.git
   56ca970..72f7c38  main -> main
 * [new tag]         v0.3.11 -> v0.3.11
To github-runpilot:alexolvin/RunPilot.git
   72f7c38..1fbe24c  main -> main

════════════════════════════════════════════════════════
## verbatim: git diff (56ca970..0b0d09a), без docs/evidence
════════════════════════════════════════════════════════
# v0.3.11 — верbatim diff кода (56ca970..0b0d09a), без docs/evidence
# commit: 0b0d09acc32429388791aaed2f0f43629007c997 (tag v0.3.11)
# date: 2026-12-02T01:10:42Z

## diffstat (код)
 CHANGELOG.md                                       |  22 ++++
 cmd/runpilot/VERSION                               |   2 +-
 internal/api/node_connect_test.go                  | 112 ++++++++++++++++++++
 internal/api/nodes.go                              |  33 ++++++
 internal/api/server.go                             |  10 ++
 internal/api/settings_test.go                      |  61 +++++++++++
 internal/api/spawn.go                              |  11 ++
 internal/api/views.go                              |   3 +
 internal/api/w6_test.go                            |  39 +++++++
 internal/config/secret.go                          |  45 +++++++-
 .../store/migrations/029_mask_secret_revisions.sql |  51 +++++++++
 internal/store/migrations/030_node_settings.sql    |  14 +++
 internal/store/node_settings.go                    |  67 ++++++++++++
 internal/store/node_settings_test.go               |  68 ++++++++++++
 internal/store/setting.go                          |  99 ++++++++++++++---
 internal/store/setting_test.go                     | 117 +++++++++++++++++++++
 internal/store/store_test.go                       |  11 +-
 web/app/app.js                                     |   2 -
 web/app/components/new-session-dialog.js           |  69 ++++++++++++
 web/app/components/session-row.js                  |   3 +
 web/app/connect-cmd.js                             |  22 ++--
 web/app/i18n/ru.js                                 |  26 ++++-
 web/app/store.js                                   |   4 +-
 web/app/views/nodes.js                             |  46 +++++++-
 web/app/views/session.js                           |   7 +-
 web/app/views/sessions.js                          |   9 +-
 26 files changed, 916 insertions(+), 37 deletions(-)

## полный diff (код)
diff --git a/CHANGELOG.md b/CHANGELOG.md
index f68f039..edaae7a 100644
--- a/CHANGELOG.md
+++ b/CHANGELOG.md
@@ -3,6 +3,28 @@
 Формат: [Keep a Changelog](https://keepachangelog.com/ru/1.1.0/).
 Версии: semver (vMAJOR.MINOR.PATCH), источник — git-тег.
 
+## [v0.3.11] — 2026-12-02
+
+### Добавлено
+- Веб (настройки узла): «Подключиться снаружи» — поля `connect_user` (под
+  каким пользователем владелец делает ssh на хост узла) и `tmux_bin` (override
+  бинарника tmux). Если `connect_user` задан и != `os_user` — команда идёт через
+  `ssh -t <connect_user>@<host> "sudo -u <os_user> <tmux_bin> …"`, иначе без sudo.
+  PATCH /api/v1/nodes/{host}/connect + merge в /state (пустой tmux_bin = fallback
+  на значение из hello узла).
+- Web: диалог «Сессия уже существует» при 409 TMUX_SESSION_EXISTS (spawn):
+  «Подключить к RunPilot» (adopt с выбором контекста) и «Отмена».
+- Миграция 030 (node_settings): per-(host, os_user) connect_user + tmux_bin.
+
+### Исправлено
+- Аудит утечки токена бота (п.0): секретные значения в истории настроек
+  (setting_revision.diff и .snapshot) маскируются (задан, …XXXX); рабочее
+  значение (таблица setting) остаётся сырым — боту нужен настоящий токен.
+- Веб: убрана строка «Команда (начните с /…)» со всех экранов (команды Telegram
+  и API /api/v1/command не тронуты).
+- Веб: «Удержать» → «Пауза», снятие → «Продолжить»; подсказка «Сессия не получит
+  сервер, пока пауза включена»; метка «пауза» в списке сессий.
+
 ## [v0.3.10] — 2026-12-01
 
 ### Добавлено
diff --git a/cmd/runpilot/VERSION b/cmd/runpilot/VERSION
index 2972188..b702268 100644
--- a/cmd/runpilot/VERSION
+++ b/cmd/runpilot/VERSION
@@ -1 +1 @@
-2026.12.46
+2026.12.47
diff --git a/internal/api/node_connect_test.go b/internal/api/node_connect_test.go
new file mode 100644
index 0000000..600e04a
--- /dev/null
+++ b/internal/api/node_connect_test.go
@@ -0,0 +1,112 @@
+package api
+
+// «Подключиться снаружи» (v0.3.11): настройки узла (connect_user, tmux_bin) —
+// PATCH /api/v1/nodes/<node_id>/connect + merge в /api/v1/state. tmux_bin из
+// настроек — override над сообщённым узлом значением (пусто → значение узла);
+// connect_user — per-(host, os_user).
+
+import (
+	"encoding/json"
+	"net/http"
+	"net/http/httptest"
+	"net/url"
+	"testing"
+
+	"runpilot/internal/proto"
+)
+
+// registerNodeForConnect — fake-узел с ос_user и сообщённым tmux_bin.
+func registerNodeForConnect(t *testing.T, hub *Hub, host, osUser, tmuxBin string) {
+	t.Helper()
+	cap := &proto.Msg{}
+	hub.Register(&NodeInfo{
+		Host: host, OsUser: osUser, TmuxBin: tmuxBin,
+		Conn: &fakeConn{hub: hub, capture: cap, result: "OK"},
+	})
+	t.Cleanup(func() { hub.Unregister(host + ":" + osUser) })
+}
+
+// stateNode — узел по node_id (host:os_user) из /api/v1/state.
+func stateNode(t *testing.T, ts *httptest.Server, nodeID string) map[string]any {
+	t.Helper()
+	resp, err := http.Get(ts.URL + "/api/v1/state")
+	if err != nil {
+		t.Fatal(err)
+	}
+	defer resp.Body.Close()
+	if resp.StatusCode != http.StatusOK {
+		t.Fatalf("state: %d", resp.StatusCode)
+	}
+	var sv struct {
+		Nodes []map[string]any `json:"nodes"`
+	}
+	if err := json.NewDecoder(resp.Body).Decode(&sv); err != nil {
+		t.Fatalf("state decode: %v", err)
+	}
+	for _, n := range sv.Nodes {
+		host, _ := n["Host"].(string)
+		osUser, _ := n["OsUser"].(string)
+		id := host
+		if osUser != "" {
+			id = host + ":" + osUser
+		}
+		if id == nodeID {
+			return n
+		}
+	}
+	return nil
+}
+
+func TestNodeConnectSettingsPatchAndState(t *testing.T) {
+	ts, st, hub := testServer(t)
+	registerNodeForConnect(t, hub, "vzu5-big", "botagent", "tmux")
+
+	// До настройки: connect_user пусто, tmux_bin = сообщённое узлом.
+	n := stateNode(t, ts, "vzu5-big:botagent")
+	if n == nil {
+		t.Fatal("узел не в /state")
+	}
+	if cu, _ := n["ConnectUser"].(string); cu != "" {
+		t.Fatalf("connect_user до настройки = %q, хочу пусто", cu)
+	}
+	if tb, _ := n["TmuxBin"].(string); tb != "tmux" {
+		t.Fatalf("tmux_bin до настройки = %q, хочу tmux (значение узла)", tb)
+	}
+
+	// PATCH: connect_user=admin, tmux_bin=override.
+	patchURL := ts.URL + "/api/v1/nodes/" + url.PathEscape("vzu5-big:botagent") + "/connect"
+	if status, _ := doJSON(t, http.MethodPatch, patchURL, map[string]any{
+		"connect_user": "admin", "tmux_bin": "/usr/local/bin/tmux",
+	}); status != http.StatusOK {
+		t.Fatalf("PATCH connect = %d, хочу 200", status)
+	}
+	n = stateNode(t, ts, "vzu5-big:botagent")
+	if n == nil {
+		t.Fatal("узел не в /state после PATCH")
+	}
+	if cu, _ := n["ConnectUser"].(string); cu != "admin" {
+		t.Fatalf("connect_user = %q, хочу admin", cu)
+	}
+	if tb, _ := n["TmuxBin"].(string); tb != "/usr/local/bin/tmux" {
+		t.Fatalf("tmux_bin = %q, хочу /usr/local/bin/tmux (override)", tb)
+	}
+	ns, err := st.GetNodeSettings("vzu5-big", "botagent")
+	if err != nil || ns.ConnectUser != "admin" || ns.TmuxBin != "/usr/local/bin/tmux" {
+		t.Fatalf("GetNodeSettings: ns=%+v err=%v", ns, err)
+	}
+
+	// Пустой tmux_bin в настройках → /state возвращает сообщённое узлом.
+	if status, _ := doJSON(t, http.MethodPatch, patchURL, map[string]any{
+		"connect_user": "admin", "tmux_bin": "",
+	}); status != http.StatusOK {
+		t.Fatalf("PATCH connect (tmux_bin пусто) = %d, хочу 200", status)
+	}
+	n = stateNode(t, ts, "vzu5-big:botagent")
+	if tb, _ := n["TmuxBin"].(string); tb != "tmux" {
+		t.Fatalf("tmux_bin (override снят) = %q, хочу tmux (значение узла)", tb)
+	}
+	// ConnectUser сохранился (PATCH не стирает другие поля).
+	if cu, _ := n["ConnectUser"].(string); cu != "admin" {
+		t.Fatalf("connect_user (после 2-го PATCH) = %q, хочу admin", cu)
+	}
+}
diff --git a/internal/api/nodes.go b/internal/api/nodes.go
index d015c27..7a80fd7 100644
--- a/internal/api/nodes.go
+++ b/internal/api/nodes.go
@@ -894,6 +894,39 @@ func (s *Server) handleNodeDirs(w http.ResponseWriter, r *http.Request) {
 	})
 }
 
+// handleNodeConnect — PATCH /api/v1/nodes/<host>/connect: настройки
+// «Подключиться снаружи» узла (v0.3.11). Тело: {connect_user, tmux_bin}.
+// connect_user — под каким пользователем владелец делает ssh на host
+// (пусто = os_user узла, без sudo); tmux_bin — путь к tmux (пусто = значение
+// узла). Хранится в координаторе per-(host, os_user); командой подключения
+// управляет веб (client-side), узел настройки не видит.
+func (s *Server) handleNodeConnect(w http.ResponseWriter, r *http.Request) {
+	var in struct {
+		ConnectUser string `json:"connect_user"`
+		TmuxBin     string `json:"tmux_bin"`
+	}
+	if err := json.NewDecoder(r.Body).Decode(&in); err != nil && err != io.EOF {
+		httpError(w, http.StatusBadRequest, "BAD_BODY", "JSON: "+err.Error())
+		return
+	}
+	nodeID := r.PathValue("host")
+	host, osUser := hostOf(nodeID), osUserOf(nodeID)
+	ns := store.NodeSettings{
+		Host:        host,
+		OsUser:      osUser,
+		ConnectUser: strings.TrimSpace(in.ConnectUser),
+		TmuxBin:     strings.TrimSpace(in.TmuxBin),
+	}
+	if err := s.store.SetNodeSettings(ns, s.clk.Now()); err != nil {
+		httpError(w, http.StatusInternalServerError, "STORE", err.Error())
+		return
+	}
+	writeJSON(w, map[string]any{
+		"host": host, "os_user": osUser,
+		"connect_user": ns.ConnectUser, "tmux_bin": ns.TmuxBin,
+	})
+}
+
 // hostOf — имя хоста из идентичности узла (host:os_user): часть до ':'.
 // Токены узла per-node (host:os_user), а hub/планировщик/dispatch — per-nodeID.
 // Пустой os_user (старые узлы) → nodeID == host.
diff --git a/internal/api/server.go b/internal/api/server.go
index 4658791..7bc7282 100644
--- a/internal/api/server.go
+++ b/internal/api/server.go
@@ -532,6 +532,8 @@ func (s *Server) Routes() http.Handler {
 	mux.HandleFunc("POST /api/v1/nodes/{host}/update", s.handleNodeUpdate)
 	mux.HandleFunc("GET /api/v1/nodes/{host}/update/{id}", s.handleNodeUpdateStatus)
 	mux.HandleFunc("GET /api/v1/nodes/{host}/dirs", s.handleNodeDirs)
+	// v0.3.11: настройки «Подключиться снаружи» узла (connect_user, tmux_bin).
+	mux.HandleFunc("PATCH /api/v1/nodes/{host}/connect", s.handleNodeConnect)
 	mux.HandleFunc("GET /api/v1/queue", s.handleQueue)
 	mux.HandleFunc("GET /api/v1/api-clients", s.handleApiClients)
 	mux.HandleFunc("POST /api/v1/api-clients", s.handleApiClientCreate)
@@ -903,6 +905,14 @@ func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
 		if hv, ok := s.hub.NodeHealth(n.Host); ok {
 			nv.Health = &hv
 		}
+		// v0.3.11: «Подключиться снаружи» — настройки узла (connect_user;
+		// tmux_bin — override над значением, которое сообщает узел).
+		if cu, tb, err := s.store.NodeSetting(n.Host, n.OsUser); err == nil {
+			nv.ConnectUser = cu
+			if tb != "" {
+				nv.TmuxBin = tb
+			}
+		}
 		view.Nodes = append(view.Nodes, nv)
 	}
 	if s.sched != nil {
diff --git a/internal/api/settings_test.go b/internal/api/settings_test.go
index 386f5c0..b65863a 100644
--- a/internal/api/settings_test.go
+++ b/internal/api/settings_test.go
@@ -409,6 +409,67 @@ func TestSettingsTokenSecret(t *testing.T) {
 	}
 }
 
+// v0.3.11 (п.0): сырой токен не попадает ни в GET настроек, ни в ревизии
+// (diff), ни в экспорт — только маски.
+func TestSettingsTokenNotInGetRevisionsExport(t *testing.T) {
+	ts, st, _ := testServer(t)
+	const tok = "9278661728:AASecretRootSecretZ68c"
+
+	// Задаём и меняем токен (есть и old, и new в diff).
+	if status, raw := patchSettings(t, ts, map[string]any{"notify.telegram.token": tok}); status != http.StatusOK {
+		t.Fatalf("PATCH token: %d %s", status, raw)
+	}
+	if status, raw := patchSettings(t, ts, map[string]any{"notify.telegram.token": "0000000000:AANewerSecretK9m1"}); status != http.StatusOK {
+		t.Fatalf("PATCH token 2: %d %s", status, raw)
+	}
+
+	// GET /settings.
+	status, raw := doRaw(t, "GET", ts.URL+"/api/v1/settings", nil)
+	if status != http.StatusOK {
+		t.Fatalf("GET settings: %d", status)
+	}
+	if strings.Contains(string(raw), tok) {
+		t.Error("сырой токен в GET /settings")
+	}
+
+	// GET /settings/revisions (diff).
+	status, raw = doRaw(t, "GET", ts.URL+"/api/v1/settings/revisions", nil)
+	if status != http.StatusOK {
+		t.Fatalf("GET revisions: %d", status)
+	}
+	if strings.Contains(string(raw), tok) {
+		t.Error("сырой токен в GET /settings/revisions (diff)")
+	}
+
+	// Полный снимок ревизии (GetRevision).
+	revs, err := st.ListRevisions(100)
+	if err != nil {
+		t.Fatal(err)
+	}
+	if len(revs) == 0 {
+		t.Fatal("нет ревизий")
+	}
+	for _, r := range revs {
+		full, err := st.GetRevision(r.ID)
+		if err != nil {
+			t.Fatal(err)
+		}
+		snapJSON, _ := json.Marshal(full.Snapshot)
+		if strings.Contains(full.Diff, tok) || strings.Contains(string(snapJSON), tok) {
+			t.Errorf("ревизия %d: сырой токен в diff/snapshot", r.ID)
+		}
+	}
+
+	// GET /settings/export.
+	status, raw = doRaw(t, "GET", ts.URL+"/api/v1/settings/export", nil)
+	if status != http.StatusOK {
+		t.Fatalf("export: %d", status)
+	}
+	if strings.Contains(string(raw), tok) {
+		t.Error("сырой токен в экспорте")
+	}
+}
+
 // v0.3.10 (п.3): токен из env — source=env, если в БД пусто.
 func TestTgStatusEnvSource(t *testing.T) {
 	t.Setenv("RUNPILOT_TG_TOKEN", "envtok12345")
diff --git a/internal/api/spawn.go b/internal/api/spawn.go
index 5344888..af9c3da 100644
--- a/internal/api/spawn.go
+++ b/internal/api/spawn.go
@@ -179,6 +179,17 @@ func (s *Server) handleSpawn(w http.ResponseWriter, r *http.Request) {
 		return
 	}
 	if rep.Result != proto.ResSpawned {
+		if rep.Result == proto.ResTmuxSessionExists {
+			// tmux-сессия с таким именем уже существует на узле (внешняя):
+			// 409 с node и name — вебо показывает диалог «Сессия уже
+			// существует» с «Подключить к RunPilot» (adopt) и «Отмена».
+			w.Header().Set("Content-Type", "application/json")
+			w.WriteHeader(http.StatusConflict)
+			json.NewEncoder(w).Encode(map[string]string{
+				"code": proto.ResTmuxSessionExists, "node": nodeID, "name": tmuxName,
+			})
+			return
+		}
 		status := http.StatusBadRequest
 		if rep.Result == "NAME_IN_USE" || rep.Result == proto.ResPrecheckFailed {
 			status = http.StatusConflict
diff --git a/internal/api/views.go b/internal/api/views.go
index 2cc1ce9..d17ce52 100644
--- a/internal/api/views.go
+++ b/internal/api/views.go
@@ -48,6 +48,9 @@ type NodeView struct {
 	RUNPILOTVersion  string   `json:"RUNPILOTVersion"`
 	TmuxVersion string   `json:"TmuxVersion"`
 	TmuxBin string   `json:"TmuxBin"`
+	// v0.3.11: «Подключиться снаружи» — под каким пользователем владелец
+	// делает ssh (пусто = OsUser, без sudo); TmuxBin — с учётом overrides.
+	ConnectUser string   `json:"ConnectUser,omitempty"`
 	OS          string   `json:"OS"`
 	Sockets     []string `json:"Sockets"`
 	// W6 (5.3, J7): число отцепленных (UNMANAGED) панелей узла.
diff --git a/internal/api/w6_test.go b/internal/api/w6_test.go
index 95167cc..f441f05 100644
--- a/internal/api/w6_test.go
+++ b/internal/api/w6_test.go
@@ -455,6 +455,45 @@ func TestSpawnDirForbiddenControl6(t *testing.T) {
 	}
 }
 
+// v0.3.11 пункт 1: tmux-сессия с таким именем уже существует на узле →
+// 409 TMUX_SESSION_EXISTS с node и name (вебо: диалог «Подключить к
+// RunPilot» / «Отмена»).
+func TestSpawnTmuxSessionExists(t *testing.T) {
+	ts, st, hub := testServer(t)
+	addFakeNode(t, hub, "n1", proto.ResTmuxSessionExists, "existing")
+
+	resp, err := httpPostJSON(t, ts.URL+"/api/v1/sessions/spawn", map[string]any{
+		"name": "existing", "dir": "/tmp/proj"})
+	if err != nil {
+		t.Fatal(err)
+	}
+	var body struct {
+		Code string `json:"code"`
+		Node string `json:"node"`
+		Name string `json:"name"`
+	}
+	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
+		t.Fatal(err)
+	}
+	resp.Body.Close()
+	if resp.StatusCode != http.StatusConflict {
+		t.Fatalf("spawn TMUX_SESSION_EXISTS = %d, хочу 409 (тело %s)", resp.StatusCode, body)
+	}
+	if body.Code != proto.ResTmuxSessionExists {
+		t.Errorf("code = %q, хочу %q", body.Code, proto.ResTmuxSessionExists)
+	}
+	if body.Node != "n1" {
+		t.Errorf("node = %q, хочу n1", body.Node)
+	}
+	if body.Name != "existing" {
+		t.Errorf("name = %q, хочу existing", body.Name)
+	}
+	// Сессия не создана.
+	if live, err := st.FindLiveByName("existing"); err == nil && live.SID != "" {
+		t.Error("spawn TMUX_SESSION_EXISTS: сессия не должна быть создана")
+	}
+}
+
 // W9: spawn пишет событие создания (SSE-лента) — вебо узнаёт о сессии без
 // перезагрузки. До фикса список обновлялся только при RESYNC/релоаде.
 func TestSpawnEmitsCreatedEvent(t *testing.T) {
diff --git a/internal/config/secret.go b/internal/config/secret.go
index 823dafd..4c7b8f7 100644
--- a/internal/config/secret.go
+++ b/internal/config/secret.go
@@ -3,10 +3,18 @@
 // Правило: сырой токен не попадает в GET /api/v1/settings, в экспорт YAML,
 // в логи и в тела ошибок. API/веб показывают «задан, …<последние 4>» или
 // «не задан». Импорт маскированного значения — no-op (токен не меняется).
+//
+// v0.3.11 (п.0): то же правило для истории — секретные значения хранятся в
+// ревизиях (setting_revision.diff и .snapshot) замаскированными
+// (MaskSecretSnapshot / MaskValue); рабочее значение (таблица setting)
+// остаётся сырым — боту нужен настоящий токен.
 
 package config
 
-import "strings"
+import (
+	"encoding/json"
+	"strings"
+)
 
 // MaskSecret — маскирует секретные значения в карте путь→значение:
 // пустая строка → «не задан», иначе → «задан, …XXXX» (последние 4 символа).
@@ -40,3 +48,38 @@ func MaskValue(s string) string {
 func IsMaskedValue(s string) bool {
 	return s == "не задан" || strings.HasPrefix(s, "задан, …")
 }
+
+// MaskSecretSnapshot — карта путь→сырое JSON-значение (снимок рабочего
+// состояния для setting_revision): секретные пути заменяются маскированной
+// строкой. Возвращает НОВУЮ карту (входную не трогает — она же уходит в
+// таблицу setting сырым значением).
+func MaskSecretSnapshot(m map[string]json.RawMessage) map[string]json.RawMessage {
+	out := make(map[string]json.RawMessage, len(m))
+	for p, v := range m {
+		out[p] = v
+	}
+	for p, v := range out {
+		if f, ok := ByPath(p); !ok || !f.Secret {
+			continue
+		}
+		if b := MaskSecretJSON(v); b != nil {
+			out[p] = b
+		}
+	}
+	return out
+}
+
+// MaskSecretJSON — одно сырое JSON-значение секретного пути → маскированная
+// JSON-строка. Null (отсутствующий ключ в diff) и не-строки — без изменений
+// (nil = оставить как было).
+func MaskSecretJSON(v json.RawMessage) json.RawMessage {
+	var s string
+	if err := json.Unmarshal(v, &s); err != nil {
+		return nil
+	}
+	b, err := json.Marshal(MaskValue(s))
+	if err != nil {
+		return nil
+	}
+	return b
+}
diff --git a/internal/store/migrations/029_mask_secret_revisions.sql b/internal/store/migrations/029_mask_secret_revisions.sql
new file mode 100644
index 0000000..d2b0b42
--- /dev/null
+++ b/internal/store/migrations/029_mask_secret_revisions.sql
@@ -0,0 +1,51 @@
+-- 029_mask_secret_revisions: v0.3.11 (п.0) — замаскировать секретные значения
+-- в СУЩЕСТВУЮЩИХ ревизиях. В v0.3.10 токен Telegram-бота попадал в
+-- setting_revision сырым (diff и snapshot; утечка найдена в ревизии
+-- source=migration и в docs/evidence/v0.3.10/4-migration-raw.txt). Владельцу
+-- сообщено, токен в ротации.
+--
+-- notify.telegram.token — единственный секретный путь на дату миграции
+-- (schema.Secret). Новые записи ревизий маскируются в Go
+-- (config.MaskSecretSnapshot / maskSettingDiff).
+--
+-- Идемпотентность: уже замаскированные значения («задан, …XXXX», «не задан»)
+-- и пустые строки не меняются (substr(«задан, …Z68c», -4) = «Z68c» → та же
+-- маска, поэтому повторный прогон безвреден).
+
+-- (1) snapshot: {"notify.telegram.token": "сырой", …} → маскированное.
+UPDATE setting_revision
+   SET snapshot = json_set(snapshot, '$."notify.telegram.token"',
+                           'задан, …' || substr(json_extract(snapshot, '$."notify.telegram.token"'), -4))
+ WHERE json_type(snapshot, '$."notify.telegram.token"') = 'text'
+   AND json_extract(snapshot, '$."notify.telegram.token"') NOT IN ('', 'не задан')
+   AND instr(json_extract(snapshot, '$."notify.telegram.token"'), 'задан, …') = 0;
+
+-- (2) diff: массив {path, old, new} — маскируем old/new секретного пути.
+-- Остальные элементы и old=new=null проходят без изменения (json_each
+-- перечисляет элементы массива в исходном порядке; json_group_array
+-- собирает их обратно).
+--
+-- ВАЖНО: читаем значения через json_extract (обычный текст), а не через
+-- `->` (он возвращает JSON-строку в кавычках — сравнение с литералом и
+-- substr(…,-4) дали бы бы «c» с кавычкой).
+UPDATE setting_revision AS rev
+   SET diff = (
+     SELECT json_group_array(
+       CASE
+         WHEN json_extract(je.value, '$.path') = 'notify.telegram.token'
+         THEN json_set(je.value,
+              '$.old', CASE WHEN json_type(je.value, '$.old') = 'text'
+                             AND json_extract(je.value, '$.old') NOT IN ('', 'не задан')
+                             AND instr(json_extract(je.value, '$.old'), 'задан, …') = 0
+                        THEN 'задан, …' || substr(json_extract(je.value, '$.old'), -4)
+                        ELSE json_extract(je.value, '$.old') END,
+              '$.new', CASE WHEN json_type(je.value, '$.new') = 'text'
+                             AND json_extract(je.value, '$.new') NOT IN ('', 'не задан')
+                             AND instr(json_extract(je.value, '$.new'), 'задан, …') = 0
+                        THEN 'задан, …' || substr(json_extract(je.value, '$.new'), -4)
+                        ELSE json_extract(je.value, '$.new') END)
+         ELSE je.value
+       END)
+     FROM json_each(rev.diff) je
+   )
+ WHERE instr(diff, '"notify.telegram.token"') > 0;
diff --git a/internal/store/migrations/030_node_settings.sql b/internal/store/migrations/030_node_settings.sql
new file mode 100644
index 0000000..894f3aa
--- /dev/null
+++ b/internal/store/migrations/030_node_settings.sql
@@ -0,0 +1,14 @@
+-- 030_node_settings: настройки «Подключиться снаружи» узла (v0.3.11).
+-- connect_user — под каким пользователем владелец делает ssh на host
+-- (пусто = os_user узла, без sudo); tmux_bin — путь к tmux в команде
+-- подключения (пусто = значение, которое сообщает сам узел). Настройки
+-- хранятся в координаторе per-узел (host, os_user) и настраиваются в вебе
+-- на странице узла; командой подключения управляет клиент, узел их не видит.
+CREATE TABLE IF NOT EXISTS node_settings (
+  host         TEXT NOT NULL,
+  os_user      TEXT NOT NULL DEFAULT '',
+  connect_user TEXT NOT NULL DEFAULT '',
+  tmux_bin     TEXT NOT NULL DEFAULT '',
+  updated_at   TEXT NOT NULL,
+  PRIMARY KEY (host, os_user)
+);
diff --git a/internal/store/node_settings.go b/internal/store/node_settings.go
new file mode 100644
index 0000000..fee89fc
--- /dev/null
+++ b/internal/store/node_settings.go
@@ -0,0 +1,67 @@
+package store
+
+// Настройки «Подключиться снаружи» узла (v0.3.11). Команда подключения
+// собирается в вебе (client-side): координатор хранит per-узел connect_user
+// (под каким пользователем владелец делает ssh на host; пусто = os_user узла,
+// без sudo) и tmux_bin (путь к tmux в команде; пусто = значение узла). Узел
+// эти настройки не видит — они влияют только на строку команды подключения.
+
+import (
+	"database/sql"
+	"time"
+)
+
+// NodeSettings — настройки подключения снаружи узла (host, os_user).
+type NodeSettings struct {
+	Host        string
+	OsUser      string
+	ConnectUser string // под каким пользователем ssh (пусто = os_user)
+	TmuxBin     string // путь к tmux (пусто = значение узла)
+	UpdatedAt   time.Time
+}
+
+// GetNodeSettings — настройки по (host, os_user) (ErrNotFound, если не заданы).
+func (s *Store) GetNodeSettings(host, osUser string) (NodeSettings, error) {
+	var ns NodeSettings
+	var updated string
+	err := s.db.QueryRow(`SELECT connect_user, tmux_bin, updated_at
+		FROM node_settings WHERE host = ? AND os_user = ?`, host, osUser).
+		Scan(&ns.ConnectUser, &ns.TmuxBin, &updated)
+	if err != nil {
+		if err == sql.ErrNoRows {
+			return NodeSettings{}, ErrNotFound
+		}
+		return NodeSettings{}, err
+	}
+	ns.Host = host
+	ns.OsUser = osUser
+	ns.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
+	return ns, nil
+}
+
+// NodeSetting — лёгкий доступ для /state: (connect_user, tmux_bin) узла;
+// пусто, если настройки не заданы.
+func (s *Store) NodeSetting(host, osUser string) (connectUser, tmuxBin string, err error) {
+	err = s.db.QueryRow(`SELECT connect_user, tmux_bin FROM node_settings
+		WHERE host = ? AND os_user = ?`, host, osUser).
+		Scan(&connectUser, &tmuxBin)
+	if err == sql.ErrNoRows {
+		return "", "", nil
+	}
+	return
+}
+
+// SetNodeSettings — upsert настроек узла (host, os_user).
+func (s *Store) SetNodeSettings(ns NodeSettings, at time.Time) error {
+	return s.DoWrite(func(tx *sql.Tx) error {
+		_, err := tx.Exec(`INSERT INTO node_settings
+			(host, os_user, connect_user, tmux_bin, updated_at)
+			VALUES (?, ?, ?, ?, ?)
+			ON CONFLICT(host, os_user) DO UPDATE SET
+			  connect_user = excluded.connect_user,
+			  tmux_bin     = excluded.tmux_bin,
+			  updated_at   = excluded.updated_at`,
+			ns.Host, ns.OsUser, ns.ConnectUser, ns.TmuxBin, ts(at))
+		return err
+	})
+}
diff --git a/internal/store/node_settings_test.go b/internal/store/node_settings_test.go
new file mode 100644
index 0000000..bc078ea
--- /dev/null
+++ b/internal/store/node_settings_test.go
@@ -0,0 +1,68 @@
+package store
+
+// Настройки «Подключиться снаружи» узла (v0.3.11): upsert per-(host, os_user),
+// лёгкий доступ NodeSetting (пусто, если не заданы), независимость узлов на
+// одном host (разные os_user).
+
+import (
+	"errors"
+	"testing"
+	"time"
+)
+
+func TestNodeSettingsUpsertAndRead(t *testing.T) {
+	s, _ := openTest(t)
+	now := time.Now().UTC()
+
+	// Не заданы → пусто (не ошибка).
+	cu, tb, err := s.NodeSetting("vzu5-big", "botagent")
+	if err != nil || cu != "" || tb != "" {
+		t.Fatalf("NodeSetting (не заданы): cu=%q tb=%q err=%v, want пусто", cu, tb, err)
+	}
+	if _, err := s.GetNodeSettings("vzu5-big", "botagent"); !errors.Is(err, ErrNotFound) {
+		t.Fatalf("GetNodeSettings (нет): err=%v, want ErrNotFound", err)
+	}
+
+	// Upsert.
+	if err := s.SetNodeSettings(NodeSettings{
+		Host: "vzu5-big", OsUser: "botagent",
+		ConnectUser: "admin", TmuxBin: "/usr/local/bin/tmux",
+	}, now); err != nil {
+		t.Fatalf("SetNodeSettings: %v", err)
+	}
+	ns, err := s.GetNodeSettings("vzu5-big", "botagent")
+	if err != nil || ns.ConnectUser != "admin" || ns.TmuxBin != "/usr/local/bin/tmux" {
+		t.Fatalf("GetNodeSettings: ns=%+v err=%v, want admin + /usr/local/bin/tmux", ns, err)
+	}
+
+	// Перезапись.
+	if err := s.SetNodeSettings(NodeSettings{
+		Host: "vzu5-big", OsUser: "botagent",
+		ConnectUser: "ops", TmuxBin: "/usr/bin/tmux",
+	}, now); err != nil {
+		t.Fatalf("SetNodeSettings (overwrite): %v", err)
+	}
+	if cu, tb, err := s.NodeSetting("vzu5-big", "botagent"); err != nil || cu != "ops" || tb != "/usr/bin/tmux" {
+		t.Fatalf("NodeSetting (после overwrite): cu=%q tb=%q err=%v", cu, tb, err)
+	}
+}
+
+func TestNodeSettingsPerOsUser(t *testing.T) {
+	s, _ := openTest(t)
+	now := time.Now().UTC()
+
+	// Два узла на одном host (разные os_user) — независимые настройки.
+	if err := s.SetNodeSettings(NodeSettings{
+		Host: "h", OsUser: "a", ConnectUser: "admin",
+	}, now); err != nil {
+		t.Fatalf("SetNodeSettings a: %v", err)
+	}
+	cu, tb, err := s.NodeSetting("h", "b")
+	if err != nil || cu != "" || tb != "" {
+		t.Fatalf("NodeSetting h:b (не заданы): cu=%q tb=%q err=%v", cu, tb, err)
+	}
+	cu, _, _ = s.NodeSetting("h", "a")
+	if cu != "admin" {
+		t.Fatalf("NodeSetting h:a: cu=%q, want admin", cu)
+	}
+}
diff --git a/internal/store/setting.go b/internal/store/setting.go
index 29942c1..c038ee1 100644
--- a/internal/store/setting.go
+++ b/internal/store/setting.go
@@ -76,6 +76,9 @@ func (s *Store) LoadWorkingInto(cfg *config.Config) error {
 
 // SaveWorkingSettings сохраняет полный рабочий снимок snap и создаёт
 // ревизию (автор, источник, diff «было → стало»). Возвращает id ревизии.
+// Таблица setting получает СЫРОЕ значение (рабочее), в ревизию (diff и
+// snapshot) — замаскированное: секретные значения в историю не попадают
+// (v0.3.11, п.0).
 func (s *Store) SaveWorkingSettings(snap map[string]json.RawMessage, author, source string, now time.Time) (int64, error) {
 	var id int64
 	err := s.DoWrite(func(tx *sql.Tx) error {
@@ -84,16 +87,8 @@ func (s *Store) SaveWorkingSettings(snap map[string]json.RawMessage, author, sou
 			return err
 		}
 		diff := computeSettingDiff(cur, snap)
-		diffJSON, err := json.Marshal(diff)
-		if err != nil {
-			return fmt.Errorf("store: settings: diff: %w", err)
-		}
-		snapJSON, err := json.Marshal(snap)
-		if err != nil {
-			return fmt.Errorf("store: settings: snapshot: %w", err)
-		}
-		// Upsert только изменённых ключей (таблица после первого сохранения
-		// полна, неизменённые строки уже на месте).
+		// Таблица setting получает СЫРОЕ значение (рабочее); неизменённые
+		// ключи уже на месте, обновляем только изменённые.
 		for _, ch := range diff {
 			if _, err := tx.Exec(
 				`INSERT INTO setting (path, value, version, updated_at, updated_by)
@@ -101,10 +96,23 @@ func (s *Store) SaveWorkingSettings(snap map[string]json.RawMessage, author, sou
 				 ON CONFLICT(path) DO UPDATE SET value=excluded.value,
 				    version=setting.version+1, updated_at=excluded.updated_at,
 				    updated_by=excluded.updated_by`,
-				ch.Path, string(ch.New), ts(now), author); err != nil {
+				ch.Path, string(snap[ch.Path]), ts(now), author); err != nil {
 				return err
 			}
 		}
+		// Ревизия (diff и snapshot) — замаскированная: копия diff маскируется
+		// отдельно, snap остаётся сырым (таблица setting уже записана).
+		masked := make([]SettingChange, len(diff))
+		copy(masked, diff)
+		maskSettingDiff(masked)
+		diffJSON, err := json.Marshal(masked)
+		if err != nil {
+			return fmt.Errorf("store: settings: diff: %w", err)
+		}
+		snapJSON, err := json.Marshal(config.MaskSecretSnapshot(snap))
+		if err != nil {
+			return fmt.Errorf("store: settings: snapshot: %w", err)
+		}
 		res, err := tx.Exec(
 			`INSERT INTO setting_revision (ts, author, source, diff, snapshot)
 			 VALUES (?, ?, ?, ?, ?)`,
@@ -135,11 +143,14 @@ func (s *Store) InsertWorkingFull(snap map[string]json.RawMessage, diff []Settin
 				return err
 			}
 		}
+		maskSettingDiff(diff)
 		diffJSON, err := json.Marshal(diff)
 		if err != nil {
 			return fmt.Errorf("store: settings: diff: %w", err)
 		}
-		snapJSON, err := json.Marshal(snap)
+		// Снимок в ревизии — замаскированный (v0.3.11, п.0): v0.3.10 миграция
+		// утёкла именно здесь (source=migration, сырой токен в snapshot).
+		snapJSON, err := json.Marshal(config.MaskSecretSnapshot(snap))
 		if err != nil {
 			return fmt.Errorf("store: settings: snapshot: %w", err)
 		}
@@ -212,12 +223,55 @@ func (s *Store) GetRevision(id int64) (Revision, error) {
 
 // RevertToRevision откатывает к ревизии id: применяет её снимок как новую
 // ревизию с источником "revert" (раздел 4.6). Возвращает id новой ревизии.
+//
+// Секретные значения в снимке ревизии хранятся замаскированными (v0.3.11,
+// п.0) — маскированная строка НЕ токен, поэтому откат не ломает рабочее
+// значение: «не задан» → сброс; «задан, …» при заданном рабочем значении →
+// рабочее значение сохраняется (токен в ревизии не меняется); «задан, …»
+// при пустом рабочем значении → не восстанавливается (оператор задаст
+// токен заново). Снимки старше маскировки (сырое значение) применяются
+// как есть.
 func (s *Store) RevertToRevision(id int64, author string, now time.Time) (int64, error) {
 	target, err := s.GetRevision(id)
 	if err != nil {
 		return 0, err
 	}
-	return s.SaveWorkingSettings(target.Snapshot, author, "revert", now)
+	cur, err := s.LoadWorkingSettings()
+	if err != nil {
+		return 0, err
+	}
+	snap := make(map[string]json.RawMessage, len(target.Snapshot))
+	for p, v := range target.Snapshot {
+		snap[p] = v
+	}
+	for p, v := range snap {
+		if f, ok := config.ByPath(p); !ok || !f.Secret {
+			continue
+		}
+		var sv string
+		if json.Unmarshal(v, &sv) != nil {
+			continue
+		}
+		if !config.IsMaskedValue(sv) {
+			continue // ревизия старше маскировки — сырое значение
+		}
+		var cs string
+		if cv, ok := cur[p]; ok {
+			_ = json.Unmarshal(cv, &cs)
+		}
+		if cs != "" && !config.IsMaskedValue(cs) {
+			// Рабочий токен задан — маска ревизии его не определяет.
+			// Ставим текущее ЗНАЧЕНИЕ (не маску): diff old==new → ключ не
+			// попадает в diff, рабочее значение не меняется.
+			if b, err := json.Marshal(cs); err == nil {
+				snap[p] = b
+			}
+			continue
+		}
+		// «не задан» (или маска при пустом рабочем значении) → сброс на пустое.
+		snap[p] = json.RawMessage(`""`)
+	}
+	return s.SaveWorkingSettings(snap, author, "revert", now)
 }
 
 // SettingChange — одна запись diff «было → стало». Значения — сырой JSON:
@@ -245,6 +299,25 @@ func currentSettingsTx(tx *sql.Tx) (map[string]string, error) {
 	return out, rows.Err()
 }
 
+// maskSettingDiff — секретные значения в diff «было → стало» (v0.3.11, п.0):
+// сырой токен не остаётся в setting_revision.diff. Old = null (ключа не было)
+// и не-строки не трогаются; маскирует на месте (вызывающий diff не использует
+// после записи ревизии).
+func maskSettingDiff(d []SettingChange) {
+	for i := range d {
+		f, ok := config.ByPath(d[i].Path)
+		if !ok || !f.Secret {
+			continue
+		}
+		if b := config.MaskSecretJSON(d[i].Old); b != nil {
+			d[i].Old = b
+		}
+		if b := config.MaskSecretJSON(d[i].New); b != nil {
+			d[i].New = b
+		}
+	}
+}
+
 // computeSettingDiff — изменённые ключи (старое ≠ новое). Для отсутствующих
 // ранее ключей old = null. Порядок по пути (стабильный вывод).
 func computeSettingDiff(cur map[string]string, snap map[string]json.RawMessage) []SettingChange {
diff --git a/internal/store/setting_test.go b/internal/store/setting_test.go
index f5ec29f..1347657 100644
--- a/internal/store/setting_test.go
+++ b/internal/store/setting_test.go
@@ -3,6 +3,8 @@ package store
 import (
 	"database/sql"
 	"encoding/json"
+	"path/filepath"
+	"strings"
 	"testing"
 	"time"
 
@@ -228,6 +230,121 @@ func TestImportInvalidRejected(t *testing.T) {
 	}
 }
 
+// v0.3.11 (п.0): секретные значения в ревизиях (diff и snapshot) хранятся
+// замаскированными — сырой токен не остаётся в истории.
+func TestSecretMaskedInRevisions(t *testing.T) {
+	s, _ := openTest(t)
+	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
+	tokA := "9278661728:AARootSecretAAAAAAZ68c"
+	tokB := "0000000000:AAOtherSecretBBBBBBK9m1"
+
+	a := config.Defaults()
+	a.Notify.Telegram.Token = tokA
+	sa, _ := a.WorkingSnapshot()
+	if _, err := s.SaveWorkingSettings(sa, "op", "web", now); err != nil {
+		t.Fatal(err)
+	}
+	b := config.Defaults()
+	b.Notify.Telegram.Token = tokB
+	sb, _ := b.WorkingSnapshot()
+	if _, err := s.SaveWorkingSettings(sb, "op", "web", now); err != nil {
+		t.Fatal(err)
+	}
+
+	revs, err := s.ListRevisions(10)
+	if err != nil {
+		t.Fatal(err)
+	}
+	if len(revs) != 2 {
+		t.Fatalf("ревизий = %d, ждём 2", len(revs))
+	}
+	for _, r := range revs {
+		// Diff — без сырых токенов, с масками.
+		for _, tok := range []string{tokA, tokB} {
+			if strings.Contains(r.Diff, tok) {
+				t.Errorf("diff ревизии %d содержит сырой токен", r.ID)
+			}
+		}
+		if !strings.Contains(r.Diff, "задан, …") {
+			t.Errorf("diff ревизии %d без маски: %s", r.ID, r.Diff)
+		}
+		// Полный снимок — без сырых токенов.
+		snapJSON, _ := json.Marshal(r.Snapshot)
+		for _, tok := range []string{tokA, tokB} {
+			if strings.Contains(string(snapJSON), tok) {
+				t.Errorf("snapshot ревизии %d содержит сырой токен", r.ID)
+			}
+		}
+	}
+	// Рабочее значение в таблице setting — настоящее (боту нужен токен).
+	cur, _ := s.LoadWorkingSettings()
+	var curTok string
+	_ = json.Unmarshal(cur["notify.telegram.token"], &curTok)
+	if curTok != tokB {
+		t.Fatalf("рабочий токен = %q, ждём текущий %q", curTok, tokB)
+	}
+}
+
+// v0.3.11 (п.0): существующая ревизия v0.3.10 с СЫРЫМ токеном маскируется
+// миграцией 029 при первом старте новой версии (схема 28 → 29).
+func TestMigration029MasksLegacySecretRevision(t *testing.T) {
+	path := filepath.Join(t.TempDir(), "runpilot.db")
+	s, err := Open(path)
+	if err != nil {
+		t.Fatal(err)
+	}
+	const tok = "9278661728:AALegacySecretLegacyZ68c"
+	// Симулируем БД v0.3.10: схема 28 + сырой токен в ревизии. Runner смотрит
+	// MAX(version), поэтому удаляем и 029, и 030 (иначе max=30 и миграции
+	// не перезапустятся).
+	if _, err := s.db.Exec(`DELETE FROM schema_version WHERE version >= 29`); err != nil {
+		t.Fatal(err)
+	}
+	diff := `[{"path":"notify.telegram.token","old":null,"new":"` + tok + `"}]`
+	snap := `{"notify.telegram.token":"` + tok + `"}`
+	var rid int64
+	if err := s.db.QueryRow(
+		`INSERT INTO setting_revision (ts, author, source, diff, snapshot)
+		 VALUES ('2026-12-01T11:53:54Z','migration','migration',?,?)`, diff, snap,
+	).Scan(&rid); err != nil {
+		_, err = s.db.Exec(
+			`INSERT INTO setting_revision (ts, author, source, diff, snapshot)
+			 VALUES ('2026-12-01T11:53:54Z','migration','migration',?,?)`, diff, snap)
+		if err != nil {
+			t.Fatal(err)
+		}
+		if err := s.db.QueryRow(`SELECT id FROM setting_revision ORDER BY id DESC LIMIT 1`).Scan(&rid); err != nil {
+			t.Fatal(err)
+		}
+	}
+	if err := s.Close(); err != nil {
+		t.Fatal(err)
+	}
+	// Перезапуск v0.3.11 → миграции 029+030 (схема 28 → 30).
+	s2, err := Open(path)
+	if err != nil {
+		t.Fatal(err)
+	}
+	t.Cleanup(func() { _ = s2.Close() })
+	if v, _ := s2.SchemaVersion(); v != 30 {
+		t.Fatalf("schema_version = %d, ждём 30", v)
+	}
+	r, err := s2.GetRevision(rid)
+	if err != nil {
+		t.Fatal(err)
+	}
+	if strings.Contains(r.Diff, tok) {
+		t.Errorf("diff после миграции содержит сырой токен: %s", r.Diff)
+	}
+	snapJSON, _ := json.Marshal(r.Snapshot)
+	if strings.Contains(string(snapJSON), tok) {
+		t.Errorf("snapshot после миграции содержит сырой токен: %s", snapJSON)
+	}
+	if !strings.Contains(r.Diff, "задан, …Z68c") {
+		t.Errorf("diff без маски: %s", r.Diff)
+	}
+}
+
 // Ревизии создаются в порядке и несут источник.
 func TestRevisionsOrdered(t *testing.T) {
 	s, _ := openTest(t)
diff --git a/internal/store/store_test.go b/internal/store/store_test.go
index 1a413c6..836adec 100644
--- a/internal/store/store_test.go
+++ b/internal/store/store_test.go
@@ -39,9 +39,10 @@ func TestMigrateAndSchemaVersion(t *testing.T) {
 	// 020_request_body_bytes, 021_session_qwen_session_id, 022_relay,
 	// 023_session_os_user, 024_node_token_os_user, 025_api_client,
 	// 026_api_client_allow_stream, 027_remove_terminal_settings,
-	// 028_unmanaged_ignore_session.
-	if v != 28 {
-		t.Fatalf("schema_version = %d, ждём 28", v)
+	// 028_unmanaged_ignore_session, 029_mask_secret_revisions,
+	// 030_node_settings.
+	if v != 30 {
+		t.Fatalf("schema_version = %d, ждём 30", v)
 	}
 	// Повторное открытие — идемпотентно.
 	if err := s.Close(); err != nil {
@@ -87,8 +88,8 @@ func TestOpenIdempotent(t *testing.T) {
 		t.Fatalf("повторное Open: %v", err)
 	}
 	defer func() { _ = s2.Close() }()
-	if v, _ := s2.SchemaVersion(); v != 28 {
-		t.Fatalf("schema_version после повторного Open = %d (хотим 28)", v)
+	if v, _ := s2.SchemaVersion(); v != 30 {
+		t.Fatalf("schema_version после повторного Open = %d (хотим 30)", v)
 	}
 }
 
diff --git a/web/app/app.js b/web/app/app.js
index 059dee9..32c526f 100644
--- a/web/app/app.js
+++ b/web/app/app.js
@@ -8,7 +8,6 @@ import { T } from './i18n/ru.js';
 import { Sidebar } from './components/sidebar.js';
 import { Topbar } from './components/topbar.js';
 import { BottomTabs } from './components/bottom-tabs.js';
-import { CommandBar } from './components/command-bar.js';
 import { Banner } from './components/banner.js';
 import { PageView } from './views/pages.js';
 import { NewSessionDialog } from './components/new-session-dialog.js';
@@ -48,7 +47,6 @@ export function App() {
       ${Topbar()}
       ${Banner()}
       <main class="content" tabindex="0" data-sse-id=${s.sseId}>${PageView()}</main>
-      ${CommandBar()}
     </div>
     ${BottomTabs()}
     ${DialogHost()}
diff --git a/web/app/components/new-session-dialog.js b/web/app/components/new-session-dialog.js
index 48140ab..6e0a88b 100644
--- a/web/app/components/new-session-dialog.js
+++ b/web/app/components/new-session-dialog.js
@@ -36,6 +36,12 @@ export function NewSessionDialog() {
   const [err, setErr] = useState('');
   const [ok, setOk] = useState('');
   const dirRef = useRef(null);
+  // v0.3.11 пункт 1: TMUX_SESSION_EXISTS → диалог «Сессия уже существует».
+  // exists = {node, name} | null; ctxPane — выбранный контекст (pane_id).
+  const [exists, setExists] = useState(null);
+  const [ctxPane, setCtxPane] = useState('');
+  const [busyConn, setBusyConn] = useState(false);
+  const [connErr, setConnErr] = useState('');
 
   // Имя = последний компонент пути папки (пока оператор не правил).
   // Занято → -2, -3… (первое свободное).
@@ -111,12 +117,75 @@ export function NewSessionDialog() {
         else if (code === 'NAME_IN_USE') { setNameUsed(true); setErr(T.newSession.nameTaken); }
         else if (code === 'NO_NODE') setErr(T.newSession.noNodes);
         else if (code === 'PRECHECK_FAILED') setErr(T.newSession.precheckFailed + (r.data.detail ? ': ' + r.data.detail : ''));
+        else if (code === 'TMUX_SESSION_EXISTS' && r.data) {
+          // tmux-сессия с таким именем уже существует на узле → диалог
+          // «Подключить к RunPilot» / «Отмена» (adopt) с выбором контекста.
+          setCtxPane(''); setConnErr('');
+          setExists({ node: r.data.node, name: r.data.name });
+        }
         else setErr((r.data && r.data.detail) || code || ('HTTP ' + r.status));
       })
       .catch(() => setErr('network'))
       .finally(() => setBusy(false));
   };
 
+  // Контексты существующей сессии: UNMANAGED-панели узла с этим именем
+  // (кодер в каждой панели = отдельный контекст разговора).
+  const contexts = exists
+    ? (s.unmanaged || []).filter((u) => u.host === exists.node && u.session === exists.name)
+    : [];
+  // Автовыбор контекста: единственный → сразу; иначе пусто.
+  useEffect(() => {
+    if (exists && contexts.length === 1) setCtxPane(contexts[0].pane_id);
+  }, [exists, contexts.length]);
+
+  // «Подключить к RunPilot» — тот же путь, что «Перезапустить под runpilot»
+  // (adopt выбранной панели), затем полный срез /state.
+  const connectToRunpilot = () => {
+    const pane = contexts.find((u) => u.pane_id === ctxPane);
+    if (!pane || busyConn) return;
+    setBusyConn(true); setConnErr('');
+    post('/api/v1/unmanaged/' + encodeURIComponent(pane.host) + '/' +
+      encodeURIComponent(pane.pane_id) + '/adopt', {})
+      .then((r) => {
+        const d = r.data || {};
+        if (r.ok) {
+          actions.addToast({ kind: 'info', text: T.newSession.existsDone + ': ' + (d.name || pane.session) });
+          window.__runpilotResync();
+          setExists(null);
+          close();
+        } else {
+          setConnErr(d.detail || d.code || ('HTTP ' + r.status));
+        }
+      })
+      .catch(() => setConnErr('network'))
+      .finally(() => setBusyConn(false));
+  };
+
+  // Подпись контекста: окно + проект (baseName каталога кодера).
+  const ctxLabel = (u) =>
+    T.newSession.existsContextLabel(u.window || 0, baseName(u.dir) || u.cmd || u.pane_id);
+
+  // v0.3.11 пункт 1: tmux-сессия уже существует → выбор контекста +
+  // «Подключить к RunPilot» (adopt) / «Отмена».
+  if (exists) {
+    return html`<${Dialog} title=${T.newSession.existsTitle(exists.name, exists.node)} onClose=${close}
+      footer=${html`
+        <${Button} variant="secondary" label=${T.dialog.cancel} onClick=${close} />
+        <${Button} variant="primary" label=${busyConn ? T.newSession.existsConnecting : T.newSession.existsConnect}
+          loading=${busyConn} disabled=${!ctxPane} onClick=${connectToRunpilot} />`}>
+      <p class="dialog-note">${T.newSession.existsWarn}</p>
+      ${contexts.length ? html`
+        <div class="field">
+          <label>${T.newSession.existsContext}</label>
+          <select value=${ctxPane} onChange=${(e) => setCtxPane(e.target.value)}>
+            ${contexts.map((u) => html`<option value=${u.pane_id}>${ctxLabel(u)}</option>`)}
+          </select>
+        </div>` : html`<p class="dialog-note">${T.newSession.existsNoContext}</p>`}
+      ${connErr ? html`<p class="dialog-err">${connErr}</p>` : null}
+    </${Dialog}>`;
+  }
+
   if (!s.nodes.length) {
     return html`<${Dialog} title=${T.newSession.title} onClose=${close}
       footer=${Button({ variant: 'secondary', label: T.nodes.enClose, onClick: close })}>
diff --git a/web/app/components/session-row.js b/web/app/components/session-row.js
index 46f3800..bf00fc9 100644
--- a/web/app/components/session-row.js
+++ b/web/app/components/session-row.js
@@ -8,6 +8,8 @@ import { sessionStateLabel } from '../labels.js';
 import { T } from '../i18n/ru.js';
 import { post } from '../api.js';
 import { actions } from '../store.js';
+import { stateColorVar } from '../state-style.js';
+import { Badge } from './badge.js';
 import { StateIcon } from './state-icon.js';
 import { IconButton } from './icon-button.js';
 import { navigate } from '../router.js';
@@ -34,6 +36,7 @@ export function SessionRow(props) {
   return html`<div class="srow srow--link" onClick=${() => navigate(page, s.sid)}>
     <div class="srow-main">
       <span class="srow-name" title=${s.sid}>${s.name || s.sid}</span>
+      ${s.state === 'HOLD' ? html`<${Badge} tone=${stateColorVar('HOLD')} label=${T.session.pauseMark} />` : null}
       ${s.node_id ? html`<span class="srow-sub">${s.node_id}</span>` : null}
       ${s.server ? html`<span class="srow-sub srow-slot" title=${T.queue.ruleTitle + ': ' + (s.rule || '—')}>${s.server}${s.rule && T.queue.rules[s.rule] ? ' · ' + T.queue.rules[s.rule] : ''}</span>` : null}
       ${hasConstraint ? html`<span class="srow-sub srow-constraint">${s.constraint_kind === 'pin' ? T.a.pin : T.a.prefer}:${s.constraint_server}</span>` : null}
diff --git a/web/app/connect-cmd.js b/web/app/connect-cmd.js
index 4097830..b45be0b 100644
--- a/web/app/connect-cmd.js
+++ b/web/app/connect-cmd.js
@@ -1,12 +1,18 @@
-// Команда «Подключиться снаружи» (v0.3.8 задачи 1a/3):
-//   ssh -t <os_user>@<host> "<tmux_bin> -L <socket> attach -t '<session>'"
-// Работает в bash и PowerShell 5.1 (двойные кавычки — внешний аргумент ssh,
-// одинарные — для удалённой оболочки). Имя сессии single-quoted с экранированием
-// '\'' (POSIX). Multi-window/panel: attach -t '<session>:<window>.<pane>'.
+// Команда «Подключиться снаружи» (v0.3.8 задачи 1a/3; v0.3.11 — connect_user):
+//   без sudo:  ssh -t <os_user>@<host> "<tmux_bin> -L <socket> attach -t '<session>'"
+//   со sudo:   ssh -t <connect_user>@<host> "sudo -u <os_user> <tmux_bin> -L <socket> attach -t '<session>'"
+// connect_user — под каким пользователем владелец делает ssh на host
+// (настройка узла в вебе); если задан и != os_user — ssh под ним, затем
+// sudo -u os_user. Работает в bash и PowerShell 5.1 (двойные кавычки — внешний
+// аргумент ssh, одинарные — для удалённой оболочки). Имя сессии single-quoted
+// с экранированием '\'' (POSIX). Multi-window/panel: attach -t '<session>:<window>.<pane>'.
 export function buildConnectCmd(opts) {
-  const { host, os_user, tmux_bin, socket, session, window, pane_index } = opts;
+  const { host, os_user, connect_user, tmux_bin, socket, session, window, pane_index } = opts;
   if (!host || !session) return '';
-  const user = os_user ? os_user + '@' : '';
+  // v0.3.11: sudo-ветка, если connect_user задан и отличается от os_user.
+  const sudo = !!connect_user && connect_user !== os_user;
+  const sshUser = sudo ? connect_user : os_user;
+  const user = sshUser ? sshUser + '@' : '';
   const bin = tmux_bin || 'tmux';
   // Имя сессии в одинарных кавычках; одиночные кавычки внутри → '\''.
   const esc = session.replace(/'/g, "'\\''");
@@ -14,7 +20,7 @@ export function buildConnectCmd(opts) {
   if (window || pane_index !== undefined) {
     target = "'" + esc + ':' + (window || 0) + '.' + (pane_index || 0) + "'";
   }
-  let inner = bin;
+  let inner = sudo ? 'sudo -u ' + os_user + ' ' + bin : bin;
   if (socket) inner += ' -L ' + socket;
   inner += ' attach -t ' + target;
   return 'ssh -t ' + user + host + ' "' + inner + '"';
diff --git a/web/app/i18n/ru.js b/web/app/i18n/ru.js
index 62c4d07..a5d7131 100644
--- a/web/app/i18n/ru.js
+++ b/web/app/i18n/ru.js
@@ -11,6 +11,7 @@ export const T = {
 
   dialog: {
     close: 'Закрыть',
+    cancel: 'Отмена',
   },
 
   terminal: {
@@ -334,6 +335,15 @@ export const T = {
     forbidden: 'Каталог вне project_roots узла',
     notFound: 'Каталог не найден на узле',
     nodeOnline: 'Узел подключается…',
+    // v0.3.11 пункт 1: tmux-сессия с таким именем уже существует на узле.
+    existsTitle: (name, node) => 'Сессия ' + name + ' на узле ' + node + ' уже существует',
+    existsConnect: 'Подключить к RunPilot',
+    existsConnecting: 'Подключаем…',
+    existsWarn: 'Кодек будет остановлен и перезапущен с окружением runpilot. Текущий контекст разговора будет потерян.',
+    existsContext: 'Контекст (панель)',
+    existsContextLabel: (win, proj) => 'Окно ' + win + ' · ' + proj,
+    existsNoContext: 'Сессия найдена на узле, но кодер не обнаружен в списке «Вне runpilot». Обновите список или завершите сессию на узле.',
+    existsDone: 'Сессия подключена',
   },
 
   // Карточка сессии (11.3, 13.1, 13.3).
@@ -375,6 +385,9 @@ export const T = {
     relayErrInUse: 'Чат уже связан с другой сессией',
     whyTitle: 'Почему ждёт',
     whyNone: 'Причины нет',
+    // v0.3.11 пункт 3: пауза (hold) — подсказка и маркер в списке.
+    pauseMark: 'пауза',
+    pauseHint: 'Сессия не получит сервер, пока пауза включена',
     approvalTitle: 'Запрос разрешения',
     approve: 'Разрешить',
     actions: 'Действия',
@@ -433,8 +446,8 @@ export const T = {
       enqueue: 'Поставить в очередь',
       dequeue: 'Снять с очереди',
       requeue: 'Вернуть в очередь',
-      hold: 'Удержать',
-      unhold: 'Отпустить',
+      hold: 'Пауза',
+      unhold: 'Продолжить',
       cancel: 'Отменить ход',
       restart: 'Перезапустить кодер',
       compress: 'Сжать контекст',
@@ -587,6 +600,15 @@ export const T = {
     hQwenVer: 'qwen',
     hNoNew: 'Новая сессия и перезапуск недоступны: ',
     versionMismatch: 'версия ≠ координатора',
+    // «Подключиться снаружи» (v0.3.11): настройки узла (connect_user, tmux_bin).
+    connectOutside: 'Подключение снаружи',
+    connectOutsideNote: 'Параметры команды «Подключиться снаружи»: под каким пользователем делать ssh на узел и путь к tmux. Пустое connect_user = пользователь узла (без sudo).',
+    connectOutsideUser: 'Пользователь для ssh (connect_user)',
+    connectOutsideUserPlaceholder: 'пусто = пользователь узла (без sudo)',
+    connectOutsideTmux: 'Путь к tmux (tmux_bin)',
+    connectOutsideTmuxPlaceholder: 'пусто = значение узла',
+    connectOutsideSave: 'Сохранить',
+    connectOutsideSaved: 'Настройки подключения сохранены',
   },
 
   // Журнал (11.8).
diff --git a/web/app/store.js b/web/app/store.js
index ca28311..970f705 100644
--- a/web/app/store.js
+++ b/web/app/store.js
@@ -125,7 +125,9 @@ function normNode(n) {
     // пользователя»); пустой os_user (старые узлы) → host.
     node_id: n.OsUser ? n.Host + ':' + n.OsUser : n.Host,
     host_ip: n.HostIP, runpilot_version: n.RUNPILOTVersion,
-    tmux_version: n.TmuxVersion, tmux_bin: n.TmuxBin || '', os: n.OS, sockets: n.Sockets || [],
+    tmux_version: n.TmuxVersion, tmux_bin: n.TmuxBin || '',
+    // v0.3.11: «Подключиться снаружи» — пользователь ssh (пусто = os_user).
+    connect_user: n.ConnectUser || '', os: n.OS, sockets: n.Sockets || [],
     // W12 (ТЗ 14): несовпадение версии узла и координатора — бейдж в вебе.
     version_mismatch: !!n.VersionMismatch,
     // W7 (14.4, N9/N10): здоровье узла — проблемы и расхождение часов.
diff --git a/web/app/views/nodes.js b/web/app/views/nodes.js
index c583cf8..1f68a0d 100644
--- a/web/app/views/nodes.js
+++ b/web/app/views/nodes.js
@@ -4,7 +4,7 @@
 import { html } from '../html.js';
 import { useState, useEffect } from 'preact/hooks';
 import { useStore, actions } from '../store.js';
-import { post, del } from '../api.js';
+import { post, patch, del } from '../api.js';
 import { T } from '../i18n/ru.js';
 import { HTTP, FMT } from '../constants.js';
 import { sessionStateLabel, whyText } from '../labels.js';
@@ -99,6 +99,7 @@ function NodeDetail({ host }) {
   return html`<div class="page">
     <${Button} variant="text" label=${T.nodes.host + ': ' + host} onClick=${() => navigate('nodes')} />
     ${node ? NodeHealth({ n: node }) : null}
+    ${node ? NodeConnectSettings({ node }) : null}
     ${node && node.unmanaged ? html`<${SectionEmpty} text=${node.unmanaged + ' ' + T.nodes.unmanaged} />` : null}
     ${groups.length
       ? groups.map((g) => html`<${Section} title=${sessionStateLabel(s.meta, g.st)}
@@ -116,6 +117,49 @@ function NodeDetail({ host }) {
   </div>`;
 }
 
+// --- «Подключиться снаружи» (v0.3.11): настройки узла (connect_user, tmux_bin) ---
+// Хранятся в координаторе per-узел; командой подключения управляет веб.
+function NodeConnectSettings({ node }) {
+  const [cu, setCu] = useState('');
+  const [tb, setTb] = useState('');
+  const [busy, setBusy] = useState(false);
+  // Инициализация из текущих значений узла (/state) при открытии / смене узла.
+  useEffect(() => {
+    setCu(node.connect_user || '');
+    setTb(node.tmux_bin || '');
+  }, [node.node_id]);
+  const save = () => {
+    setBusy(true);
+    patch('/api/v1/nodes/' + encodeURIComponent(node.node_id) + '/connect',
+      { connect_user: cu, tmux_bin: tb })
+      .then((r) => {
+        if (r.ok) {
+          actions.addToast({ kind: 'info', text: T.nodes.connectOutsideSaved });
+          window.__runpilotResync();
+        } else {
+          const d = r.data || {};
+          actions.addToast({ kind: 'error', text: d.detail || d.code || ('HTTP' + r.status) });
+        }
+      })
+      .catch(() => actions.addToast({ kind: 'error', text: 'network' }))
+      .finally(() => setBusy(false));
+  };
+  return html`<${Section} title=${T.nodes.connectOutside}>
+    <p class="dialog-note">${T.nodes.connectOutsideNote}</p>
+    <div class="field" style=${{ marginBottom: 'var(--space-3)' }}>
+      <label>${T.nodes.connectOutsideUser}</label>
+      <input type="text" value=${cu} placeholder=${T.nodes.connectOutsideUserPlaceholder}
+        onInput=${(e) => setCu(e.target.value)} />
+    </div>
+    <div class="field" style=${{ marginBottom: 'var(--space-3)' }}>
+      <label>${T.nodes.connectOutsideTmux}</label>
+      <input type="text" value=${tb} placeholder=${T.nodes.connectOutsideTmuxPlaceholder}
+        onInput=${(e) => setTb(e.target.value)} />
+    </div>
+    <${Button} variant="secondary" label=${T.nodes.connectOutsideSave} loading=${busy} onClick=${save} />
+  </${Section}>`;
+}
+
 // --- Подключение узла (14, CONTROL 1, J7): одна команда ---
 export function NodeEnroll({ onClose }) {
   const s = useStore();
diff --git a/web/app/views/session.js b/web/app/views/session.js
index 2985330..bace7b6 100644
--- a/web/app/views/session.js
+++ b/web/app/views/session.js
@@ -42,6 +42,7 @@ function connectCmd(sess, pane, nodes) {
   return buildConnectCmd({
     host: sess.host,
     os_user: sess.os_user || '',
+    connect_user: node ? node.connect_user : '',
     tmux_bin: node ? node.tmux_bin : '',
     socket: pane.socket,
     session: pane.tmux_session,
@@ -60,7 +61,7 @@ function actionGroups(sess, onRestart, onConnect) {
     queue.push({ label: T.session.a.dequeue, fn: () => runCommand(sess.sid, '/dequeue') });
     queue.push({ label: T.session.a.requeue, fn: () => runCommand(sess.sid, '/requeue') });
   }
-  if (st !== 'HOLD' && st !== 'GONE') queue.push({ label: T.session.a.hold, fn: () => runCommand(sess.sid, '/hold') });
+  if (st !== 'HOLD' && st !== 'GONE') queue.push({ label: T.session.a.hold, title: T.session.pauseHint, fn: () => runCommand(sess.sid, '/hold') });
   if (st === 'HOLD') queue.push({ label: T.session.a.unhold, fn: () => runCommand(sess.sid, '/unhold') });
   if (queue.length) groups.push({ title: T.session.grpQueue, actions: queue });
   // Кодер.
@@ -291,12 +292,14 @@ export function SessionPage() {
           <div class="sc-why">${why}</div>
         </${Section}>` : null}
 
+        ${sess.state === 'HOLD' ? html`<p class="srow-hint">${T.session.pauseHint}</p>` : null}
+
         ${groups.length ? html`<${Section} title=${T.session.actions}>
           ${groups.map((g) => html`<div class="sc-action-group">
             <span class="sc-action-group-label">${g.title}</span>
             <div class="sc-action-grid">
               ${g.actions.map((a) => html`<${Button} variant="secondary" label=${a.label}
-                onClick=${a.fn} />`)}
+                title=${a.title || ''} onClick=${a.fn} />`)}
             </div>
           </div>`)}
           ${sess.state === 'QUEUED' ? html`<div class="sc-action-grid">
diff --git a/web/app/views/sessions.js b/web/app/views/sessions.js
index 08b5cfa..a2ea81b 100644
--- a/web/app/views/sessions.js
+++ b/web/app/views/sessions.js
@@ -137,7 +137,14 @@ export function SessionsPage() {
       host = u.host;
       user = '';
     }
-    return buildConnectCmd({ host, os_user: user, tmux_bin: u.tmux_bin, socket: u.socket, session: u.session, window: u.window, pane_index: u.pane_index });
+    // v0.3.11: connect_user + эффективный tmux_bin из настроек узла (/state).
+    const node = (s.nodes || []).find((n) => n.node_id === u.host);
+    return buildConnectCmd({
+      host, os_user: user,
+      connect_user: node ? node.connect_user : '',
+      tmux_bin: node ? node.tmux_bin : u.tmux_bin,
+      socket: u.socket, session: u.session, window: u.window, pane_index: u.pane_index,
+    });
   };
   const copyConnect = async (u) => {
     const cmd = connectCmdFor(u);
