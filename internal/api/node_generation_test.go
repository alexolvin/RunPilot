package api

// v0.3.68 (ТЗ 1.4): поколения соединений узла — завершающие действия
// выполняет только текущее соединение; регистрация нового соединения
// закрывает предыдущее; дедлайн чтения координатора = три периода
// nodePingInterval, продлевается pong и любым сообщением.

import (
	"sync"
	"testing"
	"time"

	"runpilot/internal/proto"

	"github.com/gorilla/websocket"
)

// closeRecordingConn — NodeConn, записывающий закрытие соединения (ТЗ 1.4).
type closeRecordingConn struct {
	closed chan struct{}
	once   sync.Once
}

func (c *closeRecordingConn) WriteJSON(any) error                       { return nil }
func (c *closeRecordingConn) WriteControl(int, []byte, time.Time) error { return nil }

func (c *closeRecordingConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

// TestRegisterGenerationClosesPrevious — регистрация нового соединения:
// поколения инкрементируются, предыдущее соединение закрывается;
// завершающие действия старого соединения пропускаются, текущего —
// выполняются и снимают узел с учёта. Поколения разных узлов независимы.
func TestRegisterGenerationClosesPrevious(t *testing.T) {
	_, _, hub := testServer(t)
	a := &closeRecordingConn{closed: make(chan struct{})}
	b := &closeRecordingConn{closed: make(chan struct{})}
	genA := hub.Register(&NodeInfo{Host: "gen1", HostIP: "127.0.0.1", Conn: a})
	genB := hub.Register(&NodeInfo{Host: "gen1", HostIP: "127.0.0.1", Conn: b})
	if genA != 1 || genB != 2 {
		t.Fatalf("поколения: A=%d B=%d, хочу 1 и 2", genA, genB)
	}
	// Регистрация нового соединения закрыла предыдущее.
	select {
	case <-a.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("предыдущее соединение не закрыто регистрацией нового")
	}
	// Завершающие действия: старое соединение — пропускает.
	if fin := hub.FinishConnection("gen1", genA); fin != nil {
		t.Fatal("старое соединение выполнило завершающие действия")
	}
	// Текущее — выполняет и снимает узел с учёта.
	fin := hub.FinishConnection("gen1", genB)
	if fin == nil {
		t.Fatal("текущее соединение не выполнило завершающие действия")
	}
	fin.Unlock()
	if _, ok := hub.Registered("gen1"); ok {
		t.Fatal("узел остался в реестре после завершения соединения")
	}
	// Разные узлы — независимые поколения.
	genX := hub.Register(&NodeInfo{Host: "gen2", HostIP: "127.0.0.1"})
	if genX != 1 {
		t.Fatalf("поколение второго узла = %d, хочу 1", genX)
	}
}

// TestNodeWSReadTimeoutUnregisters — молчащий узел (ни сообщений, ни
// pong): дедлайн чтения (3×nodePingInterval, в тесте shortened) разбивает
// read-цикл — узел снимается с учёта.
func TestNodeWSReadTimeoutUnregisters(t *testing.T) {
	old := nodePingInterval
	nodePingInterval = 200 * time.Millisecond // дедлайн чтения = 600 мс
	t.Cleanup(func() { nodePingInterval = old })
	ts, _, hub := testServer(t)
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	m := proto.New(proto.KindHello)
	m.Host, m.HostIP = "h-timeout", "127.0.0.1"
	if err := conn.WriteJSON(m); err != nil {
		t.Fatal(err)
	}
	// Узел зарегистрирован и молчит.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ok := hub.Registered("h-timeout"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("узел не зарегистрирован после hello")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Дедлайн истёк (600 мс с момента соединения): узел снят с учёта.
	time.Sleep(900 * time.Millisecond)
	if _, ok := hub.Registered("h-timeout"); ok {
		t.Fatal("молчащий узел не снят с учёта по дедлайну чтения")
	}
}

// TestNodeWSPongExtendsDeadline — живой узел, шлющий pong: дедлайн
// продлевается, узел не снимается с учёта; pong прекратились — дедлайн
// истёк, узел снят.
func TestNodeWSPongExtendsDeadline(t *testing.T) {
	old := nodePingInterval
	nodePingInterval = 300 * time.Millisecond // дедлайн чтения = 900 мс
	t.Cleanup(func() { nodePingInterval = old })
	ts, _, hub := testServer(t)
	dialer := websocket.Dialer{}
	conn, _, err := dialer.Dial(wsURL(ts.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	m := proto.New(proto.KindHello)
	m.Host, m.HostIP = "h-pong", "127.0.0.1"
	if err := conn.WriteJSON(m); err != nil {
		t.Fatal(err)
	}
	// Регистрация — в горутине WS-петли: ждём, не читая сразу после записи.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ok := hub.Registered("h-pong"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("узел не зарегистрирован после hello")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Pong каждые 300 мс в течение двух дедлайнов (1.8 с > 2×900 мс).
	stop := make(chan struct{})
	go func() {
		tk := time.NewTicker(300 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
				_ = conn.WriteControl(websocket.PongMessage, nil,
					time.Now().Add(time.Second))
			}
		}
	}()
	time.Sleep(1800 * time.Millisecond)
	if _, ok := hub.Registered("h-pong"); !ok {
		close(stop)
		t.Fatal("живой узел (pong) снят с учёта — дедлайн не продлён")
	}
	close(stop)
	// Pong прекратились: дедлайн истёк — узел снят с учёта.
	time.Sleep(1300 * time.Millisecond)
	if _, ok := hub.Registered("h-pong"); ok {
		t.Fatal("узел не снят с учёта после остановки pong")
	}
}
