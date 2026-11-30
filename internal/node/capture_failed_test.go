package node

// v0.3.6: capture_failed — узел после N подряд неудач capture-pane шлёт
// координатору сигнал CaptureFailed (в поле proto.Pane). Сброс счётчика
// при успешном capture и при исчезновении панели.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"runpilot/internal/proto"
)

// captureFailMax — 3 подряд (из consts.go).
var captureFailErr = errors.New("tmux: capture-pane: failed")

// failCaptureRespond — responder: ps/panes как обычно, capture-pane → err.
func failCaptureRespond(psOut, paneOut string) func(string, ...string) (string, error) {
	return func(name string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		switch {
		case name == "ps":
			return psOut, nil
		case strings.Contains(joined, "capture-pane"):
			return "", captureFailErr
		case strings.Contains(joined, "list-panes"):
			return paneOut, nil
		default:
			return "", nil
		}
	}
}

// TestCaptureFailedNodeSignal — 3 сбоя подряд capture-pane → ровно ОДНО
// сообщение с CaptureFailed=true (на 3-м сбое); после успешного capture
// счётчик сброшен — следующая серия начинает от 1.
func TestCaptureFailedNodeSignal(t *testing.T) {
	const paneID = "%40"
	psOut := "1\t0\t0\t999999\t/sbin/init\n6001\t1\t1000\t50\tqwen\n"
	paneOut := paneLine("cf", paneID, 6001, "qwen", 0, "CF1", "", "/p")

	ex := &fakeExec{respond: failCaptureRespond(psOut, paneOut)}
	n := newTestNode(t, ex)

	var msgs []proto.Msg
	send := func(m proto.Msg) error {
		msgs = append(msgs, m)
		return nil
	}

	// Три цикла с неудачным capture-pane.
	for i := 0; i < captureFailMax; i++ {
		if err := n.cycle(context.Background(), send); err != nil {
			t.Fatalf("цикл %d: %v", i+1, err)
		}
	}

	// Ровно одно сообщение с CaptureFailed=true.
	cfCount := 0
	for _, m := range msgs {
		if m.Type != proto.KindPane || m.Pane == nil {
			continue
		}
		if m.Pane.CaptureFailed {
			cfCount++
			if m.Pane.CaptureErr != captureFailErr.Error() {
				t.Errorf("CaptureErr = %q, хочу %q", m.Pane.CaptureErr, captureFailErr.Error())
			}
			if m.Pane.SID != "CF1" {
				t.Errorf("SID = %q, хочу CF1", m.Pane.SID)
			}
		}
	}
	if cfCount != 1 {
		t.Fatalf("сообщений capture_failed = %d, хочу 1 (всего сообщений: %d)", cfCount, len(msgs))
	}

	// Успешный capture → счётчик сброшен.
	ex.respond = scanRespond(psOut, paneOut, idleScreen)
	if err := n.cycle(context.Background(), send); err != nil {
		t.Fatal(err)
	}

	// Повторный сбой: счётчик от 1 — capture_failed ещё нет.
	ex.respond = failCaptureRespond(psOut, paneOut)
	before := len(msgs)
	if err := n.cycle(context.Background(), send); err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs[before:] {
		if m.Type == proto.KindPane && m.Pane != nil && m.Pane.CaptureFailed {
			t.Error("capture_failed после сброса счётчика — не должно быть (count=1, не 3)")
		}
	}
}

// TestCaptureFailedCounterResetGone — панель исчезла → счётчик captureFailCount
// очищен (не «накапливается» по исчезнувшей панели).
func TestCaptureFailedCounterResetGone(t *testing.T) {
	const paneID = "%41"
	psOut := "1\t0\t0\t999999\t/sbin/init\n6002\t1\t1000\t50\tqwen\n"
	paneOut := paneLine("cf2", paneID, 6002, "qwen", 0, "CF2", "", "/p")

	ex := &fakeExec{respond: failCaptureRespond(psOut, paneOut)}
	n := newTestNode(t, ex)

	var msgs []proto.Msg
	send := func(m proto.Msg) error {
		msgs = append(msgs, m)
		return nil
	}

	// Два сбоя (count=2, ещё не captureFailMax).
	for i := 0; i < 2; i++ {
		if err := n.cycle(context.Background(), send); err != nil {
			t.Fatal(err)
		}
	}
	if n.captureFailCount[paneID] != 2 {
		t.Fatalf("captureFailCount = %d, хочу 2", n.captureFailCount[paneID])
	}

	// Панель исчезла (list-panes пустой) → cycle → pane_gone → счётчик сброшен.
	ex.respond = failCaptureRespond(psOut, "")
	if err := n.cycle(context.Background(), send); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.captureFailCount[paneID]; ok {
		t.Error("captureFailCount не очищен для исчезнувшей панели")
	}
}
