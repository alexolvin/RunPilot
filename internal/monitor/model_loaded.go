package monitor

import "runpilot/internal/model"

// ModelLoaded — факт загрузки модели сервера (v0.3.68, ТЗ 2.2/2.3):
// ЕДИНСТВЕННАЯ точка перехода MODEL_OFF ↔ UP, поэтому меняет состояние
// только монитор (как Pause/Sleep), а не команда мимо автомата.
//
// loaded=true — модель загружена: MODEL_OFF → UP («после загрузки или
// смены модели сервер всегда "Работает"», ТЗ 2.2); из прочих состояний —
// no-op. loaded=false — модель не загружена (выгружена или загружается):
// любое состояние → MODEL_OFF, пауза снимается (ТЗ 2.2: «выгрузка модели
// на паузе снимает паузу»).
//
// Вызывается api.Server.onModelFact по факту от узла с gpu_server;
// model.ModelUnknown вызывающий не передаёт (UNKNOWN состояние сервера не
// меняет). Возвращает новое состояние и был ли сервер найден.
func (m *Monitor) ModelLoaded(name string, loaded bool) (model.ServerState, bool) {
	ss, ok := m.srvs[name]
	if !ok {
		return "", false
	}
	ss.mu.Lock()
	health, changed := ss.health.SetModelOff(!loaded)
	if changed {
		ss.health = health
	}
	st := ss.health.State
	ss.mu.Unlock()
	if changed {
		m.sink.SetState(name, st)
	}
	m.log.Info("monitor: состояние модели сервера",
		"server", name, "loaded", loaded, "state", string(st))
	return st, true
}