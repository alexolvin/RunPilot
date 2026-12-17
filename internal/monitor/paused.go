package monitor

import "runpilot/internal/model"

// Pause — команда оператора: модель сервера остановлена/запущена
// (v0.3.60, владелец — кнопка «Остановить» в блоке «Модель сервера»).
// PAUSED — «модель не запущена»: сервер не алертит и не карантинится,
// в выдачу не берётся; health-пробы состояние не сбрасывают (502 гейта —
// ожидаемый отказ, см. ServerHealth.ObserveSlow). Возврат в UP — только
// успешные start/switch (hook в api.serverVllmControl).
// on=true: UP/OVERLOADED/DOWN → PAUSED. on=false: PAUSED → UP.
// Возвращает новое состояние и был ли сервер найден (как Sleep).
func (m *Monitor) Pause(name string, on bool) (model.ServerState, bool) {
	ss, ok := m.srvs[name]
	if !ok {
		return "", false
	}
	ss.mu.Lock()
	health, changed := ss.health.SetPaused(on)
	if changed {
		ss.health = health
	}
	st := ss.health.State
	ss.mu.Unlock()
	if changed {
		m.sink.SetState(name, st)
	}
	m.log.Info("monitor: пауза модели сервера", "server", name, "pause", on, "state", string(st))
	return st, true
}