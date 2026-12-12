package gateway

// Ошибки апстрима на стриминговом API-пути (владелец 2026-12-11: провайдер
// возвращал «400 + ERR_CONTENT_LENGTH_MISMATCH»). Апстрим отвечает не SSE
// (JSON + Content-Length): тело не содержит «\n\n» и застревало в
// pending-буфере streamingWriter, пока заголовок Content-Length уже ушёл
// клиенту — клиент получал укороченное тело. Не-SSE ответ (ошибка любого
// статуса, 2xx не-SSE) должен доходить до клиента целиком; 5xx с телом
// длиннее faultBodyLimit — в согласованном с Content-Length префиксе.
//
// Запуск: go test -run TestAPIStreamUpstreamError ./internal/gateway/

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/store"
)

// apiStreamPostErr — POST /v1/chat/completions с ошибкой чтения тела
// (рвётся на несовпадении Content-Length и фактических байт).
func apiStreamPostErr(gwURL, key, body string) (int, string, error) {
	req, _ := http.NewRequest(http.MethodPost, gwURL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	b, rerr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, string(b), rerr
}

func TestAPIStreamUpstreamError(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(filepath.Join(t.TempDir(), "runpilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	fake := newAPIStreamFakeLLM("srv-model")
	defer fake.Close()

	cfg := config.Defaults()
	cfg.Servers = []config.Server{apiE2ESrvCfg("a", 10, 1, fake.URL)}
	cfg.Gateway.MaxInflight = 256

	clk := clock.NewReal()
	gw, err := NewGateway(cfg, st, clk, log)
	if err != nil {
		t.Fatal(err)
	}
	gwSrv := httptest.NewServer(gw.Handler())
	defer gwSrv.Close()

	key, err := st.CreateApiClient(store.ApiClient{
		Name: "streamer", Enabled: true, MaxHoldSec: 3, StickyIdleSec: 0, AgingSec: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := st.GetApiClient("streamer")
	c.AllowStream = true
	if _, err := st.SetApiClient(c); err != nil {
		t.Fatal(err)
	}

	// --- f1: апстрим 400 JSON (не SSE) на stream-запрос → тело клиенту
	// целиком (без разрыва чтения). ---
	t.Log("=== f1: апстрим 400 JSON на stream-запрос ===")
	fake.setErr(http.StatusBadRequest, `{"error":{"message":"bad messages","type":"invalid_request_error"}}`)
	code, body, rerr := apiStreamPostErr(gwSrv.URL, key, `{"model":"any","stream":true}`)
	fake.setErr(0, "")
	t.Logf("f1.status=%d body=%q rerr=%v", code, body, rerr)
	if rerr != nil {
		t.Fatalf("f1: чтение тела апстрим-ошибки не должно рваться: %v", rerr)
	}
	if code != http.StatusBadRequest || !strings.Contains(body, "bad messages") {
		t.Fatalf("f1: хочу 400 с телом апстрима, получил %d %q", code, body)
	}

	// --- f2: апстрим 500 с телом длиннее faultBodyLimit на stream-запрос →
	// клиент получает согласованные с Content-Length байты (префикс). ---
	t.Log("=== f2: апстрим 500 длинное тело, stream ===")
	long := `{"error":{"message":"` + strings.Repeat("x", 2*faultBodyLimit) + `"}}`
	fake.setErr(http.StatusInternalServerError, long)
	code, body, rerr = apiStreamPostErr(gwSrv.URL, key, `{"model":"any","stream":true}`)
	fake.setErr(0, "")
	t.Logf("f2.status=%d len(body)=%d rerr=%v", code, len(body), rerr)
	if rerr != nil {
		t.Fatalf("f2: чтение 500-тела не должно рваться: %v", rerr)
	}
	if code != http.StatusInternalServerError || len(body) != faultBodyLimit {
		t.Fatalf("f2: хочу 500 с префиксом %d байт, получил %d, len=%d",
			faultBodyLimit, code, len(body))
	}

	// --- f3: non-streaming + апстрим 500 длинное тело → буферный путь
	// отдаёт согласованное тело (Content-Length обновляется под префикс). ---
	t.Log("=== f3: апстрим 500 длинное тело, non-streaming ===")
	fake.setErr(http.StatusInternalServerError, long)
	code, body, rerr = apiStreamPostErr(gwSrv.URL, key, `{"model":"any","max_tokens":10}`)
	fake.setErr(0, "")
	t.Logf("f3.status=%d len(body)=%d rerr=%v", code, len(body), rerr)
	if rerr != nil {
		t.Fatalf("f3: чтение 500-тела не должно рваться: %v", rerr)
	}
	if code != http.StatusInternalServerError || len(body) != faultBodyLimit {
		t.Fatalf("f3: хочу 500 с префиксом %d байт, получил %d, len=%d",
			faultBodyLimit, code, len(body))
	}
	t.Log("=== готово ===")
}
