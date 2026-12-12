package api

// Схема имён моделей v2 (владелец 2026-12-12): имя модели — свойство
// СЕССИИ (session.model), список допустимых имён — свойство СЕРВЕРА
// (model_aliases). Одна сессия может обращаться к разным серверам, поэтому
// гарантия: имя сессии должно входить в списки ВСЕХ достижимых серверов
// (проверка на создании и на pin; у сервера с пустым списком имя проходит —
// «принимает любое имя»). На проходе шлюза чужое имя подменяется внутренней
// моделью сервера + одноразовый WARN (решение владельца: rewrite + WARN).

import (
	"strings"

	"runpilot/internal/config"
)

// trimNames — обрезка пробелов и отбрасывание пустых имён (списки из UI/JSON).
func trimNames(list []string) []string {
	var out []string
	for _, x := range list {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// ServerAllowsModel — поддерживает ли сервер имя модели: пустой список
// ModelAliases = «принимает любое имя» (совместимость со старыми серверами).
func ServerAllowsModel(srv config.Server, model string) bool {
	if len(srv.ModelAliases) == 0 {
		return true
	}
	for _, a := range srv.ModelAliases {
		if a == model {
			return true
		}
	}
	return false
}

// CheckModelAllowed — гарантия создания/pin: имя сессии должно входить в
// списки всех заданных серверов (пустой список сервера = любое имя).
// Servers — пул (серверы, к которым может прийти ход). Возвращает "" если
// имя допустимо, иначе — пояснение для отказа.
func CheckModelAllowed(model string, servers []config.Server) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return ""
	}
	var rejectors []string
	for _, srv := range servers {
		if !ServerAllowsModel(srv, model) {
			rejectors = append(rejectors, srv.Name)
		}
	}
	if len(rejectors) == 0 {
		return ""
	}
	return "модель «" + model + "» не поддерживается серверами: " +
		strings.Join(rejectors, ", ")
}

// PoolModelUnion — объединение списков ModelAliases пула (порядок: по
// серверам, без дублей). Пустой результат = у пула нет именованных серверов
// (действует глобальный алиас profiles.qwen.model_alias).
func PoolModelUnion(servers []config.Server) []string {
	var out []string
	seen := map[string]bool{}
	for _, srv := range servers {
		for _, a := range srv.ModelAliases {
			if a != "" && !seen[a] {
				seen[a] = true
				out = append(out, a)
			}
		}
	}
	return out
}

// ResolveModelName — имя для env кодера: имя сессии, иначе глобальный алиас.
func ResolveModelName(sessionModel, globalAlias string) string {
	if m := strings.TrimSpace(sessionModel); m != "" {
		return m
	}
	return globalAlias
}