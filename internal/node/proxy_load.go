package node

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"runpilot/internal/monitor"
	"runpilot/internal/proto"
)

// proxy_load (v0.3.0 этап 3 / v0.3.1): узел читает у локального прокси
// нагрузку из /metrics (in_flight = running, external = waiting) и
// «последних клиентов» из access.log (model=<alias>, кроме model=-).

// ProxyLoadEnabled — телеметрия включена: заданы (метрики ИЛИ лог) и
// имя сервера.
func (n *Node) ProxyLoadEnabled() bool {
	return (n.cfg.Node.ProxyMetricsURL != "" || n.cfg.Node.ProxyAccessLog != "") &&
		n.cfg.Node.ProxyServer != ""
}

// RunProxyLoad — телеметрия нагрузки прокси: каждые scan_interval_sec узел
// читает /metrics (in_flight, external) и хвост лога (tenants) и шлёт
// KindProxyLoad{server, in_flight, external, tenants}.
func (n *Node) RunProxyLoad(ctx context.Context, send func(proto.Msg) error) error {
	server := n.cfg.Node.ProxyServer
	interval := time.Duration(n.cfg.Node.ScanIntervalSec) * time.Second
	if interval <= 0 {
		interval = time.Second
	}
	client := &http.Client{Timeout: proxyMetricsTimeoutSec * time.Second}
	t := time.NewTicker(interval)
	defer t.Stop()
	run := func() {
		inFlight, external := 0, 0
		if n.cfg.Node.ProxyMetricsURL != "" {
			inFlight, external = n.fetchProxyMetrics(ctx, client)
		}
		var tenants []string
		if n.cfg.Node.ProxyAccessLog != "" {
			tenants = n.readTenants()
		}
		m := proto.New(proto.KindProxyLoad)
		m.Server = server
		m.InFlight = inFlight
		m.External = external
		m.Tenants = tenants
		if err := send(m); err != nil {
			n.log.Warn("node: proxy_load: отправка: " + err.Error())
		}
	}
	run() // первый цикл сразу
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("node: proxy_load: остановлен: %w", ctx.Err())
		case <-t.C:
			run()
		}
	}
}

// fetchProxyMetrics — GET /metrics → (in_flight, external) из vLLM-метрик.
// Ошибка → (0, 0) без WARN (цикл повторится).
func (n *Node) fetchProxyMetrics(ctx context.Context, client *http.Client) (int, int) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, n.cfg.Node.ProxyMetricsURL, nil)
	if err != nil {
		return 0, 0
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, proxyMetricsBodyMax))
	if err != nil || resp.StatusCode != http.StatusOK {
		return 0, 0
	}
	m, err := monitor.ParseVLLMMetrics(body)
	if err != nil {
		return 0, 0
	}
	running, waiting := 0, 0
	if m.Running != nil {
		running = *m.Running
	}
	if m.Waiting != nil {
		waiting = *m.Waiting
	}
	return running, waiting
}

// readTenants — хвост access.log: «последние клиенты» (model=<alias>,
// кроме model=-). Возвращает отсортированный список.
func (n *Node) readTenants() []string {
	data, err := readTail(n.cfg.Node.ProxyAccessLog, proxyTailBytes)
	if err != nil {
		return nil
	}
	window := time.Duration(n.cfg.Node.ProxyWindowSec) * time.Second
	if window <= 0 {
		window = proxyWindowDefaultSec * time.Second
	}
	_, tenants := parseProxyAccessLog(data, time.Now(), window)
	return tenants
}

// readTail — последние maxB байтов файла (лог не читается целиком).
func readTail(path string, maxB int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	start := int64(0)
	if fi.Size() > int64(maxB) {
		start = fi.Size() - int64(maxB)
	}
	if _, err := f.Seek(start, 0); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

// parseProxyAccessLog — разбирает строки лога: Tenants = разные alias'ы
// (model=<alias>), кроме model=- (пробы). Возвращает число запросов в
// окне и отсортированный список абонентов.
func parseProxyAccessLog(data []byte, now time.Time, window time.Duration) (inFlight int, tenants []string) {
	set := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < proxyMinFields {
			continue
		}
		alias := ""
		for _, f := range fields {
			if strings.HasPrefix(f, "model=") {
				alias = strings.TrimPrefix(f, "model=")
				break
			}
		}
		if alias == "" || alias == proxyModelProbe {
			continue // нет alias / пробы+health — не абонент
		}
		ts, err := time.Parse(time.RFC3339, fields[0])
		if err != nil {
			ts = now // не распарсилось — считаем запрос свежим
		}
		if now.Sub(ts) > window {
			continue // вне окна
		}
		set[alias] = true
	}
	for a := range set {
		tenants = append(tenants, a)
	}
	sort.Strings(tenants)
	return len(set), tenants
}
