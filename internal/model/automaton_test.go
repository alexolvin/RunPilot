package model

import (
	"errors"
	"testing"
	"time"
)

// TestSessionTransitionsComplete — каждая строка таблицы автомата применяется
// функцией NextSessionState.
func TestSessionTransitionsComplete(t *testing.T) {
	seen := map[SessionState]map[SessionEvent]bool{}
	for _, tr := range SessionTransitions() {
		got, err := NextSessionState(tr.From, tr.Ev)
		if err != nil {
			t.Fatalf("NextSessionState(%s, %s): неожиданный отказ: %v", tr.From, tr.Ev, err)
		}
		if got != tr.To {
			t.Fatalf("NextSessionState(%s, %s) = %s, в таблице %s", tr.From, tr.Ev, got, tr.To)
		}
		if seen[tr.From] == nil {
			seen[tr.From] = map[SessionEvent]bool{}
		}
		if seen[tr.From][tr.Ev] {
			t.Fatalf("дублирующая строка таблицы: %s + %s", tr.From, tr.Ev)
		}
		seen[tr.From][tr.Ev] = true
	}
}

// TestTransitionCount — число переходов фиксировано; маппинг строк в раздел 4
// ТЗ — docs/evidence/Э0/automaton-transitions.md:
// 21 строка диаграммы (2 двухпричинные стрелки расписаны) +
// 6 GONE («из любого состояния») + 2 «DETACHED ведёт себя как RUNNING» +
// 2 ручной hold (OPERATOR из таблицы hold_reason) +
// 3 аварийная остановка (v2 6.2: DISPATCHING/RUNNING/DETACHED → HOLD) +
// 4 кодер завершился (v2 7.3 C1: DISPATCHING/RUNNING/DETACHED/IDLE → HOLD) +
// 5 узел потерял связь (NODE_LOST: IDLE/QUEUED/DISPATCHING/RUNNING/DETACHED → HOLD) +
// 1 активность на шлюзе (HOLD → RUNNING) +
// 1 APPROVAL_TIMEOUT (RUNNING → HOLD) = 45 +
// 2 v0.3.9 (инвариант аренды: DISPATCHING + EvLeaseRevoked → QUEUED —
// снята PENDING-аренда до старта; DETACHED + EvLeaseGranted → DISPATCHING —
// плановая ре-выдача снятой в ходе аренды) +
// 1 v0.3.12 (п.3: RUNNING + EvHold → HOLD — «Пауза» в работе) = 48,
// плюс начальный ∅ → IDLE (runpilot run) = 49 переходов всего.
func TestTransitionCount(t *testing.T) {
	const wantTable = 48
	const wantTotal = 49 // таблица + начальный переход
	if got := len(SessionTransitions()); got != wantTable {
		t.Fatalf("строк в таблице автомата = %d, ждём %d (см. отчёт о маппинге)", got, wantTable)
	}
	if wantTotal != len(SessionTransitions())+1 {
		t.Fatalf("итого переходов (включая ∅ → IDLE) должно быть %d", wantTotal)
	}
}

// TestExhaustiveClassification — 100% покрытие: каждая пара
// (состояние, событие) либо описана таблицей, либо отвергнута.
func TestExhaustiveClassification(t *testing.T) {
	table := map[SessionState]map[SessionEvent]SessionState{}
	for _, tr := range SessionTransitions() {
		if table[tr.From] == nil {
			table[tr.From] = map[SessionEvent]SessionState{}
		}
		table[tr.From][tr.Ev] = tr.To
	}
	pairs := 0
	for _, from := range AllSessionStates {
		for _, ev := range AllSessionEvents {
			pairs++
			to, err := NextSessionState(from, ev)
			want, ok := table[from][ev]
			if ok {
				if err != nil {
					t.Fatalf("(%s, %s): в таблице переход, но функция отказала", from, ev)
				}
				if to != want {
					t.Fatalf("(%s, %s) = %s, в таблице %s", from, ev, to, want)
				}
			} else if !errors.Is(err, ErrInvalidTransition) {
				t.Fatalf("(%s, %s): не в таблице, но функция не дала ErrInvalidTransition: %v", from, ev, err)
			}
		}
	}
	t.Logf("происследовано пар (состояние, событие): %d", pairs)
}

