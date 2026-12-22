package model

import "testing"

// v0.3.0 этап 3: SLEEPING — «машина прокси авто-выключена». Отличается от
// DOWN: отказ ожидаем (не алерт/карантин), живой /health-проб снимает сон.

// Сон ставится оператором из UP, DOWN и OVERLOADED (v0.3.59: сервер в
// выдаче, но отстаёт); из других состояний не ставится.
func TestSetSleepingFromUpAndDown(t *testing.T) {
	up := NewServerHealth()
	h, changed := up.SetSleeping(true)
	if !changed || h.State != ServerSleeping {
		t.Fatalf("UP → sleep: %v changed=%v", h.State, changed)
	}
	down := ServerHealth{State: ServerDown}
	h2, changed2 := down.SetSleeping(true)
	if !changed2 || h2.State != ServerSleeping {
		t.Fatalf("DOWN → sleep: %v changed=%v", h2.State, changed2)
	}
	// Из MODEL_OFF сон не ставится (v0.3.68: сервер не в выдаче).
	dr := ServerHealth{State: ServerModelOff}
	if _, c := dr.SetSleeping(true); c {
		t.Fatal("MODEL_OFF → sleep не должен менять состояние")
	}
	// Из OVERLOADED сон ставится (v0.3.59).
	ov := ServerHealth{State: ServerOverloaded}
	if h3, c := ov.SetSleeping(true); !c || h3.State != ServerSleeping {
		t.Fatalf("OVERLOADED → sleep: %v changed=%v", h3.State, c)
	}
	// Уже спит — повторный sleep не меняет.
	if _, c := h.SetSleeping(true); c {
		t.Fatal("повторный sleep не должен алертить сменой")
	}
}

// Пробуждение: SLEEPING → UP, только из SLEEPING.
func TestSetSleepingWake(t *testing.T) {
	h := ServerHealth{State: ServerSleeping}
	h, changed := h.SetSleeping(false)
	if !changed || h.State != ServerUp {
		t.Fatalf("wake: %v changed=%v", h.State, changed)
	}
	// Из UP wake ничего не делает.
	if _, c := NewServerHealth().SetSleeping(false); c {
		t.Fatal("wake из UP не должен менять состояние")
	}
}

// Сон устойчив к неудачным пробам (машина выключена, проба падает — это не
// сбой и не переводит в DOWN), и снимается ОДНИМ живым ответом.
func TestSleepingStickyAndWakesOnHealthy(t *testing.T) {
	h := ServerHealth{State: ServerSleeping}
	// Серия неудачных проб — остаётся SLEEPING (не DOWN).
	for i := 0; i < 10; i++ {
		h, _ = h.Observe(false, 2, 2)
	}
	if h.State != ServerSleeping {
		t.Fatalf("сон сменился на %v после неудачных проб (должен остаться SLEEPING)", h.State)
	}
	// Один живой ответ — сразу UP.
	h, changed := h.Observe(true, 2, 2)
	if !changed || h.State != ServerUp {
		t.Fatalf("живой проб не снял сон: %v changed=%v", h.State, changed)
	}
}

// DOWN (не сон) по-прежнему идёт в DOWN по серии и возвращается по серии.
func TestDownUnaffected(t *testing.T) {
	h := NewServerHealth()
	for i := 0; i < 2; i++ {
		h, _ = h.Observe(false, 2, 2)
	}
	if h.State != ServerDown {
		t.Fatalf("2 неудачи: %v, ждём DOWN", h.State)
	}
}
