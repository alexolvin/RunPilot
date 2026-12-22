package model

// Action — доступное действие сущности в ответе API (v2 раздел 15.2).
// Веб строит кнопки и меню «⋮» только из этого поля; доступность вычисляет
// сервер тем же кодом, что и при выполнении действия.
type Action struct {
	ID      string `json:"id"`
	Enabled bool   `json:"enabled"`
	Reason  string `json:"reason,omitempty"`
}

// a — конструктор Action: причина заполняется только при недоступности.
func a(id string, enabled bool, reasonWhenDisabled string) Action {
	if enabled {
		return Action{ID: id, Enabled: true}
	}
	return Action{ID: id, Enabled: false, Reason: reasonWhenDisabled}
}

// SessionActions — ЕДИНСТВЕННЫЙ источник набора действий сессии по состоянию
// (v0.3.12 п.3; v2 15.2). Веб и API строят кнопки только из этого поля.
//
// Таблица (подтверждена ТЗ v0.3.12 п.3):
//   - IDLE     — Пауза, Перезапустить кодер, Подключиться снаружи, Закрыть
//   - QUEUED   — Пауза (снимает из очереди), Прервать запрос (→ IDLE), Подключиться, Закрыть
//   - RUNNING  — Пауза (запрос до конца → PAUSED → HOLD), Прервать запрос (Esc), Подключиться
//   - HOLD     — Продолжить (→ очередь с текущим приоритетом), Перезапустить, Подключиться, Закрыть
//
// v0.3.68 (ТЗ 1.8): «Восстановить» — для GONE и HOLD(AGENT_EXITED) (кодер
// сессии вышел);hold-причина нужна, чтобы отличать HOLD(AGENT_EXITED) от
// прочих причин удержания.
func SessionActions(st SessionState, hold HoldReason) []Action {
	inWork := st == SessionDispatching || st == SessionRunning || st == SessionDetached
	return []Action{
		a("pause", st == SessionIdle || st == SessionQueued || inWork,
			"доступно в ожидании, очереди или работе"),
		a("continue", st == SessionHold, "доступно на паузе"),
		a("cancel", st == SessionQueued || inWork,
			"нет идущего запроса или записи в очереди"),
		a("restart", st == SessionIdle || st == SessionHold,
			"кодер в работе или запуске"),
		a("connect", st != SessionGone, "сессия уже закрыта"),
		a("close", st == SessionIdle || st == SessionQueued || st == SessionHold,
			"закрытие доступно в ожидании, очереди или на паузе"),
		// ТЗ 1.8: «Восстановить» — завершённая сессия (GONE) или
		// HOLD(AGENT_EXITED) (кодер сессии вышел).
		a("restore", st == SessionGone || (st == SessionHold && hold == HoldAgentExited),
			"сессия не завершена и кодер не выходил"),
	}
}

// ServerActions — действия сервера по его состоянию (v2 15.2).
//
// v0.3.68 (ТЗ 2.6): drain/restore заменены на pause/unpause — «Пауза» и
// «Снять с паузы» (состояние DRAINING заменено на PAUSED). Маршрут
// /drain и команда CLI продолжают работать и ставят паузу.
func ServerActions(st ServerState) []Action {
	return []Action{
		a("pause", st.Assignable(), "сервер не в выдаче"),
		a("unpause", st == ServerPaused, "сервер не на паузе"),
		// v0.3.0 этап 3: сон/пробуждение машины прокси (SLEEPING ≠ DOWN).
		a("sleep", st.Assignable() || st == ServerDown, "доступно только из UP/OVERLOADED/DOWN"),
		a("wake", st == ServerSleeping, "сервер не спит"),
	}
}

// NodeActions — действия узла (v2 15.2): узел зарегистрирован — его можно
// выводить из выдачи (drain).
func NodeActions() []Action {
	return []Action{a("drain", true, "")}
}

// QueueActions — действия записи очереди (v2 15.2): запись можно снять с
// очереди.
func QueueActions() []Action {
	return []Action{a("dequeue", true, "")}
}
