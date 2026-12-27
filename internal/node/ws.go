package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/proto"

	"github.com/gorilla/websocket"
)

// ErrUpdated — self-update завершён успешно (раздел 14.2 ТЗ): бинарник
// заменён (runpilot.prev + rename), процесс должен завершиться кодом 75, чтобы
// systemd (Restart) перезапустил НОВЫЙ бинарник. tmux и кодеры не
// затрагиваются; сессии находятся заново по @runpilot_sid.
var ErrUpdated = errors.New("node: self-update: бинарник заменён")

// errHostConflict — координатор закрыл соединение HOST_CONFLICT (конфликт
// имени хоста, N7): имя хоста занято узлом с другим токеном. Узел уходит в
// длинную паузу (до wsHostConflictMax), а не спамит переподключениями раз/сек.
var errHostConflict = errors.New("node: host conflict (HOST_CONFLICT)")

// WSClient — канал узла к координатору (раздел 13 ТЗ).
type WSClient struct {
	url        string
	token      string
	runpilotVersion string
	clk        clock.Clock
	log        *slog.Logger
	node       *Node
}

// NewWSClient собирает клиент; coordURL — адрес координатора
// (http://host:api_port), токен — Bearer (раздел 14 ТЗ).
func NewWSClient(coordURL, token, runpilotVersion string, clk clock.Clock, log *slog.Logger, node *Node) *WSClient {
	u, err := url.Parse(coordURL)
	if err != nil {
		u = &url.URL{Scheme: "http", Host: coordURL}
	}
	scheme := "ws"
	if u.Scheme == "https" {
		scheme = "wss"
	}
	u.Scheme = scheme
	u.Path = "/api/v1/node"
	u.RawQuery = ""
	return &WSClient{url: u.String(), token: token, runpilotVersion: runpilotVersion, clk: clk, log: log, node: node}
}

// wsBackoffState — экспоненциальная задержка узла: обычная (1 → 30 с) и при
// конфликте имени хоста (1 → 5 мин, N7). next* возвращает текущую задержку и
// увеличивает её на следующий шаг.
type wsBackoffState struct {
	normal   time.Duration
	conflict time.Duration
}

// reset — сброс обеих задержек к начальной (узел успешно зарегистрирован).
func (s *wsBackoffState) reset() {
	s.normal = wsBackoffBase
	s.conflict = wsBackoffBase
}

// nextNormal — задержка перед повтором (обычная) с удвоением до wsBackoffMax.
func (s *wsBackoffState) nextNormal() time.Duration {
	d := s.normal
	s.normal *= wsBackoffFactor
	if s.normal > wsBackoffMax {
		s.normal = wsBackoffMax
	}
	return d
}

// nextConflict — задержка при конфликте имени хоста с удвоением до
// wsHostConflictMax (конфликт не исчезает сам → длинная пауза, не спам 1/с).
func (s *wsBackoffState) nextConflict() time.Duration {
	d := s.conflict
	s.conflict *= wsBackoffFactor
	if s.conflict > wsHostConflictMax {
		s.conflict = wsHostConflictMax
	}
	return d
}

