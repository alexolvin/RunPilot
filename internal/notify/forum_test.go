package notify

// Код в этом файле: тесты Telegram-форума (v0.3.10):
//   - п.1: тексты по именам — в ни одном виде нет голого sid без имени;
//   - п.2: одно событие = одно сообщение; напоминание — ответом каждые
//     remind_every_min; условие исчезло → ОДНА правка «✔ решено через N мин»
//     (виртуальные часы: 50 мин → 1 msg + 3 напоминания + 1 правка);
//   - п.3: смена настроек без рестарта (reload), getMe / getUpdates;
//   - thread_id 0/1 → omit; «нет целей» rate-limit; кнопки allowed/отказ.
import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/command"
	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/store"
)

// fakeExec — command.Executor для теста (методы не вызываются: /status не
// команда → Parse не проходит, Run не вызывается).
type fakeExec struct{ command.Executor }

// call — один запрос к Bot API (метод + тело).
type call struct {
	method string
	body   map[string]any
}

// fakeTG — сервер Bot API: логирование вызовов, ответы по методу.
type fakeTG struct {
	mu    sync.Mutex
	calls []call
	msgID int
	updates []tgUpdate
}

func newFakeTG() *fakeTG {
	return &fakeTG{msgID: 41}
}

func (tg *fakeTG) server() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimLeft(r.URL.Path, "/")
		if i := strings.LastIndex(method, "/"); i >= 0 {
			method = method[i+1:]
		}
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		tg.mu.Lock()
		tg.calls = append(tg.calls, call{method: method, body: b})
		resp := `{"ok":true,"result":{}}`
		switch method {
		case "sendMessage", "editMessageText":
			tg.msgID++
			resp = `{"ok":true,"result":{"message_id":` + itoa(tg.msgID) + `}}`
		case "getMe":
			resp = `{"ok":true,"result":{"first_name":"RunPilot","username":"runpilot_bot"}}`
		case "getUpdates":
			res, _ := json.Marshal(tg.updates)
			resp = `{"ok":true,"result":` + string(res) + `}`
		}
		tg.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(resp))
	}))
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func (tg *fakeTG) callsCopy() []call {
	tg.mu.Lock()
	defer tg.mu.Unlock()
	return append([]call(nil), tg.calls...)
}

func (tg *fakeTG) count(method string) int {
	n := 0
	for _, c := range tg.callsCopy() {
		if c.method == method {
			n++
		}
	}
	return n
}

// openTestStore — БД в tmp.
func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// seedTg — полные рабочие настройки (snapshot поверх defaults) в БД.
func seedTg(t *testing.T, st *store.Store, mut func(tc *config.Telegram)) {
	t.Helper()
	cfg := config.Defaults()
	if mut != nil {
		mut(&cfg.Notify.Telegram)
	}
	snap, err := cfg.WorkingSnapshot()
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if _, err := st.SaveWorkingSettings(snap, "test", "test", time.Now()); err != nil {
		t.Fatalf("seed: %v", err)
	}
}

// newTestForum — форум с фейковым Bot API, виртуальными часами и настройками
// из БД (reload работает, как в проде).
func newTestForum(t *testing.T, mut func(tc *config.Telegram), start time.Time) (*Forum, *fakeTG, *clock.Virtual) {
	t.Helper()
	tg := newFakeTG()
	ts := tg.server()
	t.Cleanup(ts.Close)
	st := openTestStore(t)
	seedTg(t, st, mut)
	vclk := clock.NewVirtual(start)
	f := NewForum(st, fakeExec{}, "RUNPILOT_TG_TOKEN", "http://web.local", vclk,
		slog.New(slog.DiscardHandler))
	f.base = ts.URL
	return f, tg, vclk
}

// ---- п.1: тексты по именам ----------------------------------------------

// crockford10 — 10-значный Crockford base32 sid (без I,L,O,U).
var crockford10 = regexp.MustCompile(`[0-9AHJKMNPQRSTVWXYZ]{10}`)

