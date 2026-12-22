// Package texts — тексты для оператора (v2 раздел 3, 9.4, 15.1).
//
// Подписи состояний, классов, причин, событий и единиц. В интерфейс
// приходят только через GET /api/v1/meta (R2: тексты живут здесь, а
// соответствие кода токену цвета — единственное web/app/state-style.js).
// Технических значений (пороги, таймауты, пути) здесь нет.
package texts

import (
	"runpilot/internal/model"
)

// Enum — код + подпись. Цвета намеренно нет (см. state-style.js).
type Enum struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// Data — ответ GET /api/v1/meta (v2 раздел 15.1).
type Data struct {
	Version     string            `json:"version"`
	Mode        string            `json:"mode"`
	Sessions    []Enum            `json:"sessions"`
	Panes       []Enum            `json:"panes"`
	Classes     []Enum            `json:"classes"`
	Servers     []Enum            `json:"servers"`
	Modes       []Enum            `json:"modes"`
	Severities  []Enum            `json:"severities"`
	HoldReasons map[string]string `json:"hold_reasons"`
	GoneReasons map[string]string `json:"gone_reasons"`
	Ineligible  map[string]string `json:"ineligible"`
	Units       map[string]string `json:"units"`
}

// Meta собирает перечисления с подписями. version/mode — из вызывающего.
func Meta(version, mode string) *Data {
	return &Data{
		Version:     version,
		Mode:        mode,
		Sessions:    sessionLabels(),
		Panes:       paneLabels(),
		Classes:     classLabels(),
		Servers:     serverLabels(),
		Modes:       modeLabels(),
		Severities:  severityLabels(),
		HoldReasons: holdReasonText(),
		GoneReasons: goneReasonText(),
		Ineligible:  ineligibleText(),
		Units:       unitLabels(),
	}
}

func sessionLabels() []Enum {
	return []Enum{
		{Code: string(model.SessionRunning), Label: "Работает"},
		{Code: string(model.SessionDispatching), Label: "Запуск"},
		{Code: string(model.SessionQueued), Label: "Ждёт сервер"},
		{Code: string(model.SessionDetached), Label: "Выполняется без слота"},
		{Code: string(model.SessionHold), Label: "Пауза"},
		{Code: string(model.SessionIdle), Label: "Свободна"},
		{Code: string(model.SessionGone), Label: "Закрыта"},
	}
}

func paneLabels() []Enum {
	return []Enum{
		{Code: string(model.PanePrompt), Label: "Ждёт разрешения"},
		{Code: string(model.PaneUnmanaged), Label: "Вне runpilot"},
		{Code: string(model.PaneIdle), Label: "Свободна"},
		{Code: string(model.PaneBusy), Label: "Выполняется"},
		{Code: string(model.PaneWaitUI), Label: "Служебный экран"},
		{Code: string(model.PaneUnknown), Label: "Экран не распознан"},
	}
}

// classLabels — подписи уровней очереди (v0.3.63: единая шкала по
// убыванию realtime > high > normal > low > batch). resume — alias
// разбора realtime (старые accept-списки), оставлен для фолбэка.
func classLabels() []Enum {
	return []Enum{
		{Code: "realtime", Label: "Реалтайм"},
		{Code: "high", Label: "Высокий"},
		{Code: "normal", Label: "Обычный"},
		{Code: "low", Label: "Низкий"},
		{Code: "batch", Label: "Фоновый"},
		{Code: "resume", Label: "Продолжение"},
	}
}

// serverLabels — отображаемые состояния сервера (v2 раздел 3.2).
// v0.3.68 (ТЗ 2.1/2.2): UP — «Работает»; «Пауза» заменяет DRAINING;
// MODEL_OFF — «Модель не загружена».
func serverLabels() []Enum {
	return []Enum{
		{Code: "UP", Label: "Работает"},
		{Code: "PAUSED", Label: "Пауза"},
		{Code: "MODEL_OFF", Label: "Модель не загружена"},
		{Code: "QUARANTINED", Label: "Карантин"},
		{Code: "DOWN", Label: "Недоступен"},
		{Code: "OVERLOADED", Label: "Перегружен"},
		{Code: "MODEL_PROBLEM", Label: "Модель не определена"},
		{Code: "KEY_MISSING", Label: "Нет ключа"},
		{Code: "DISABLED", Label: "Отключён"},
		{Code: "REMOVING", Label: "Удаляется"},
	}
}

func modeLabels() []Enum {
	return []Enum{
		{Code: "NORMAL", Label: "Работает"},
		{Code: "PAUSED", Label: "Пауза"},
		{Code: "EMERGENCY", Label: "Аварийная остановка"},
		{Code: "SAFE_MODE", Label: "Безопасный режим"},
	}
}

func severityLabels() []Enum {
	return []Enum{
		{Code: "CRIT", Label: "Критично"},
		{Code: "WARN", Label: "Внимание"},
		{Code: "INFO", Label: "Инфо"},
	}
}

