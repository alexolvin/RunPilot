// Секретные рабочие настройки (v0.3.10, п.3): маскировка в GET и экспорте.
//
// Правило: сырой токен не попадает в GET /api/v1/settings, в экспорт YAML,
// в логи и в тела ошибок. API/веб показывают «задан, …<последние 4>» или
// «не задан». Импорт маскированного значения — no-op (токен не меняется).
//
// v0.3.11 (п.0): то же правило для истории — секретные значения хранятся в
// ревизиях (setting_revision.diff и .snapshot) замаскированными
// (MaskSecretSnapshot / MaskValue); рабочее значение (таблица setting)
// остаётся сырым — боту нужен настоящий токен.

package config

import (
	"encoding/json"
	"strings"
)

// MaskSecret — маскирует секретные значения в карте путь→значение:
// пустая строка → «не задан», иначе → «задан, …XXXX» (последние 4 символа).
func MaskSecret(m map[string]any) {
	for p, v := range m {
		f, ok := ByPath(p)
		if !ok || !f.Secret {
			continue
		}
		s, ok := v.(string)
		if !ok {
			continue
		}
		m[p] = MaskValue(s)
	}
}

// MaskValue — одно секретное значение → «не задан» / «задан, …XXXX».
func MaskValue(s string) string {
	if s == "" {
		return "не задан"
	}
	if len(s) <= secretTailLen {
		return "задан, …XXXX"
	}
	return "задан, …" + s[len(s)-secretTailLen:]
}

// IsMaskedValue — значение уже маскировано (из экспорта/GET)? Импорт таких
// значений не меняет настройку.
func IsMaskedValue(s string) bool {
	return s == "не задан" || strings.HasPrefix(s, "задан, …")
}

// MaskSecretSnapshot — карта путь→сырое JSON-значение (снимок рабочего
// состояния для setting_revision): секретные пути заменяются маскированной
// строкой. Возвращает НОВУЮ карту (входную не трогает — она же уходит в
// таблицу setting сырым значением).
func MaskSecretSnapshot(m map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(m))
	for p, v := range m {
		out[p] = v
	}
	for p, v := range out {
		if f, ok := ByPath(p); !ok || !f.Secret {
			continue
		}
		if b := MaskSecretJSON(v); b != nil {
			out[p] = b
		}
	}
	return out
}

// MaskSecretJSON — одно сырое JSON-значение секретного пути → маскированная
// JSON-строка. Null (отсутствующий ключ в diff) и не-строки — без изменений
// (nil = оставить как было).
func MaskSecretJSON(v json.RawMessage) json.RawMessage {
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return nil
	}
	b, err := json.Marshal(MaskValue(s))
	if err != nil {
		return nil
	}
	return b
}