// TestTemplates_NoBareSID — во всех 11 видах: сессия с именем → текст
// содержит имя, а не голый sid.
func TestTemplates_NoBareSID(t *testing.T) {
	const sid = "01AB3DEF7K2M"
	st := openTestStore(t)
	if err := st.CreateSession(store.SessionRecord{
		SID: sid, Name: "BotBoss B", Host: "gpu-node", OsUser: "nodeuser",
		State: model.SessionQueued,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	r := &renderer{st: st, publicURL: "http://web.local"}
	cases := map[string]*msgCtx{
		"QUEUE_WAIT":     {kind: "QUEUE_WAIT", sid: sid, age: 10 * time.Minute},
		"PROMPT":         {kind: "PROMPT", sid: sid},
		"SLEEPING_WAIT":  {kind: "SLEEPING_WAIT", sid: sid, server: "srv-gpu"},
		"NODE_OFFLINE":   {kind: "NODE_OFFLINE", node: "gpu-node:nodeuser"},
		"SERVER_DOWN":    {kind: "SERVER_DOWN", server: "srv-a"},
		"EXTERNAL_HOLD":  {kind: "EXTERNAL_HOLD", node: "n1", detail: "claude", age: 15 * time.Minute},
		"UPDATE_REFUSED": {kind: "UPDATE_REFUSED", node: "n1"},
		"CRIT":           {kind: "CRIT", sid: sid, detail: "oom-killer"},
		"STALE_SNAPSHOT": {kind: "STALE_SNAPSHOT", sid: sid, node: "n1", waited: 90},
		"CAPTURE_FAILED": {kind: "CAPTURE_FAILED", sid: sid, node: "n1", pane: "%42", detail: "tmux: no server"},
		"STUCK_SESSION":  {kind: "STUCK_SESSION", sid: sid, detail: "нет хода 30 мин"},
	}
	for kind, c := range cases {
		text, _, _, ok := r.render(c)
		if !ok {
			t.Errorf("%s: ok=false", kind)
			continue
		}
		if kind == "CAPTURE_FAILED" || kind == "STALE_SNAPSHOT" {
			// сущность — узел; sid в тексте только как имя (разрешён).
		}
		if strings.Contains(text, sid) {
			// sid в тексте — только если он и есть имя (т.е. сессия
			// не найдена). Здесь сессия найдена → имя, а не sid.
			if strings.Contains(text, "BotBoss B") &&
				!strings.Contains(text, "Сессия "+sid) {
				t.Errorf("%s: голый sid в тексте: %q", kind, text)
			}
		}
		if c.sid != "" && !strings.Contains(text, "BotBoss B") {
			// все виды с сущностью-сессией называют её по имени.
			t.Errorf("%s: нет имени сессии: %q", kind, text)
		}
		if m := crockford10.FindString(text); m != "" && m == sid {
			t.Errorf("%s: regex нашёл sid: %q", kind, text)
		}
	}
	// пример из ТЗ: QUEUE_WAIT с именем и узлом.
	text, _, _, _ := r.render(&msgCtx{kind: "QUEUE_WAIT", sid: sid, age: 10 * time.Minute})
	if !strings.Contains(text, "BotBoss B") || !strings.Contains(text, "gpu-node:nodeuser") {
		t.Errorf("QUEUE_WAIT: %q (хочу имя + узел)", text)
	}
}

// ---- п.2: одно сообщение / напоминания / одна правка ---------------------

// TestForum_DedupeRemindResolve — условие держится 50 мин (виртуальные
// часы, remind 15 мин) → ровно 1 sendMessage + 3 напоминания (ответы на
// первое сообщение) + 1 editMessageText «✔ решено через 50 мин». Пока
// условие держится — никаких новых сообщений и редакций.
func TestForum_DedupeRemindResolve(t *testing.T) {
	const sid = "01AB3DEF7K2M"
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f, tg, vclk := newTestForum(t, func(tc *config.Telegram) {
		tc.Token = "test-token"
		tc.RemindEveryMin = 15
		tc.Kinds = []string{"QUEUE_WAIT"}
		tc.QueueWaitWarnSec = 600
		tc.Targets = []config.Target{{Name: "RunPilot", ChatID: -1004292530645, ThreadID: 1}}
	}, t0)
	st := f.st
	if err := st.CreateSession(store.SessionRecord{
		SID: sid, Name: "BotBoss B", Host: "gpu-node", OsUser: "nodeuser",
		State: model.SessionQueued,
	}); err != nil {
		t.Fatalf("session: %v", err)
	}
	if err := st.QueueUpsert(model.QueueEntry{
		SID: sid, Class: model.ClassNormal, EnqueuedAt: t0.Add(-11 * time.Minute),
	}); err != nil {
		t.Fatalf("queue: %v", err)
	}
	ctx := context.Background()

	// t0: условие держится → первое и единственное сообщение.
	f.tickQueueWait(ctx)
	if got := tg.count("sendMessage"); got != 1 {
		t.Fatalf("t0: sendMessage=%d, хочу 1", got)
	}
	calls := tg.callsCopy()
	first := calls[0]
	if first.body["text"] == nil || !strings.Contains(first.body["text"].(string), "BotBoss B") {
		t.Errorf("t0: текст=%v", first.body["text"])
	}
	if _, hasThread := first.body["message_thread_id"]; hasThread {
		t.Error("t0: thread_id=1 → message_thread_id должен быть omit")
	}
	if _, hasReply := first.body["reply_to_message_id"]; hasReply {
		t.Error("t0: первое сообщение — не ответ")
	}
	if first.body["reply_markup"] == nil {
		t.Error("t0: нет кнопки «Открыть» (reply_markup)")
	}

	// t0+15/30/45: условие всё ещё держится → только напоминания (ответы),
	// ни одного нового sendMessage-события и ни одной правки.
	for _, plus := range []time.Duration{15 * time.Minute, 30 * time.Minute, 45 * time.Minute} {
		vclk.Advance(time.Minute)
		_ = vclk.Now()
		vclk.Set(t0.Add(plus))
		f.tickReminders(ctx, vclk.Now())
		f.tickQueueWait(ctx)
	}
	if got := tg.count("sendMessage"); got != 4 {
		t.Fatalf("t0+45: sendMessage=%d, хочу 4 (1 первое + 3 напоминания), got=%d", got, tg.count("sendMessage"))
	}
	if got := tg.count("editMessageText"); got != 0 {
		t.Fatalf("t0+45: editMessageText=%d, хочу 0 (условие ещё держится)", got)
	}
	calls = tg.callsCopy()
	for i, want := range map[int]string{1: "уже 15 мин", 2: "уже 30 мин", 3: "уже 45 мин"} {
		body := calls[i].body
		text, _ := body["text"].(string)
		if !strings.Contains(text, "Всё ещё") || !strings.Contains(text, want) {
			t.Errorf("напоминание[%d]: text=%q (хочу «Всё ещё … %s»)", i, text, want)
		}
		rid, _ := body["reply_to_message_id"].(float64)
		if int(rid) != 42 {
			t.Errorf("напоминание[%d]: reply_to=%v, хочу 42 (первое сообщение)", i, body["reply_to_message_id"])
		}
	}

	// t0+50: условие снято (dequeue) → ОДНА правка «✔ решено через 50 мин».
	vclk.Set(t0.Add(50 * time.Minute))
	_ = st.QueueDelete(sid)
	f.tickReminders(ctx, vclk.Now())
	f.tickQueueWait(ctx)
	if got := tg.count("sendMessage"); got != 4 {
		t.Fatalf("t0+50: sendMessage=%d, хочу всё ещё 4", got)
	}
	if got := tg.count("editMessageText"); got != 1 {
		t.Fatalf("t0+50: editMessageText=%d, хочу 1", got)
	}
	calls = tg.callsCopy()
	edit := calls[len(calls)-1]
	if edit.method != "editMessageText" {
		t.Fatalf("последний вызов=%s, хочу editMessageText", edit.method)
	}
	if mid, _ := edit.body["message_id"].(float64); int(mid) != 42 {
		t.Errorf("правка: message_id=%v, хочу 42 (первое сообщение)", edit.body["message_id"])
	}
	if !strings.Contains(edit.body["text"].(string), "✔ решено через 50 мин") {
		t.Errorf("правка: text=%v, хочу «✔ решено через 50 мин»", edit.body["text"])
	}

	// t0+65: условие уже снято — никаких новых вызовов (повторов нет).
	vclk.Set(t0.Add(65 * time.Minute))
	f.tickReminders(ctx, vclk.Now())
	f.tickQueueWait(ctx)
	if got := len(tg.callsCopy()); got != 5 {
		t.Fatalf("t0+65: вызовов=%d, хочу 5 (1+3+1)", got)
	}
}

// TestForum_ResolveServerOverloaded — v0.3.59: DOWN → OVERLOADED (узел
// ожил, но отстаёт) — тема «недоступен» разрешается ОДНОЙ правкой; сам
// OVERLOADED сообщения не шлёт (владелец: только жёлтая точка).
func TestForum_ResolveServerOverloaded(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	f, tg, vclk := newTestForum(t, func(tc *config.Telegram) {
		tc.Token = "test-token"
		tc.RemindEveryMin = 15
		tc.Kinds = []string{"SERVER_DOWN"}
		tc.Targets = []config.Target{{Name: "RunPilot", ChatID: -1004292530645, ThreadID: 1}}
	}, t0)
	ctx := context.Background()

	// t0: сервер DOWN → первое сообщение (тема активна).
	f.handleEvent(ctx, model.Event{Kind: model.KindServerState,
		Server: "srv-gpu", Payload: []byte(`{"state":"DOWN","server":"srv-gpu"}`)}, vclk.Now())
	if got := tg.count("sendMessage"); got != 1 {
		t.Fatalf("t0: sendMessage=%d, хочу 1", got)
	}

	// t0+15: напоминание — тема всё ещё держится.
	vclk.Set(t0.Add(15 * time.Minute))
	f.tickReminders(ctx, vclk.Now())
	if got := tg.count("sendMessage"); got != 2 {
		t.Fatalf("t0+15: sendMessage=%d, хочу 2 (первое + напоминание)", got)
	}

	// t0+16: сервер перешёл в OVERLOADED — тема разрешается ОДНОЙ правкой.
	vclk.Set(t0.Add(16 * time.Minute))
	f.handleEvent(ctx, model.Event{Kind: model.KindServerState,
		Server: "srv-gpu", Payload: []byte(`{"state":"OVERLOADED","server":"srv-gpu"}`)}, vclk.Now())
	if got := tg.count("sendMessage"); got != 2 {
		t.Fatalf("OVERLOADED: sendMessage=%d, хочу всё ещё 2 (OVERLOADED не алертит)", got)
	}
	if got := tg.count("editMessageText"); got != 1 {
		t.Fatalf("OVERLOADED: editMessageText=%d, хочу 1 (тема разрешена)", got)
	}
	calls := tg.callsCopy()
	edit := calls[len(calls)-1]
	if edit.method != "editMessageText" {
		t.Fatalf("последний вызов=%s, хочу editMessageText", edit.method)
	}
	if !strings.Contains(edit.body["text"].(string), "✔ решено через 16 мин") {
		t.Errorf("правка: text=%v, хочу «✔ решено через 16 мин»", edit.body["text"])
	}

	// t0+31: тема разрешена — повторов нет.
	vclk.Set(t0.Add(31 * time.Minute))
	f.tickReminders(ctx, vclk.Now())
	if got := len(tg.callsCopy()); got != 3 {
		t.Fatalf("t0+31: вызовов=%d, хочу 3 (1 первое + 1 напоминание + 1 правка)", got)
	}
}

// TestForum_ResolveServerPaused — v0.3.64 (владелец: «я сам поставил этот
// сервер на паузу»): DOWN → PAUSED разрешает тему ОДНОЙ правкой; сам
// PAUSED сообщения не шлёт; напоминаний после разрешения нет.
func TestForum_ResolveServerPaused(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	f, tg, vclk := newTestForum(t, func(tc *config.Telegram) {
		tc.Token = "test-token"
		tc.RemindEveryMin = 15
		tc.Kinds = []string{"SERVER_DOWN"}
		tc.Targets = []config.Target{{Name: "RunPilot", ChatID: -1004292530645, ThreadID: 1}}
	}, t0)
	ctx := context.Background()

	// t0: сервер DOWN → первое сообщение (тема активна).
	f.handleEvent(ctx, model.Event{Kind: model.KindServerState,
		Server: "srv-gpu", Payload: []byte(`{"state":"DOWN","server":"srv-gpu"}`)}, vclk.Now())
	if got := tg.count("sendMessage"); got != 1 {
		t.Fatalf("t0: sendMessage=%d, хочу 1", got)
	}

	// t0+15: напоминание — тема всё ещё держится.
	vclk.Set(t0.Add(15 * time.Minute))
	f.tickReminders(ctx, vclk.Now())
	if got := tg.count("sendMessage"); got != 2 {
		t.Fatalf("t0+15: sendMessage=%d, хочу 2 (первое + напоминание)", got)
	}

	// t0+16: оператор поставил сервер на паузу — тема разрешается ОДНОЙ
	// правкой; PAUSED сам сообщения не шлёт.
	vclk.Set(t0.Add(16 * time.Minute))
	f.handleEvent(ctx, model.Event{Kind: model.KindServerState,
		Server: "srv-gpu", Payload: []byte(`{"state":"PAUSED","server":"srv-gpu"}`)}, vclk.Now())
	if got := tg.count("sendMessage"); got != 2 {
		t.Fatalf("PAUSED: sendMessage=%d, хочу всё ещё 2 (PAUSED не алертит)", got)
	}
	if got := tg.count("editMessageText"); got != 1 {
		t.Fatalf("PAUSED: editMessageText=%d, хочу 1 (тема разрешена)", got)
	}
	calls := tg.callsCopy()
	edit := calls[len(calls)-1]
	if edit.method != "editMessageText" {
		t.Fatalf("последний вызов=%s, хочу editMessageText", edit.method)
	}
	if !strings.Contains(edit.body["text"].(string), "✔ решено через 16 мин") {
		t.Errorf("правка: text=%v, хочу «✔ решено через 16 мин»", edit.body["text"])
	}

	// t0+31: тема разрешена — повторов нет.
	vclk.Set(t0.Add(31 * time.Minute))
	f.tickReminders(ctx, vclk.Now())
	if got := len(tg.callsCopy()); got != 3 {
		t.Fatalf("t0+31: вызовов=%d, хочу 3 (1 первое + 1 напоминание + 1 правка)", got)
	}
}

// TestForum_ServerDownRemindCap — владелец 2026-12-29: «три сообщения
// максимум. Дальше сообщать не нужно». DOWN держится часами (прод: 18,5 ч —
// ~74 напоминания раньше): ровно первое + 2 «Всё ещё» = 3 sendMessage;
// новые тики — молчание. Решение условия (UP) всё ещё даёт правку
// «✔ решено», а новый DOWN-эпизод получает свежий кап.
func TestForum_ServerDownRemindCap(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	f, tg, vclk := newTestForum(t, func(tc *config.Telegram) {
		tc.Token = "test-token"
		tc.RemindEveryMin = 15
		tc.Kinds = []string{"SERVER_DOWN"}
		tc.Targets = []config.Target{{Name: "RunPilot", ChatID: -1004292530645, ThreadID: 1}}
	}, t0)
	ctx := context.Background()
	down := model.Event{Kind: model.KindServerState,
		Server: "srv-gpu", Payload: []byte(`{"state":"DOWN","server":"srv-gpu"}`)}

	// t0: DOWN → первое сообщение.
	f.handleEvent(ctx, down, vclk.Now())
	if got := tg.count("sendMessage"); got != 1 {
		t.Fatalf("t0: sendMessage=%d, хочу 1", got)
	}

	// t0+15/30: два напоминания — кап не исчерпан.
	for _, plus := range []time.Duration{15 * time.Minute, 30 * time.Minute} {
		vclk.Set(t0.Add(plus))
		f.tickReminders(ctx, vclk.Now())
	}
	if got := tg.count("sendMessage"); got != 3 {
		t.Fatalf("t0+30: sendMessage=%d, хочу 3 (первое + 2 напоминания)", got)
	}
	calls := tg.callsCopy()
	for i, want := range map[int]string{1: "уже 15 мин", 2: "уже 30 мин"} {
		text, _ := calls[i].body["text"].(string)
		if !strings.Contains(text, "Всё ещё") || !strings.Contains(text, want) {
			t.Errorf("напоминание[%d]: text=%q (хочу «Всё ещё … %s»)", i, text, want)
		}
	}

	// t0+45…+225: кап исчерпан — новые тики молчат (прод-сценарий:
	// сервер DOWN часами; раньше здесь шло ~напоминание каждые 15 мин).
	for i := 1; i <= 12; i++ {
		vclk.Set(t0.Add(time.Duration(45+i*15) * time.Minute))
		f.tickReminders(ctx, vclk.Now())
	}
	if got := tg.count("sendMessage"); got != 3 {
		t.Fatalf("t0+225: sendMessage=%d, хочу 3 (кап: молчание после 3-го)", got)
	}

	// UP: условие снято → ОДНА правка «✔ решено» (кап её не блокирует).
	vclk.Set(t0.Add(4 * time.Hour))
	f.handleEvent(ctx, model.Event{Kind: model.KindServerState,
		Server: "srv-gpu", Payload: []byte(`{"state":"UP","server":"srv-gpu"}`)}, vclk.Now())
	if got := tg.count("sendMessage"); got != 3 {
		t.Fatalf("UP: sendMessage=%d, хочу всё ещё 3", got)
	}
	if got := tg.count("editMessageText"); got != 1 {
		t.Fatalf("UP: editMessageText=%d, хочу 1 (тема разрешена)", got)
	}
	calls = tg.callsCopy()
	edit := calls[len(calls)-1]
	if edit.method != "editMessageText" {
		t.Fatalf("последний вызов=%s, хочу editMessageText", edit.method)
	}
	if !strings.Contains(edit.body["text"].(string), "✔ решено через 240 мин") {
		t.Errorf("правка: text=%v", edit.body["text"])
	}

	// Новый DOWN-эпизод — свежий кап: первое сообщение снова шлётся.
	vclk.Set(t0.Add(5 * time.Hour))
	f.handleEvent(ctx, down, vclk.Now())
	if got := tg.count("sendMessage"); got != 4 {
		t.Fatalf("новый эпизод: sendMessage=%d, хочу 4 (свежий кап)", got)
	}
	vclk.Set(t0.Add(5*time.Hour + 15*time.Minute))
	f.tickReminders(ctx, vclk.Now())
	if got := tg.count("sendMessage"); got != 5 {
		t.Fatalf("новый эпизод t+15: sendMessage=%d, хочу 5", got)
	}
}

// TestForum_PausedSilent — владелец 2026-12-29: «если на сервере установлена
// Пауза … вообще никаких сообщений слать не нужно». DOWN → PAUSED: одна
// правка «✔ решено», дальше час тиков — ни одного нового сообщения; новый
// DOWN-эпизод после PAUSED шлётся заново (свежий кап).
func TestForum_PausedSilent(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	f, tg, vclk := newTestForum(t, func(tc *config.Telegram) {
		tc.Token = "test-token"
		tc.RemindEveryMin = 15
		tc.Kinds = []string{"SERVER_DOWN"}
		tc.Targets = []config.Target{{Name: "RunPilot", ChatID: -1004292530645, ThreadID: 1}}
	}, t0)
	ctx := context.Background()

	f.handleEvent(ctx, model.Event{Kind: model.KindServerState,
		Server: "srv-gpu", Payload: []byte(`{"state":"DOWN","server":"srv-gpu"}`)}, vclk.Now())
	if got := tg.count("sendMessage"); got != 1 {
		t.Fatalf("t0: sendMessage=%d, хочу 1", got)
	}

	// PAUSED: тишина + одна правка.
	vclk.Set(t0.Add(10 * time.Minute))
	f.handleEvent(ctx, model.Event{Kind: model.KindServerState,
		Server: "srv-gpu", Payload: []byte(`{"state":"PAUSED","server":"srv-gpu"}`)}, vclk.Now())
	if got := tg.count("sendMessage"); got != 1 {
		t.Fatalf("PAUSED: sendMessage=%d, хочу 1 (PAUSED не алертит)", got)
	}
	if got := tg.count("editMessageText"); got != 1 {
		t.Fatalf("PAUSED: editMessageText=%d, хочу 1 (тема разрешена)", got)
	}

	// Час тиков на паузе — ни одного нового сообщения (машина выключена,
	// пробы прилипают к PAUSED — событий нет; напоминаний тоже нет).
	for i := 1; i <= 4; i++ {
		vclk.Set(t0.Add(10 * time.Minute + time.Duration(i*15) * time.Minute))
		f.tickReminders(ctx, vclk.Now())
	}
	if got := tg.count("sendMessage"); got != 1 {
		t.Fatalf("пауза: sendMessage=%d, хочу 1 (тишина при PAUSED)", got)
	}

	// Сняли паузу, сервер снова DOWN — свежий эпизод шлётся.
	vclk.Set(t0.Add(2 * time.Hour))
	f.handleEvent(ctx, model.Event{Kind: model.KindServerState,
		Server: "srv-gpu", Payload: []byte(`{"state":"DOWN","server":"srv-gpu"}`)}, vclk.Now())
	if got := tg.count("sendMessage"); got != 2 {
		t.Fatalf("после паузы: sendMessage=%d, хочу 2 (новый эпизод)", got)
	}
}

// ---- п.3: настройка без рестарта (reload) --------------------------------

// pollUntil — ожидание условия (EventRecord асинхронный: writeCh).
func pollUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("ожидание: %s (2 с)", what)
}

// TestForum_ReloadNoRestart — цели добавлены в БД БЕЗ рестарта координатора:
// следующий тик уже шлёт в новую цель.
func TestForum_ReloadNoRestart(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	f, tg, vclk := newTestForum(t, func(tc *config.Telegram) {
		tc.Token = "test-token"
		tc.Kinds = []string{"NODE_OFFLINE"}
		tc.Targets = []config.Target{{Name: "A", ChatID: -1001, ThreadID: 1}}
	}, t0)
	ctx := context.Background()
	_ = f.st.EventRecord(model.Event{TS: vclk.Now(), Kind: model.KindNodeState,
		Payload: []byte(`{"state":"DOWN","host":"n1"}`)})
	pollUntil(t, "событие в A", func() bool {
		f.tickEvents(ctx)
		return countByChat(tg, "sendMessage", -1001) >= 1
	})
	if n := countByChat(tg, "sendMessage", -1001); n != 1 {
		t.Fatalf("A: sendMessage=%d, хочу 1", n)
	}
	if n := countByChat(tg, "sendMessage", -1002); n != 0 {
		t.Fatalf("B до добавления: sendMessage=%d, хочу 0", n)
	}
	// цель B добавлена в БД (без рестарта форума).
	seedTg(t, f.st, func(tc *config.Telegram) {
		tc.Token = "test-token"
		tc.Kinds = []string{"NODE_OFFLINE"}
		tc.Targets = []config.Target{
			{Name: "A", ChatID: -1001, ThreadID: 1},
			{Name: "B", ChatID: -1002, ThreadID: 5},
		}
	})
	_ = f.st.EventRecord(model.Event{TS: vclk.Now(), Kind: model.KindNodeState,
		Payload: []byte(`{"state":"DOWN","host":"n2"}`)})
	pollUntil(t, "событие в B (без рестарта)", func() bool {
		f.tickEvents(ctx) // reload внутри тика
		return countByChat(tg, "sendMessage", -1002) >= 1
	})
	if n := countByChat(tg, "sendMessage", -1002); n != 1 {
		t.Fatalf("B после добавления: sendMessage=%d, хочу 1 (без рестарта)", n)
	}
}

// TestForum_NodeOfflineSessionList — v0.3.68 (ТЗ 1.2): уведомление об
// offline-узле — ОДНО на узел со списком имён его сессий (не по одному на
// сессию); при возврате узла это же сообщение обновляется (правка
// «✔ решено через N мин»).
func TestForum_NodeOfflineSessionList(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	f, tg, vclk := newTestForum(t, func(tc *config.Telegram) {
		tc.Token = "test-token"
		tc.Kinds = []string{"NODE_OFFLINE"}
		tc.Targets = []config.Target{{Name: "A", ChatID: -1001, ThreadID: 1}}
	}, t0)
	ctx := context.Background()
	for _, s := range []struct{ sid, name string }{
		{"01AB3DEF7K2M", "OlvinLab"}, {"02CD4EFG8L3N", "PartyPad"},
	} {
		if err := f.st.CreateSession(store.SessionRecord{
			SID: s.sid, Name: s.name, Host: "n1", OsUser: "nodeuser",
			State: model.SessionIdle,
		}); err != nil {
			t.Fatalf("session: %v", err)
		}
	}
	// Узел оффлайн: одно сообщение со списком имён обеих сессий.
	_ = f.st.EventRecord(model.Event{TS: vclk.Now(), Kind: model.KindNodeState,
		Payload: []byte(`{"state":"DOWN","host":"n1:nodeuser"}`)})
	pollUntil(t, "сообщение об offline-узле", func() bool {
		f.tickEvents(ctx)
		return countByChat(tg, "sendMessage", -1001) >= 1
	})
	if n := countByChat(tg, "sendMessage", -1001); n != 1 {
		t.Fatalf("sendMessage=%d, хочу 1 (одно на узел, не по одному на сессию)", n)
	}
	var text string
	for _, c := range tg.callsCopy() {
		if c.method == "sendMessage" {
			text, _ = c.body["text"].(string)
		}
	}
	if !strings.Contains(text, "OlvinLab") || !strings.Contains(text, "PartyPad") {
		t.Fatalf("текст без списка имён сессий узла: %q", text)
	}
	// Повторный тик: сообщение не дублируется (условие держится).
	f.tickEvents(ctx)
	if n := countByChat(tg, "sendMessage", -1001); n != 1 {
		t.Fatalf("sendMessage после повтора=%d, хочу 1", n)
	}

	// Возврат узла: то же сообщение обновляется правкой «✔ решено».
	_ = f.st.EventRecord(model.Event{TS: vclk.Now(), Kind: model.KindNodeState,
		Payload: []byte(`{"state":"UP","host":"n1:nodeuser"}`)})
	pollUntil(t, "правка при возврате узла", func() bool {
		f.tickEvents(ctx)
		return countByChat(tg, "editMessageText", -1001) >= 1
	})
	var editID int
	var editText string
	for _, c := range tg.callsCopy() {
		if c.method == "editMessageText" {
			v, _ := c.body["message_id"].(float64)
			editID = int(v)
			editText, _ = c.body["text"].(string)
		}
	}
	if editID == 0 {
		t.Fatalf("правка без message_id исходного сообщения")
	}
	if !strings.Contains(editText, "✔ решено") {
		t.Fatalf("текст правки: %q, хочу «✔ решено…»", editText)
	}
}

func countByChat(tg *fakeTG, method string, chatID int64) int {
	n := 0
	for _, c := range tg.callsCopy() {
		if c.method != method {
			continue
		}
		if v, _ := c.body["chat_id"].(float64); int64(v) == chatID {
			n++
		}
	}
	return n
}

// TestForum_CheckTokenAndGetUpdates — getMe (Проверить токен) и find-chats
// (бот запоминает группы/темы из сообщений).
func TestForum_CheckTokenAndGetUpdates(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	f, tg, _ := newTestForum(t, func(tc *config.Telegram) {
		tc.Token = "test-token"
		tc.Targets = []config.Target{{Name: "A", ChatID: -1001, ThreadID: 1}}
	}, t0)
	ctx := context.Background()
	name, err := f.CheckToken(ctx)
	if err != nil || !strings.Contains(name, "runpilot_bot") {
		t.Fatalf("CheckToken: %q err=%v", name, err)
	}
	tg.updates = []tgUpdate{
		{UpdateID: 1, Message: &tgMessageIn{
			From: &tgUser{ID: 187636719, Name: "оператор"},
			Chat: &tgChat{ID: -1004292530645, Title: "RunPilot"},
		}},
		{UpdateID: 2, CallbackQuery: &tgCallbackQuery{
			ID: "cb", From: tgUser{ID: 187636719}, FromChat: &tgChat{ID: -1004292530645, Title: "RunPilot"},
		}},
	}
	chats, err := f.FindChats(ctx)
	if err != nil {
		t.Fatalf("FindChats: %v", err)
	}
	found := false
	for _, c := range chats {
		if c.ChatID == -1004292530645 && c.Name == "RunPilot" {
			found = true
		}
	}
	if !found {
		t.Errorf("FindChats: нет найденного чата %v", chats)
	}
}

// ---- отправка ------------------------------------------------------------

// TestForum_ThreadIDOmittedForGeneral — thread_id 0/1 → поле omit; ≠0/1 →
// отправляется.
func TestForum_ThreadIDOmittedForGeneral(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	f, tg, _ := newTestForum(t, func(tc *config.Telegram) {
		tc.Token = "test-token"
		tc.Targets = []config.Target{{Name: "A", ChatID: -1004292530645, ThreadID: 1}}
	}, t0)
	ctx := context.Background()
	if _, err := f.sendOne(ctx, []config.Target{{ChatID: -1004292530645, ThreadID: 1}}, "привет", "", 0); err != nil {
		t.Fatalf("sendOne: %v", err)
	}
	calls := tg.callsCopy()
	if _, has := calls[len(calls)-1].body["message_thread_id"]; has {
		t.Error("thread_id=1: message_thread_id должен быть omit")
	}
	_, _ = f.sendOne(ctx, []config.Target{{ChatID: 1, ThreadID: 5}}, "x", "", 0)
	calls = tg.callsCopy()
	if _, has := calls[len(calls)-1].body["message_thread_id"]; !has {
		t.Error("thread_id=5: message_thread_id должен быть отправлен")
	}
}

// countWarnHandler — slog-обработчик, считает WARN «нет целей».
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

// TestForum_NoTargetsRateLimit — «нет целей» логируется не чаще раза в час.
func TestForum_NoTargetsRateLimit(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	f, _, _ := newTestForum(t, nil, t0)
	ch := &countWarnHandler{}
	f.log = slog.New(ch)
	ctx := context.Background()
	if _, err := f.sendOne(ctx, nil, "x", "", 0); err == nil {
		t.Fatal("ожидалась ошибка «нет целей»")
	}
	if ch.count != 1 {
		t.Fatalf("ожидал 1 запись, got %d", ch.count)
	}
	_, _ = f.sendOne(ctx, nil, "y", "", 0)
	if ch.count != 1 {
		t.Fatalf("rate-limit: ожидал 1, got %d", ch.count)
	}
	f.noTargetsMu.Lock()
	f.lastNoTargetsLog = time.Now().Add(-time.Hour - time.Second)
	f.noTargetsMu.Unlock()
	_, _ = f.sendOne(ctx, nil, "z", "", 0)
	if ch.count != 2 {
		t.Fatalf("после часа ожидал 2, got %d", ch.count)
	}
}

// ---- маппинг событий → контекст ------------------------------------------

func TestForum_EventMapping(t *testing.T) {
	cases := []struct {
		ev   model.Event
		kind string
		ok   bool
	}{
		{model.Event{Kind: model.KindNodeState, Payload: []byte(`{"state":"DOWN","host":"n1"}`)}, "NODE_OFFLINE", true},
		{model.Event{Kind: model.KindServerState, Payload: []byte(`{"state":"DOWN","server":"srv-gpu"}`)}, "SERVER_DOWN", true},
		{model.Event{Kind: model.KindHold, Payload: []byte(`{"reason":"APPROVAL_TIMEOUT"}`)}, "PROMPT", true},
		{model.Event{Kind: model.KindServerState, Payload: []byte(`{"state":"UP","server":"srv-gpu"}`)}, "", false},
		{model.Event{Kind: model.KindServerState, Payload: []byte(`{"state":"OVERLOADED","server":"srv-gpu"}`)}, "", false},
		{model.Event{Kind: model.KindNotify, Payload: []byte(`{"action":"crash","detail":"oom"}`)}, "CRIT", true},
		{model.Event{Kind: model.KindNotify, Payload: []byte(`{"action":"stuck_session","detail":"нет хода"}`)}, "STUCK_SESSION", true},
	}
	for _, c := range cases {
		got, ok := eventToCtx(c.ev)
		gotKind := ""
		if got != nil {
			gotKind = got.kind
		}
		if ok != c.ok || (ok && gotKind != c.kind) {
			t.Errorf("eventToCtx(%s): got kind=%q ok=%v, want kind=%q ok=%v", c.ev.Kind, gotKind, ok, c.kind, c.ok)
		}
	}
}

// TestForumCaptureFailed — capture_failed: node/pane/detail в тексте.
func TestForumCaptureFailed(t *testing.T) {
	st := openTestStore(t)
	r := &renderer{st: st}
	c, ok := eventToCtx(model.Event{
		Kind: model.KindNotify,
		Payload: []byte(`{"action":"capture_failed","node":"gpu-node:nodeuser","pane":"%42","detail":"tmux: capture-pane: no server running"}`),
	})
	if !ok {
		t.Fatal("capture_failed: ok=false")
	}
	text, _, _, _ := r.render(c)
	if !strings.Contains(text, "gpu-node:nodeuser") || !strings.Contains(text, "%42") ||
		!strings.Contains(text, "no server running") {
		t.Errorf("text=%q: нет node/pane/detail", text)
	}
	c2, ok2 := eventToCtx(model.Event{
		Kind: model.KindNotify, Payload: []byte(`{"action":"capture_failed","node":"n1","pane":"%1"}`),
	})
	if !ok2 {
		t.Fatal("без detail: ok=false")
	}
	text2, _, _, _ := r.render(c2)
	if !strings.Contains(text2, "n1") || !strings.Contains(text2, "%1") {
		t.Errorf("без detail: text=%q", text2)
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

// ---- кнопки ----------------------------------------------------------------

// TestForum_CallbackAllowedAndRefused — allowed → callback_ok; чужой →
// callback_refused (+аудит в события).
func TestForum_CallbackAllowedAndRefused(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	f, _, _ := newTestForum(t, func(tc *config.Telegram) {
		tc.Token = "test-token"
		tc.AllowedUserIDs = []int64{187636719}
		tc.Targets = []config.Target{{Name: "A", ChatID: -1001, ThreadID: 1}}
	}, t0)
	ctx := context.Background()
	audit := func(wantAction string) []map[string]any {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			evs, _ := f.st.EventList(0, 10)
			var out []map[string]any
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
		return nil
	}
	f.handleCallback(ctx, &tgCallbackQuery{ID: "cb1", From: tgUser{ID: 187636719}, Data: "status"})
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
	f.handleCallback(ctx, &tgCallbackQuery{ID: "cb2", From: tgUser{ID: 999}, Data: "status"})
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
