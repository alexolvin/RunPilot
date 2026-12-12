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
