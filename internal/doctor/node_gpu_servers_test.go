package doctor

// ТЗ v0.3.68 3.2: checkNodeGPUServers — исполнитель vllm-команд один:
// два узла с одинаковым gpu_server — FAIL, единственный — PASS, gpu_server
// не значится среди узлов — WARN, колбэка/координатора нет — WARN,
// gpu_server узла не объявлен — PASS.

import (
	"errors"
	"strings"
	"testing"

	"runpilot/internal/config"
)

func gpuServersCtx(server string, fn func() ([]NodeGPUServerInfo, error)) *Context {
	cfg := &config.Config{}
	cfg.Node.GPUServer = server
	return &Context{Cfg: cfg, CfgPath: "/tmp/cfg.yaml", NodeGPUServers: fn}
}

// gpu_server узла не объявлен — проверка пропущена (PASS).
func TestNodeGPUServersNotDeclared(t *testing.T) {
	r := checkNodeGPUServers(gpuServersCtx("", func() ([]NodeGPUServerInfo, error) {
		t.Fatal("колбэк не должен вызываться")
		return nil, nil
	}))
	if r.Level != PASS {
		t.Fatalf("уровень=%s, хочу PASS; detail=%s", r.Level, r.Detail)
	}
}

// Колбэка нет (координатор старый / недоступен) — WARN, не FAIL.
func TestNodeGPUServersNoCallback(t *testing.T) {
	r := checkNodeGPUServers(gpuServersCtx("vzu5", nil))
	if r.Level != WARN {
		t.Fatalf("уровень=%s, хочу WARN; detail=%s", r.Level, r.Detail)
	}
}

// Координатор вернул ошибку — WARN, не FAIL.
func TestNodeGPUServersCoordinatorError(t *testing.T) {
	r := checkNodeGPUServers(gpuServersCtx("vzu5", func() ([]NodeGPUServerInfo, error) {
		return nil, errors.New("connection refused")
	}))
	if r.Level != WARN {
		t.Fatalf("уровень=%s, хочу WARN; detail=%s", r.Level, r.Detail)
	}
}

// Два узла с одним gpu_server (vzu5-big до переноса: botagent и admin) —
// FAIL с перечислением узлов.
func TestNodeGPUServersDuplicate(t *testing.T) {
	r := checkNodeGPUServers(gpuServersCtx("vzu5", func() ([]NodeGPUServerInfo, error) {
		return []NodeGPUServerInfo{
			{Node: "vzu5-big:botagent", GPUServer: "vzu5"},
			{Node: "vzu5-big:admin", GPUServer: "vzu5"},
		}, nil
	}))
	if r.Level != FAIL {
		t.Fatalf("уровень=%s, хочу FAIL; detail=%s", r.Level, r.Detail)
	}
	if !strings.Contains(r.Detail, "vzu5-big:botagent") ||
		!strings.Contains(r.Detail, "vzu5-big:admin") {
		t.Fatalf("detail = %q, хочу перечисление обоих узлов", r.Detail)
	}
}

// Единственный исполнитель — PASS с именем узла.
func TestNodeGPUServersUnique(t *testing.T) {
	r := checkNodeGPUServers(gpuServersCtx("vzu5", func() ([]NodeGPUServerInfo, error) {
		return []NodeGPUServerInfo{
			{Node: "vzu5-big:admin", GPUServer: "vzu5"},
			{Node: "3p14-aaa", GPUServer: "3p14"},
		}, nil
	}))
	if r.Level != PASS {
		t.Fatalf("уровень=%s, хочу PASS; detail=%s", r.Level, r.Detail)
	}
	if !strings.Contains(r.Detail, "vzu5-big:admin") {
		t.Fatalf("detail = %q, хочу имя узла", r.Detail)
	}
}

// gpu_server узла не значится среди подключённых — WARN.
func TestNodeGPUServersUnknown(t *testing.T) {
	r := checkNodeGPUServers(gpuServersCtx("srv-x", func() ([]NodeGPUServerInfo, error) {
		return []NodeGPUServerInfo{{Node: "vzu5-big:admin", GPUServer: "vzu5"}}, nil
	}))
	if r.Level != WARN {
		t.Fatalf("уровень=%s, хочу WARN; detail=%s", r.Level, r.Detail)
	}
}