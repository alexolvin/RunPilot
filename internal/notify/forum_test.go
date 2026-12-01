package notify

// Код в этом файле: тесты Telegram-форума (v0.3.0 Этап 1): отправка в тему с
// omit message_thread_id (0/1), маппинг событий→виды, кнопки (allowed vs
// отказ+аудит), разбор целей (Targets / ChatIDs).
import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"runpilot/internal/command"
	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/store"
)

// fakeExec — command.Executor для теста: встраивает nil-интерфейс (методы не
// вызываются — handleCallback идёт по ветке Parse→Run, но /status не команда).
type fakeExec struct{ command.Executor }

func newTestForum(t *testing.T, body *map[string]any, bodyMu *sync.Mutex) (*Forum, *httptest.Server) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodyMu.Lock()
		*body = b
		bodyMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/getUpdates" {
			_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":42}}`))
	}))
	t.Cleanup(ts.Close)
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := &Forum{
		token:    "test-token",
		base:     ts.URL,
		targets:  []config.Target{{ChatID: -1004292530645, ThreadID: 1}},
		allowed:  map[int64]bool{187636719: true},
		kinds:    map[string]bool{"PROMPT": true, "NODE_OFFLINE": true, "SERVER_DOWN": true, "CRIT": true},
		coalesce: 0,
		st:       st,
		exec:     fakeExec{},
		log:      slog.New(slog.DiscardHandler),
		client:   ts.Client(),
		lastMsg:  map[string]int{},
	}
	return f, ts
}

// TestForum_ThreadIDOmittedForGeneral — тема 1 (General) и thread_id 0 → поле
// message_thread_id НЕ отправляется; thread_id≠0/1 → отправляется.
func TestForum_ThreadIDOmittedForGeneral(t *testing.T) {
	var body map[string]any
	var mu sync.Mutex
	// General: thread_id=1 → omit.
	f, _ := newTestForum(t, &body, &mu)
	if _, err := f.sendAll(context.Background(), "привет"); err != nil {
		t.Fatalf("sendAll: %v", err)
	}
	mu.Lock()
	_, hasThread := body["message_thread_id"]
	mu.Unlock()
	if hasThread {
		t.Errorf("thread_id=1: message_thread_id должен быть omit, body=%v", body)
	}
	// Не-General: thread_id=5 → present (меняем цели на месте, без копии lock).
	f.targets = []config.Target{{ChatID: 1, ThreadID: 5}}
	if _, err := f.sendAll(context.Background(), "x"); err != nil {
		t.Fatalf("sendAll(5): %v", err)
	}
	mu.Lock()
	_, hasThread = body["message_thread_id"]
	mu.Unlock()
	if !hasThread {
		t.Errorf("thread_id=5: message_thread_id должен быть отправлен, body=%v", body)
	}
}

// countWarnHandler — slog-обработчик, считает WARN-записи с «нет целей».
type countWarnHandler struct {
	mu    sync.Mutex
	count int
}

func (h *countWarnHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *countWarnHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Level == slog.LevelWarn && strings.Contains(r.Message, "нет целей") {
		h.mu.Lock()
		h.count++
		h.mu.Unlock()
	}
	return nil
}
func (h *countWarnHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *countWarnHandler) WithGroup(string) slog.Handler      { return h }

// TestForum_NoTargetsRateLimit — v0.3.9 п.5.2: «нет целей» логируется не чаще
// раза в час (не spammed при каждом событии).
func TestForum_NoTargetsRateLimit(t *testing.T) {
	var body map[string]any
	var mu sync.Mutex
	f, _ := newTestForum(t, &body, &mu)
	f.targets = nil // целей нет
	ch := &countWarnHandler{}
	f.log = slog.New(ch)

	// Первый вызов без целей → ошибка + одна WARN-запись.
	if _, err := f.sendAll(context.Background(), "x"); err == nil {
		t.Fatal("ожидалась ошибка «нет целей»")
	}
	if ch.count != 1 {
		t.Fatalf("ожидал 1 запись «нет целей», got %d", ch.count)
	}
	// Повтор в пределах часа → больше НЕ логируется (rate-limit).
	_, _ = f.sendAll(context.Background(), "y")
	if ch.count != 1 {
		t.Fatalf("rate-limit: ожидал всё ещё 1, got %d", ch.count)
	}
	// После часа → снова логируется.
	f.noTargetsMu.Lock()
	f.lastNoTargetsLog = time.Now().Add(-time.Hour - time.Second)
	f.noTargetsMu.Unlock()
	_, _ = f.sendAll(context.Background(), "z")
	if ch.count != 2 {
		t.Fatalf("после часа ожидал 2 записи, got %d", ch.count)
	}
}

