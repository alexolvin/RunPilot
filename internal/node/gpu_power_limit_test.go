package node

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"runpilot/internal/proto"
)

// TestNodeGPUPowerLimitSet — команда координатора KindGPUPowerLimit (v0.3.30):
// nvidia-smi -pl запускается НА УЗЛЕ (карты живут не на координаторе).
func TestNodeGPUPowerLimitSet(t *testing.T) {
	ex := &fakeExec{}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindGPUPowerLimit)
	m.CmdID, m.GPUPowerWatts = "c1", 300
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResGPUPowerSet {
		t.Fatalf("result = %s, хочу GPU_POWER_SET", rep.Result)
	}
	if !ex.callContains("nvidia-smi", "-pl", "300") {
		t.Fatalf("нет вызова nvidia-smi -pl 300: %+v", ex.calls)
	}
}

// watts=0 — сброс к дефолту: дефолтные лимиты опрашиваются у карт и
// применяются покарточно (сборки nvidia-smi без -rgpl).
func TestNodeGPUPowerLimitReset(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "0, 350\n1, 350\n", nil
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindGPUPowerLimit)
	m.CmdID = "c2"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResGPUPowerSet {
		t.Fatalf("result = %s, хочу GPU_POWER_SET", rep.Result)
	}
	if !ex.callContains("nvidia-smi", "-i", "0", "-pl", "350") {
		t.Fatalf("нет вызова nvidia-smi -i 0 -pl 350: %+v", ex.calls)
	}
	if !ex.callContains("-i", "1", "-pl", "350") {
		t.Fatalf("нет вызова nvidia-smi -i 1 -pl 350: %+v", ex.calls)
	}
	if ex.callCount("-rgpl") != 0 {
		t.Fatalf("-rgpl не должен вызываться: %+v", ex.calls)
	}
}

// Ошибка опроса дефолтных лимитов — GPU_POWER_FAILED.
func TestNodeGPUPowerLimitResetQueryFailed(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "", errors.New("nvidia-smi: query failed")
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindGPUPowerLimit)
	m.CmdID = "c6"
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResGPUPowerFailed || rep.Detail == "" {
		t.Fatalf("reply = %+v, хочу GPU_POWER_FAILED + Detail", rep)
	}
}

// Ошибка команды — GPU_POWER_FAILED с текстом в Detail (координатор логирует WARN).
func TestNodeGPUPowerLimitFailed(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "", errors.New("Insufficient Permissions")
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindGPUPowerLimit)
	m.CmdID, m.GPUPowerWatts = "c3", 300
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResGPUPowerFailed || rep.Detail == "" {
		t.Fatalf("reply = %+v, хочу GPU_POWER_FAILED + Detail", rep)
	}
}

// Отказ с текстом в stderr — Detail содержит причину («Insufficient
// Permissions»), а не лишь «exit status N» (nvidia-smi пишет причину в stderr).
func TestNodeGPUPowerLimitFailedStderr(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "", &exec.ExitError{Stderr: []byte("Failed to set power management limit: Insufficient Permissions\n")}
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindGPUPowerLimit)
	m.CmdID, m.GPUPowerWatts = "c4", 300
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResGPUPowerFailed {
		t.Fatalf("result = %s, хочу GPU_POWER_FAILED", rep.Result)
	}
	if !strings.Contains(rep.Detail, "Insufficient Permissions") {
		t.Fatalf("detail = %q, хочу текст stderr", rep.Detail)
	}
}

// Сборки nvidia-smi пишут причину отказа в stdout — Detail берёт его,
// когда stderr пуст.
func TestNodeGPUPowerLimitFailedStdout(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		return "Failed to set power management limit: Insufficient Permissions\n", &exec.ExitError{}
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindGPUPowerLimit)
	m.CmdID, m.GPUPowerWatts = "c5", 300
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResGPUPowerFailed {
		t.Fatalf("result = %s, хочу GPU_POWER_FAILED", rep.Result)
	}
	if !strings.Contains(rep.Detail, "Insufficient Permissions") {
		t.Fatalf("detail = %q, хочу текст stdout", rep.Detail)
	}
}

// nvidia-smi -pl требует root: при отказе прямого вызова узел повторяет
// через sudo -n (узкая sudoers-правило для nvidia-smi на машине с картами);
// sudo прошёл — GPU_POWER_SET.
func TestNodeGPUPowerLimitSudoFallback(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if name == "sudo" {
			return "", nil
		}
		return "", errors.New("Insufficient Permissions")
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindGPUPowerLimit)
	m.CmdID, m.GPUPowerWatts = "c7", 300
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResGPUPowerSet {
		t.Fatalf("result = %s, хочу GPU_POWER_SET (через sudo)", rep.Result)
	}
	if !ex.callContains("sudo", "-n", "nvidia-smi", "-pl", "300") {
		t.Fatalf("нет вызова sudo -n nvidia-smi -pl 300: %+v", ex.calls)
	}
}

// Отказали оба вызова — Detail содержит причину каждого (координатор
// показывает обе в WARN: и «Insufficient Permissions», и причину sudo).
func TestNodeGPUPowerLimitSudoFallbackFailed(t *testing.T) {
	ex := &fakeExec{}
	ex.respond = func(name string, args ...string) (string, error) {
		if name == "sudo" {
			return "", errors.New("sudo: a password is required")
		}
		return "", errors.New("Insufficient Permissions")
	}
	n := newTestNode(t, ex)
	m := proto.New(proto.KindGPUPowerLimit)
	m.CmdID, m.GPUPowerWatts = "c8", 300
	rep, err := n.Handle(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Result != proto.ResGPUPowerFailed {
		t.Fatalf("result = %s, хочу GPU_POWER_FAILED", rep.Result)
	}
	if !strings.Contains(rep.Detail, "Insufficient Permissions") ||
		!strings.Contains(rep.Detail, "a password is required") {
		t.Fatalf("detail = %q, хочу причины обоих вызовов", rep.Detail)
	}
}
