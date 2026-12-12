package store

// v0.3.10 (п.4): регрессия миграции Telegram-настроек.
//
// Живой инцидент: в БД была цель, записанная v0.3.9 в форме
// {"ChatID":…,"ThreadID":…} (без json-тегов v0.3.10) и allowed_user_ids=null.
// Старая логика has() видела ключи «существующими», не сеяла, но сохраняла
// весь снимок cfg (где цели уже нулевые) — рабочая цель терялась.

import (
	"encoding/json"
	"testing"
	"time"

	"runpilot/internal/config"
)

// legacySeedDB — снимок, имитирующий БД после v0.3.9: цели в старой форме,
// allowed_user_ids = null, токена нет (жил в env).
func legacySeedDB(t *testing.T) (*Store, map[string]json.RawMessage) {
	t.Helper()
	s, _ := openTest(t)
	cfg := config.Defaults()
	cfg.Scheduler.AgingSec = 777
	snap, err := cfg.WorkingSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	snap["notify.telegram.targets"] =
		json.RawMessage(`[{"ChatID":-1004292530645,"ThreadID":1}]`)
	snap["notify.telegram.allowed_user_ids"] = json.RawMessage(`null`)
	delete(snap, "notify.telegram.token")
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := s.SaveWorkingSettings(snap, "op", "web", now); err != nil {
		t.Fatal(err)
	}
	return s, snap
}

// Миграция восстанавливает нулевые/устаревшие значения, не трогает остальные,
// токен берёт из env; второй запуск ничего не сеет.
func TestSeedTelegramWorkingLegacyShape(t *testing.T) {
	s, orig := legacySeedDB(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	t.Setenv("RUNPILOT_TG_TOKEN", "12345:TEST-TOKEN")

	cfg := config.Defaults()
	if err := s.LoadWorkingInto(cfg); err != nil {
		t.Fatal(err)
	}
	seeded, err := s.SeedTelegramWorking(cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if !seeded {
		t.Fatal("seed: хочу true (ключи нулевые/устаревшие)")
	}
	cur, err := s.LoadWorkingSettings()
	if err != nil {
		t.Fatal(err)
	}
	var tok string
	if err := json.Unmarshal(cur["notify.telegram.token"], &tok); err != nil || tok != "12345:TEST-TOKEN" {
		t.Fatalf("токен: %q (хочу из env)", tok)
	}
	var tgs []config.Target
	if err := json.Unmarshal(cur["notify.telegram.targets"], &tgs); err != nil ||
		len(tgs) != 1 || tgs[0].ChatID != seedTgChatID || tgs[0].ThreadID != seedTgThreadID {
		t.Fatalf("цели: %+v (хочу рабочую супергруппу, тема 1)", tgs)
	}
	var allowed []int64
	if err := json.Unmarshal(cur["notify.telegram.allowed_user_ids"], &allowed); err != nil ||
		len(allowed) != 1 || allowed[0] != seedTgAllowedUserID {
		t.Fatalf("allowed: %v (хочу оператора)", allowed)
	}
	// Остальные ключи не тронуты.
	if string(cur["scheduler.aging_sec"]) != string(orig["scheduler.aging_sec"]) {
		t.Fatalf("чужой ключ изменён: %s", cur["scheduler.aging_sec"])
	}

	// Идемпотентность: второго посева нет.
	if seeded, err := s.SeedTelegramWorking(cfg, now); err != nil || seeded {
		t.Fatalf("вторая итерация: seeded=%v err=%v (хочу false, nil)", seeded, err)
	}
}

// Рабочие значения, сохранённые в форме v0.3.10, миграция не перезаписывает.
func TestSeedTelegramWorkingKeepsWorkingValues(t *testing.T) {
	s, _ := legacySeedDB(t)
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	t.Setenv("RUNPILOT_TG_TOKEN", "12345:TEST-TOKEN")

	// Оператор сохранил свои рабочие значения (форма v0.3.10).
	cfg := config.Defaults()
	if err := s.LoadWorkingInto(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Notify.Telegram.Token = "99999:USER-TOKEN"
	cfg.Notify.Telegram.Targets = []config.Target{{Name: "Своя", ChatID: -100200300400, ThreadID: 7}}
	cfg.Notify.Telegram.AllowedUserIDs = []int64{555}
	snap, err := cfg.WorkingSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveWorkingSettings(snap, "op", "web", now); err != nil {
		t.Fatal(err)
	}

	cfg2 := config.Defaults()
	if err := s.LoadWorkingInto(cfg2); err != nil {
		t.Fatal(err)
	}
	seeded, err := s.SeedTelegramWorking(cfg2, now)
	if err != nil {
		t.Fatal(err)
	}
	if seeded {
		t.Fatal("seed: рабочие значения на месте — сеять нечего")
	}
	cur, err := s.LoadWorkingSettings()
	if err != nil {
		t.Fatal(err)
	}
	var tgs []config.Target
	if err := json.Unmarshal(cur["notify.telegram.targets"], &tgs); err != nil ||
		len(tgs) != 1 || tgs[0].ChatID != -100200300400 || tgs[0].ThreadID != 7 {
		t.Fatalf("рабочую цель перезаписали: %+v", tgs)
	}
	var tok string
	if err := json.Unmarshal(cur["notify.telegram.token"], &tok); err != nil || tok != "99999:USER-TOKEN" {
		t.Fatalf("рабочий токен перезаписали: %q", tok)
	}
}
