package scheduler

// v0.3.68 (ТЗ 1.5): рестарт координатора — узел с живыми сессиями, не
// подключившийся с момента старта, считается отсутствующим с момента
// старта; его сессии проходят 1.2 (HOLD(NODE_LOST) через
// node_lost_release_sec) и 1.3 (NodeReturn при возврате узла).

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"runpilot/internal/model"
	"runpilot/internal/proto"
)

// restart — рестарт координатора: второй планировщик на той же БД и тех же
// часах. Реестры в памяти (узлы, снимки панелей) пусты, как при настоящем
// рестарте; уведомления и закрытия удержаний — общие со стендом (захват
// замыканием на h).
func restart(t *testing.T, h *harn) *harn {
	t.Helper()
	panes := &fakePanes{bySID: map[string]PaneSnap{}, byPane: map[string]PaneSnap{}}
	sch := New(Options{
		Cfg: h.cfg, Store: h.st, Clk: h.clk, Servers: h.srv, Panes: panes,
		Dispatch: func(ctx context.Context, key model.PaneKey, m proto.Msg) (proto.Msg, error) {
			return proto.Msg{}, errors.New("dispatch отключён в тесте")
		},
		ResumeText:      "continue",
		NoAsyncDispatch: true,
		HeldClose:       func(sid string) bool { h.heldClosed[sid]++; return true },
		Notify:          func(text string) { h.notified = append(h.notified, text) },
		Reload:          func() error { return h.st.LoadWorkingInto(h.cfg) },
	})
	r := &harn{t: t, clk: h.clk, st: h.st, srv: h.srv, panes: panes,
		cfg: h.cfg, heldClosed: h.heldClosed, dbPath: h.dbPath}
	r.sch = sch
	return r
}

// ТЗ 1.5 + 1.2 + 1.3: узел с RUNNING-сессией не подключился после рестарта
// — отсутствие считается с момента старта (до node_lost_release_sec — тишина,
// после — HOLD(NODE_LOST) с прежним состоянием, снятой арендой и одним
// уведомлением на узел); реконнект (NodeSeen + полный список) возвращает
// сессию по таблице 1.3 (ход не завершён, панель в простое → QUEUED resume).
func TestMarkAbsentFromStartup(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "RestartOne", "node1", model.SessionRunning, model.ClassNormal, model.NoConstraint)
	if _, err := h.st.LeaseCreate(model.Lease{SID: "s1", Server: "s", Slot: 1,
		State: model.LeaseActive, Origin: model.LeaseOriginImplicit, GrantedAt: h.clk.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.TurnStart("s1", h.clk.Now()); err != nil {
		t.Fatal(err)
	}
	h.setPane("s1", "node1", model.PaneBusy, 1, false)

	// Рестарт координатора: новый планировщик, узел ещё не подключился.
	r := restart(t, h)
	r.sch.MarkAbsentFromStartup()

	rel := time.Duration(h.cfg.Turn.NodeLostReleaseSec) * time.Second
	// До node_lost_release_sec от момента старта — сессия не тронута.
	r.advance(rel - time.Second)
	r.tick()
	if st := r.sessionState("s1"); st != model.SessionRunning {
		t.Fatalf("до release: state=%s, хочу RUNNING", st)
	}
	// После — 1.2: HOLD(NODE_LOST), прежнее состояние, аренда снята.
	r.advance(2 * time.Second)
	r.tick()
	rec := r.session("s1")
	if rec.State != model.SessionHold || rec.HoldReason != model.HoldNodeLost ||
		rec.NodeLostPrevState != string(model.SessionRunning) {
		t.Fatalf("1.2: state=%s hold=%q prev=%q, хочу HOLD(NODE_LOST)/RUNNING",
			rec.State, rec.HoldReason, rec.NodeLostPrevState)
	}
	if _, ok := r.leaseOf("s1"); ok {
		t.Fatal("1.2: аренда не снята")
	}
	// Уведомление ОДНО на узел с именем сессии (1.2).
	var found int
	for _, n := range h.notified {
		if strings.Contains(n, "node1") && strings.Contains(n, "RestartOne") {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("1.2: уведомлений с узлом = %d (хочу 1): %v", found, h.notified)
	}

	// Реконнект — 1.3: NodeSeen снимает отсутствие, полный список панелей
	// возвращает сессию. Ход не завершён, панель в простое → QUEUED resume.
	r.sch.NodeSeen("node1")
	r.setPane("s1", "node1", model.PaneIdle, 1, false)
	r.sch.NodeReturn("node1")
	rec = r.session("s1")
	if rec.State != model.SessionQueued || rec.HoldReason != "" {
		t.Fatalf("1.3: state=%s hold=%q, хочу QUEUED/''", rec.State, rec.HoldReason)
	}
	if e, ok := r.queueEntry("s1"); !ok || e.Mode != model.QueueModeResume {
		t.Fatalf("1.3: запись очереди=%+v (ok=%v), хочу resume", e, ok)
	}
}

// ТЗ 1.5: узел, подключившийся до вызова (NodeSeen), отсутствующим не
// считается — его сессии живут обычным порядком; GONE-сессии узла не
// считаются живыми (узел без них не держится за планировщиком).
func TestMarkAbsentFromStartupSkipsSeen(t *testing.T) {
	h := newHarn(t, []ServerView{srv("s", 10, 1)})
	h.addSession("s1", "SeenOne", "node1", model.SessionIdle, model.ClassNormal, model.NoConstraint)
	h.addSession("s2", "GoneOne", "node2", model.SessionGone, model.ClassNormal, model.NoConstraint)
	h.addSession("s3", "LiveOne", "node3", model.SessionIdle, model.ClassNormal, model.NoConstraint)

	r := restart(t, h)
	r.sch.NodeSeen("node1") // подключился до старта-хука
	r.sch.MarkAbsentFromStartup()

	rel := time.Duration(h.cfg.Turn.NodeLostReleaseSec) * time.Second
	r.advance(rel + time.Second)
	r.tick()

	if st := r.sessionState("s1"); st != model.SessionIdle {
		t.Fatalf("node1 (подключён): state=%s, хочу IDLE — не отсутствующий", st)
	}
	if st := r.sessionState("s3"); st != model.SessionHold {
		t.Fatalf("node3 (не подключался): state=%s, хочу HOLD(NODE_LOST)", st)
	}
	if rec := r.session("s3"); rec.HoldReason != model.HoldNodeLost ||
		rec.NodeLostPrevState != string(model.SessionIdle) {
		t.Fatalf("node3: hold=%q prev=%q, хочу NODE_LOST/IDLE",
			rec.HoldReason, rec.NodeLostPrevState)
	}
	if st := r.sessionState("s2"); st != model.SessionGone {
		t.Fatalf("node2 (GONE): state=%s, хочу GONE без изменений", st)
	}
}
