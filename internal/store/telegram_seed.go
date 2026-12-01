package store

// v0.3.10 (п.4): миграция рабочих значений Telegram в БД.
//
// Токен бота до v0.3.10 жил только в env (RUNPILOT_TG_TOKEN). v0.3.10 хранит
// его как секретную рабочую настройку в БД (изменяется из веба). На старте
// координатора недостающие ключи сеются ОДИН раз (source=migration):
//
//   - notify.telegram.token            ← env (BotTokenEnv);
//   - notify.telegram.targets          ← текущая рабочая цель (супергруппа, тема 1);
//   - notify.telegram.allowed_user_ids ← текущий допущенный user_id.
//
// «Недостающий» = ключа нет, он null/пустой, либо значение нулевое/устаревшей
// формы: цели в БД до v0.3.10 писались в форме {"ChatID":…,"ThreadID":…}
// (без json-тегов v0.3.10) — при чтении в config.Target дают нулевой ChatID
// и считаются отсутствующими. Уже сохранённая рабочая цель (ChatID ≠ 0)
// никогда не перезаписывается. env остаётся запасным источником: пустой
// token в БД → берётся env.
//
// Функция идемпотентна: второй запуск ничего не сеет.

import (
	"encoding/json"
	"os"
	"time"

	"runpilot/internal/config"
)

// seedRawMissing — сырое JSON-значение считается отсутствующим: ключа нет,
// null или пустая строка.
func seedRawMissing(raw json.RawMessage) bool {
	if raw == nil {
		return true
	}
	s := string(raw)
	return s == "" || s == "null"
}

// SeedTelegramWorking — сеет недостающие ключи Telegram рабочей настройкой
// (миграция, source=migration). Возвращает true, если что-то посеяно.
// cfg обязан уже содержать текущие рабочие настройки (LoadWorkingInto).
func (s *Store) SeedTelegramWorking(cfg *config.Config, now time.Time) (bool, error) {
	cur, err := s.LoadWorkingSettings()
	if err != nil {
		return false, err
	}
	changed := false

	// Токен: из env, если в БД пусто (ключ отсутствует, null или "").
	var tok string
	if raw, ok := cur["notify.telegram.token"]; ok && !seedRawMissing(raw) {
		_ = json.Unmarshal(raw, &tok)
	}
	if tok == "" {
		env := cfg.Notify.Telegram.BotTokenEnv
		if env == "" {
			env = "RUNPILOT_TG_TOKEN"
		}
		if t := os.Getenv(env); t != "" {
			cfg.Notify.Telegram.Token = t
			changed = true
		}
	}
	// Цель: если в БД пусто/нулевые цели (включая устаревшую форму записи),
	// — текущая рабочая супергруппа, тема General (значения — consts.go).
	var tgs []config.Target
	if raw, ok := cur["notify.telegram.targets"]; ok && !seedRawMissing(raw) {
		_ = json.Unmarshal(raw, &tgs)
	}
	if zeroTargets(tgs) {
		cfg.Notify.Telegram.Targets = []config.Target{
			{Name: "RunPilot", ChatID: seedTgChatID, ThreadID: seedTgThreadID},
		}
		changed = true
	}
	// Допущенные user_id: если пусто, — текущий оператор.
	var allowed []int64
	if raw, ok := cur["notify.telegram.allowed_user_ids"]; ok && !seedRawMissing(raw) {
		_ = json.Unmarshal(raw, &allowed)
	}
	if len(allowed) == 0 {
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

// zeroTargets — список целей считается отсутствующим: пуст или все ChatID=0
// (нулевое значение либо запись устаревшей формы {"ChatID":…}, не распарсенная
// в поле chat_id).
func zeroTargets(tgs []config.Target) bool {
	if len(tgs) == 0 {
		return true
	}
	for _, t := range tgs {
		if t.ChatID != 0 {
			return false
		}
	}
	return true
}
