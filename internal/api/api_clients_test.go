package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"

	"runpilot/internal/model"
	"runpilot/internal/store"
)

// TestDeleteClientNoPseudoSession — v0.3.8 задача 5b: удаление клиента
// удаляет и его псевдо-сессию (api:<name>); сирот «Клиент не найден» больше нет.
func TestDeleteClientNoPseudoSession(t *testing.T) {
	ts, st, _, _ := unmanagedTestServer(t)
	// Создать клиента.
	body, _ := json.Marshal(map[string]string{"name": "deploycheck"})
	resp, err := http.Post(ts.URL+"/api/v1/api-clients", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("create client: %d %s", resp.StatusCode, raw)
	}
	// Псевдо-сессия (как после первого запроса шлюза, gateway/api.go).
	if err := st.EnsureAPISession("deploycheck", model.ClassBatch); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetSession(store.APISessionSID("deploycheck")); err != nil {
		t.Fatalf("псевдо-сессия не создана: %v", err)
	}
	// Удалить клиента.
	req, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/v1/api-clients/deploycheck", nil)
	dresp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	dresp.Body.Close()
	if dresp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete client: %d", dresp.StatusCode)
	}
	// Псевдо-сессия удалена вместе с клиентом.
	if _, err := st.GetSession(store.APISessionSID("deploycheck")); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("псевдо-сессия осталась после удаления клиента: %v", err)
	}
}

// TestCreateClientStreamDefault — владелец 2026-12-16: при создании
// API-шлюза стриминг включён по умолчанию (allow_stream не передано →
// true). Явное значение в теле запроса переопределяет значение по
// умолчанию.
func TestCreateClientStreamDefault(t *testing.T) {
	ts, _, _, _ := unmanagedTestServer(t)

	create := func(name, extra string) ApiClientView {
		resp, err := http.Post(ts.URL+"/api/v1/api-clients", "application/json",
			bytes.NewReader([]byte(`{"name":"`+name+`"`+extra+`}`)))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("create client: %d %s", resp.StatusCode, raw)
		}
		gresp, err := http.Get(ts.URL + "/api/v1/api-clients/" + name)
		if err != nil {
			t.Fatal(err)
		}
		gaw, _ := io.ReadAll(gresp.Body)
		gresp.Body.Close()
		if gresp.StatusCode != http.StatusOK {
			t.Fatalf("get client: %d %s", gresp.StatusCode, gaw)
		}
		var v ApiClientView
		if err := json.Unmarshal(gaw, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}

	if v := create("stream-default", ""); !v.AllowStream {
		t.Fatal("allow_stream без поля: want true, got false")
	}
	if v := create("stream-off", `, "allow_stream": false`); v.AllowStream {
		t.Fatal("allow_stream=false: want false, got true")
	}
	if v := create("stream-on", `, "allow_stream": true`); !v.AllowStream {
		t.Fatal("allow_stream=true: want true, got false")
	}
}