// TestGoneIsTerminal — из GONE нет переходов.
func TestGoneIsTerminal(t *testing.T) {
	if !SessionGone.IsTerminal() {
		t.Fatal("GONE должен быть терминальным")
	}
	for _, ev := range AllSessionEvents {
		if _, err := NextSessionState(SessionGone, ev); !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("GONE + %s: ожидался отказ", ev)
		}
	}
}

// TestHoldReasonFor — каждое событие, ведущее в HOLD, даёт свой код.
func TestHoldReasonFor(t *testing.T) {
	want := map[SessionEvent]HoldReason{
		EvEmptyInput:        HoldEmptyInput,
		EvStartNotConfirmed: HoldStartNotConfirmed,
		EvErrorFatal:        HoldRequeueLimit,
		EvPinUnavailable:    HoldPinUnavailable,
		EvDependencyFailed:  HoldDependencyFailed,
		EvNodeDrain:         HoldNodeDrain,
		EvNodeLost:          HoldNodeLost,
		EvHold:              HoldOperator,
		EvApprovalTimeout:   HoldApprovalTimeout,
	}
	for ev, code := range want {
		got, ok := HoldReasonFor(ev)
		if !ok || got != code {
			t.Fatalf("HoldReasonFor(%s) = %v, %v; ждём %v", ev, got, ok, code)
		}
	}
	// События, не ведущие в HOLD, кода не дают.
	for _, ev := range AllSessionEvents {
		if _, isHold := want[ev]; isHold {
			continue
		}
		if _, ok := HoldReasonFor(ev); ok {
			t.Fatalf("HoldReasonFor(%s) не должен давать код", ev)
		}
	}
}

func TestServerHealthUpDown(t *testing.T) {
	const downAfter, upAfter = 3, 2

	h := NewServerHealth()
	if h.State != ServerUp {
		t.Fatalf("старт не UP: %s", h.State)
	}
	// UP: две неудачи — ещё не DOWN.
	for i := 0; i < downAfter-1; i++ {
		h, _ = h.Observe(false, downAfter, upAfter)
	}
	if h.State != ServerUp {
		t.Fatalf("после %d неудач сервер уже не UP: %s", downAfter-1, h.State)
	}
	// Третья — DOWN.
	h, changed := h.Observe(false, downAfter, upAfter)
	if h.State != ServerDown || !changed {
		t.Fatalf("после %d неудач: %s, changed=%v", downAfter, h.State, changed)
	}
	// DOWN: одна удача — ещё не UP.
	h, _ = h.Observe(true, downAfter, upAfter)
	if h.State != ServerDown {
		t.Fatalf("после одной удачи сервер уже не DOWN: %s", h.State)
	}
	h, changed = h.Observe(true, downAfter, upAfter)
	if h.State != ServerUp || !changed {
		t.Fatalf("после %d удач: %s, changed=%v", upAfter, h.State, changed)
	}
	// Серия сбрасывается при смене исхода.
	h, _ = h.Observe(false, downAfter, upAfter)
	h, _ = h.Observe(true, downAfter, upAfter)
	h, _ = h.Observe(false, downAfter, upAfter)
	if h.State != ServerUp {
		t.Fatalf("серия не сброшена: %s", h.State)
	}
}

