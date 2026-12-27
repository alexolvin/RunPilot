package gateway

// Обрыв потока (ТЗ v0.3.71 этап 1): общий вызов прокси (proxyServe)
// перехватывает http.ErrAbortHandler, учёт выполняется всегда и ровно
// один раз, клиент видит обрыв (стрим/сессия) или 502 с Retry-After
// (non-stream), аренда снимается с причиной SERVER_DOWN — сразу или
// последним из запросов клиента.
//
// Запуск: go test -run 'TestT[12356]' ./internal/gateway/

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/store"
)

// --- фейковый vLLM с управляемым обрывом ---

// Режимы обрыва. Короткий Content-Length → EOF в середине тела →
// io.ErrUnexpectedEOF в copyResponse → panic(http.ErrAbortHandler)
// в ReverseProxy (только под настоящим http.Server). Пауза (hang) —
// поток зависает после первого чанка (или до заголовков): клиент или
// узел успевают уйти раньше.
const (
	abortContent  = "content" // стрим: оборвать после первого чанка
	abortAfterUse = "usage"   // стрим: оборвать после usage-чанка
	abortPlain    = "plain"   // non-stream: оборвать на середине JSON
	abortHang     = "hang"    // стрим: пауза после первого чанка
	abortHangHead = "hanghdr" // non-stream: пауза до заголовков
)

// abortFakeLLM — vLLM с режимом ответа по номеру запроса (modes);
// последний режим повторяется.
type abortFakeLLM struct {
	*httptest.Server
	mu    sync.Mutex
	model string
	mode  string
	modes []string
	count int
}

func newAbortFakeLLM(model string) *abortFakeLLM {
	f := &abortFakeLLM{model: model}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":"ok"}`)
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"object":"list","data":[{"id":%q,"object":"model"}]}`, model)
	})
	mux.HandleFunc("/v1/chat/completions", f.handleChat)
	f.Server = httptest.NewServer(mux)
	return f
}

func (f *abortFakeLLM) setMode(mode string) {
	f.mu.Lock()
	f.mode, f.modes = mode, nil
	f.mu.Unlock()
}

func (f *abortFakeLLM) setModes(modes ...string) {
	f.mu.Lock()
	f.modes = modes
	f.mu.Unlock()
}

func (f *abortFakeLLM) modeAt(n int) string {
	if len(f.modes) == 0 {
		return f.mode
	}
	if n-1 < len(f.modes) {
		return f.modes[n-1]
	}
	return f.modes[len(f.modes)-1]
}

func (f *abortFakeLLM) received() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count
}

func (f *abortFakeLLM) fullJSON() string {
	return fmt.Sprintf(`{"id":"gen-1","object":"chat.completion","model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`, f.model)
}