func holdReasonText() map[string]string {
	return map[string]string{
		"EMPTY_INPUT":         "Ввод кодера пуст",
		"START_NOT_CONFIRMED": "Старт не подтверждён",
		"REQUEUE_LIMIT":       "Превышен лимит перепостановок",
		"PANE_UNKNOWN":        "Экран не распознан",
		"NODE_LOST":           "Нет связи с узлом",
		"NODE_DRAIN":          "Узел на обслуживании",
		"OPERATOR":            "Удержано оператором",
		"UPSTREAM_4XX":        "Ошибка апстрима (4xx)",
		"DEPENDENCY_FAILED":   "Зависимость недоступна",
		"PIN_UNAVAILABLE":     "Закреплённый сервер недоступен",
		"AGENT_EXITED":        "Кодер завершился",
		"EMERGENCY":           "Аварийная остановка",
		"APPROVAL_TIMEOUT":    "Ждёт разрешения (таймаут)",
	}
}

// goneReasonText — подписи причин завершения (коды gone_reason, v0.3.68
// ТЗ 1.7). Зеркало web/app/i18n — статус.gone (ru/en).
func goneReasonText() map[string]string {
	return map[string]string{
		string(model.GoneOwner):      "Закрыл владелец",
		string(model.GonePaneGone):   "Панель пропала",
		string(model.GoneUnmanaged):  "Метка с панели снята",
		string(model.GoneCrash):      "Кодер завершился аварийно",
		string(model.GoneClientLost): "Клиент задания пропал",
		string(model.GoneDone):       "Задание завершено",
		string(model.GoneProbe):      "Медиа-проба завершена",
	}
}

func ineligibleText() map[string]string {
	return map[string]string{
		model.ReasonPause:          "Очередь на паузе",
		model.ReasonNotBefore:      "Ждёт времени not_before",
		model.ReasonAfterWait:      "Ждёт хода зависимости",
		model.ReasonStaleSnapshot:  "Снимок панели устарел",
		model.ReasonNotIdle:        "Сессия не свободна",
		model.ReasonOperatorTyping: "Оператор печатает",
		model.ReasonWaitUI:         "Служебный экран кодера",
		model.ReasonPinMismatch:    "Не совпадает закрепление",
		model.ReasonPinDown:        "Закреплённый сервер недоступен",
		model.ReasonPinPaused:      "Сервер на паузе",
		model.ReasonPinModelOff:    "Модель не загружена",
		model.ReasonPreferWait:     "Ждём предпочитаемый сервер",
		model.ReasonAccept:         "Сервер не принимает класс",
		model.ReasonCooldown:       "Слоты в паузе",
		model.ReasonExternal:       "Внешняя нагрузка",
		model.ReasonNoUpServer:     "Нет доступного сервера",
		model.ReasonNodeDrain:      "Узел на обслуживании",
		model.ReasonHeldOK:         "Удержание запроса",
		model.ReasonEmergency:      "Координатор в аварийном режиме",
		model.ReasonSafeMode:       "Координатор в безопасном режиме",
		model.ReasonServerDisabled: "Подходящие серверы отключены или удаляются",
		model.ReasonServerQuarantine: "Подходящие серверы в карантине",
		model.ReasonModelProblem:   "У подходящих серверов модель не определена",
		model.ReasonKeyMissing:     "У подходящих серверов нет ключа в окружении",
	}
}

func unitLabels() map[string]string {
	return map[string]string{
		"sec": "с", "ms": "мс", "min": "мин",
		"gb": "ГБ", "mb": "МБ",
		"tok_s": "ток/с", "pct": "%",
		"count": "шт",
	}
}

// Label — подпись состояния сессии (для why.text и журналов).
func SessionLabel(s model.SessionState) string {
	for _, e := range sessionLabels() {
		if e.Code == string(s) {
			return e.Label
		}
	}
	return string(s)
}

// HoldLabel — текст причины удержания (кода hold_reason).
func HoldLabel(h model.HoldReason) string {
	if t, ok := holdReasonText()[string(h)]; ok {
		return t
	}
	return string(h)
}

// GoneLabel — текст причины завершения (кода gone_reason, v0.3.68 ТЗ 1.7).
func GoneLabel(g model.GoneReason) string {
	if t, ok := goneReasonText()[string(g)]; ok {
		return t
	}
	return string(g)
}

// IneligibleLabel — текст ineligible_reason.
func IneligibleLabel(code string) string {
	if t, ok := ineligibleText()[code]; ok {
		return t
	}
	return code
}

// ServerLabel — подпись отображаемого состояния сервера (раздел 3.2).
func ServerLabel(code string) string {
	for _, e := range serverLabels() {
		if e.Code == code {
			return e.Label
		}
	}
	return code
}
