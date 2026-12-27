package api

// ТЗ v0.3.71 4.1 (Т8): событие capture_failed — ОДНО на серию сбоев
// (N=paneCaptureFailMax подряд); успешный снимок завершает серию; новая
// серия — новое событие. Причина сбоя (CaptureErr) узел несёт на каждом
// снимке-сбое; координатор различает «снимок не получен» (CaptureFailed)
// и «экран не распознан» (capture удался, State=UNKNOWN без признака).

import (
	"database/sql"
	"encoding/json"
	"testing"

	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/store"
)

// flushEvents — барьер очереди писателя: DoWrite синхронен и идёт тем же
// единственным писателем (FIFO), поэтому после него все ранее поставленные
// QueueWrite-события гарантированно в БД (дренирование — как в тестах
// планировщика).
func flushEvents(t *testing.T, st *store.Store) {
	t.Helper()
	if err := st.DoWrite(func(tx *sql.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

// notifyActions — события KindNotify с действием action (из payload) в
// порядке записи. Общий помощник capture_failed_test.go / rights_test.go.
func notifyActions(t *testing.T, st *store.Store, action string) []map[string]any {
	t.Helper()
	flushEvents(t, st)
	events, err := st.EventList(0, 500)
	if err != nil {
		t.Fatalf("EventList: %v", err)
	}
	var out []map[string]any
	for _, e := range events {
		if e.Kind != model.KindNotify {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(e.Payload, &m); err != nil {
			continue
		}
		if a, _ := m["action"].(string); a == action {
			out = append(out, m)
		}
	}
	return out
}

// paneCaptureMsg — снимок панели для ApplyNodeMsg (KindPane).
func paneCaptureMsg(paneID, sid, state string, hash uint64, captureFailed bool, capErr string) proto.Msg {
	m := proto.New(proto.KindPane)
	m.Pane = &proto.Pane{
		PaneID: paneID, SID: sid, State: state, Hash: hash,
		CaptureFailed: captureFailed, CaptureErr: capErr,
	}
	return m
}

// TestCaptureFailedEventOncePerSeries — ТЗ 4.1: событие capture_failed
// ОДНО на серию: до N-го подряд сбоя событий нет; на N-м — одно (с
// причиной сбоя); повтор серии — без дубля; успешный снимок завершает
// серию; новая серия — новое событие.
func TestCaptureFailedEventOncePerSeries(t *testing.T) {
	_, st, srv, _ := unmanagedTestServer(t)
	const nodeID = "gpu-node:nodeuser"
	const paneID = "%42"
	const sid = "CS1"
	const err1 = "tmux: capture-pane: no server running"

	// До N-го сбоя: событий нет (порог N — анти-спам).
	for i := 1; i < paneCaptureFailMax; i++ {
		srv.ApplyNodeMsg(nodeID, paneCaptureMsg(paneID, sid, "UNKNOWN", uint64(i), true, err1))
	}
	if evs := notifyActions(t, st, "capture_failed"); len(evs) != 0 {
		t.Fatalf("до N-го сбоя: событий = %d, хочу 0", len(evs))
	}

	// N-й подряд сбой → ОДНО событие с причиной сбоя и идентификаторами.
	srv.ApplyNodeMsg(nodeID, paneCaptureMsg(paneID, sid, "UNKNOWN", uint64(paneCaptureFailMax), true, err1))
	evs := notifyActions(t, st, "capture_failed")
	if len(evs) != 1 {
		t.Fatalf("на N-м сбое: событий = %d, хочу 1", len(evs))
	}
	if evs[0]["detail"] != err1 {
		t.Errorf("detail = %v, хочу %q — причина сбоя обязательна", evs[0]["detail"], err1)
	}
	if evs[0]["pane"] != paneID || evs[0]["sid"] != sid || evs[0]["node"] != nodeID {
		t.Errorf("pane/sid/node = %v/%v/%v, хочу %s/%s/%s",
			evs[0]["pane"], evs[0]["sid"], evs[0]["node"], paneID, sid, nodeID)
	}

	// N+1-й сбой той же серии → без дубля.
	srv.ApplyNodeMsg(nodeID, paneCaptureMsg(paneID, sid, "UNKNOWN", uint64(paneCaptureFailMax+1), true, err1))
	if evs := notifyActions(t, st, "capture_failed"); len(evs) != 1 {
		t.Fatalf("повтор серии: событий = %d, хочу 1 (одно на серию)", len(evs))
	}

	// Успешный снимок — серия завершена.
	srv.ApplyNodeMsg(nodeID, paneCaptureMsg(paneID, sid, "IDLE", 100, false, ""))

	// Новая серия: до N-го — событий нет; на N-м — второе событие.
	const err2 = "tmux: capture-pane: failed"
	for i := 1; i < paneCaptureFailMax; i++ {
		srv.ApplyNodeMsg(nodeID, paneCaptureMsg(paneID, sid, "UNKNOWN", uint64(200+i), true, err2))
	}
	if evs := notifyActions(t, st, "capture_failed"); len(evs) != 1 {
		t.Fatalf("новая серия до N-го: событий = %d, хочу 1", len(evs))
	}
	srv.ApplyNodeMsg(nodeID, paneCaptureMsg(paneID, sid, "UNKNOWN", 300, true, err2))
	evs = notifyActions(t, st, "capture_failed")
	if len(evs) != 2 {
		t.Fatalf("новая серия на N-м: событий = %d, хочу 2", len(evs))
	}
	if evs[1]["detail"] != err2 {
		t.Errorf("detail второй серии = %v, хочу %q", evs[1]["detail"], err2)
	}
}

// TestCaptureFailedPerPaneCounter — счётчик серии — по паре
// (узел, панель): сбои другой панели не смешиваются с серией первой;
// серия каждой панели даёт своё событие.
func TestCaptureFailedPerPaneCounter(t *testing.T) {
	_, st, srv, _ := unmanagedTestServer(t)
	const nodeID = "gpu-node:nodeuser"
	const errX = "tmux: capture-pane: dead"

	// Панель A: 2 сбоя (<N) — событий нет. Панель B: N сбоев — событие B.
	srv.ApplyNodeMsg(nodeID, paneCaptureMsg("%A1", "SA", "UNKNOWN", 1, true, errX))
	srv.ApplyNodeMsg(nodeID, paneCaptureMsg("%A1", "SA", "UNKNOWN", 2, true, errX))
	for i := 1; i <= paneCaptureFailMax; i++ {
		srv.ApplyNodeMsg(nodeID, paneCaptureMsg("%B1", "SB", "UNKNOWN", uint64(i), true, errX))
	}
	evs := notifyActions(t, st, "capture_failed")
	if len(evs) != 1 || evs[0]["pane"] != "%B1" {
		t.Fatalf("события = %v, хочу одно по панели B", evs)
	}

	// A: третий сбой — событие по панели A (своя серия).
	srv.ApplyNodeMsg(nodeID, paneCaptureMsg("%A1", "SA", "UNKNOWN", 3, true, errX))
	evs = notifyActions(t, st, "capture_failed")
	if len(evs) != 2 || evs[1]["pane"] != "%A1" {
		t.Fatalf("события = %v, хочу второе по панели A", evs)
	}
}