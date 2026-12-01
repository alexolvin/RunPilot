package gateway

// v0.3.9 (п.2.2 / п.2.3): удержанный HTTP-запрос кодера — клиент получает
// ответ (200, если слот выдан, или 503, если сторож закрыл запрос),
// а не виснет. Тест на виртуальных часах (реальный таймер удержания
// HoldMaxSec=3600 не срабатывает — выход только через выдачу/закрытие).

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/testutil/fakellm"
)

// waitHeld — дождаться, пока запрос войдёт в удержание (heldCount ≥ 1).
func waitHeld(t *testing.T, gw *Gateway, sid string, label string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if gw.heldCountGet(sid) >= 1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("[%s] запрос не вошёл в удержание (heldCount=0)", label)
}

// TestWatchdogCloseHeld503 — сторож закрыл удержанный запрос: клиент
// получает 503 + Retry-After: 1 + тело OpenAI-формата (code
// runpilot_watchdog_stuck). Запись очереди остаётся held (флаг не снимается
// без ответа), request.error = WATCHDOG_STUCK, аренды нет.
func TestWatchdogCloseHeld503(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	t.Setenv("VC_KEY", "k")
	st, gw, _, clk, ts := vclockEnv(t, []config.Server{srvCfg("s", 10, 1, a.URL, "VC_KEY")})

	// Слот занят — запрос сессии "w" пойдёт в удержание.
	holder := vcSession(t, st, model.SessionRunning)
	occupy(t, st, clk, holder, "s", 1)

	w := vcSession(t, st, model.SessionIdle)
	url := ts.URL + "/s/" + w + "/v1/chat/completions"

	respCh := make(chan *http.Response, 1)
	go func() {
		respCh <- postOpen(t, url, chatBody("runpilot", ""))
	}()

	// Запрос вошёл в удержание.
	waitHeld(t, gw, w, "close503")

	// Сторож закрыл запрос (выдача не удалась).
	if !gw.CloseHeldWatchdog(w) {
		t.Fatal("CloseHeldWatchdog: запрос не был в удержании")
	}

	select {
	case resp := <-respCh:
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("статус = %d, хочу 503 (тело: %s)", resp.StatusCode, body)
		}
		if ra := resp.Header.Get("Retry-After"); ra != "1" {
			t.Fatalf("Retry-After = %q, хочу \"1\"", ra)
		}
		if !strings.Contains(string(body), "runpilot_watchdog_stuck") {
			t.Fatalf("тело без кода runpilot_watchdog_stuck: %s", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("клиент не получил ответ (виснет) — п.2.3")
	}

	// Запись очереди остаётся held (флаг не снят без ответа).
	if e, err := st.QueueGet(w); err != nil || !e.HeldRequest {
		t.Fatalf("запись очереди должна остаться held: %v %v", e, err)
	}
	// Аренды нет (выдача не удалась).
	if _, err := st.LeaseGet(w); err == nil {
		t.Fatal("аренда появилась при закрытом запросе")
	}
	// request.error = WATCHDOG_STUCK.
	reqs, _ := st.RequestList(w, 5)
	found := false
	for _, r := range reqs {
		if r.Error == "WATCHDOG_STUCK" {
			found = true
		}
	}
	if !found {
		t.Fatal("нет request.error = WATCHDOG_STUCK")
	}
}

// TestWatchdogHeldGranted200 — удержанный запрос выдан (свободен слот):
// клиент получает 200 (проксирование в апстрим), не виснет.
func TestWatchdogHeldGranted200(t *testing.T) {
	a := fakellm.Start("srv-model")
	defer a.Close()
	t.Setenv("VC_KEY", "k")
	st, gw, sch, clk, ts := vclockEnv(t, []config.Server{srvCfg("s", 10, 1, a.URL, "VC_KEY")})

	w := vcSession(t, st, model.SessionIdle)
	url := ts.URL + "/s/" + w + "/v1/chat/completions"

	// Запрос вошёл в удержание (слот занят holder'ом).
	holder := vcSession(t, st, model.SessionRunning)
	occupy(t, st, clk, holder, "s", 1)

	respCh := make(chan *http.Response, 1)
	go func() {
		respCh <- postOpen(t, url, chatBody("runpilot", ""))
	}()
	waitHeld(t, gw, w, "granted200")

	// Слот освобождён — планировщик выдает аренду удержанному запросу.
	_ = st.LeaseRelease(holder, "TURN_DONE", clk.Now())
	sch.Tick()
	clk.Advance(100 * time.Millisecond)

	select {
	case resp := <-respCh:
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("статус = %d, хочу 200 (тело: %s)", resp.StatusCode, body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("клиент не получил ответ (виснет) — п.2.3")
	}
	// Запись очереди удалена при выдаче.
	if _, err := st.QueueGet(w); err == nil {
		t.Fatal("запись очереди должна быть удалена при выдаче")
	}
}
