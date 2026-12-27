package scheduler

// Обрыв потока и исход хода (ТЗ v0.3.71 этап 1, п. 1.6): исход хода
// в closeTurn определяется по статусу И полю error — у оборванного
// потока статус 200, одного статуса недостаточно. UPSTREAM_LOST —
// ERROR_TRANSIENT и продолжение по действующим правилам; успешный
// повтор кодера определяет исход; CLIENT_GONE автоматического
// продолжения не вызывает.
//
// Запуск: go test -run 'TestT4' ./internal/scheduler/

import (
	"strings"
	"testing"
	"time"

	"runpilot/internal/model"
)

// recordTurnRequests — запросы хода (генерирующий путь) с записью в БД
// и дренированием очереди писателя. inflight снимается (RequestTick),
// чтобы ход мог закрыться.
func recordTurnRequests(t *testing.T, h *harn, sid string, errs ...string) {
	t.Helper()
	now := h.clk.Now()
	for _, e := range errs {
		h.sch.RequestTick(sid, true)
		if err := h.st.RequestRecord(model.Request{
			SID: sid, Server: "s", Path: "v1/chat/completions", Status: 200,
			TStart: now, TEnd: now, Error: e,
		}); err != nil {
			t.Fatal(err)
		}
		h.sch.RequestTick(sid, false)
	}
	h.flushWrites(t)
}

// paneWorked — кодер отработал: панель BUSY → IDLE ПОСЛЕ старта хода
// (анти-фантом), тишина ≥ done_quiet, стабильность ≥ done_stable.
func paneWorked(t *testing.T, h *harn, sid string) {
	t.Helper()
	h.setPane(sid, "host", model.PaneBusy, 1, false)
	h.advance(time.Second)
	h.setPane(sid, "host", model.PaneIdle, 2, false)
	h.advance(time.Duration(h.cfg.Turn.DoneQuietSec+h.cfg.Turn.DoneStableSec+1) * time.Second)
}

// Т4 — ход: успешный запрос, затем обрыв — исход ERROR_TRANSIENT, сессия
// в очереди на продолжение. Обрыв, затем успешный повтор кодера — OK.
// CLIENT_GONE — без автоматического продолжения.
func TestT4TurnOutcomeByError(t *testing.T) {
	t.Run("abort-after-ok", func(t *testing.T) {
		h := newHarn(t, []ServerView{srv("s", 10, 1)})
		runningWithLease(t, h, "s1", "host", "s")
		// Успешный запрос, затем обрыв потока (статус 200 + UPSTREAM_LOST):
		// исход определяет ПОСЛЕДНИЙ запрос — обрыв.
		recordTurnRequests(t, h, "s1", "", "UPSTREAM_LOST")
		paneWorked(t, h, "s1")
		h.tick()

		if oc, ok := h.turnOutcome(t, "s1"); !ok || oc != model.TurnError {
			t.Fatalf("исход хода=%q (найдено=%v), хочу ERROR (TRANSIENT)", oc, ok)
		}
		if st := h.sessionState("s1"); st != model.SessionQueued {
			t.Fatalf("state=%s, хочу QUEUED (очередь на продолжение)", st)
		}
		e, ok := h.queueEntry("s1")
		if !ok {
			t.Fatal("RESUME-записи очереди нет")
		}
		if e.Mode != model.QueueModeResume {
			t.Fatalf("mode=%q, хочу resume", e.Mode)
		}
		if sess := h.session("s1"); sess.Attempts != 1 {
			t.Fatalf("attempts=%d, хочу 1", sess.Attempts)
		}
		if _, ok := h.leaseOf("s1"); ok {
			t.Fatal("аренда не снята")
		}
	})

	t.Run("ok-after-retry", func(t *testing.T) {
		h := newHarn(t, []ServerView{srv("s", 10, 1)})
		runningWithLease(t, h, "s1", "host", "s")
		// Обрыв, затем успешный повтор кодера: исход определяет ПОВТОР.
		recordTurnRequests(t, h, "s1", "UPSTREAM_LOST", "")
		paneWorked(t, h, "s1")
		h.tick()

		if oc, ok := h.turnOutcome(t, "s1"); !ok || oc != model.TurnOK {
			t.Fatalf("исход хода=%q (найдено=%v), хочу OK", oc, ok)
		}
		if st := h.sessionState("s1"); st != model.SessionIdle {
			t.Fatalf("state=%s, хочу IDLE", st)
		}
		if sess := h.session("s1"); sess.Attempts != 0 {
			t.Fatalf("attempts=%d, хочу 0 (успех сбрасывает)", sess.Attempts)
		}
		if _, ok := h.queueEntry("s1"); ok {
			t.Fatal("успех не перепостанавливается (нет RESUME-записи)")
		}
	})

	t.Run("client-gone-no-resume", func(t *testing.T) {
		h := newHarn(t, []ServerView{srv("s", 10, 1)})
		runningWithLease(t, h, "s1", "host", "s")
		// Уход клиента (CLIENT_GONE): автоматического продолжения нет.
		recordTurnRequests(t, h, "s1", "CLIENT_GONE")
		paneWorked(t, h, "s1")
		h.tick()

		if oc, ok := h.turnOutcome(t, "s1"); !ok || oc != model.TurnError {
			t.Fatalf("исход хода=%q (найдено=%v), хочу ERROR", oc, ok)
		}
		if st := h.sessionState("s1"); st != model.SessionHold {
			t.Fatalf("state=%s, хочу HOLD", st)
		}
		if hr := h.session("s1").HoldReason; hr != model.HoldUpstream4XX {
			t.Fatalf("hold_reason=%s, хочу UPSTREAM_4XX", hr)
		}
		if _, ok := h.queueEntry("s1"); ok {
			t.Fatal("CLIENT_GONE не перепостанавливается (нет RESUME-записи)")
		}
		// Уведомление говорит про уход клиента, а не про 4xx.
		found := false
		for _, n := range h.notified {
			if strings.Contains(n, "клиент ушёл") {
				found = true
			}
			if strings.Contains(n, "4xx") {
				t.Fatalf("уведомление про 4xx при уходе клиента: %q", n)
			}
		}
		if !found {
			t.Fatalf("уведомления нет: %v", h.notified)
		}
	})
}