// Run — цикл: dial → hello → panes → read/write; переподключение
// с экспоненциальной задержкой 1 → 30 с (обычная) и 1 → 5 мин при конфликте
// имени хоста (HOST_CONFLICT, N7). Обычная задержка сбрасывается к 1 с после
// успешного hello (узел был зарегистрирован — следующий обрыв перекрывается
// быстрой первой попыткой, а не накопленными 30 с). Возвращает ошибку ctx.
func (w *WSClient) Run(ctx context.Context) error {
	var bo wsBackoffState
	bo.reset()
	for {
		established, err := w.session(ctx)
		if errors.Is(err, ErrUpdated) {
			return ErrUpdated // 14.2: переподключение не нужно — узел завершится кодом 75
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var d time.Duration
		if errors.Is(err, errHostConflict) {
			// N7: имя хоста занято узлом с другим токеном — конфликт не
			// исчезает сам; длинная пауза (до 5 мин), а не спам раз в секунду.
			d = bo.nextConflict()
			w.log.Error("node: конфликт имени хоста (HOST_CONFLICT): имя занято узлом с другим токеном; пауза перед повтором", "backoff", d)
		} else {
			if err != nil {
				w.log.Warn("node: канал: " + err.Error())
			}
			if established {
				// Успешный hello — сброс обеих задержек к начальной (1 с),
				// чтобы рестарт координатора не копился.
				bo.reset()
			}
			d = bo.nextNormal()
		}
		if err := w.waitBackoff(ctx, d); err != nil {
			return err
		}
	}
}

// waitBackoff — ждать d (или отмену ctx) по часам узла (виртуальные — тесты).
func (w *WSClient) waitBackoff(ctx context.Context, d time.Duration) error {
	done := make(chan struct{})
	w.clk.AfterFunc(d, func() { close(done) })
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return nil
	}
}