func (f *abortFakeLLM) handleChat(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.count++
	mode := f.modeAt(f.count)
	f.mu.Unlock()
	stream := bytes.Contains(raw, []byte(`"stream":true`))
	if !stream {
		switch mode {
		case abortPlain:
			w.Header().Set("Content-Length", "1000")
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"gen-1","object":"chat.completion","model":`+
				fmt.Sprintf("%q", f.model)+`,"choices":[{"index":0,"message":{"role":"assistant","content":"hello`)
		case abortHangHead:
			time.Sleep(2 * time.Second)
			fmt.Fprint(w, f.fullJSON())
		default:
			fmt.Fprint(w, f.fullJSON())
		}
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	fl := w.(http.Flusher)
	ev := func(choices, usage string) string {
		return "data: {\"id\":\"gen-1\",\"object\":\"chat.completion.chunk\",\"model\":" +
			fmt.Sprintf("%q", f.model) + `,"choices":` + choices + usage + "}\n\n"
	}
	ev1 := ev(`[{"index":0,"delta":{"content":"He"}}]`, ``)
	ev2 := ev(`[{"index":0,"delta":{"content":"llo"},"finish_reason":"stop"}]`, ``)
	evUsage := ev(`[]`, `,"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}`)
	switch mode {
	case abortContent:
		w.Header().Set("Content-Length", "1000")
		_, _ = io.WriteString(w, ev1)
		fl.Flush()
		// Пауза перед обрывом: параллельный запрос Т5 успевает в
		// работу (обрыв без паузы гонится с его стартом).
		time.Sleep(300 * time.Millisecond)
		return
	case abortAfterUse:
		w.Header().Set("Content-Length", "1000")
		_, _ = io.WriteString(w, ev1+ev2+evUsage)
		fl.Flush()
		return
	case abortHang:
		_, _ = io.WriteString(w, ev1)
		fl.Flush()
		time.Sleep(2 * time.Second)
		_, _ = io.WriteString(w, ev2+evUsage+"data: [DONE]\n\n")
		fl.Flush()
		return
	}
	_, _ = io.WriteString(w, ev1)
	fl.Flush()
	_, _ = io.WriteString(w, ev2+evUsage+"data: [DONE]\n\n")
	fl.Flush()
}

// --- инфраструктура ---

// testEnvBuf — testEnv с логом в буфер (проверка A.3.3: одна строка на
// обрыв, без трассировки).
func testEnvBuf(t *testing.T, servers []config.Server) (*store.Store, *Gateway, *httptest.Server, *bytes.Buffer) {
	t.Helper()
	cfg := config.Defaults()
	cfg.Servers = servers
	cfg.Gateway.HoldMaxSec = 1
	cfg.Gateway.RetryAfterSec = 7
	cfg.Gateway.MaxInflight = 2
	cfg.Gateway.MaxBodyMB = 1
	cfg.Coordinator.ShutdownGraceSec = 1
	st, err := store.Open(filepath.Join(t.TempDir(), "runpilot.db"))
	if err != nil {
		t.Fatal(err)
	}
	logBuf := &bytes.Buffer{}
	gw, err := NewGateway(cfg, st, clock.NewReal(),
		slog.New(slog.NewTextHandler(logBuf, nil)))
	if err != nil {
		st.Close()
		t.Fatal(err)
	}
	ts := httptest.NewServer(gw.Handler())
	t.Cleanup(func() {
		ts.Close()
		_ = st.Close()
	})
	return st, gw, ts, logBuf
}

func mkApiClient(t *testing.T, st *store.Store, name string, sticky int, allowStream bool) string {
	t.Helper()
	key, err := st.CreateApiClient(store.ApiClient{
		Name: name, Enabled: true, MaxHoldSec: 3, StickyIdleSec: sticky, AgingSec: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := st.GetApiClient(name)
	if err != nil {
		t.Fatal(err)
	}
	c.AllowStream = allowStream
	if _, err := st.SetApiClient(c); err != nil {
		t.Fatal(err)
	}
	return key
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("waitFor: таймаут")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitForRequests(t *testing.T, st *store.Store, sid string, want int) []model.Request {
	t.Helper()
	var out []model.Request
	waitFor(t, func() bool {
		reqs, err := st.RequestList(sid, 10)
		if err != nil {
			return false
		}
		out = reqs
		return len(reqs) >= want
	})
	return out
}

func apiRowCount(t *testing.T, st *store.Store) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM api_request`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func apiLast(t *testing.T, st *store.Store) (result string, prompt, completion int) {
	t.Helper()
	var p, c int
	err := st.DB().QueryRow(`SELECT result, prompt_tokens, completion_tokens
FROM api_request ORDER BY id DESC LIMIT 1`).Scan(&result, &p, &c)
	if errors.Is(err, sql.ErrNoRows) {
		t.Fatal("api_request: строк нет")
	}
	if err != nil {
		t.Fatal(err)
	}
	return result, p, c
}

func leaseState(t *testing.T, st *store.Store, sid string) string {
	t.Helper()
	var state string
	err := st.DB().QueryRow(`SELECT state FROM lease WHERE sid = ?
ORDER BY id DESC LIMIT 1`, sid).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func leaseRows(t *testing.T, st *store.Store, sid string) string {
	t.Helper()
	rows, err := st.DB().Query(`SELECT id, state, release_reason FROM lease WHERE sid = ? ORDER BY id`, sid)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out string
	for rows.Next() {
		var id int
		var state, reason string
		if err := rows.Scan(&id, &state, &reason); err != nil {
			t.Fatal(err)
		}
		out += fmt.Sprintf("[%d %s %q] ", id, state, reason)
	}
	return out
}

func leaseReleaseReason(t *testing.T, st *store.Store, sid string) string {
	t.Helper()
	var reason string
	err := st.DB().QueryRow(`SELECT release_reason FROM lease WHERE sid = ?
ORDER BY id DESC LIMIT 1`, sid).Scan(&reason)
	if err != nil {
		t.Fatal(err)
	}
	return reason
}

func waitForLeaseState(t *testing.T, st *store.Store, sid, want string) string {
	t.Helper()
	got := ""
	waitFor(t, func() bool {
		got = leaseState(t, st, sid)
		return got == want
	})
	return got
}

func countLogs(buf *bytes.Buffer, substrs ...string) int {
	n := 0
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		ok := true
		for _, s := range substrs {
			if !strings.Contains(line, s) {
				ok = false
				break
			}
		}
		if ok {
			n++
		}
	}
	return n
}

// postCancelStream — POST, отменяемый во время ответа: дождаться
// первого запроса фейка, дать потоку пойти (fake hangs ≥ 2 с),
// отменить контекст клиента и вернуть статус/тело, прочитанные до
// ухода клиента. key — "" без авторизации.
func postCancelStream(t *testing.T, fake *abortFakeLLM, url, key, body string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req = req.WithContext(ctx)
	type res struct {
		code int
		body string
	}
	done := make(chan res, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- res{}
			return
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		done <- res{resp.StatusCode, string(b)}
	}()
	waitFor(t, func() bool { return fake.received() > 0 })
	time.Sleep(200 * time.Millisecond) // поток пошёл, фейк ещё держит
	cancel()                           // клиент уходит
	r := <-done
	return r.code, r.body
}

// --- Т1 ---

// Т1 — настоящие http.Server и клиент; сервер рвёт поток после первого
// чанка. Три пути: сессия, API со стримом, API без стрима. Строка учёта
// одна, error верный, клиент видит обрыв или 502.
func TestT1AbortThreePaths(t *testing.T) {
	t.Run("session", func(t *testing.T) {
		fake := newAbortFakeLLM("srv-model")
		defer fake.Close()
		fake.setMode(abortContent)
		t.Setenv("RUNPILOT_TEST_KEY", "k")
		st, _, ts, logBuf := testEnvBuf(t, []config.Server{
			srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY")})
		s := mkSession(t, st, model.SessionIdle)

		resp, body := postJSON(t, ts.URL+"/s/"+s+"/v1/chat/completions",
			chatBody("runpilot", `"stream":true`))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("статус: %d, хочу 200 (заголовки уже отправлены)", resp.StatusCode)
		}
		if !strings.Contains(body, `"content":"He"`) || strings.Contains(body, "[DONE]") {
			t.Fatalf("клиент не видит обрыв: %q", body)
		}
		reqs := waitForRequests(t, st, s, 1)
		if len(reqs) != 1 {
			t.Fatalf("строк request: %d, хочу ровно 1", len(reqs))
		}
		if reqs[0].Error != "UPSTREAM_LOST" || reqs[0].Status != 200 {
			t.Fatalf("учёт: error=%q status=%d, хочу UPSTREAM_LOST/200",
				reqs[0].Error, reqs[0].Status)
		}
		// A.3.3: одна строка WARN на обрыв, без трассировки.
		if n := countLogs(logBuf, "level=WARN", "обрыв"); n != 1 {
			t.Fatalf("строк WARN-обрыв: %d, хочу 1 (лог: %q)", n, logBuf.String())
		}
		if strings.Contains(logBuf.String(), "goroutine") {
			t.Fatalf("в логе трассировка: %q", logBuf.String())
		}
	})

	t.Run("api-stream", func(t *testing.T) {
		fake := newAbortFakeLLM("srv-model")
		defer fake.Close()
		fake.setMode(abortContent)
		t.Setenv("RUNPILOT_TEST_KEY", "k")
		st, _, ts, _ := testEnvBuf(t, []config.Server{
			srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY")})
		key := mkApiClient(t, st, "streamer", 0, true)
		sid := store.APISessionSID("streamer")

		code, body, _ := apiStreamPost(ts.URL, key, `{"model":"any","stream":true}`)
		if code != http.StatusOK {
			t.Fatalf("статус: %d, хочу 200 (заголовки уже отправлены)", code)
		}
		if !strings.Contains(body, `"content":"He"`) || strings.Contains(body, "[DONE]") {
			t.Fatalf("клиент не видит обрыв: %q", body)
		}
		if n := apiRowCount(t, st); n != 1 {
			t.Fatalf("строк api_request: %d, хочу ровно 1", n)
		}
		if res, _, _ := apiLast(t, st); res != "502" {
			t.Fatalf("result=%q, хочу 502", res)
		}
		// Псевдосессия — IDLE; аренда снята с причиной SERVER_DOWN
		// (учёт и перевод делает обработчик — ждать).
		waitFor(t, func() bool {
			sess, err := st.GetSession(sid)
			return err == nil && sess.State == model.SessionIdle
		})
		waitForLeaseState(t, st, sid, "RELEASED")
		if rr := leaseReleaseReason(t, st, sid); rr != "SERVER_DOWN" {
			t.Fatalf("причина аренды=%q, хочу SERVER_DOWN", rr)
		}
	})

	t.Run("api-plain", func(t *testing.T) {
		fake := newAbortFakeLLM("srv-model")
		defer fake.Close()
		fake.setMode(abortPlain)
		t.Setenv("RUNPILOT_TEST_KEY", "k")
		st, _, ts, _ := testEnvBuf(t, []config.Server{
			srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY")})
		key := mkApiClient(t, st, "streamer", 0, false)
		sid := store.APISessionSID("streamer")

		// Обрыв без стрима: неполное тело не отправляется — клиент
		// получает 502 с Retry-After.
		code, body, ra := apiStreamPost(ts.URL, key, `{"model":"any"}`)
		if code != http.StatusBadGateway || ra == "" {
			t.Fatalf("хочу 502 + Retry-After, получил %d %q", code, ra)
		}
		if !strings.Contains(body, "runpilot_server_down") || strings.Contains(body, "hello") {
			t.Fatalf("неполное тело отправлено: %q", body)
		}
		if n := apiRowCount(t, st); n != 1 {
			t.Fatalf("строк api_request: %d, хочу ровно 1", n)
		}
		if res, _, _ := apiLast(t, st); res != "502" {
			t.Fatalf("result=%q, хочу 502", res)
		}
		waitForLeaseState(t, st, sid, "RELEASED")
		if rr := leaseReleaseReason(t, st, sid); rr != "SERVER_DOWN" {
			t.Fatalf("причина аренды=%q, хочу SERVER_DOWN", rr)
		}
	})
}

// --- Т2 ---

// Т2 — То же, соединение рвёт клиент: учёт CLIENT_GONE/499, псевдосессия
// IDLE, одна строка INFO без трассировки (A.3.3).
func TestT2ClientGone(t *testing.T) {
	t.Run("session", func(t *testing.T) {
		fake := newAbortFakeLLM("srv-model")
		defer fake.Close()
		fake.setMode(abortHang)
		t.Setenv("RUNPILOT_TEST_KEY", "k")
		st, _, ts, logBuf := testEnvBuf(t, []config.Server{
			srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY")})
		s := mkSession(t, st, model.SessionIdle)

		code, body := postCancelStream(t, fake, ts.URL+"/s/"+s+"/v1/chat/completions",
			"", chatBody("runpilot", `"stream":true`))
		if code != http.StatusOK {
			t.Fatalf("статус до отмены: %d, хочу 200", code)
		}
		if !strings.Contains(body, `"content":"He"`) || strings.Contains(body, "[DONE]") {
			t.Fatalf("клиент не видит обрыв: %q", body)
		}
		reqs := waitForRequests(t, st, s, 1)
		if reqs[0].Error != "CLIENT_GONE" {
			t.Fatalf("error=%q, хочу CLIENT_GONE", reqs[0].Error)
		}
		if n := countLogs(logBuf, "level=INFO", "ушёл"); n != 1 {
			t.Fatalf("строк INFO-уход: %d, хочу 1 (лог: %q)", n, logBuf.String())
		}
		if strings.Contains(logBuf.String(), "goroutine") {
			t.Fatalf("в логе трассировка: %q", logBuf.String())
		}
	})

	t.Run("api-stream", func(t *testing.T) {
		fake := newAbortFakeLLM("srv-model")
		defer fake.Close()
		fake.setMode(abortHang)
		t.Setenv("RUNPILOT_TEST_KEY", "k")
		st, _, ts, logBuf := testEnvBuf(t, []config.Server{
			srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY")})
		key := mkApiClient(t, st, "streamer", 0, true)
		sid := store.APISessionSID("streamer")

		code, body := postCancelStream(t, fake, ts.URL+"/v1/chat/completions",
			key, `{"model":"any","stream":true}`)
		if code != http.StatusOK {
			t.Fatalf("статус до отмены: %d, хочу 200", code)
		}
		if !strings.Contains(body, `"content":"He"`) || strings.Contains(body, "[DONE]") {
			t.Fatalf("клиент не видит обрыв: %q", body)
		}
		// Обработчик ещё мог не закончить учёт (клиент ушёл раньше) —
		// ждать строку учёта.
		waitFor(t, func() bool { return apiRowCount(t, st) == 1 })
		if res, _, _ := apiLast(t, st); res != "499" {
			t.Fatalf("result=%q, хочу 499", res)
		}
		// Псевдосессия — IDLE (перевод делает обработчик — ждать).
		waitFor(t, func() bool {
			sess, err := st.GetSession(sid)
			return err == nil && sess.State == model.SessionIdle
		})
		// Уход клиента — обычный порядок: StickyIdleSec=0 → аренда снята.
		waitForLeaseState(t, st, sid, "RELEASED")
		if n := countLogs(logBuf, "level=INFO", "ушёл"); n != 1 {
			t.Fatalf("строк INFO-уход: %d, хочу 1 (лог: %q)", n, logBuf.String())
		}
	})

	t.Run("api-plain", func(t *testing.T) {
		fake := newAbortFakeLLM("srv-model")
		defer fake.Close()
		fake.setMode(abortHangHead)
		t.Setenv("RUNPILOT_TEST_KEY", "k")
		st, _, ts, _ := testEnvBuf(t, []config.Server{
			srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY")})
		key := mkApiClient(t, st, "streamer", 0, false)

		// Клиент уходит до заголовков (фейк держит паузу).
		code, _ := postCancelStream(t, fake, ts.URL+"/v1/chat/completions",
			key, `{"model":"any"}`)
		if code != 0 { // Do вернул ошибку отмены
			t.Fatalf("код=%d, хочу ошибку отмены клиента", code)
		}
		waitFor(t, func() bool { return apiRowCount(t, st) == 1 })
		if res, _, _ := apiLast(t, st); res != "499" {
			t.Fatalf("result=%q, хочу 499", res)
		}
	})
}

// --- Т3 ---

// Т3 — Внутренняя отмена (причина из context.Cause в учёте); посторонняя
// паника не перехвачена (идёт дальше без изменений).
func TestT3InternalCancelAndForeignPanic(t *testing.T) {
	t.Run("internal-cancel", func(t *testing.T) {
		fake := newAbortFakeLLM("srv-model")
		defer fake.Close()
		fake.setMode(abortHang)
		t.Setenv("RUNPILOT_TEST_KEY", "k")
		st, gw, ts, _ := testEnvBuf(t, []config.Server{
			srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY")})
		s := mkSession(t, st, model.SessionIdle)

		done := make(chan struct{})
		go func() {
			defer close(done)
			resp, err := http.Post(ts.URL+"/s/"+s+"/v1/chat/completions",
				"application/json", strings.NewReader(chatBody("runpilot", `"stream":true`)))
			if err == nil {
				_, _ = io.ReadAll(resp.Body)
				_ = resp.Body.Close()
			}
		}()
		waitFor(t, func() bool { return fake.received() > 0 })
		gw.CancelSID(s) // внутренняя отмена запросов сессии
		<-done

		reqs := waitForRequests(t, st, s, 1)
		if reqs[0].Error != "internal_cancel:CancelSID" {
			t.Fatalf("error=%q, хочу internal_cancel:CancelSID", reqs[0].Error)
		}
	})

	t.Run("foreign-panic", func(t *testing.T) {
		gw := &Gateway{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		st := newAttemptState()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		p := &httputil.ReverseProxy{
			Rewrite: func(pr *httputil.ProxyRequest) { panic("boom") },
		}
		defer func() {
			r := recover()
			if r != any("boom") {
				t.Fatalf("посторонняя паника не прошла насквозь: %v", r)
			}
		}()
		gw.proxyServe(st, p, httptest.NewRecorder(), req)
		t.Fatal("паника не произошла")
	})
}

// --- Т5 ---

// Т5 — Два параллельных запроса API-клиента, один оборван: аренда снята
// после завершения второго (причина SERVER_DOWN — ТЗ v0.3.71 1.5).
func TestT5AbortWithConcurrentRequest(t *testing.T) {
	fake := newAbortFakeLLM("srv-model")
	defer fake.Close()
	t.Setenv("RUNPILOT_TEST_KEY", "k")
	st, gw, ts, logBuf := testEnvBuf(t, []config.Server{
		srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY")})
	key := mkApiClient(t, st, "streamer", 0, true)
	sid := store.APISessionSID("streamer")

	// Первый запрос обрывается после первого чанка; второй — полный
	// поток и завершается позже.
	fake.setModes(abortContent, abortHang)

	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		_, _, _ = apiStreamPost(ts.URL, key, `{"model":"any","stream":true}`)
	}()
	waitFor(t, func() bool { return fake.received() >= 1 })
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		_, _, _ = apiStreamPost(ts.URL, key, `{"model":"any","stream":true}`)
	}()
	waitFor(t, func() bool { return fake.received() >= 2 })

	<-done1
	// Первый завершён (обрыв): аренда ещё держится — у клиента есть
	// другой запрос в работе (аренду снимает последний из них).
	if ls := leaseState(t, st, sid); ls != "ACTIVE" {
		t.Fatalf("аренда %q после обрыва первого запроса, хочу ACTIVE\nLEASE: %s",
			ls, leaseRows(t, st, sid))
	}
	waitFor(t, func() bool { return apiRowCount(t, st) == 1 })

	<-done2
	// Второй завершён: аренду снял последний — с причиной SERVER_DOWN.
	waitForLeaseState(t, st, sid, "RELEASED")
	if rr := leaseReleaseReason(t, st, sid); rr != "SERVER_DOWN" {
		t.Fatalf("причина аренды=%q, хочу SERVER_DOWN (hasPendingGone=%v)\nLEASE: %s\nЛОГ: %s",
			rr, gw.hasPendingGone(sid), leaseRows(t, st, sid), logBuf.String())
	}
	if n := apiRowCount(t, st); n != 2 {
		t.Fatalf("строк api_request: %d, хочу 2", n)
	}
	if res, p, c := apiLast(t, st); res != "OK" || p != 11 || c != 7 {
		t.Fatalf("второй запрос: result=%q токены %d/%d, хочу OK 11/7", res, p, c)
	}
}

// --- Т6 ---

// Т6 — usage пришёл до обрыва — записан; не пришёл — токены 0
// (ТЗ v0.3.71 A.3.2).
func TestT6UsageBeforeAbort(t *testing.T) {
	t.Run("usage-arrived", func(t *testing.T) {
		fake := newAbortFakeLLM("srv-model")
		defer fake.Close()
		fake.setMode(abortAfterUse)
		t.Setenv("RUNPILOT_TEST_KEY", "k")
		st, _, ts, _ := testEnvBuf(t, []config.Server{
			srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY")})
		key := mkApiClient(t, st, "streamer", 0, true)

		code, body, _ := apiStreamPost(ts.URL, key, `{"model":"any","stream":true}`)
		if code != http.StatusOK {
			t.Fatalf("статус: %d, хочу 200", code)
		}
		// Поток оборван после usage-чанка: [DONE] не дошёл.
		if strings.Contains(body, "[DONE]") {
			t.Fatalf("клиент не видит обрыв (есть [DONE]): %q", body)
		}
		// Учёт асинхронен: ждём строку, иначе flakes под -count=50.
		waitFor(t, func() bool { return apiRowCount(t, st) == 1 })
		res, p, c := apiLast(t, st)
		if res != "502" || p != 11 || c != 7 {
			t.Fatalf("учёт: result=%q токены %d/%d, хочу 502 11/7", res, p, c)
		}
	})

	t.Run("usage-missing", func(t *testing.T) {
		fake := newAbortFakeLLM("srv-model")
		defer fake.Close()
		fake.setMode(abortContent)
		t.Setenv("RUNPILOT_TEST_KEY", "k")
		st, _, ts, _ := testEnvBuf(t, []config.Server{
			srvCfg("a", 10, 1, fake.URL, "RUNPILOT_TEST_KEY")})
		key := mkApiClient(t, st, "streamer", 0, true)

		code, _, _ := apiStreamPost(ts.URL, key, `{"model":"any","stream":true}`)
		if code != http.StatusOK {
			t.Fatalf("статус: %d, хочу 200", code)
		}
		// Учёт асинхронен: ждём строку, иначе flakes под -count=50.
		waitFor(t, func() bool { return apiRowCount(t, st) == 1 })
		res, p, c := apiLast(t, st)
		if res != "502" || p != 0 || c != 0 {
			t.Fatalf("учёт: result=%q токены %d/%d, хочу 502 0/0", res, p, c)
		}
	})
}