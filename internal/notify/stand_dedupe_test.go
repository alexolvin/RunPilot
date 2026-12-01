//go:build stand

// v0.3.10 (п.2) — стенд-тест виртуальных часов: условие (сессия в очереди)
// держится 50 мин → ровно 1 sendMessage + 3 напоминания (ответы на первое
// сообщение, каждые remind_every_min=15) + 1 editMessageText «✔ решено
// через 50 мин». Пока условие держится — ни одного нового сообщения/правки.
//
// Запись raw-вызовов Bot API (полные тела sendMessage/editMessageText) — в
// jsonl-файл RP_EVIDENCE_PATH.
//
// Запуск:
//   RP_EVIDENCE_PATH=docs/evidence/v0.3.10/2-raw-api-calls.jsonl \
//   go test -tags stand -run TestStandDedupeRawCalls -v ./internal/notify/

package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/store"
)

func TestStandDedupeRawCalls(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f, tg, vclk := newTestForum(t, func(tc *config.Telegram) {
		tc.Token = "stand-token"
		tc.RemindEveryMin = 15
		tc.Kinds = []string{"QUEUE_WAIT"}
		tc.QueueWaitWarnSec = 600
		// Реальная цель боевого стенда (супергруппа RunPilot, тема General).
		tc.Targets = []config.Target{{Name: "RunPilot", ChatID: -1004292530645, ThreadID: 1}}
	}, t0)
	st := f.st
	const sid = "KRTTWE7BDE" // реальная сессия стенда (PhoneBroker)
	if err := st.CreateSession(store.SessionRecord{
		SID: sid, Name: "PhoneBroker", Host: "vzu5-wall", OsUser: "user",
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

	// t0: первое и единственное сообщение о событии.
	f.tickQueueWait(ctx)
	mark(t, tg, "t0: условие возникло")

	// t0+15/30/45: условие держится → только напоминания-ответы.
	for _, plus := range []time.Duration{15 * time.Minute, 30 * time.Minute, 45 * time.Minute} {
		vclk.Set(t0.Add(plus))
		f.tickReminders(ctx, vclk.Now())
		f.tickQueueWait(ctx)
		mark(t, tg, fmt.Sprintf("t0+%v: условие всё ещё держится", plus))
	}
	if got := tg.count("editMessageText"); got != 0 {
		t.Fatalf("пока условие держится: editMessageText=%d, хочу 0", got)
	}

	// t0+50: условие снято (декодирование из очереди) → одна правка.
	vclk.Set(t0.Add(50 * time.Minute))
	_ = st.QueueDelete(sid)
	f.tickReminders(ctx, vclk.Now())
	f.tickQueueWait(ctx)
	mark(t, tg, "t0+50m: условие снято (dequeue)")

	// t0+65: ничего нового.
	vclk.Set(t0.Add(65 * time.Minute))
	f.tickReminders(ctx, vclk.Now())
	f.tickQueueWait(ctx)

	// Итог: ровно 1 первое + 3 напоминания + 1 правка = 5 вызовов.
	total := len(tg.callsCopy())
	if got := tg.count("sendMessage"); got != 4 {
		t.Fatalf("sendMessage=%d, хочу 4 (1 первое + 3 напоминания)", got)
	}
	if got := tg.count("editMessageText"); got != 1 {
		t.Fatalf("editMessageText=%d, хочу 1", got)
	}
	if total != 5 {
		t.Fatalf("всего вызовов=%d, хочу 5", total)
	}

	if p := os.Getenv("RP_EVIDENCE_PATH"); p != "" {
		if err := dumpCalls(p, tg.callsCopy()); err != nil {
			t.Fatalf("dump: %v", err)
		}
	}
	t.Logf("итог: %d вызовов Bot API (sendMessage=%d, editMessageText=%d)",
		total, tg.count("sendMessage"), tg.count("editMessageText"))
}

// mark — контрольная точка срабатывания (для отчёта по шагам).
func mark(t *testing.T, tg *fakeTG, what string) {
	t.Helper()
	t.Logf("%s (всего вызовов: %d)", what, len(tg.callsCopy()))
	if strings.Contains(what, "t0: ") {
		if n := tg.count("sendMessage"); n != 1 {
			t.Fatalf("%s: sendMessage=%d, хочу 1", what, n)
		}
	}
}

// dumpCalls — raw-вызовы Bot API в jsonl (метод + полное тело запроса).
func dumpCalls(path string, calls []call) error {
	fh, err := os.Create(path)
	if err != nil {
		return err
	}
	defer fh.Close()
	enc := json.NewEncoder(fh)
	for i, c := range calls {
		err := enc.Encode(map[string]any{"seq": i + 1, "method": c.method, "body": c.body})
		if err != nil {
			return err
		}
	}
	return nil
}