// session — одно соединение; (true, err) — hello прошёл (узел зарегистрирован).
func (w *WSClient) session(ctx context.Context) (bool, error) {
	established := false
	dialer := websocket.Dialer{}
	hdr := http.Header{}
	if w.token != "" {
		hdr.Set("Authorization", "Bearer "+w.token)
	}
	conn, _, err := dialer.Dial(w.url, hdr)
	if err != nil {
		return false, fmt.Errorf("dial: %w", err)
	}
	defer conn.Close()
	// Разрыв соединения при отмене ctx (SIGTERM/SIGINT): без этого ReadMessage
	// ждёт wsReadDeadline (2 мин) — узел не выходит сразу по stop/restart.
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	// Э6: ping координатора (WS-контрольный кадр) продлевает read deadline.
	// Пинг потребляется внутри ReadJSON (авто-pong) и до цикла чтения не
	// доходит — без этого узел реконнектится через wsReadDeadline при
	// простое (координатор молчит, dispatch не ходит).
	conn.SetPingHandler(func(appData string) error {
		_ = conn.SetReadDeadline(time.Now().Add(wsReadDeadline))
		return conn.WriteControl(websocket.PongMessage, []byte(appData),
			time.Now().Add(wsPongWriteTimeout))
	})

	// После подключения — hello и полный список панелей (раздел 13 ТЗ).
	if err := w.hello(ctx, conn); err != nil {
		return false, err
	}
	established = true

	// Цикл снимков и горутина записи живут только пока живо соединение:
	// connCtx отменяется при любой ошибке чтения/записи, чтобы readErr мог
	// дождаться и writerDone, и nodeDone. Иначе writer, наблюдающий лишь
	// внешний ctx, не завершался, session() вешался навсегда, и узел больше
	// не переподключался после wsReadDeadline (молчание координатора > 2 мин).
	connCtx, cancelConn := context.WithCancel(ctx)
	defer cancelConn()

	out := make(chan proto.Msg, wsOutBufLen)
	// flushReq — барьер записи (14.2): писатель — одна горутина, обрабатывает
	// сообщения FIFO, поэтому барьер, поставленный после ответа, закрыт
	// только после того, как все предшествующие записи завершены.
	// Ожидание лишь освобождения out недостаточно: писатель мог забрать
	// сообщение из канала, но ещё не дописать кадр — ранний conn.Close
	// оборвёт ответ (найден на W9: координатор не видел UPDATED).
	flushReq := make(chan chan struct{})
	writeErr := make(chan error, 1)
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for {
			select {
			case m := <-out:
				if err := conn.WriteJSON(&m); err != nil {
					select {
					case writeErr <- err:
					default:
					}
					return
				}
			case ack := <-flushReq:
				close(ack)
			case <-writeErr:
				return
			case <-connCtx.Done():
				return
			}
		}
	}()

	send := func(m proto.Msg) error {
		select {
		case out <- m:
			return nil
		case <-connCtx.Done():
			return connCtx.Err()
		}
	}

	nodeDone := make(chan error, 1)
	go func() { nodeDone <- w.node.Run(connCtx, send) }()

	// GPU-телеметрия (Э6): только пока живо соединение; завершается
	// вместе с node (connCtx).
	var gpuDone <-chan error
	if w.node.GPUEnabled() {
		ch := make(chan error, 1)
		go func() { ch <- w.node.RunGPU(connCtx, send) }()
		gpuDone = ch
	}
	// proxy_load (v0.3.0 этап 3): узел читает у локального прокси запросы в
	// работе и их абонентов → карточка сервера.
	var proxyDone <-chan error
	if w.node.ProxyLoadEnabled() {
		ch := make(chan error, 1)
		go func() { ch <- w.node.RunProxyLoad(connCtx, send) }()
		proxyDone = ch
	}
	// model_fact (v0.3.68, ТЗ 2.3): состояние модели по факту — источник
	// истины для состояния сервера (MODEL_OFF ↔ UP).
	var modelDone <-chan error
	if w.node.ModelFactEnabled() {
		ch := make(chan error, 1)
		go func() { ch <- w.node.RunModelFact(connCtx, send) }()
		modelDone = ch
	}
	// executor_rights (v0.3.71, ТЗ 2.2): права узла-исполнителя — при
	// подключении, раз в час и после отказа команды.
	var rightsDone <-chan error
	if w.node.RightsEnabled() {
		ch := make(chan error, 1)
		go func() { ch <- w.node.RunRights(connCtx, send) }()
		rightsDone = ch
	}

	readErr := func(err error) (bool, error) {
		cancelConn()
		<-nodeDone
		if gpuDone != nil {
			<-gpuDone
		}
		if proxyDone != nil {
			<-proxyDone
		}
		if modelDone != nil {
			<-modelDone
		}
		if rightsDone != nil {
			<-rightsDone
		}
		<-writerDone
		return established, err
	}
	for {
		// Ограничение на молчание канала: мёртвое соединение (FIN потерян,
		// NAT сросся) не должно жить вечно.
		_ = conn.SetReadDeadline(time.Now().Add(wsReadDeadline))
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			// N7: координатор закрыл с HOST_CONFLICT — имя хоста занято
			// узлом с другим токеном → длинная пауза (до 5 мин), не спам 1/с.
			var cerr *websocket.CloseError
			if errors.As(err, &cerr) && cerr.Code == websocket.ClosePolicyViolation &&
				strings.HasPrefix(cerr.Text, "HOST_CONFLICT") {
				return readErr(fmt.Errorf("%w: %s", errHostConflict, cerr.Text))
			}
			return readErr(fmt.Errorf("read: %w", err))
		}
		// Двоичные кадры (вывод PTY) не используются — терминал убран (v0.3.0).
		if msgType == websocket.BinaryMessage {
			continue
		}
		var m proto.Msg
		if err := json.Unmarshal(data, &m); err != nil {
			return readErr(fmt.Errorf("read: %w", err))
		}
		reply, err := w.handleCommand(ctx, m, out)
		if err != nil {
			return readErr(err)
		}
		// 14.2 ТЗ: self-update успешен — бинарник уже заменён; дождаться
		// ЗАПИСИ ответа UPDATED в сокет и завершиться (процесс — кодом 75).
		if reply != nil && m.Type == proto.KindUpdate && reply.Result == proto.ResUpdated {
			w.awaitReplyWritten(flushReq, out)
			return true, ErrUpdated
		}
		select {
		case err := <-writeErr:
			return readErr(fmt.Errorf("write: %w", err))
		default:
		}
	}
}

