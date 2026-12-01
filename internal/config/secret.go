// Секретные рабочие настройки (v0.3.10, п.3): маскировка в GET и экспорте.
//
// Правило: сырой токен не попадает в GET /api/v1/settings, в экспорт YAML,
// в логи и в тела ошибок. API/веб показывают «задан, …<последние 4>» или
// «не задан». Импорт маскированного значения — no-op (токен не меняется).

package config

import "strings"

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