func TestForum_EventMapping(t *testing.T) {
	cases := []struct {
		ev   model.Event
		kind string
		ok   bool
	}{
		{model.Event{Kind: model.KindNodeState, Payload: []byte(`{"state":"DOWN","host":"n1"}`)}, "NODE_OFFLINE", true},
		{model.Event{Kind: model.KindServerState, Payload: []byte(`{"state":"DOWN","server":"vzu5"}`)}, "SERVER_DOWN", true},
		{model.Event{Kind: model.KindHold, Payload: []byte(`{"reason":"APPROVAL_TIMEOUT"}`)}, "PROMPT", true},
		{model.Event{Kind: model.KindServerState, Payload: []byte(`{"state":"UP","server":"vzu5"}`)}, "", false},
		{model.Event{Kind: model.KindNotify, Payload: []byte(`{"action":"crash","detail":"oom"}`)}, "CRIT", true},
	}
	for _, c := range cases {
		kind, _, ok := mapEvent(c.ev)
		if ok != c.ok || (ok && kind != c.kind) {
			t.Errorf("mapEvent(%s): got kind=%q ok=%v, want kind=%q ok=%v", c.ev.Kind, kind, ok, c.kind, c.ok)
		}
	}
}

// TestForumCaptureFailed — событие KindNotify action=capture_failed (v0.3.6) →
// CAPTURE_FAILED; detail (текст ошибки tmux) включён в сообщение.
func TestForumCaptureFailed(t *testing.T) {
	kind, msg, ok := mapEvent(model.Event{
		Kind: model.KindNotify,
		Payload: []byte(`{"action":"capture_failed","node":"vzu5-big:botagent","pane":"%42","sid":"s1","detail":"tmux: capture-pane: no server running"}`),
	})
	if !ok {
		t.Fatal("capture_failed: ok=false, хочу true")
	}
	if kind != "CAPTURE_FAILED" {
		t.Fatalf("kind = %q, хочу CAPTURE_FAILED", kind)
	}
	if !strings.Contains(msg, "vzu5-big:botagent") || !strings.Contains(msg, "%42") {
		t.Errorf("msg = %q: нет node/pane", msg)
	}
	if !strings.Contains(msg, "no server running") {
		t.Errorf("msg = %q: нет detail", msg)
	}
	// Без detail — сообщение тоже корректно (detail опционально).
	kind2, msg2, ok2 := mapEvent(model.Event{
		Kind: model.KindNotify,
		Payload: []byte(`{"action":"capture_failed","node":"n1","pane":"%1"}`),
	})
	if !ok2 || kind2 != "CAPTURE_FAILED" {
		t.Fatalf("без detail: kind=%q ok=%v, хочу CAPTURE_FAILED/true", kind2, ok2)
	}
	if !strings.Contains(msg2, "n1") || !strings.Contains(msg2, "%1") {
		t.Errorf("без detail: msg=%q: нет node/pane", msg2)
	}
}

func TestForum_Targets(t *testing.T) {
	if got := telegramTargets(config.Telegram{Targets: []config.Target{{ChatID: 1, ThreadID: 5}}}); len(got) != 1 || got[0].ThreadID != 5 {
		t.Errorf("Targets: %v", got)
	}
	if got := telegramTargets(config.Telegram{ChatIDs: []string{"123", "0"}}); len(got) != 1 || got[0].ChatID != 123 {
		t.Errorf("ChatIDs fallback: %v", got)
	}
}

