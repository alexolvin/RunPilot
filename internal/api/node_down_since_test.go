package api

// v0.3.68 (ТЗ 1.10): GET /api/v1/state и GET /api/v1/sessions несут время
// потери связи узла сессии (node_down_since) — подпись «Узел недоступен
// с ЧЧ:ММ» в вебе берётся из состояния узла (scheduler.nodeDown), а не из
// записи сессии. Узел на связи — поля нет; обрыв — поле у сессий узла
// (в том числе HOLD — «на паузе»); возврат узла — поле исчезает.

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"runpilot/internal/model"
)

// stateNodeDown — карта sid → значение node_down_since (string) по срезе
// URL; отсутствующее поле в карту не попадает. /state — объект с ключом
// sessions; /sessions — голый массив (обе формы разбираются).
func stateNodeDown(t *testing.T, url string) map[string]string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v (%s)", url, err, raw)
	}
	var rows []any
	switch v := doc.(type) {
	case map[string]any:
		rows, _ = v["sessions"].([]any)
	case []any:
		rows = v
	}
	out := map[string]string{}
	for _, r := range rows {
		s, _ := r.(map[string]any)
		if s == nil {
			continue
		}
		sidv, _ := s["SID"].(string)
		if sidv == "" {
			sidv, _ = s["sid"].(string)
		}
		if v, ok := s["node_down_since"].(string); ok {
			out[sidv] = v
		}
	}
	return out
}

func TestStateNodeDownSince(t *testing.T) {
	ts, st, srv, _ := unmanagedTestServer(t)
	// ND1 — HOLD («на паузе») на узле h1; ND2 — IDLE на узле h2 (контроль).
	seedSession(t, st, "ND1", "nd-one", "h1", model.SessionHold)
	seedSession(t, st, "ND2", "nd-two", "h2", model.SessionIdle)

	stateURL := ts.URL + "/api/v1/state"
	sessionsURL := ts.URL + "/api/v1/sessions"

	// До обрыва: времени потери нет ни у одной сессии.
	if m := stateNodeDown(t, stateURL); len(m) != 0 {
		t.Fatalf("до обрыва: node_down_since не должно быть: %v", m)
	}

	// Обрыв узла h1: время потери — у сессии h1 (в том числе HOLD),
	// у сессии h2 поля нет.
	srv.NodeLost("h1")
	m := stateNodeDown(t, stateURL)
	v, ok := m["ND1"]
	if !ok {
		t.Fatalf("ND1 (узел h1): нет node_down_since после обрыва: %v", m)
	}
	if _, err := time.Parse(time.RFC3339, v); err != nil {
		t.Fatalf("ND1: node_down_since=%q — не RFC3339: %v", v, err)
	}
	if v2, ok2 := m["ND2"]; ok2 {
		t.Fatalf("ND2 (узел h2 на связи): node_down_since=%q, хочу отсутствие", v2)
	}

	// /api/v1/sessions — то же поле (SessionView общий для эндпоинтов).
	ms := stateNodeDown(t, sessionsURL)
	if vs, ok := ms["ND1"]; !ok || vs != v {
		t.Fatalf("/sessions ND1: node_down_since=%q (ok=%v), хочу %q", vs, ok, v)
	}
	if v2, ok2 := ms["ND2"]; ok2 {
		t.Fatalf("/sessions ND2: node_down_since=%q, хочу отсутствие", v2)
	}

	// Возврат узла h1: время потери снято — подпись исчезает.
	srv.NodeSeen("h1")
	if m := stateNodeDown(t, stateURL); len(m) != 0 {
		t.Fatalf("после возврата узла: node_down_since не должно быть: %v", m)
	}
}