// v0.3.68 (ТЗ 2.1/2.2): MODEL_OFF — «Модель не загружена». Ставится фактом
// с узла (SetModelOff(true) из любого состояния), возврат в UP — только
// загрузка модели (SetModelOff(false)); health-пробы состояние не меняют.
func TestServerHealthModelOff(t *testing.T) {
	const downAfter, upAfter = 3, 2
	h := NewServerHealth()
	h, changed := h.SetModelOff(true)
	if h.State != ServerModelOff || !changed {
		t.Fatalf("UP → MODEL_OFF: %s, %v", h.State, changed)
	}
	// Повторный факт — no-op.
	h, changed = h.SetModelOff(true)
	if h.State != ServerModelOff || changed {
		t.Fatalf("повторный SetModelOff(true): %s, changed=%v", h.State, changed)
	}
	// Пробы (неудача, быстрый/медленный успех) состояние не меняют.
	for _, c := range []struct{ healthy, slow bool }{
		{false, false}, {true, false}, {true, true},
	} {
		h, _ = h.ObserveSlow(c.healthy, c.slow, downAfter, upAfter, 5000)
		if h.State != ServerModelOff {
			t.Fatalf("MODEL_OFF + проба (healthy=%v, slow=%v): %s", c.healthy, c.slow, h.State)
		}
	}
	// Загрузка модели: MODEL_OFF → UP («после загрузки сервер всегда
	// "Работает"», ТЗ 2.2).
	h, changed = h.SetModelOff(false)
	if h.State != ServerUp || !changed {
		t.Fatalf("MODEL_OFF → UP: %s, changed=%v", h.State, changed)
	}
	// Из UP загрузка не меняет состояние.
	h, changed = h.SetModelOff(false)
	if h.State != ServerUp || changed {
		t.Fatalf("повторный SetModelOff(false) из UP: %s, changed=%v", h.State, changed)
	}
}

// v0.3.68 (ТЗ 2.2): выгрузка модели на паузе снимает паузу — MODEL_OFF
// перезаписывает PAUSED; обратный переход (загрузка) ведёт в UP, а не в
// паузу.
func TestServerHealthModelOffClearsPause(t *testing.T) {
	h, _ := NewServerHealth().SetPaused(true)
	h, changed := h.SetModelOff(true)
	if h.State != ServerModelOff || !changed {
		t.Fatalf("PAUSED → MODEL_OFF: %s, changed=%v", h.State, changed)
	}
	h, changed = h.SetModelOff(false)
	if h.State != ServerUp || !changed {
		t.Fatalf("MODEL_OFF → UP (пауза не восстановилась): %s, changed=%v", h.State, changed)
	}
}

// v0.3.68 (ТЗ 2.2): пауза переживает временную недоступность сервера —
// DOWN → UP не снимает её (в отличие от прежнего DRAINING, который обходил
// автомат монитора и снимался циклом DOWN→UP).
func TestServerHealthPauseSurvivesDownUp(t *testing.T) {
	const downAfter, upAfter = 3, 2
	h, _ := NewServerHealth().SetPaused(true)
	// Пауза прилипает: неудачные пробы не ведут в DOWN.
	for i := 0; i < downAfter*2; i++ {
		h, _ = h.Observe(false, downAfter, upAfter)
	}
	if h.State != ServerPaused {
		t.Fatalf("PAUSED + %d неудач: %s", downAfter*2, h.State)
	}
	// Пауза, поставленная на DOWN-сервере, тоже переживает восстановление.
	down := ServerHealth{State: ServerDown}
	down, _ = down.SetPaused(true)
	if down.State != ServerPaused {
		t.Fatalf("DOWN → PAUSED: %s", down.State)
	}
	for i := 0; i < upAfter; i++ {
		down, _ = down.Observe(true, downAfter, upAfter)
	}
	if down.State != ServerPaused {
		t.Fatalf("PAUSED + %d удач: %s (пауза не должна сниматься)", upAfter, down.State)
	}
}

