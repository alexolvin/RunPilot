package node

// proxy_load (v0.3.1): in_flight/external из /metrics, tenants из access.log.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
// список сортирован. В v0.3.1 parseProxyAccessLog возвращает только tenants
// (в-flight из /metrics, не из лога).
func TestParseProxyAccessLog(t *testing.T) {
	tt := now(t)
	window := 60 * time.Second
	data := at(t, 5) + " 100.1.2.3 model=qwencoder POST /v1/chat/completions 200\n" +
		at(t, 10) + " 100.1.2.4 model=qwencoder POST /v1/chat/completions 200\n" +
		at(t, 3) + " 100.1.2.5 model=botboss POST /v1/chat/completions 200\n" +
		at(t, 2) + " 127.0.0.1 model=- GET /health 200\n" +
		at(t, 120) + " 100.1.2.3 model=qwencoder POST /v1/chat/completions 200\n"

	_, tenants := parseProxyAccessLog([]byte(data), tt, window)
	want := []string{"botboss", "qwencoder"}
	if len(tenants) != 2 || tenants[0] != want[0] || tenants[1] != want[1] {
		t.Fatalf("tenants = %v, хочу %v (сортировано, без -)", tenants, want)
	}
}

// TestParseProxyAccessLogEmpty — пустой лог и лог только из проб → пусто.
func TestParseProxyAccessLogEmpty(t *testing.T) {
	tt := now(t)
	if _, ten := parseProxyAccessLog([]byte(""), tt, 60*time.Second); len(ten) != 0 {
		t.Fatalf("пустой лог: ten=%v, хочу пусто", ten)
	}
	onlyProbes := at(t, 1) + " 127.0.0.1 model=- GET /health 200\n" +
		at(t, 2) + " 127.0.0.1 model=- GET /v1/models 200\n"
	if _, ten := parseProxyAccessLog([]byte(onlyProbes), tt, 60*time.Second); len(ten) != 0 {
		t.Fatalf("только пробы: ten=%v, хочу пусто", ten)
	}
}

// TestParseProxyAccessLogBadTime — не-RFC3339 время первой колонки → считаем
// запрос свежим (в окне).
func TestParseProxyAccessLogBadTime(t *testing.T) {
	tt := now(t)
	data := "not-a-time 100.1.2.3 model=qwencoder POST /v1/chat/completions 200\n"
	_, ten := parseProxyAccessLog([]byte(data), tt, 60*time.Second)
	if len(ten) != 1 || ten[0] != "qwencoder" {
		t.Fatalf("bad time: ten=%v, хочу [qwencoder]", ten)
	}
}

// newProxyNode — узел с заданными proxy-настройками.
func newProxyNode(t *testing.T, metricsURL, log, server string) *Node {
	t.Helper()
	cfg := config.Defaults()
	cfg.Node.ProxyMetricsURL = metricsURL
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

// TestProxyLoadEnabled — выключено без (metrics ИЛИ log) или без server.
func TestProxyLoadEnabled(t *testing.T) {
	cases := []struct {
		name        string
		metricsURL  string
		log         string
		server      string
		want        bool
	}{
		{"none", "", "", "", false},
		{"log-no-server", "", "/var/log/vllm-gate/access.log", "", false},
		{"metrics-no-server", "http://127.0.0.1:8004/metrics", "", "", false},
		{"metrics+server", "http://127.0.0.1:8004/metrics", "", "srv-gpu", true},
		{"log+server", "", "/var/log/vllm-gate/access.log", "srv-gpu", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n := newProxyNode(t, c.metricsURL, c.log, c.server)
			if got := n.ProxyLoadEnabled(); got != c.want {
				t.Errorf("ProxyLoadEnabled(metrics=%q, log=%q, server=%q) = %v, хочу %v",
					c.metricsURL, c.log, c.server, got, c.want)
			}
		})
	}
}

// fakeMetrics — Prometheus text с заданными running/waiting.
func fakeMetrics(running, waiting int) string {
	return fmt.Sprintf(`# HELP vllm:num_requests_running Number of running requests.
# TYPE vllm:num_requests_running gauge
vllm:num_requests_running %d
# HELP vllm:num_requests_waiting Number of waiting requests.
# TYPE vllm:num_requests_waiting gauge
vllm:num_requests_waiting %d
`, running, waiting)
}

