package gateway

// Разрыв до апстрима (раздел 6 ТЗ): и обрыв клиента, и CancelSID закрывают
// соединение с апстримом немедленно (fakellm фиксирует разрыв ≤ 100 мс).
// Длинный поток (chunks=1000, chunkPause=50 мс → ~50 с): короткий поток
// доказательством не считается (оператор).
import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/store"
	"runpilot/internal/testutil/fakellm"
)

const (
	longChunks   = 1000
	longChunkMs  = 50
	breakBudget  = 100 * time.Millisecond
)

// startLongStream — сессия RUNNING + аренда + потоковый запрос в полёте;
// возвращает sid и канал завершения обработчика шлюза (handlerDone).
func startLongStream(t *testing.T, st *store.Store, gw *Gateway, ts string) (string, <-chan struct{}) {
	t.Helper()
	s := mkSession(t, st, model.SessionRunning)
	if _, err := st.LeaseCreate(model.Lease{
		SID: s, Server: "a", Slot: 1, State: model.LeaseActive,
		Origin: model.LeaseOriginDispatch, GrantedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	handlerDone := make(chan struct{})
	go func() {
		resp, err := http.Post(ts+"/s/"+s+"/v1/chat/completions",
			"application/json", strings.NewReader(chatBody("runpilot", `"stream":true`)))
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		close(handlerDone)
	}()
	waitInflight(t, gw, s)
	return s, handlerDone
}

// waitInflight — дождаться, пока запрос войдёт в inflight(sid)>0.
func waitInflight(t *testing.T, gw *Gateway, s string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		gw.im.Lock()
		n := gw.bySID[s]
		gw.im.Unlock()
		if n > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("запрос не вошёл в inflight")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitDisconnect — дождаться фиксации разрыва fakellm; возвращает момент
// разрыва и время ожидания (для проверки бюджета breakBudget).
func waitDisconnect(t *testing.T, a *fakellm.Server, tTrigger time.Time) (time.Time, time.Duration) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for a.Disconnects() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("fakellm не зафиксировал разрыв соединения")
		}
		time.Sleep(2 * time.Millisecond)
	}
	tBreak := a.LastDisconnect()
	return tBreak, tBreak.Sub(tTrigger)
}