// v0.3.59: OVERLOADED — «Перегружен»: успешный /health медленнее порога
// (ObserveSlow). UP → OVERLOADED после upAfter медленных подряд; быстрый
// успех upAfter подряд возвращает в UP; неудачные пробы ведут в DOWN;
// DRAINING/SLEEPING прилипают (как в Observe).
func TestServerHealthOverloaded(t *testing.T) {
	const downAfter, upAfter = 3, 2

	// UP: один медленный успех — ещё UP (порог upAfter подряд).
	h, _ := NewServerHealth().ObserveSlow(true, true, downAfter, upAfter, 5000)
	if h.State != ServerUp {
		t.Fatalf("один медленный успех уже не UP: %s", h.State)
	}
	// Второй подряд — OVERLOADED.
	h, changed := h.ObserveSlow(true, true, downAfter, upAfter, 5000)
	if h.State != ServerOverloaded || !changed {
		t.Fatalf("два медленных успеха подряд: %s, changed=%v", h.State, changed)
	}
	// Медленные успехи не выводят из OVERLOADED.
	h, _ = h.ObserveSlow(true, true, downAfter, upAfter, 7000)
	if h.State != ServerOverloaded {
		t.Fatalf("медленный успех сменил OVERLOADED: %s", h.State)
	}
	// Быстрый успех: один — ещё OVERLOADED (порог upAfter подряд),
	// второй — UP.
	h, _ = h.ObserveSlow(true, false, downAfter, upAfter, 0)
	if h.State != ServerOverloaded {
		t.Fatalf("один быстрый успех уже не OVERLOADED: %s", h.State)
	}
	h, changed = h.ObserveSlow(true, false, downAfter, upAfter, 0)
	if h.State != ServerUp || !changed {
		t.Fatalf("два быстрых успеха подряд: %s, changed=%v", h.State, changed)
	}
	// Полный круг: DOWN → UP → OVERLOADED → DOWN.
	h = NewServerHealth()
	for i := 0; i < downAfter; i++ {
		h, _ = h.Observe(false, downAfter, upAfter)
	}
	if h.State != ServerDown {
		t.Fatalf("%d неудач: %s", downAfter, h.State)
	}
	for i := 0; i < upAfter; i++ {
		h, _ = h.ObserveSlow(true, false, downAfter, upAfter, 0)
	}
	if h.State != ServerUp {
		t.Fatalf("DOWN + %d быстрых удач: %s", upAfter, h.State)
	}
	for i := 0; i < upAfter; i++ {
		h, changed = h.ObserveSlow(true, true, downAfter, upAfter, 5000)
	}
	if h.State != ServerOverloaded || !changed {
		t.Fatalf("UP + %d медленных удач: %s, changed=%v", upAfter, h.State, changed)
	}
	for i := 0; i < downAfter; i++ {
		h, _ = h.Observe(false, downAfter, upAfter)
	}
	if h.State != ServerDown {
		t.Fatalf("OVERLOADED + %d неудач: %s", downAfter, h.State)
	}
	// v0.3.68: MODEL_OFF прилипает — медленные успехи не берут в OVERLOADED.
	dr, _ := NewServerHealth().SetModelOff(true)
	dr, _ = dr.ObserveSlow(true, true, downAfter, upAfter, 5000)
	if dr.State != ServerModelOff {
		t.Fatalf("MODEL_OFF + медленный успех: %s", dr.State)
	}
	// SLEEPING: живой медленный проб снимает сон в UP (сон — одним ответом).
	h = ServerHealth{State: ServerSleeping}
	h, changed = h.ObserveSlow(true, true, downAfter, upAfter, 5000)
	if h.State != ServerUp || !changed {
		t.Fatalf("SLEEPING + медленный живой проб: %s, changed=%v", h.State, changed)
	}
	// v0.3.60: PAUSED прилипает — пробы (неудача, быстрый/медленный успех)
	// состояние не меняют (модель не запущена, 502 гейта ожидаем).
	h = ServerHealth{State: ServerPaused}
	for _, c := range []struct{ healthy, slow bool }{
		{false, false}, {true, false}, {true, true},
	} {
		h, _ = h.ObserveSlow(c.healthy, c.slow, downAfter, upAfter, 5000)
		if h.State != ServerPaused {
			t.Fatalf("PAUSED + проба (healthy=%v, slow=%v): %s", c.healthy, c.slow, h.State)
		}
	}
}

