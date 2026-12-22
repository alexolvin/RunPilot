package api

// Состояние модели сервера по факту (v0.3.68, ТЗ 2.2–2.4): источник истины —
// факт с узла, а не последняя команда. Узел с gpu_server сообщает
// LOADED/LOADING/UNLOADED/UNKNOWN (механика — internal/node/model_fact.go),
// координатор переводит сервер между «Работает» и «Модель не загружена»
// только через монитор (ТЗ 2.2: «все состояния сервера меняет только
// монитор»).

import (
	"fmt"
	"time"

	"runpilot/internal/model"
	"runpilot/internal/store"
)

// onModelFact — сообщение model_fact узла (ТЗ 2.3). UNKNOWN состояние
// сервера не меняет (узел не смог определить — docker недоступен), но
// сохраняется: текст ошибки уходит на страницу сервера — строку
// «Исполнитель» (ТЗ 2.6: нет доступа — текст ошибки вместо
// «container: stopped»).
//
// Переход считается по СМЕНЕ факта: повторный LOADED/LOADING/UNLOADED
// состояния не трогает и уведомлений не поднимает.
//
// ТЗ 2.4: пауза и выгрузка из RunPilot тревогу не поднимают; модель
// выгрузилась без команды RunPilot — одно уведомление.
func (s *Server) onModelFact(server, node string, fact model.ModelFact, detail string) {
	if server == "" || fact == "" {
		return
	}
	prev := s.seedModelFact(server)
	s.hub.SetModelState(server, node, fact, detail)
	if prev == fact {
		return
	}
	switch fact {
	case model.ModelLoaded:
		// «После загрузки или смены модели сервер всегда "Работает"» (ТЗ 2.2).
		s.takeModelCmd(server, fact)
		s.setModel(server, true)
	case model.ModelLoading, model.ModelUnloaded:
		s.setModel(server, false)
		if fact == model.ModelUnloaded && !s.takeModelCmd(server, fact) {
			s.notify(fmt.Sprintf("runpilot: [WARN] %s: модель выгружена не командой RunPilot", server))
		}
	}
	// UNKNOWN: переходов и уведомлений нет (состояние сервера не меняется).
}

// seedModelFact — предыдущий факт для сравнения (переход считается по
// СМЕНЕ факта). Факт в хабе уже есть (повторный отчёт узла) —prev равен
// ему: повтор состояния не трогает и уведомлений не поднимает. Факта не
// было (рестарт координатора или первое подключение узла) — seed по
// текущему состоянию сервера: MODEL_OFF означает «не загружена», всё
// остальное — «загружена». Без этого первый отчёт о загруженной модели
// снимал бы восстановленную при старте паузу.
func (s *Server) seedModelFact(server string) model.ModelFact {
	if info, ok := s.hub.ModelState(server); ok {
		return info.Fact
	}
	if s.serverReg != nil && s.serverReg.StateOf(server) == model.ServerModelOff {
		return model.ModelUnloaded
	}
	return model.ModelLoaded
}

// setModel — переход MODEL_OFF ↔ UP через монитор (единственный источник
// состояния сервера, ТЗ 2.2). Переход в MODEL_OFF снимает паузу и её
// персист (ТЗ 2.2: «выгрузка модели на паузе снимает паузу»); переход в UP
// её не восстанавливает.
func (s *Server) setModel(name string, loaded bool) {
	if s.serverModelOff == nil {
		return
	}
	s.serverModelOff(name, loaded)
	if loaded {
		return
	}
	s.clearModelPause(name)
}

// clearModelPause — снять паузу с персиста при выгрузке модели: иначе
// рестарт координатора вернул бы паузу на сервер без модели.
func (s *Server) clearModelPause(name string) {
	if err := s.store.SetOperatorState(name, store.OperatorStateServerPaused, false); err != nil {
		s.log.Warn("api: пауза не снята при выгрузке модели", "server", name, "err", err)
	}
}

// markModelCmd — ожидаемое состояние модели от команды RunPilot (ТЗ 2.4):
// stop → UNLOADED, start/switch → LOADED. Вызывается после успешной
// команды узлу: расхождение факта с ожиданием поднимает уведомление.
func (s *Server) markModelCmd(name string, want model.ModelFact) {
	s.modelCmdMu.Lock()
	s.modelCmd[name] = want
	s.modelCmdMu.Unlock()
}

// takeModelCmd — снять ожидание; true — факт совпал с ожиданием команды
// RunPilot (уведомление не поднимается).
func (s *Server) takeModelCmd(name string, got model.ModelFact) bool {
	s.modelCmdMu.Lock()
	want, ok := s.modelCmd[name]
	delete(s.modelCmd, name)
	s.modelCmdMu.Unlock()
	return ok && want == got
}

// watchModelLoad — загрузка модели не завершилась за таймаут (ТЗ 2.2):
// сервер остаётся «Модель не загружена», причина уходит на страницу
// сервера (detail факта) и одно уведомление. Темп опроса —
// vllmSwitchPollInterval.
func (s *Server) watchModelLoad(name string) {
	deadline := time.Now().Add(vllmSwitchWatchTimeout)
	tick := time.NewTicker(vllmSwitchPollInterval)
	defer tick.Stop()
	for range tick.C {
		info, ok := s.hub.ModelState(name)
		if ok && info.Fact == model.ModelLoaded {
			return
		}
		if time.Now().After(deadline) {
			detail := ""
			if ok {
				detail = info.Detail
			}
			s.log.Warn("api: vllm: модель не загрузилась за таймаут",
				"server", name, "state", info.Fact, "detail", detail)
			s.notify(fmt.Sprintf("runpilot: [WARN] %s: модель не загрузилась за %s: %s",
				name, vllmSwitchWatchTimeout, detail))
			return
		}
	}
}