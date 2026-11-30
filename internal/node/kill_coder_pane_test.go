package node

// v0.3.8: «Завершить» UNMANAGED-панели (kill_coder_pane) и cwdDeleted.

import (
	"context"
	"testing"

	"runpilot/internal/proto"
)

// TestKillCoderPane — узел находит PID кодера в дереве панели (потомки
// pane_pid, совпадающие с cmdline_regex) и шлёт TERM.
func TestKillCoderPane(t *testing.T) {
	const paneID = "%30"
	psOut := "1\t0\t0\t999999\t/sbin/init\n" +
		"4242\t1\t1000\t50\tbash\n" +
		"4243\t4242\t1000\t40\tnode /home/user/.local/bin/qwen --approval-mode yolo\n"
	paneOut := paneLine("manproj", paneID, 4242, "bash", 0, "", "", "~/proj")
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, idleScreen)}
	n := newTestNode(t, ex)
	seedUnmanaged(t, n, PaneInfo{PaneID: paneID, PanePID: 4242})

	m := proto.New(proto.KindKillCoderPane)
	m.CmdID = "c1"
	m.PaneID = paneID
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResKilled {
		t.Fatalf("Result = %q, хочу KILLED", rep.Result)
	}
	if !ex.callContains("kill", "TERM", "4243") {
		t.Errorf("kill TERM не отправлен PID кодера (4243); вызовы: %v", ex.calls)
	}
}

// TestKillCoderPaneGone — кодера в панели нет (bash в простое) → PROCESS_GONE
// (цель «Завершить» достигнута).
func TestKillCoderPaneGone(t *testing.T) {
	const paneID = "%31"
	psOut := "1\t0\t0\t999999\t/sbin/init\n4250\t1\t1000\t50\tbash\n"
	paneOut := paneLine("emptyproj", paneID, 4250, "bash", 0, "", "", "~/proj")
	ex := &fakeExec{respond: scanRespond(psOut, paneOut, idleScreen)}
	n := newTestNode(t, ex)
	seedUnmanaged(t, n, PaneInfo{PaneID: paneID})

	m := proto.New(proto.KindKillCoderPane)
	m.CmdID = "c1"
	m.PaneID = paneID
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResProcessGone {
		t.Fatalf("Result = %q, хочу PROCESS_GONE", rep.Result)
	}
	if ex.callCount("kill") != 0 {
		t.Error("kill не должен вызываться без кодера")
	}
}

// TestCWDDeleted — cwdDeleted не падает на не-живых PID (0/отрицательный/нет).
func TestCWDDeleted(t *testing.T) {
	if cwdDeleted(0) {
		t.Fatal("pid=0 — не удалён")
	}
	if cwdDeleted(-1) {
		t.Fatal("pid<0 — не удалён")
	}
	if cwdDeleted(99999999) {
		t.Fatal("несуществующий pid — не удалён (readlink ошибка → false)")
	}
}