// v0.3.60: PAUSED — «Пауза» (команда владельца): операторная команда.
// UP/OVERLOADED/DOWN → PAUSED; PAUSED → UP только SetPaused(false) со
// сбросом серии; из SLEEPING/MODEL_OFF — no-op.
func TestServerHealthPaused(t *testing.T) {
	h, changed := NewServerHealth().SetPaused(true)
	if h.State != ServerPaused || !changed {
		t.Fatalf("UP → PAUSED: %s, changed=%v", h.State, changed)
	}
	// Повторная команда — no-op.
	h, changed = h.SetPaused(true)
	if h.State != ServerPaused || changed {
		t.Fatalf("повторный SetPaused(true): %s, changed=%v", h.State, changed)
	}
	// Снятие: PAUSED → UP, серия сбрасывается.
	h, changed = h.SetPaused(false)
	if h.State != ServerUp || !changed {
		t.Fatalf("PAUSED → UP: %s, changed=%v", h.State, changed)
	}
	if h.FailStreak != 0 || h.OKStreak != 0 {
		t.Fatalf("серия не сброшена: %+v", h)
	}
	// Из SLEEPING/MODEL_OFF пауза не ставится (no-op): без загруженной
	// модели паузу снимает загрузка (ТЗ 2.2).
	for _, st := range []ServerState{ServerSleeping, ServerModelOff} {
		hh := ServerHealth{State: st}
		hh, changed = hh.SetPaused(true)
		if hh.State != st || changed {
			t.Fatalf("%s → PAUSED: %s, changed=%v (ожидается no-op)", st, hh.State, changed)
		}
	}
	// Из DOWN ставится (машина выключена, кнопка нажата).
	hh := ServerHealth{State: ServerDown}
	hh, changed = hh.SetPaused(true)
	if hh.State != ServerPaused || !changed {
		t.Fatalf("DOWN → PAUSED: %s, changed=%v", hh.State, changed)
	}
	// Из OVERLOADED ставится.
	hh = ServerHealth{State: ServerOverloaded}
	hh, _ = hh.SetPaused(true)
	if hh.State != ServerPaused {
		t.Fatalf("OVERLOADED → PAUSED: %s", hh.State)
	}
}

func TestSlotLifecycle(t *testing.T) {
	now := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	const cooldown = 2 * time.Second
	const confirm = 3 * time.Second

	s := NewSlot()
	if s.State != SlotFree {
		t.Fatalf("новый слот не FREE: %s", s.State)
	}
	s = s.Leased()
	if s.State != SlotLeased {
		t.Fatalf("Leased() = %s", s.State)
	}
	s = s.ReleasedAt(now, cooldown)
	if s.State != SlotCooldown {
		t.Fatalf("ReleasedAt = %s", s.State)
	}
	// До истечения — COOLDOWN.
	s2 := s.TickCooldown(now.Add(cooldown - time.Millisecond))
	if s2.State != SlotCooldown {
		t.Fatalf("до истечения cooldown слот %s", s2.State)
	}
	// Истечение — FREE.
	s2 = s.TickCooldown(now.Add(cooldown))
	if s2.State != SlotFree {
		t.Fatalf("после cooldown слот %s", s2.State)
	}
	s = s2

	// EXTERNAL: ext > 0 держится confirm.
	s = s.SampleExternal(true, now)
	if s.ExternalReady(now.Add(confirm-time.Millisecond), confirm) {
		t.Fatal("ExternalReady раньше confirm")
	}
	if !s.ExternalReady(now.Add(confirm), confirm) {
		t.Fatal("ExternalReady позже confirm должно быть true")
	}
	s = s.ToExternal()
	if s.State != SlotExternal {
		t.Fatalf("ToExternal = %s", s.State)
	}
	// Возврат: ext = 0 держится confirm.
	t1 := now.Add(10 * time.Second)
	s = s.SampleExternal(false, t1)
	if s.ExternalCleared(t1.Add(confirm-time.Millisecond), confirm) {
		t.Fatal("ExternalCleared раньше confirm")
	}
	if !s.ExternalCleared(t1.Add(confirm), confirm) {
		t.Fatal("ExternalCleared позже confirm должно быть true")
	}
	s = s.ToFree()
	if s.State != SlotFree {
		t.Fatalf("после ToFree = %s", s.State)
	}
}
