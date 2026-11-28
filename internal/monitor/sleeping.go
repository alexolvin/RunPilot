package monitor

import "runpilot/internal/model"

// Sleep — команда оператора: перевести сервер в SLEEPING / из него
// (v0.3.0 этап 3). SLEEPING — «машина прокси авто-выключена»: отказ ожидаем
// (не сбой), сервер не алертит и не карантинится, аренды RUNNING-сессий
// снимаются (scheduler.ServerState). Живой /health-проб сам возвращает в UP.
// on=true: UP/DOWN → SLEEPING. on=false: SLEEPING → UP.
// Возвращает новое состояние и был ли сервер найден.
func (m *Monitor) Sleep(name string, on bool) (model.ServerState, bool) {
	ss, ok := m.srvs[name]
	if !ok {
		return "", false
	}
	ss.mu.Lock()
	health, changed := ss.health.SetSleeping(on)
	if changed {
		ss.health = health
	}
	st := ss.health.State
	ss.mu.Unlock()
	if changed {
		m.sink.SetState(name, st)
	}
	m.log.Info("monitor: сон машины прокси", "server", name, "sleep", on, "state", string(st))
	return st, true
}
