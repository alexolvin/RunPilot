package node

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"runpilot/internal/proto"
)

// proxy_load (v0.3.0 этап 3): узел читает у локального прокси запросы в работе
// и их абонентов → карточка сервера. Лог прокси /var/log/vllm-gate/access.log
// ведёт завершённые запросы строкой
//
//	{time} {ip} model=<alias> {METHOD} {path} {status}
//
// Пробы/health (model=-) — не абонент. InFlight — число запросов за окно
// (proxy_window_sec, по времени строки); Tenants — разные абоненты-алиасы за то
// же окно. Токены не пишутся (R3): читаем только alias.

// ProxyLoadEnabled — телеметрия включена: заданы и лог прокси, и имя сервера,
// к строке которого привязывается телеметрия (аналог gpu_server).
func (n *Node) ProxyLoadEnabled() bool {
	return n.cfg.Node.ProxyAccessLog != "" && n.cfg.Node.ProxyServer != ""
}

// RunProxyLoad — телеметрия нагрузки прокси: каждые scan_interval_sec узел
// читает хвост лога, считает InFlight и Tenants и шлёт KindProxyLoad{server,
// in_flight, tenants}. Ошибка чтения — WARN и пропуск цикла (последнее
// значение у координатора остаётся).
func (n *Node) RunProxyLoad(ctx context.Context, send func(proto.Msg) error) error {
	logPath := n.cfg.Node.ProxyAccessLog
	server := n.cfg.Node.ProxyServer
	window := time.Duration(n.cfg.Node.ProxyWindowSec) * time.Second
	if n.cfg.Node.ProxyWindowSec <= 0 {
		window = proxyWindowDefaultSec * time.Second
	}
	interval := time.Duration(n.cfg.Node.ScanIntervalSec) * time.Second
	if interval <= 0 {
		interval = time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	run := func() {
		data, err := readTail(logPath, proxyTailBytes)
		if err != nil {
			n.log.Warn("node: proxy_load: чтение лога: " + err.Error())
			return
		}
		inFlight, tenants := parseProxyAccessLog(data, time.Now(), window)
		m := proto.New(proto.KindProxyLoad)
		m.Server = server
		m.InFlight = inFlight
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

// parseProxyAccessLog — разбирает строки лога: InFlight = число запросов за
// окно (время первой колонки, RFC3339; не распарсилось — считаем текущим
// моментом), Tenants = разные alias'ы (model=<alias>), кроме model=- (пробы).
// Возвращает число запросов в окне и отсортированный список абонентов.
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