func TestForum_CallbackAllowedAndRefused(t *testing.T) {
	var body map[string]any
	var mu sync.Mutex
	f, _ := newTestForum(t, &body, &mu)
	// audit — события (EventRecord асинхронный: writeCh). Ретраим до фиксации.
	audit := func(wantAction string) []map[string]any {
		var out []map[string]any
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			evs, _ := f.st.EventList(0, 10)
			out = nil
			for _, e := range evs {
				var m map[string]any
				if _ = json.Unmarshal(e.Payload, &m); m != nil {
					out = append(out, m)
				}
			}
			if wantAction == "" {
				return out
			}
			for _, m := range out {
				if m["action"] == wantAction {
					return out
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		return out
	}
	// allowed → callback_ok, без refused.
	f.handleCallback(context.Background(), &tgCallbackQuery{ID: "cb1", From: tgUser{ID: 187636719}, Data: "status"})
	var ok, ref bool
	for _, m := range audit("callback_ok") {
		if m["action"] == "callback_ok" {
			ok = true
		}
		if m["action"] == "callback_refused" {
			ref = true
		}
	}
	if !ok || ref {
		t.Errorf("allowed user: callback_ok=%v callback_refused=%v (want true/false)", ok, ref)
	}
	// чужой → callback_refused.
	f.handleCallback(context.Background(), &tgCallbackQuery{ID: "cb2", From: tgUser{ID: 999}, Data: "status"})
	ref = false
	for _, m := range audit("callback_refused") {
		if m["action"] == "callback_refused" {
			ref = true
		}
	}
	if !ref {
		t.Error("foreign user: callback_refused не записан")
	}
}

// TestForum_CoalesceEditsSameMessage — повтор того же события (ключ
// kind|sid|server) в окне coalesce редактирует ПРЕДЫДУЩЕЕ сообщение
// (editMessageText), а не шлёт новое (sendMessage). Первое — sendMessage,
// второе — editMessageText на ТОТ ЖЕ message_id, с обновлённым текстом.
func TestForum_CoalesceEditsSameMessage(t *testing.T) {
	type call struct {
		method string
		body   map[string]any
	}
	var calls []call
	var mu sync.Mutex
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// метод — в пути /bot<token>/<method>.
		parts := strings.Split(r.URL.Path, "/")
		method := parts[len(parts)-1]
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		calls = append(calls, call{method: method, body: b})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":42}}`))
	}))
	t.Cleanup(ts.Close)
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f := &Forum{
		token:    "test-token",
		base:     ts.URL,
		targets:  []config.Target{{ChatID: -1004292530645, ThreadID: 1}},
		allowed:  map[int64]bool{187636719: true},
		kinds:    map[string]bool{"PROMPT": true},
		coalesce: 3 * time.Second,
		st:       st,
		exec:     fakeExec{},
		log:      slog.New(slog.DiscardHandler),
		client:   ts.Client(),
		lastMsg:  map[string]int{},
	}
	ctx := context.Background()
	// первое: новое сообщение.
	f.coalesceSend(ctx, "PROMPT", "кодер ждёт", "S1", "")
	// второе (тот же ключ, в окне coalesce): редактирование.
	f.coalesceSend(ctx, "PROMPT", "кодер ждёт (2)", "S1", "")
	mu.Lock()
	got := append([]call(nil), calls...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("вызовов: %d, хочу 2 (sendMessage + editMessageText), got=%+v", len(got), got)
	}
	if got[0].method != "sendMessage" {
		t.Errorf("[0] метод=%s, хочу sendMessage", got[0].method)
	}
	if got[1].method != "editMessageText" {
		t.Errorf("[1] метод=%s, хочу editMessageText", got[1].method)
	}
	if mid, _ := got[1].body["message_id"].(float64); mid != 42 {
		t.Errorf("edit: message_id=%v, хочу 42 (то же, что вернул sendMessage)", got[1].body["message_id"])
	}
	if got[1].body["text"] != "кодер ждёт (2)" {
		t.Errorf("edit: text=%v, хочу обновлённый текст", got[1].body["text"])
	}
}
