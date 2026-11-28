package gateway

// Совместимость шлюза с прозрачным TCP-форвардером (ТЗ перенос 3p14→vzu5-wall).
//
// На 3p14 остаётся user-юнит runpilot-gw-forward (socat): старый адрес шлюза
// http://100.124.155.106:8787 прозрачно ведёт в шлюз на vzu5-wall. Уже
// запущенные кодеры (без перезапуска) и MoxHome (без правки конфига) ходят
// через него. Прозрачный прокси передаёт путь/заголовки/тело byte-for-byte,
// поэтому идентификация сессии в шлюзе обязана работать ТАК ЖЕ, как напрямую:
//   - API-клиент — по Bearer-ключу (MoxHome: sid=api:<name>);
//   - кодер — по пути /s/<sid> + сверка host_ip (remoteIP == sess.HostIP).
//
// Тест поднимает реальный шлюз и прозрачный TCP-форвардер перед ним и
// доказывает: запрос напрямую и запрос через форвардер идентифицируются
// одинаково (200, дошли до апстрима, та же псевдо-сессия; чужой ключ — 401).

import (
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"testing"

	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/store"
	"runpilot/internal/testutil/fakellm"
)

// startForwarder — прозрачный TCP-форвардер (аналог socat TCP-LISTEN→TCP):
// каждый принятый коннект пайпится в target byte-for-byte. Возвращает
// http://127.0.0.1:<port> — адрес, по которому ходит «старый» клиент.
//
// Принятые коннекты отслеживаются и закрываются при cleanup: HTTP-клиент
// держит keep-alive, и без явного закрытия piper-горутинные бы оставались
// живыми (idle io.Copy) и мешали timing-тестам пакета под -race.
func startForwarder(t *testing.T, targetURL string) string {
	t.Helper()
	u, err := url.Parse(targetURL)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
			go pipeForward(c, u.Host)
		}
	}()
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	})
	return "http://" + ln.Addr().String()
}

func pipeForward(c net.Conn, target string) {
	u, err := net.Dial("tcp", target)
	if err != nil {
		_ = c.Close()
		return
	}
	defer func() { _ = c.Close() }()
	defer func() { _ = u.Close() }()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(u, c); _ = u.Close(); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, u); _ = c.Close(); done <- struct{}{} }()
	<-done
}

// TestForwardIdentical — идентификация сессии напрямую == через форвардер.
func TestForwardIdentical(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	t.Setenv("RP_FORWARD_KEY", "secret")
	st, _, ts := testEnv(t, []config.Server{srvCfg("s1", 10, 2, a.URL, "RP_FORWARD_KEY")})

	body := chatBody("srv-model", `"max_tokens":10`)

	// --- API-клиент (идентификация по Bearer-ключу, кейс MoxHome) ---
	key, err := st.CreateApiClient(store.ApiClient{Name: "moxhome", Class: model.ClassNormal, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if code, _, _ := apiE2EPost(ts.URL, key, body); code != http.StatusOK {
		t.Fatalf("прямой запрос: expected 200, got %d", code)
	}
	if code, _, _ := apiE2EPost(startForwarder(t, ts.URL), key, body); code != http.StatusOK {
		t.Fatalf("запрос через форвардер: expected 200 (идентичная идентификация), got %d", code)
	}
	// Чужой ключ через форвардер — 401: идентификация по ключу активна,
	// форвардер не «пропускает всё подряд».
	if code, _, _ := apiE2EPost(startForwarder(t, ts.URL), "rp_wrongkey0000000000000000000000000000000000000000000000000000000000", body); code != http.StatusUnauthorized {
		t.Fatalf("чужой ключ через форвардер: expected 401, got %d", code)
	}
	if got := a.Requests(); got != 2 {
		t.Fatalf("апстрим-запросы = %d, want 2 (прямой + через форвардер)", got)
	}

	// --- кодер (идентификация по пути /s/<sid> + host_ip) ---
	sid := mkSession(t, st, model.SessionIdle) // HostIP=127.0.0.1
	if resp, _ := postJSON(t, ts.URL+"/s/"+sid+"/v1/chat/completions", body); resp.StatusCode != http.StatusOK {
		t.Fatalf("кодер прямой: expected 200, got %d", resp.StatusCode)
	}
	if resp, _ := postJSON(t, startForwarder(t, ts.URL)+"/s/"+sid+"/v1/chat/completions", body); resp.StatusCode != http.StatusOK {
		t.Fatalf("кодер через форвардер: expected 200 (идентичная идентификация), got %d", resp.StatusCode)
	}
	if got := a.Requests(); got != 4 {
		t.Fatalf("апстрим-запросы = %d, want 4 (2 API + 2 кодера)", got)
	}
}