// TestClientKillBreaksStream — клиент убит посреди потока (TCP-разрыв):
// fakellm фиксирует разрыв ≤ breakBudget. Сырое TCP-подключение — имитация
// kill -9 кодера (ядро закрывает сокет).
func TestClientKillBreaksStream(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	a.SetDelays(0, longChunkMs*time.Millisecond, longChunks)
	t.Setenv("RUNPILOT_TEST_KEY", "secret-key")
	st, gw, ts := testEnv(t, []config.Server{srvCfg("a", 10, 1, a.URL, "RUNPILOT_TEST_KEY")})

	s := mkSession(t, st, model.SessionRunning)
	if _, err := st.LeaseCreate(model.Lease{
		SID: s, Server: "a", Slot: 1, State: model.LeaseActive,
		Origin: model.LeaseOriginDispatch, GrantedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	// Сырое TCP-подключение: POST + чтение части потока + разрыв.
	conn, err := net.Dial("tcp", strings.TrimPrefix(ts.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	host := strings.TrimPrefix(ts.URL, "http://")
	req := fmt.Sprintf("POST /s/%s/v1/chat/completions HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		s, host, len(chatBody("runpilot", `"stream":true`)), chatBody("runpilot", `"stream":true`))
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	// Дождаться, пока запрос войдёт в inflight и пойдёт поток.
	waitInflight(t, gw, s)
	// Прочитать часть потока (заголовок + хотя бы один чанк).
	br := bufio.NewReader(conn)
	deadline := time.Now().Add(3 * time.Second)
	sawChunk := false
	for time.Now().Before(deadline) {
		line, err := br.ReadString('\n')
		if err != nil {
			break
		}
		if strings.HasPrefix(line, "data: {") {
			sawChunk = true
			break
		}
	}
	if !sawChunk {
		t.Fatal("поток не пошёл (не прочитан ни один чанк)")
	}

	// Убийство клиента: разрыв TCP.
	tKill := time.Now()
	_ = conn.Close()

	tBreak, dt := waitDisconnect(t, a, tKill)
	if dt > breakBudget {
		t.Errorf("разрыв апстрима через %v после убийства клиента (бюджет %v)", dt, breakBudget)
	}
	t.Logf("клиент убит → разрыв апстрима за %v (tBreak=%s)", dt, tBreak)

	// Обработчик шлюза завершён, inflight(sid)=0, аренда снята.
	deadline = time.Now().Add(3 * time.Second)
	for {
		gw.im.Lock()
		n := gw.bySID[s]
		gw.im.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("inflight(sid) не дошёл до 0 после убийства клиента")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestCancelSIDBreaksStreamLiveClient — CancelSID при живом клиенте:
// fakellm фиксирует разрыв ≤ breakBudget, обработчик завершён, inflight=0.
func TestCancelSIDBreaksStreamLiveClient(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	a.SetDelays(0, longChunkMs*time.Millisecond, longChunks)
	t.Setenv("RUNPILOT_TEST_KEY", "secret-key")
	st, gw, ts := testEnv(t, []config.Server{srvCfg("a", 10, 1, a.URL, "RUNPILOT_TEST_KEY")})

	s, handlerDone := startLongStream(t, st, gw, ts.URL)

	// Дождаться, пока fakellm примет запрос (TCP-соединение установлено,
	// read-goroutine writeSSE запущена). Без этого CancelSID может
	// сработать до DialContext — inflightClose nil, разрыв не детектируется.
	deadline := time.Now().Add(3 * time.Second)
	for a.Requests() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("fakellm не принял запрос")
		}
		time.Sleep(1 * time.Millisecond)
	}

	tCancel := time.Now()
	gw.CancelSID(s)

	tBreak, dt := waitDisconnect(t, a, tCancel)
	if dt > breakBudget {
		t.Errorf("разрыв апстрима через %v после CancelSID (бюджет %v)", dt, breakBudget)
	}
	t.Logf("CancelSID → разрыв апстрима за %v (tBreak=%s)", dt, tBreak)

	// Обработчик шлюза завершён.
	select {
	case <-handlerDone:
	case <-time.After(3 * time.Second):
		t.Fatal("обработчик шлюза не завершён после CancelSID")
	}
	// inflight(sid)=0.
	deadline = time.Now().Add(3 * time.Second)
	for {
		gw.im.Lock()
		n := gw.bySID[s]
		gw.im.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("inflight(sid) не дошёл до 0 после CancelSID")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestGoneLongStreamRelease — GONE (ReleaseOnGone) на длинном потоке:
// LEASE_RELEASE не раньше разрыва и inflight=0.
func TestGoneLongStreamRelease(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	a.SetDelays(0, longChunkMs*time.Millisecond, longChunks)
	t.Setenv("RUNPILOT_TEST_KEY", "secret-key")
	st, gw, ts := testEnv(t, []config.Server{srvCfg("a", 10, 1, a.URL, "RUNPILOT_TEST_KEY")})

	s, _ := startLongStream(t, st, gw, ts.URL)

	// Дождаться, пока fakellm примет запрос (TCP-соединение установлено).
	deadline := time.Now().Add(3 * time.Second)
	for a.Requests() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("fakellm не принял запрос")
		}
		time.Sleep(1 * time.Millisecond)
	}

	tGone := time.Now()
	gw.ReleaseOnGone(s, model.ReleaseCrash)

	_, dt := waitDisconnect(t, a, tGone)
	if dt > breakBudget {
		t.Errorf("разрыв апстрима через %v после GONE (бюджет %v)", dt, breakBudget)
	}

	// Аренда снята (inflight=0).
	deadline = time.Now().Add(3 * time.Second)
	for {
		if _, err := st.LeaseGet(s); errors.Is(err, store.ErrNotFound) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("аренда не снята после GONE на длинном потоке")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// --- keep-alive: каждый генерирующий запрос на своём соединении ---
//
// До фикса транспорт апстрима переиспользовал TCP-соединения (keep-alive):
// cancelConn и реестр inflightClose связаны с контекстом/ид запроса, ОТКРЫВШЕГО
// соединение, и после его завершения пул выдавал это соединение другому
// запросу — Read второго возвращал «context canceled» первого, а CancelSID(A)
// рвал соединение, на котором уже шла сессия B. DisableKeepAlives: true —
// каждый запрос на своём соединении.

// mkLease — аренда сессии на слоте (t.Fatal при ошибке).
func mkLease(t *testing.T, st *store.Store, sid string, slot int) {
	t.Helper()
	if _, err := st.LeaseCreate(model.Lease{
		SID: sid, Server: "a", Slot: slot, State: model.LeaseActive,
		Origin: model.LeaseOriginDispatch, GrantedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

// startStreamBody — потоковый запрос в полёте; по завершении (успех/обрыв)
// в чан уходит весь прочитанный тело.
func startStreamBody(t *testing.T, ts, sid string) <-chan string {
	t.Helper()
	ch := make(chan string, 1)
	go func() {
		body := ""
		resp, err := http.Post(ts+"/s/"+sid+"/v1/chat/completions",
			"application/json", strings.NewReader(chatBody("runpilot", `"stream":true`)))
		if err == nil {
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			body = string(raw)
		}
		ch <- body
	}()
	return ch
}

// TestSequentialRequestsOwnConnections — два последовательных запроса сессии
// A и один запрос сессии B: все 200, каждый на собственном TCP-соединении
// (fakellm Connections() == 3). До фикса (keep-alive) повторный запрос шёл на
// соединении первого → «context canceled».
func TestSequentialRequestsOwnConnections(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	t.Setenv("RUNPILOT_TEST_KEY", "secret-key")
	st, _, ts := testEnv(t, []config.Server{srvCfg("a", 10, 2, a.URL, "RUNPILOT_TEST_KEY")})

	sa := mkSession(t, st, model.SessionRunning)
	sb := mkSession(t, st, model.SessionRunning)
	mkLease(t, st, sa, 1)
	mkLease(t, st, sb, 2)

	do := func(sid string) int {
		resp, _ := postJSON(t, ts.URL+"/s/"+sid+"/v1/chat/completions", chatBody("runpilot", ""))
		return resp.StatusCode
	}
	// A, A, B — по порядку.
	if c := do(sa); c != http.StatusOK {
		t.Fatalf("A-1: %d, хочу 200", c)
	}
	if c := do(sa); c != http.StatusOK {
		t.Fatalf("A-2: %d, хочу 200", c)
	}
	if c := do(sb); c != http.StatusOK {
		t.Fatalf("B-1: %d, хочу 200", c)
	}
	// Каждый запрос — на собственном соединении (DisableKeepAlives).
	if n := a.Connections(); n != 3 {
		t.Errorf("fakellm Connections()=%d, хочу 3 (по одному соединению на запрос)", n)
	}
}

// TestCancelSIDParallelStreams — параллельные длинные потоки A и B:
// CancelSID(A) рвёт поток A, поток B доходит до [DONE] (своё соединение,
// не затронуто отменой чужой сессии).
func TestCancelSIDParallelStreams(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	a.SetDelays(0, 10*time.Millisecond, 100) // ~1 с на поток
	t.Setenv("RUNPILOT_TEST_KEY", "secret-key")
	st, gw, ts := testEnv(t, []config.Server{srvCfg("a", 10, 2, a.URL, "RUNPILOT_TEST_KEY")})

	sa := mkSession(t, st, model.SessionRunning)
	sb := mkSession(t, st, model.SessionRunning)
	mkLease(t, st, sa, 1)
	mkLease(t, st, sb, 2)

	bodyA := startStreamBody(t, ts.URL, sa)
	bodyB := startStreamBody(t, ts.URL, sb)
	waitInflight(t, gw, sa)
	waitInflight(t, gw, sb)

	// Оба потока приняты fakellm (соединения установлены, идёт генерация).
	deadline := time.Now().Add(3 * time.Second)
	for a.SSERequests() < 2 {
		if time.Now().After(deadline) {
			t.Fatal("fakellm не принял оба потока")
		}
		time.Sleep(2 * time.Millisecond)
	}

	gw.CancelSID(sa)

	// A оборван: [DONE] нет.
	bA := <-bodyA
	if strings.Contains(bA, "[DONE]") {
		t.Errorf("поток A завершён [DONE] после CancelSID(A) — отмена не сработала")
	}
	// B дошёл до конца: [DONE] есть.
	bB := <-bodyB
	if !strings.Contains(bB, "[DONE]") {
		t.Errorf("поток B не дошёл до [DONE] — CancelSID(A) рвёт чужое соединение")
	}
}
