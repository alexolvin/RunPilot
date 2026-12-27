package node

// v0.3.6: capture_failed — узел после N подряд неудач capture-pane шлёт
// координатору сигнал CaptureFailed (в поле proto.Pane). Сброс счётчика
// при успешном capture и при исчезновении панели.
//
// v0.3.71 (ТЗ 4.1): признак CaptureFailed — на КАЖДОМ снимке-сбое
// («снимок не получен»): координатор различает его с «экраном не
// распознанным». Порог N подряд остался только для ERROR-лога узла;
// событие/уведомление координатор считает сам (один раз на серию —
// internal/api onPaneCapture).

import (
	"context"
	"errors"
	"strings"
	"testing"

	"runpilot/internal/proto"
)

// captureFailMax — 3 подряд (из consts.go).
var errCaptureFail = errors.New("tmux: capture-pane: failed")

// failCaptureRespond — responder: ps/panes как обычно, capture-pane → err.
func failCaptureRespond(psOut, paneOut string) func(string, ...string) (string, error) {
	return func(name string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		switch {
		case name == "ps":
			return psOut, nil
		case strings.Contains(joined, "capture-pane"):
			return "", errCaptureFail
		case strings.Contains(joined, "list-panes"):
			return paneOut, nil
		default:
			return "", nil
		}
	}
}

// TestCaptureFailedNodeSignal — признак CaptureFailed на КАЖДОМ снимке-сбое
// (ТЗ v0.3.71 4.1): три сбоя подряд → три сообщения с CaptureFailed=true;
// успешный capture сбрасывает счётчик; следующий сбой снова идёт с
// признаком (N-порог больше не гейтит признак — счётчик новой серии от 1).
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

	// Три цикла с неудачным capture-pane: признак — на каждом снимке.
	for i := 0; i < captureFailMax; i++ {
		if err := n.cycle(context.Background(), send); err != nil {
			t.Fatalf("цикл %d: %v", i+1, err)
		}
	}

	cfCount := 0
	for _, m := range msgs {
		if m.Type != proto.KindPane || m.Pane == nil {
			continue
		}
		if m.Pane.CaptureFailed {
			cfCount++
			if m.Pane.CaptureErr != errCaptureFail.Error() {
				t.Errorf("CaptureErr = %q, хочу %q", m.Pane.CaptureErr, errCaptureFail.Error())
			}
			if m.Pane.SID != "CF1" {
				t.Errorf("SID = %q, хочу CF1", m.Pane.SID)
			}
		}
	}
	if cfCount != captureFailMax {
		t.Fatalf("сообщений с CaptureFailed = %d, хочу %d — признак на каждом снимке-сбое (всего сообщений: %d)",
			cfCount, captureFailMax, len(msgs))
	}
	if c := n.captureFailCount[paneID]; c != captureFailMax {
		t.Fatalf("captureFailCount = %d, хочу %d", c, captureFailMax)
	}

	// Успешный capture → счётчик сброшен.
	ex.respond = scanRespond(psOut, paneOut, idleScreen)
	if err := n.cycle(context.Background(), send); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.captureFailCount[paneID]; ok {
		t.Fatal("успешный capture: счётчик не сброшен")
	}

	// Повторный сбой: признак снова с первого сбоя (N-порог не гейтит),
	// счётчик — новая серия от 1.
	ex.respond = failCaptureRespond(psOut, paneOut)
	before := len(msgs)
	if err := n.cycle(context.Background(), send); err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, m := range msgs[before:] {
		if m.Type == proto.KindPane && m.Pane != nil && m.Pane.CaptureFailed {
			seen = true
		}
	}
	if !seen {
		t.Fatal("повторный сбой после сброса счётчика: признак не отправлен")
	}
	if c := n.captureFailCount[paneID]; c != 1 {
		t.Fatalf("captureFailCount = %d, хочу 1 (счётчик новой серии)", c)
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