// TestRunProxyLoadLoop — узел читает /metrics (in_flight, external) и
// access.log (tenants) и шлёт KindProxyLoad.
func TestRunProxyLoadLoop(t *testing.T) {
	// Фейковый прокси: /metrics возвращает running=2, waiting=1.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" {
			io.WriteString(w, fakeMetrics(2, 1))
			return
		}
		http.NotFound(w, r)
	}))
	defer proxy.Close()

	// Файл access.log с двумя alias'ами.
	tt := time.Now()
	line := func(secAgo int, alias, method, path string) string {
		return tt.Add(-time.Duration(secAgo) * time.Second).Format(time.RFC3339) +
			" 100.1.2.3 model=" + alias + " " + method + " " + path + " 200\n"
	}
	logPath := filepath.Join(t.TempDir(), "access.log")
	data := line(5, "qwencoder", "POST", "/v1/chat/completions") +
		line(8, "botboss", "POST", "/v1/chat/completions") +
		line(2, "-", "GET", "/health") +
		line(90, "qwencoder", "POST", "/v1/chat/completions")
	if err := os.WriteFile(logPath, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Defaults()
	cfg.Node.ProxyMetricsURL = proxy.URL + "/metrics"
	cfg.Node.ProxyAccessLog = logPath
	cfg.Node.ProxyServer = "srv-gpu"
	cfg.Node.ProxyWindowSec = 60
	cfg.Node.ScanIntervalSec = 60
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
		if m.Server != "srv-gpu" {
			t.Fatalf("server = %q, хочу srv-gpu", m.Server)
		}
		if m.InFlight != 2 {
			t.Fatalf("in_flight = %d, хочу 2 (running)", m.InFlight)
		}
		if m.External != 1 {
			t.Fatalf("external = %d, хочу 1 (waiting)", m.External)
		}
		want := []string{"botboss", "qwencoder"}
		if len(m.Tenants) != 2 || m.Tenants[0] != want[0] || m.Tenants[1] != want[1] {
			t.Fatalf("tenants = %v, хочу %v", m.Tenants, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("proxy_load не получен")
	}
}

// TestRunProxyLoadNoMetrics — только access.log (без /metrics): in_flight=0,
// external=0, tenants из лога.
func TestRunProxyLoadNoMetrics(t *testing.T) {
	tt := time.Now()
	logPath := filepath.Join(t.TempDir(), "access.log")
	data := tt.Format(time.RFC3339) + " 100.1.2.3 model=alpha POST /v1/chat/completions 200\n"
	if err := os.WriteFile(logPath, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Defaults()
	cfg.Node.ProxyAccessLog = logPath
	cfg.Node.ProxyServer = "srv-01"
	cfg.Node.ProxyWindowSec = 60
	cfg.Node.ScanIntervalSec = 60
	prof, err := profiles.LoadEmbeddedQwen()
	if err != nil {
		t.Fatal(err)
	}
	n, err := New(cfg, prof, &fakeExec{}, clock.NewReal(),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan proto.Msg, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- n.RunProxyLoad(ctx, func(m proto.Msg) error { ch <- m; return nil })
	}()
	t.Cleanup(func() { cancel(); <-done })

	select {
	case m := <-ch:
		if m.InFlight != 0 || m.External != 0 {
			t.Fatalf("без /metrics: in_flight=%d external=%d, хочу 0/0", m.InFlight, m.External)
		}
		if len(m.Tenants) != 1 || m.Tenants[0] != "alpha" {
			t.Fatalf("tenants = %v, хочу [alpha]", m.Tenants)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("proxy_load не получен")
	}
}

// TestFetchProxyMetrics — fetchProxyMetrics парсит Prometheus text.
func TestFetchProxyMetrics(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" {
			io.WriteString(w, fakeMetrics(5, 3))
			return
		}
		http.NotFound(w, r)
	}))
	defer proxy.Close()

	n := newProxyNode(t, proxy.URL+"/metrics", "", "srv")
	client := &http.Client{Timeout: 5 * time.Second}
	inFlight, external := n.fetchProxyMetrics(context.Background(), client)
	if inFlight != 5 {
		t.Fatalf("in_flight = %d, хочу 5", inFlight)
	}
	if external != 3 {
		t.Fatalf("external = %d, хочу 3", external)
	}
}

// TestFetchProxyMetricsDown — прокси недоступен → (0, 0) без паники.
func TestFetchProxyMetricsDown(t *testing.T) {
	n := newProxyNode(t, "http://127.0.0.1:1/metrics", "", "srv")
	client := &http.Client{Timeout: 1 * time.Second}
	inFlight, external := n.fetchProxyMetrics(context.Background(), client)
	if inFlight != 0 || external != 0 {
		t.Fatalf("down: in_flight=%d external=%d, хочу 0/0", inFlight, external)
	}
}

// TestReadTail — читает последние maxB байтов файла.
func TestReadTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.txt")
	content := "abcdef"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := readTail(path, 4)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "cdef" {
		t.Fatalf("readTail = %q, хочу cdef", string(data))
	}
	// Файл короче maxB → читаем весь.
	data, err = readTail(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "abcdef" {
		t.Fatalf("readTail(full) = %q, хочу abcdef", string(data))
	}
}

// TestReadTailNotFound — несуществующий файл → ошибка.
func TestReadTailNotFound(t *testing.T) {
	if _, err := readTail("/nonexistent/path/access.log", 100); err == nil {
		t.Fatal("ожидала ошибку для несуществующего файла")
	}
}

// Guard: proxy_load.go не использует load-buffer/paste-buffer.
func TestProxyLoadNoPasteBuffer(t *testing.T) {
	data, err := os.ReadFile("proxy_load.go")
	if err != nil {
		t.Skip("proxy_load.go не найден")
	}
	for _, banned := range []string{"load-buffer", "paste-buffer"} {
		if strings.Contains(string(data), banned) {
			t.Fatalf("proxy_load.go содержит %q", banned)
		}
	}
}
