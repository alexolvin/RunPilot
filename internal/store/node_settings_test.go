package store

// Настройки «Подключиться снаружи» узла (v0.3.11): upsert per-(host, os_user),
// лёгкий доступ NodeSetting (пусто, если не заданы), независимость узлов на
// одном host (разные os_user).

import (
	"errors"
	"testing"
	"time"
)

func TestNodeSettingsUpsertAndRead(t *testing.T) {
	s, _ := openTest(t)
	now := time.Now().UTC()

	// Не заданы → пусто (не ошибка).
	cu, tb, err := s.NodeSetting("gpu-node", "nodeuser")
	if err != nil || cu != "" || tb != "" {
		t.Fatalf("NodeSetting (не заданы): cu=%q tb=%q err=%v, want пусто", cu, tb, err)
	}
	if _, err := s.GetNodeSettings("gpu-node", "nodeuser"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetNodeSettings (нет): err=%v, want ErrNotFound", err)
	}

	// Upsert.
	if err := s.SetNodeSettings(NodeSettings{
		Host: "gpu-node", OsUser: "nodeuser",
		ConnectUser: "admin", TmuxBin: "/usr/local/bin/tmux",
	}, now); err != nil {
		t.Fatalf("SetNodeSettings: %v", err)
	}
	ns, err := s.GetNodeSettings("gpu-node", "nodeuser")
	if err != nil || ns.ConnectUser != "admin" || ns.TmuxBin != "/usr/local/bin/tmux" {
		t.Fatalf("GetNodeSettings: ns=%+v err=%v, want admin + /usr/local/bin/tmux", ns, err)
	}

	// Перезапись.
	if err := s.SetNodeSettings(NodeSettings{
		Host: "gpu-node", OsUser: "nodeuser",
		ConnectUser: "ops", TmuxBin: "/usr/bin/tmux",
	}, now); err != nil {
		t.Fatalf("SetNodeSettings (overwrite): %v", err)
	}
	if cu, tb, err := s.NodeSetting("gpu-node", "nodeuser"); err != nil || cu != "ops" || tb != "/usr/bin/tmux" {
		t.Fatalf("NodeSetting (после overwrite): cu=%q tb=%q err=%v", cu, tb, err)
	}
}

func TestNodeSettingsPerOsUser(t *testing.T) {
	s, _ := openTest(t)
	now := time.Now().UTC()

	// Два узла на одном host (разные os_user) — независимые настройки.
	if err := s.SetNodeSettings(NodeSettings{
		Host: "h", OsUser: "a", ConnectUser: "admin",
	}, now); err != nil {
		t.Fatalf("SetNodeSettings a: %v", err)
	}
	cu, tb, err := s.NodeSetting("h", "b")
	if err != nil || cu != "" || tb != "" {
		t.Fatalf("NodeSetting h:b (не заданы): cu=%q tb=%q err=%v", cu, tb, err)
	}
	cu, _, _ = s.NodeSetting("h", "a")
	if cu != "admin" {
		t.Fatalf("NodeSetting h:a: cu=%q, want admin", cu)
	}
}
