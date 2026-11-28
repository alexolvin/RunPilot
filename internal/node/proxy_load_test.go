package node

// proxy_load (v0.3.0 этап 3): разбор лога прокси и выключатель телеметрии.
// Строка лога: `{time} {ip} model=<alias> {METHOD} {path} {status}`.

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/proto"
	"runpilot/profiles"
)

// now — фиксированный момент для теста.
func now(t *testing.T) time.Time {
	t.Helper()
	return time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
}

func at(t *testing.T, secAgo int) string {
	return now(t).Add(-time.Duration(secAgo) * time.Second).Format(time.RFC3339)
}

// TestParseProxyAccessLog — alias'ы из model=, window, model=- исключён,
// список сортирован, в-flight = число уникальных alias'ов в окне.
func TestParseProxyAccessLog(t *testing.T) {
	tt := now(t)
	window := 60 * time.Second
	// 2 свежих запроса qwencoder, 1 свежий botboss, 1 проба model=-,
	// 1 запрос qwencoder вне окна (120 с назад) — не учитывается.
	data := at(t, 5) + " 100.1.2.3 model=qwencoder POST /v1/chat/completions 200\n" +
		at(t, 10) + " 100.1.2.4 model=qwencoder POST /v1/chat/completions 200\n" +
		at(t, 3) + " 100.1.2.5 model=botboss POST /v1/chat/completions 200\n" +
		at(t, 2) + " 127.0.0.1 model=- GET /health 200\n" +
		at(t, 120) + " 100.1.2.3 model=qwencoder POST /v1/chat/completions 200\n"

	inFlight, tenants := parseProxyAccessLog([]byte(data), tt, window)
	if inFlight != 2 {
		t.Fatalf("in_flight = %d, хочу 2 (qwencoder, botboss)", inFlight)
	}
	want := []string{"botboss", "qwencoder"}
	if len(tenants) != 2 || tenants[0] != want[0] || tenants[1] != want[1] {
		t.Fatalf("tenants = %v, хочу %v (сортировано, без -)", tenants, want)
	}
}

// TestParseProxyAccessLogEmpty — пустой лог и лог только из проб → пусто.
func TestParseProxyAccessLogEmpty(t *testing.T) {
	tt := now(t)
	if in, ten := parseProxyAccessLog([]byte(""), tt, 60*time.Second); in != 0 || len(ten) != 0 {
		t.Fatalf("пустой лог: in=%d ten=%v, хочу пусто", in, ten)
	}
	onlyProbes := at(t, 1) + " 127.0.0.1 model=- GET /health 200\n" +
		at(t, 2) + " 127.0.0.1 model=- GET /v1/models 200\n"
	if in, ten := parseProxyAccessLog([]byte(onlyProbes), tt, 60*time.Second); in != 0 || len(ten) != 0 {
		t.Fatalf("только пробы: in=%d ten=%v, хочу пусто", in, ten)
	}
}

// TestParseProxyAccessLogBadTime — не-RFC3339 время первой колонки → считаем
// запрос свежим (в окне).
func TestParseProxyAccessLogBadTime(t *testing.T) {
	tt := now(t)
	data := "not-a-time 100.1.2.3 model=qwencoder POST /v1/chat/completions 200\n"
	in, ten := parseProxyAccessLog([]byte(data), tt, 60*time.Second)
	if in != 1 || len(ten) != 1 || ten[0] != "qwencoder" {
		t.Fatalf("bad time: in=%d ten=%v, хочу in=1 ten=[qwencoder]", in, ten)
	}
}

// newProxyNode — узел с заданными node.proxy_access_log / node.proxy_server.
func newProxyNode(t *testing.T, log, server string) *Node {
	t.Helper()
	cfg := config.Defaults()
	cfg.Node.ProxyAccessLog = log
	cfg.Node.ProxyServer = server
	prof, err := profiles.LoadEmbeddedQwen()
	if err != nil {
		t.Fatal(err)
	}
	n, err := New(cfg, prof, &fakeExec{}, clock.NewReal(),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestProxyLoadEnabled — выключено без log или без server.
func TestProxyLoadEnabled(t *testing.T) {
	cases := []struct {
		log, server string
		want        bool
	}{
		{"", "", false},
		{"/var/log/vllm-gate/access.log", "", false},
		{"", "vzu5", false},
		{"/var/log/vllm-gate/access.log", "vzu5", true},
	}
	for _, c := range cases {
		n := newProxyNode(t, c.log, c.server)
		if got := n.ProxyLoadEnabled(); got != c.want {
			t.Errorf("ProxyLoadEnabled(log=%q, server=%q) = %v, хочу %v",
				c.log, c.server, got, c.want)
		}
	}
}

// TestRunProxyLoadLoop — бэнч на фейковом прокси: узел читает хвост лога и
// шлёт KindProxyLoad{server, in_flight, tenants}. Фейковый прокси = файл лога;
// HTTP (/metrics, /health) узел НЕ трогает — активность пробы не смещается.
func TestRunProxyLoadLoop(t *testing.T) {
	tt := time.Now()
	line := func(secAgo int, alias, method, path string) string {
		return tt.Add(-time.Duration(secAgo) * time.Second).Format(time.RFC3339) +
			" 100.1.2.3 model=" + alias + " " + method + " " + path + " 200\n"
	}
	logPath := filepath.Join(t.TempDir(), "access.log")
	data := line(5, "qwencoder", "POST", "/v1/chat/completions") +
		line(8, "botboss", "POST", "/v1/chat/completions") +
		line(2, "-", "GET", "/health") + // проба — не абонент
		line(90, "qwencoder", "POST", "/v1/chat/completions") // вне окна 60 с
	if err := os.WriteFile(logPath, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Defaults()
	cfg.Node.ProxyAccessLog = logPath
	cfg.Node.ProxyServer = "vzu5"
	cfg.Node.ProxyWindowSec = 60
	cfg.Node.ScanIntervalSec = 60 // второй цикл за время теста не успевает
	prof, err := profiles.LoadEmbeddedQwen()
	if err != nil {
		t.Fatal(err)
	}
	n, err := New(cfg, prof, &fakeExec{}, clock.NewReal(),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan proto.Msg, 4)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- n.RunProxyLoad(ctx, func(m proto.Msg) error { ch <- m; return nil })
	}()
	t.Cleanup(func() { cancel(); <-done })

	select {
	case m := <-ch:
		if m.Type != proto.KindProxyLoad {
			t.Fatalf("type = %s, хочу proxy_load", m.Type)
		}
		if m.Server != "vzu5" {
			t.Fatalf("server = %q, хочу vzu5", m.Server)
		}
		if m.InFlight != 2 {
			t.Fatalf("in_flight = %d, хочу 2 (qwencoder, botboss)", m.InFlight)
		}
		want := []string{"botboss", "qwencoder"}
		if len(m.Tenants) != 2 || m.Tenants[0] != want[0] || m.Tenants[1] != want[1] {
			t.Fatalf("tenants = %v, хочу %v", m.Tenants, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("proxy_load не получен")
	}
}
