package scheduler

import (
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"runpilot/internal/model"
	"runpilot/internal/store"
)

// flush — синхронный барьер: DoWrite проходит через тот же FIFO-писатель,
// поэтому дожидается всех ранее поставленных в очередь записей (в т.ч.
// асинхронных EventRecord). Без него EventList может не увидеть событие.
func (h *harn) flush() {
	if err := h.st.DoWrite(func(tx *sql.Tx) error { return nil }); err != nil {
		h.t.Fatal(err)
	}
}

// makeQueuedStale — сессия в очереди на узле host:user с заданной давностью
// постановки и причиной непригодности.
func (h *harn) makeQueuedStale(t *testing.T, sid string, waited time.Duration, reason string) {
	t.Helper()
	if err := h.st.CreateSession(store.SessionRecord{
		SID: sid, Name: sid, TmuxSession: sid, PaneID: "p-" + sid,
		Profile: "qwen", Host: "3p14-aaa", OsUser: "user",
		State: model.SessionQueued, StateChangedAt: h.clk.Now(),
		Class: model.ClassNormal, CreatedAt: h.clk.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.st.QueueUpsert(model.QueueEntry{
		SID: sid, Class: model.ClassNormal, EnqueuedAt: h.clk.Now().Add(-waited),
		IneligibleReason: reason,
	}); err != nil {
		t.Fatal(err)
	}
}

// countStaleEvents — сколько событий action=stale_snapshot для sid.
func countStaleEvents(t *testing.T, h *harn, sid string) int {
	t.Helper()
	evs, err := h.st.EventList(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range evs {
		if e.SID != sid || e.Kind != model.KindNotify {
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(e.Payload, &p)
		if p["action"] == "stale_snapshot" {
			n++
		}
	}
	return n
}

// v0.3.4 (3p14): сессия в очереди со stale_snapshot дольше порога (60 с) →
// событие KindNotify action=stale_snapshot с ИМЕНЕМ узла (NodeID), ровно одно
// на постановку. Ниже порога — тишина; повтор тика не дублирует.
func TestTickStaleSnapshotNotify(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	// Порог по умолчанию 60 с — фиксируем предпосылку (defaults → working).
	if got := h.sch.cfg.Notify.Alerts.StaleSnapshotWarnSec; got != 60 {
		t.Fatalf("stale_snapshot_warn_sec = %d, хочу 60 (defaults)", got)
	}
	h.makeQueuedStale(t, "STALE1", 2*time.Minute, model.ReasonStaleSnapshot)
	if n := countStaleEvents(t, h, "STALE1"); n != 0 {
		t.Fatalf("до тика уже есть события: %d", n)
	}

	// waited=120s > 60s → событие с именем узла.
	h.sch.tickStaleSnapshot(h.clk.Now())
	h.flush()
	if n := countStaleEvents(t, h, "STALE1"); n != 1 {
		t.Fatalf("ожидал 1 событие, получил %d", n)
	}
	evs, _ := h.st.EventList(0, 1000)
	var payload map[string]any
	for _, e := range evs {
		if e.SID == "STALE1" {
			_ = json.Unmarshal(e.Payload, &payload)
		}
	}
	if payload["node"] != "3p14-aaa:user" {
		t.Fatalf("node = %v, хочу 3p14-aaa:user", payload["node"])
	}
	if sid, _ := payload["sid"].(string); sid != "STALE1" {
		t.Fatalf("sid = %v", sid)
	}

	// Повторный тик (без продвижения времени) — дубля нет.
	h.sch.tickStaleSnapshot(h.clk.Now())
	h.flush()
	if n := countStaleEvents(t, h, "STALE1"); n != 1 {
		t.Fatalf("после повторного тика событий %d, хочу 1 (дедупликация)", n)
	}
}

// Ниже порога (10 с < 60 с) — события нет.
func TestTickStaleSnapshotBelowThreshold(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.makeQueuedStale(t, "STALE2", 10*time.Second, model.ReasonStaleSnapshot)
	h.sch.tickStaleSnapshot(h.clk.Now())
	h.flush()
	if n := countStaleEvents(t, h, "STALE2"); n != 0 {
		t.Fatalf("ниже порога — ожидал 0 событий, получил %d", n)
	}
}

// Иная причина непригодности (не stale_snapshot) — события нет.
func TestTickStaleSnapshotOtherReason(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.makeQueuedStale(t, "STALE3", 2*time.Minute, "no_eligible_node")
	h.sch.tickStaleSnapshot(h.clk.Now())
	h.flush()
	if n := countStaleEvents(t, h, "STALE3"); n != 0 {
		t.Fatalf("иная причина — ожидал 0 событий, получил %d", n)
	}
}
