package model

import "testing"

// W1 CONTROL: схема ответа каждой сущности содержит actions — действия
// вычисляет сервер по состоянию.

func TestActionsNonEmpty(t *testing.T) {
	for st := range map[SessionState]bool{
		SessionIdle: true, SessionQueued: true, SessionDispatching: true,
		SessionRunning: true, SessionDetached: true, SessionHold: true, SessionGone: true,
	} {
		if n := len(SessionActions(st, "")); n != 7 {
			t.Errorf("SessionActions(%s) = %d, хочу 7", st, n)
		}
	}
	if n := len(ServerActions(ServerUp)); n != 4 {
		t.Errorf("ServerActions(UP) = %d, хочу 4", n)
	}
	if n := len(NodeActions()); n != 1 {
		t.Errorf("NodeActions() = %d, хочу 1", n)
	}
	if n := len(QueueActions()); n != 1 {
		t.Errorf("QueueActions() = %d, хочу 1", n)
	}
}

func enabledSet(acts []Action) map[string]bool {
	m := map[string]bool{}
	for _, a := range acts {
		m[a.ID] = a.Enabled
	}
	return m
}

// TestSessionActionsTable — таблица действий по состоянию (v0.3.12 п.3):
// единственный источник model.SessionActions; web/API строят кнопки отсюда.
func TestSessionActionsTable(t *testing.T) {
	// state → {action: enabled}. Только включённые действия; остальное off.
	want := map[SessionState]map[string]bool{
		SessionIdle:     {"pause": true, "restart": true, "connect": true, "close": true},
		SessionQueued:   {"pause": true, "cancel": true, "connect": true, "close": true},
		SessionRunning:  {"pause": true, "cancel": true, "connect": true},
		SessionHold:     {"continue": true, "restart": true, "connect": true, "close": true},
		SessionDispatching: {"pause": true, "cancel": true, "connect": true},
		SessionDetached: {"pause": true, "cancel": true, "connect": true},
	}
	for st, on := range want {
		got := enabledSet(SessionActions(st, ""))
		for a, en := range on {
			if !en {
				continue
			}
			if !got[a] {
				t.Errorf("%s: %s должен быть enabled: %v", st, a, got)
			}
		}
		// Действия, не отмеченные в want, должны быть off.
		for _, a := range []string{"pause", "continue", "cancel", "restart", "connect", "close", "restore"} {
			if _, wantOn := on[a]; !wantOn && got[a] {
				t.Errorf("%s: %s не должен быть enabled: %v", st, a, got)
			}
		}
	}
	// GONE — «Восстановить» (v0.3.68 ТЗ 1.8); прочие действия off.
	gone := enabledSet(SessionActions(SessionGone, ""))
	if !gone["restore"] {
		t.Errorf("GONE: restore должен быть enabled: %v", gone)
	}
	if gone["pause"] || gone["continue"] || gone["cancel"] || gone["restart"] || gone["connect"] || gone["close"] {
		t.Errorf("GONE: других действий не ожидается: %v", gone)
	}
}

// v0.3.68 ТЗ 1.8: «Восстановить» доступно на GONE и на HOLD(AGENT_EXITED)
// (кодер сессии вышел); на прочих состояниях и HOLD-причинах — off.
func TestSessionActionsRestore(t *testing.T) {
	held := enabledSet(SessionActions(SessionHold, HoldAgentExited))
	if !held["restore"] {
		t.Errorf("HOLD(AGENT_EXITED): restore должен быть enabled: %v", held)
	}
	other := enabledSet(SessionActions(SessionHold, HoldApprovalTimeout))
	if other["restore"] {
		t.Errorf("HOLD(APPROVAL_TIMEOUT): restore off: %v", other)
	}
	idle := enabledSet(SessionActions(SessionIdle, ""))
	if idle["restore"] {
		t.Errorf("IDLE: restore off: %v", idle)
	}
}

// Недоступное действие всегда несёт причину (веб показывает её в подсказке).
func TestDisabledActionHasReason(t *testing.T) {
	states := []SessionState{SessionIdle, SessionQueued, SessionRunning,
		SessionDetached, SessionHold, SessionGone, SessionDispatching}
	for _, st := range states {
		for _, a := range SessionActions(st, "") {
			if !a.Enabled && a.Reason == "" {
				t.Errorf("SessionActions(%s)[%s]: нет причины недоступности", st, a.ID)
			}
		}
	}
}

// v0.3.0 этап 3: sleep доступно из UP/DOWN, wake — только из SLEEPING.
// v0.3.59: OVERLOADED — как UP (pause и sleep доступны, wake — нет).
// v0.3.68 (ТЗ 2.6): PAUSED — «Снять с паузы» включено, остальное off;
// MODEL_OFF — все четыре off (пауза без загруженной модели бессмысленна).
func TestServerSleepWakeEnabledByState(t *testing.T) {
	up := enabledSet(ServerActions(ServerUp))
	if !up["sleep"] || up["wake"] || !up["pause"] || up["unpause"] {
		t.Errorf("UP: sleep и pause enabled, wake и unpause disabled: %v", up)
	}
	down := enabledSet(ServerActions(ServerDown))
	if !down["sleep"] || down["wake"] {
		t.Errorf("DOWN: sleep enabled, wake disabled: %v", down)
	}
	sleep := enabledSet(ServerActions(ServerSleeping))
	if !sleep["wake"] || sleep["sleep"] {
		t.Errorf("SLEEPING: wake enabled, sleep disabled: %v", sleep)
	}
	over := enabledSet(ServerActions(ServerOverloaded))
	if !over["sleep"] || !over["pause"] || over["wake"] {
		t.Errorf("OVERLOADED: sleep и pause enabled, wake disabled: %v", over)
	}
	paused := enabledSet(ServerActions(ServerPaused))
	if !paused["unpause"] || paused["pause"] || paused["sleep"] || paused["wake"] {
		t.Errorf("PAUSED: только unpause: %v", paused)
	}
	modelOff := enabledSet(ServerActions(ServerModelOff))
	if modelOff["pause"] || modelOff["unpause"] || modelOff["sleep"] || modelOff["wake"] {
		t.Errorf("MODEL_OFF: действий не ожидается: %v", modelOff)
	}
}
