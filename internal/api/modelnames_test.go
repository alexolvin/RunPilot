package api

// Схема имён моделей v2 (владелец 2026-12-12): гарантия создания —
// session.model обязано входить в model_aliases достижимых серверов
// (spawn/run: весь пул; pin — только пин-сервер). Пустой список сервера =
// «принимает любое имя»; пустая модель сессии допустима всегда (глобальный
// алиас). Отказ — 400 MODEL_NOT_ALLOWED с пояснением (кто отклонил / что
// допустимо). PATCH model_aliases меняет guarantee на лету.

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/store"
	"runpilot/profiles"
)

// testServerWithProfile — testServer + профиль qwen с env-шаблонами прода
// (OPENAI_MODEL из {{.ModelAlias}}): для проверки трансляции модели сессии в
// respawn-окружение (v0.3.35).
func testServerWithProfile(t *testing.T) (*httptest.Server, *store.Store, *Hub) {
	t.Helper()
	dbDir := t.TempDir()
	st, err := store.Open(filepath.Join(dbDir, "runpilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Defaults()
	clk := clock.NewReal()
	hub := NewHub(clk)
	srv := NewServer(cfg, st, hub, clk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.SetProfile(&profiles.Qwen{Env: map[string]string{
		"OPENAI_BASE_URL": "{{.Gateway}}/s/{{.SID}}/v1",
		"OPENAI_API_KEY":  "runpilot",
		"OPENAI_MODEL":    "{{.ModelAlias}}",
		"RUNPILOT_SID":    "{{.SID}}",
	}})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, st, hub
}

// createSrv — POST /api/v1/servers: сервер с заданным списком ModelAliases
// (nil = пустой список = «принимает любое имя»).
func createSrv(t *testing.T, ts *httptest.Server, name string, aliases []string) {
	t.Helper()
	body := map[string]any{
		"Name":  name,
		"Slots": 1,
		"Upstreams": map[string]any{
			"OpenAI": map[string]any{"URL": "http://127.0.0.1:9", "Model": "inner-model"},
		},
	}
	if aliases != nil {
		body["ModelAliases"] = aliases
	}
	status, m := doJSON(t, "POST", ts.URL+"/api/v1/servers", body)
	if status != http.StatusCreated {
		t.Fatalf("создание сервера %s: %d %v", name, status, m)
	}
}

// spawn: чужое имя отклоняется (400 MODEL_NOT_ALLOWED, сессия не создаётся);
// имя из списка — 201 + session.model персистится; пустая модель — 201 +
// model = ""; pin сверяется только с пин-сервером; несуществующий pin —
// отказ «не найден».
func TestSpawnModelGuarantee(t *testing.T) {
	ts, st, hub := testServer(t)
	addFakeNode(t, hub, "n1", proto.ResSpawned, "%0")
	createSrv(t, ts, "srv-a", []string{"qwen4-27b"})
	createSrv(t, ts, "srv-b", nil)

	spawn := func(name, model, pin string) (int, map[string]string) {
		t.Helper()
		body := map[string]any{"name": name, "dir": "/tmp/p"}
		if model != "" {
			body["model"] = model
		}
		if pin != "" {
			body["pin"] = pin
		}
		return doJSON(t, "POST", ts.URL+"/api/v1/sessions/spawn", body)
	}

	// a) Чужое имя → 400 MODEL_NOT_ALLOWED; пояснение — сервер-отклонитель
	// и само имя; сессия не создаётся.
	status, m := spawn("g1", "stale", "")
	if status != http.StatusBadRequest || m["code"] != "MODEL_NOT_ALLOWED" {
		t.Fatalf("a: %d %v", status, m)
	}
	if !strings.Contains(m["detail"], "srv-a") || !strings.Contains(m["detail"], "stale") {
		t.Fatalf("a: detail без отклонителя/имени: %q", m["detail"])
	}
	if live, err := st.FindLiveByName("g1"); err == nil && live.SID != "" {
		t.Error("a: сессия не должна быть создана")
	}

	// b) Имя из списка → 201 + session.model персистится.
	status, m = spawn("g2", "qwen4-27b", "")
	if status != http.StatusCreated {
		t.Fatalf("b: %d %v", status, m)
	}
	rec, err := st.GetSession(m["sid"])
	if err != nil || rec.Model != "qwen4-27b" {
		t.Fatalf("b: session.model = %q, %v", rec.Model, err)
	}

	// c) Пустая модель → 201, model = "" (глобальный алиас).
	status, m = spawn("g3", "", "")
	if status != http.StatusCreated {
		t.Fatalf("c: %d %v", status, m)
	}
	rec, err = st.GetSession(m["sid"])
	if err != nil || rec.Model != "" {
		t.Fatalf("c: session.model = %q, %v", rec.Model, err)
	}

	// d) Pin на сервер без списка («принимает любое имя») — чужое имя ок.
	status, m = spawn("g4", "whatever", "srv-b")
	if status != http.StatusCreated {
		t.Fatalf("d: %d %v", status, m)
	}

	// e) Pin на сервер со списком — чужое имя → 400; пояснение со списком
	// допустимых имён.
	status, m = spawn("g5", "whatever", "srv-a")
	if status != http.StatusBadRequest || m["code"] != "MODEL_NOT_ALLOWED" {
		t.Fatalf("e: %d %v", status, m)
	}
	if !strings.Contains(m["detail"], "qwen4-27b") {
		t.Fatalf("e: detail без допустимых имён: %q", m["detail"])
	}

	// f) Pin на несуществующий сервер → 400 («не найден»).
	status, m = spawn("g6", "whatever", "ghost")
	if status != http.StatusBadRequest || m["code"] != "MODEL_NOT_ALLOWED" ||
		!strings.Contains(m["detail"], "ghost") {
		t.Fatalf("f: %d %v", status, m)
	}
}

// run: та же гарантия создания (400 MODEL_NOT_ALLOWED; разрешённое имя —
// 201 + session.model персистится).
func TestRunModelGuarantee(t *testing.T) {
	ts, st, _ := testServer(t)
	createSrv(t, ts, "srv-a", []string{"qwen4-27b"})

	run := func(name, model string) (int, map[string]string) {
		t.Helper()
		body := map[string]any{"name": name, "host": "h1", "host_ip": "127.0.0.1", "profile": "qwen"}
		if model != "" {
			body["model"] = model
		}
		return doJSON(t, "POST", ts.URL+"/api/v1/run", body)
	}

	status, m := run("r1", "stale")
	if status != http.StatusBadRequest || m["code"] != "MODEL_NOT_ALLOWED" {
		t.Fatalf("a: %d %v", status, m)
	}
	if live, err := st.FindLiveByName("r1"); err == nil && live.SID != "" {
		t.Error("a: сессия не должна быть создана")
	}
	status, m = run("r2", "qwen4-27b")
	if status != http.StatusCreated {
		t.Fatalf("b: %d %v", status, m)
	}
	rec, err := st.GetSession(m["sid"])
	if err != nil || rec.Model != "qwen4-27b" {
		t.Fatalf("b: session.model = %q, %v", rec.Model, err)
	}
}

// v0.3.34: PATCH /sessions/{t} {model} — та же гарантия, что при создании:
// разрешённое имя → 200 + session.model персистится; чужое → 400
// MODEL_NOT_ALLOWED (прежнее значение сохраняется); пустое → сброс на
// глобальный алиас; pin-сессия сверяется только с пин-сервером. PATCH только
// модели не трогает связь с проектом (relay).
func TestPatchSessionModelGuarantee(t *testing.T) {
	ts, st, hub := testServer(t)
	addFakeNode(t, hub, "n1", proto.ResSpawned, "%0")
	createSrv(t, ts, "srv-a", []string{"qwen4-27b"})
	createSrv(t, ts, "srv-b", nil)

	spawn := func(name, pin string) string {
		t.Helper()
		body := map[string]any{"name": name, "dir": "/tmp/p"}
		if pin != "" {
			body["pin"] = pin
		}
		status, m := doJSON(t, "POST", ts.URL+"/api/v1/sessions/spawn", body)
		if status != http.StatusCreated {
			t.Fatalf("spawn %s: %d %v", name, status, m)
		}
		return m["sid"]
	}
	patchModel := func(sid, model string) (int, map[string]string) {
		t.Helper()
		return doJSON(t, "PATCH", ts.URL+"/api/v1/sessions/"+sid,
			map[string]any{"model": model})
	}

	// a) Разрешённое имя → 200 + персист; relay не тронут.
	sidA := spawn("m1", "")
	if status, m := patchModel(sidA, "qwen4-27b"); status != http.StatusOK {
		t.Fatalf("a: %d %v", status, m)
	}
	rec, err := st.GetSession(sidA)
	if err != nil || rec.Model != "qwen4-27b" {
		t.Fatalf("a: session.model = %q, %v", rec.Model, err)
	}
	_, raw := doRaw(t, "GET", ts.URL+"/api/v1/sessions/"+sidA+"/relay", nil)
	var stt relayStatus
	if err := json.Unmarshal(raw, &stt); err != nil {
		t.Fatalf("a: GET relay: %v", err)
	}
	if stt.Linked {
		t.Fatalf("a: PATCH модели не должен трогать relay: %+v", stt)
	}

	// b) Чужое имя → 400 MODEL_NOT_ALLOWED; прежнее значение сохраняется.
	status, m := patchModel(sidA, "stale")
	if status != http.StatusBadRequest || m["code"] != "MODEL_NOT_ALLOWED" {
		t.Fatalf("b: %d %v", status, m)
	}
	rec, err = st.GetSession(sidA)
	if err != nil || rec.Model != "qwen4-27b" {
		t.Fatalf("b: модель не должна меняться: %q, %v", rec.Model, err)
	}

	// c) Пустое имя → 200 + сброс на глобальный алиас.
	if status, m := patchModel(sidA, ""); status != http.StatusOK {
		t.Fatalf("c: %d %v", status, m)
	}
	rec, err = st.GetSession(sidA)
	if err != nil || rec.Model != "" {
		t.Fatalf("c: session.model = %q, %v", rec.Model, err)
	}

	// d) Pin на srv-a (список): чужое имя отклоняется, разрешённое — ок.
	sidB := spawn("m2", "srv-a")
	if status, m := patchModel(sidB, "whatever"); status != http.StatusBadRequest ||
		m["code"] != "MODEL_NOT_ALLOWED" {
		t.Fatalf("d: %d %v", status, m)
	}
	if status, m := patchModel(sidB, "qwen4-27b"); status != http.StatusOK {
		t.Fatalf("d: %d %v", status, m)
	}

	// e) Pin на srv-b («принимает любое имя») — чужое имя допустимо.
	sidC := spawn("m3", "srv-b")
	if status, m := patchModel(sidC, "whatever"); status != http.StatusOK {
		t.Fatalf("e: %d %v", status, m)
	}
}

// v0.3.35: PATCH /sessions/{t} {model} транслирует модель в IDE: IDLE-сессия
// с панелью → 200 restart:"ok" и узел получает respawn со свежим OPENAI_MODEL
// и resume-аргументом; занятая сессия → restart:"busy", модель персистится,
// respawn НЕ отправлен; без панели → restart:"no-pane"; отказ гарантии → 400,
// без сохранения и без respawn.
func TestPatchSessionModelRestartsCoder(t *testing.T) {
	ts, st, hub := testServerWithProfile(t)
	createSrv(t, ts, "srv-a", []string{"qwen4-27b"})
	createSrv(t, ts, "srv-b", nil)

	patchModel := func(sid, name string) (int, map[string]string) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"model": name})
		if err != nil {
			t.Fatal(err)
		}
		status, raw := doRaw(t, "PATCH", ts.URL+"/api/v1/sessions/"+sid, data)
		var m map[string]string
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("PATCH %s: разбор ответа %v (%s)", sid, err, raw)
		}
		return status, m
	}

	// a) IDLE + панель → restart:"ok"; respawn со свежим env и --resume.
	idleConn := &respawnReplyConn{hub: hub}
	hub.Register(&NodeInfo{Host: "big", HostIP: "127.0.0.1", Conn: idleConn})
	if err := st.CreateSession(store.SessionRecord{
		SID: "RM1", Name: "rm-idle", Host: "big", PaneID: "%0",
		Profile: "qwen", Kind: "PANE", State: model.SessionIdle,
		StateChangedAt: time.Now(), QwenSessionID: "aaaa-bbbb",
	}); err != nil {
		t.Fatal(err)
	}
	status, m := patchModel("RM1", "qwen4-27b")
	if status != http.StatusOK || m["restart"] != "ok" {
		t.Fatalf("a: %d %v", status, m)
	}
	rec, err := st.GetSession("RM1")
	if err != nil || rec.Model != "qwen4-27b" {
		t.Fatalf("a: session.model = %q, %v", rec.Model, err)
	}
	msg, ok := idleConn.last()
	if !ok || msg.Type != proto.KindRespawn {
		t.Fatalf("a: узел не получил respawn: %+v", msg)
	}
	if msg.Env["OPENAI_MODEL"] != "qwen4-27b" {
		t.Errorf("a: OPENAI_MODEL = %q, хочу qwen4-27b", msg.Env["OPENAI_MODEL"])
	}
	if msg.QwenSessionID != "aaaa-bbbb" {
		t.Errorf("a: контекст не сохранён: QwenSessionID = %q", msg.QwenSessionID)
	}

	// b) Занятая сессия → restart:"busy"; модель персистится, respawn нет.
	busyConn := &respawnReplyConn{hub: hub}
	hub.Register(&NodeInfo{Host: "busy", HostIP: "127.0.0.1", Conn: busyConn})
	if err := st.CreateSession(store.SessionRecord{
		SID: "RM2", Name: "rm-busy", Host: "busy", PaneID: "%1",
		Profile: "qwen", Kind: "PANE", State: model.SessionRunning,
		StateChangedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	status, m = patchModel("RM2", "qwen4-27b")
	if status != http.StatusOK || m["restart"] != "busy" {
		t.Fatalf("b: %d %v", status, m)
	}
	rec, err = st.GetSession("RM2")
	if err != nil || rec.Model != "qwen4-27b" {
		t.Fatalf("b: модель должна персиститься: %q, %v", rec.Model, err)
	}
	if _, sent := busyConn.last(); sent {
		t.Error("b: занятая сессия не должна получать respawn")
	}

	// c) Нет панели → restart:"no-pane".
	if err := st.CreateSession(store.SessionRecord{
		SID: "RM3", Name: "rm-nopane", Profile: "qwen", Kind: "PANE",
		State: model.SessionIdle, StateChangedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	status, m = patchModel("RM3", "qwen4-27b")
	if status != http.StatusOK || m["restart"] != "no-pane" {
		t.Fatalf("c: %d %v", status, m)
	}

	// d) Отказ гарантии → 400; без сохранения и без respawn.
	rejectConn := &respawnReplyConn{hub: hub}
	hub.Register(&NodeInfo{Host: "rej", HostIP: "127.0.0.1", Conn: rejectConn})
	if err := st.CreateSession(store.SessionRecord{
		SID: "RM4", Name: "rm-reject", Host: "rej", PaneID: "%2",
		Profile: "qwen", Kind: "PANE", State: model.SessionIdle,
		StateChangedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	status, m = patchModel("RM4", "stale")
	if status != http.StatusBadRequest || m["code"] != "MODEL_NOT_ALLOWED" {
		t.Fatalf("d: %d %v", status, m)
	}
	rec, err = st.GetSession("RM4")
	if err != nil || rec.Model != "" {
		t.Fatalf("d: модель не должна меняться: %q, %v", rec.Model, err)
	}
	if _, sent := rejectConn.last(); sent {
		t.Error("d: отказанный патч не должен получать respawn")
	}
}

// PATCH model_aliases меняет guarantee на лету: до патча (пустой список)
// любое имя; после — чужое отклоняется; GET /servers/<name> отдаёт список.
func TestServerPatchModelAliasesGuarantee(t *testing.T) {
	ts, _, hub := testServer(t)
	addFakeNode(t, hub, "n1", proto.ResSpawned, "%0")
	createSrv(t, ts, "srv-a", nil)

	spawn := func(name, model string) (int, map[string]string) {
		t.Helper()
		return doJSON(t, "POST", ts.URL+"/api/v1/sessions/spawn",
			map[string]any{"name": name, "dir": "/tmp/p", "model": model})
	}

	// a) До патча — пустой список = «принимает любое имя».
	if status, m := spawn("p1", "whatever"); status != http.StatusCreated {
		t.Fatalf("a: %d %v", status, m)
	}

	// b) PATCH model_aliases → 200; пробелы обрезаются.
	status, m := doJSON(t, "PATCH", ts.URL+"/api/v1/servers/srv-a",
		map[string]any{"model_aliases": []string{" qwen4-27b ", ""}})
	if status != http.StatusOK {
		t.Fatalf("b: %d %v", status, m)
	}
	resp, err := http.Get(ts.URL + "/api/v1/servers/srv-a")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("b: GET сервер: %v (%s)", err, raw)
	}
	list, _ := cfg["ModelAliases"].([]any)
	if len(list) != 1 || list[0] != "qwen4-27b" {
		t.Fatalf("b: GET ModelAliases = %v", cfg["ModelAliases"])
	}

	// c) После патча — чужое имя отклоняется; имя из списка — 201.
	if status, m := spawn("p2", "whatever"); status != http.StatusBadRequest ||
		m["code"] != "MODEL_NOT_ALLOWED" {
		t.Fatalf("c: %d %v", status, m)
	}
	if status, m := spawn("p3", "qwen4-27b"); status != http.StatusCreated {
		t.Fatalf("c: %d %v", status, m)
	}
}

// PATCH model_display_name — отображаемое имя для /v1/models (владелец
// 2026-12-16): пробелы по краям обрезаются; поле не передано — значение
// сохраняется; пустая строка — выключить. GET /servers/<name> раскрывает
// поле (PascalCase-конфиг).
func TestServerPatchModelDisplayName(t *testing.T) {
	ts, _, hub := testServer(t)
	addFakeNode(t, hub, "n1", proto.ResSpawned, "%0")
	createSrv(t, ts, "srv-a", nil)

	getDisp := func() string {
		t.Helper()
		resp, err := http.Get(ts.URL + "/api/v1/servers/srv-a")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var cfg map[string]any
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatalf("GET сервер: %v (%s)", err, raw)
		}
		dn, _ := cfg["ModelDisplayName"].(string)
		return dn
	}

	// a) PATCH с пробелами — значение обрезано; GET раскрывает.
	if status, m := doJSON(t, "PATCH", ts.URL+"/api/v1/servers/srv-a",
		map[string]any{"model_display_name": " Qwen4-35B-A3B (RP) "}); status != http.StatusOK {
		t.Fatalf("a: %d %v", status, m)
	}
	if dn := getDisp(); dn != "Qwen4-35B-A3B (RP)" {
		t.Fatalf("a: ModelDisplayName = %q", dn)
	}

	// b) Патч без поля — значение сохраняется.
	if status, m := doJSON(t, "PATCH", ts.URL+"/api/v1/servers/srv-a",
		map[string]any{"slots": 2}); status != http.StatusOK {
		t.Fatalf("b: %d %v", status, m)
	}
	if dn := getDisp(); dn != "Qwen4-35B-A3B (RP)" {
		t.Fatalf("b: ModelDisplayName = %q", dn)
	}

	// c) Пустая строка — выключить.
	if status, m := doJSON(t, "PATCH", ts.URL+"/api/v1/servers/srv-a",
		map[string]any{"model_display_name": ""}); status != http.StatusOK {
		t.Fatalf("c: %d %v", status, m)
	}
	if dn := getDisp(); dn != "" {
		t.Fatalf("c: ModelDisplayName = %q", dn)
	}
}
