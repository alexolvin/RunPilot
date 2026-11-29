package node

import (
	"context"
	"testing"

	"runpilot/internal/proto"
)

func approveMsg(paneID, option string) proto.Msg {
	m := proto.New(proto.KindApprove)
	m.CmdID, m.PaneID, m.Text = "c10", paneID, option
	return m
}

// TestApproveSuccess — панель в PROMPT, клавиши варианта ввели её из PROMPT.
func TestApproveSuccess(t *testing.T) {
	re := testRegexps(t)
	s := &screenExec{fakeExec: &fakeExec{}, screen: promptScreen, screenAfter: idleScreen, paneSID: "S1"}
	runner := s.run(re)
	r, err := runner.HandleCommand(context.Background(), "default", approveMsg("%10", "allow"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Result != ResApproved {
		t.Fatalf("result = %s, хочу APPROVED", r.Result)
	}
	// Клавиша варианта из профиля (allow → y) ушла в панель.
	if s.callCount("send-keys") < 1 {
		t.Fatalf("send-keys: %d, хочу >= 1", s.callCount("send-keys"))
	}
}

// TestApproveNotPrompt — панель не в PROMPT → APPROVE_NO_EFFECT, без send-keys.
func TestApproveNotPrompt(t *testing.T) {
	re := testRegexps(t)
	s := &screenExec{fakeExec: &fakeExec{}, screen: idleScreen, paneSID: "S1"}
	runner := s.run(re)
	r, err := runner.HandleCommand(context.Background(), "default", approveMsg("%10", "allow"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Result != ResApproveNoEffect {
		t.Fatalf("result = %s, хочу APPROVE_NO_EFFECT", r.Result)
	}
	if s.callCount("send-keys") != 0 {
		t.Fatalf("send-keys: %d, хочу 0 (не PROMPT)", s.callCount("send-keys"))
	}
}

// TestApproveUnknownOption — неизвестный вариант → APPROVE_NO_EFFECT.
func TestApproveUnknownOption(t *testing.T) {
	re := testRegexps(t)
	s := &screenExec{fakeExec: &fakeExec{}, screen: promptScreen, paneSID: "S1"}
	runner := s.run(re)
	r, err := runner.HandleCommand(context.Background(), "default", approveMsg("%10", "bogus"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Result != ResApproveNoEffect {
		t.Fatalf("result = %s, хочу APPROVE_NO_EFFECT", r.Result)
	}
}