// awaitReplyWritten — дождаться, пока горутина записи ДОПИШЕТ в сокет все
// сообщения, поставленные до барьера (включая ответ UPDATED). Сначала
// сток out (писатель забрал сообщения; FIFO одной горытины гарантирует,
// что барьер обработается после их записи), затем барьер.
func (w *WSClient) awaitReplyWritten(flushReq chan chan struct{}, out chan proto.Msg) {
	deadline := time.Now().Add(flushBarrierMax)
	for len(out) > 0 && time.Now().Before(deadline) {
		time.Sleep(flushDrainPoll)
	}
	ack := make(chan struct{})
	select {
	case flushReq <- ack:
	case <-time.After(flushBarrierMax):
		return
	}
	select {
	case <-ack:
	case <-time.After(flushBarrierMax):
	}
}

// hello — приветствие и полный список панелей (раздел 13 ТЗ).
func (w *WSClient) hello(ctx context.Context, conn *websocket.Conn) error {
	m := proto.New(proto.KindHello)
	// Имя узла = node.host из конфига, иначе os.Hostname (то же, что embedded
	// и host EXEC-сессии в runpilot exec) — единая функция.
	m.Host = HostnameOrDefault(w.node.cfg.Node.Host)
	m.HostIP = HostIP(hostPort(w.url))
	// ОсUser — пользователь ОС узла: идентичность узла = host:os_user.
	m.OsUser = OSUser()
	m.RUNPILOTVersion = w.runpilotVersion
	m.TmuxVersion = TmuxVersion(ctx, w.node.ex)
	// v0.3.8: путь к tmux-бинарнику узла — для команды «Подключиться снаружи».
	m.TmuxBin = w.node.cfg.Node.TmuxBin
	m.OS = OS()
	m.Sockets = w.node.AllSockets()
	m.TestDirs = w.node.cfg.Node.Tests.AllowedDirs
	// v0.3.68 (ТЗ 3.2): gpu_server узла — координатор выбирает по нему узла-
	// исполнителя vllm-команд сервера; у узла без gpu_server поле пустое.
	m.GpuServer = w.node.cfg.Node.GPUServer
	// proto 2: возможности узла (15.5). tmux-узел: spawn/paste/pty/update/
	// agent_run; external — концепт шлюза, не узла.
	m.Features = []string{"spawn", "paste", "pty", "update", "agent_run"}
	if err := conn.WriteJSON(&m); err != nil {
		return fmt.Errorf("hello: %w", err)
	}
	// Prefill ДО списка: без первичного скана список пуст (цикл ещё не
	// отработал) → координатор сверкой с БД помечает живые сессии GONE
	// (ложная потеря на чистом рестарте).
	if err := w.node.Prefill(ctx); err != nil {
		w.log.Warn("node: prefill: " + err.Error())
	}
	pm := proto.New(proto.KindPanes)
	pm.Panes = w.node.PaneList()
	// v0.3.68 (ТЗ 1.6): статус сканирования каждого сокета вместе со списком.
	pm.SocketScans = w.node.LastScans()
	if err := conn.WriteJSON(&pm); err != nil {
		return fmt.Errorf("panes: %w", err)
	}
	return nil
}

// handleCommand — команда координатора; ответ уходит в out. Возвращает
// ответ (для проверки self-update, 14.2 ТЗ).
func (w *WSClient) handleCommand(ctx context.Context, m proto.Msg, out chan<- proto.Msg) (*Reply, error) {
	if m.Type == proto.KindDrain {
		w.log.Info("node: drain", "on", m.On)
		return nil, nil
	}
	reply, err := w.node.Handle(ctx, m)
	if err != nil {
		return nil, err
	}
	if reply != nil {
		select {
		case out <- reply.msg():
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return reply, nil
}

// hostPort — host:port из ws-адреса (для HostIP).
func hostPort(u string) string {
	s := strings.TrimPrefix(u, wsScheme)
	s = strings.TrimPrefix(s, wssScheme)
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	return s
}
