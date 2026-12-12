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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"runpilot/internal/proto"
)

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