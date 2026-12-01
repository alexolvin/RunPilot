package store

// v0.3.10 (п.4): миграция рабочих значений Telegram в БД.
//
// Токен бота до v0.3.10 жил только в env (RUNPILOT_TG_TOKEN). v0.3.10 хранит
// его как секретную рабочую настройку в БД (изменяется из веба). На старте
// координатора недостающие ключи сеются ОДИН раз:
//
//   - notify.telegram.token          ← env (BotTokenEnv), если в БД пусто;
//   - notify.telegram.targets        ← текущая рабочая цель (супергруппа, тема 1);
//   - notify.telegram.allowed_user_ids ← текущий допущенный user_id.
//
// env остаётся запасным источником: пустой token в БД → берётся env.
// Функция идемпотентна: уже существующий ключ (любым значением) не перезаписывает.

import (
	"os"
	"time"

	"runpilot/internal/config"
)

// SeedTelegramWorking — сеет недостающие ключи Telegram рабочей настройкой
// (миграция, source=migration). Возвращает true, если что-то посеяно.
// cfg обязан уже содержать текущие рабочие настройки (LoadWorkingInto).
func (s *Store) SeedTelegramWorking(cfg *config.Config, now time.Time) (bool, error) {
	cur, err := s.LoadWorkingSettings()
	if err != nil {
		return false, err
	}
	has := func(p string) bool {
		_, ok := cur[p]
		return ok
	}
	changed := false

	// Токен: из env, если в БД пусто (ключ отсутствует).
	if !has("notify.telegram.token") {
		env := cfg.Notify.Telegram.BotTokenEnv
		if env == "" {
			env = "RUNPILOT_TG_TOKEN"
		}
		if tok := os.Getenv(env); tok != "" {
			cfg.Notify.Telegram.Token = tok
			changed = true
		}
	}
	// Цель: текущая рабочая супергруппа, тема General (значения — consts.go).
	if !has("notify.telegram.targets") {
		cfg.Notify.Telegram.Targets = []config.Target{
			{Name: "RunPilot", ChatID: seedTgChatID, ThreadID: seedTgThreadID},
		}
		changed = true
	}
	// Допущенные user_id: текущий оператор.
	if !has("notify.telegram.allowed_user_ids") {
		cfg.Notify.Telegram.AllowedUserIDs = []int64{seedTgAllowedUserID}
		changed = true
	}
	if !changed {
		return false, nil
	}
	snap, err := cfg.WorkingSnapshot()
	if err != nil {
		return false, err
	}
	if _, err := s.SaveWorkingSettings(snap, "migration", "migration", now); err != nil {
		return false, err
	}
	return true, nil
}
