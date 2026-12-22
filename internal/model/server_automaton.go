package model

import "time"

// ServerHealth — состояние автомата сервера (раздел 4 ТЗ):
// UP → DOWN после downAfter подряд неудачных /health,
// DOWN → UP после upAfter подряд удачных.
// v0.3.59: UP → OVERLOADED при медленном успешном /health (ObserveSlow,
// monitor.health_slow_sec); OVERLOADED → UP после upAfter быстрых подряд;
// OVERLOADED → DOWN после downAfter неудачных.
//
// Чистая функция: серии считаются здесь, тайминги — на стороне вызывающего.
type ServerHealth struct {
	State      ServerState
	FailStreak int
	OKStreak   int
	// OKSlow — успехи подряд с временем ответа /health выше
	// monitor.health_slow_sec (переход в OVERLOADED; сбрасывается быстрым
	// успешным пробом).
	OKSlow int
}

// NewServerHealth — сервер стартует в UP до первой проверки.
func NewServerHealth() ServerHealth { return ServerHealth{State: ServerUp} }

// Observe применяет результат одной health-проверки (время ответа не
// учитывается — для вызывающих без замера).
// Возвращает новое состояние и флаг смены состояния (DownSince ставит вызывающий).
//
// v0.3.0 этап 3: SLEEPING — «машина прокси авто-выключена». Её /health
// необязательно (машинa выключена, проба падает), поэтому:
//   - неудачная проба НЕ переводит SLEEPING в DOWN (отказ ожидаемый, не сбой);
//   - успешная проба сразу возвращает SLEEPING в UP (машину включили) — не
//     требуется upAfter подряд, сон снимается одним живым ответом.
func (h ServerHealth) Observe(healthy bool, downAfter, upAfter int) (ServerHealth, bool) {
	return h.ObserveSlow(healthy, false, downAfter, upAfter, 0)
}

// ObserveSlow — то же, что Observe, плюс время ответа успешного /health:
// slow=true при ответе медленнее monitor.health_slow_sec (владелец
// 2026-12-17). UP + slow подряд upAfter раз → OVERLOADED («Перегружен» —
// эндпоинт отстаёт, узел работает); DOWN/OVERLOADED + быстрый успех
// upAfter подряд → UP. SLEEPING, PAUSED и MODEL_OFF — прилипающие: пробы
// состояние не меняют, поэтому пауза переживает временную недоступность
// сервера (ТЗ v0.3.68 2.2). slowMs — время ответа при slow=true (для лога
// вызывающего).
func (h ServerHealth) ObserveSlow(healthy bool, slow bool, downAfter, upAfter int, slowMs int64) (ServerHealth, bool) {
	if h.State == ServerSleeping {
		if healthy {
			return ServerHealth{State: ServerUp, OKStreak: 1}, true
		}
		return h, false
	}
	if h.State == ServerPaused || h.State == ServerModelOff {
		// v0.3.60 (PAUSED) и v0.3.68 (MODEL_OFF): 502 гейта ожидаем, пробы
		// состояние не меняют (как у SLEEPING). Возврат в UP — только
		// SetPaused(false) / SetModelOff(false) (команда владельца или
		// загрузка модели).
		return h, false
	}
	if healthy {
		h.FailStreak = 0
		h.OKStreak++
		if slow {
			h.OKSlow++
		} else {
			h.OKSlow = 0 // быстрый успех рвёт серию медленных (см. документацию поля)
		}
		if h.State == ServerDown && h.OKStreak >= upAfter {
			return ServerHealth{State: ServerUp}, true
		}
		if h.State == ServerUp && slow && h.OKSlow >= upAfter {
			// Выход из OVERLOADED считает НОВЫЮ серию быстрых: медленные
			// успехи, приведшие сюда, в неё не входят (OKStreak = 0).
			return ServerHealth{State: ServerOverloaded, OKSlow: h.OKSlow}, true
		}
		if h.State == ServerOverloaded {
			if slow {
				h.OKStreak = 0 // серия быстрых прервана
				return h, false
			}
			if h.OKStreak >= upAfter {
				return ServerHealth{State: ServerUp}, true
			}
			return h, false
		}
		return h, false
	}
	h.OKStreak = 0
	h.OKSlow = 0
	h.FailStreak++
	if (h.State == ServerUp || h.State == ServerOverloaded) && h.FailStreak >= downAfter {
		return ServerHealth{State: ServerDown}, true
	}
	return h, false
}

// SetSleeping — команда оператора: переход в SLEEPING / из него (v0.3.0 этап 3).
// on=true: UP/OVERLOADED/DOWN → SLEEPING (машина прокси авто-выключена/будет
// выключена; отказ ожидаем, не алертим). on=false: SLEEPING → UP (пробуждение;
// следующие пробы подтвердят или опровергнут живость). Серия здоровья при
// пробуждении сбрасывается.
func (h ServerHealth) SetSleeping(on bool) (ServerHealth, bool) {
	if on {
		if h.State == ServerSleeping {
			return h, false
		}
		if !h.State.Assignable() && h.State != ServerDown {
			return h, false
		}
		return ServerHealth{State: ServerSleeping}, true
	}
	if h.State != ServerSleeping {
		return h, false
	}
	return ServerHealth{State: ServerUp}, true
}

// SetModelOff — факт загрузки модели (v0.3.68, ТЗ 2.2/2.3): единственная
// точка перехода MODEL_OFF ↔ UP. on=true — модель не загружена
// (выгружена или загружается): любое состояние → MODEL_OFF. on=false —
// модель загружена: MODEL_OFF → UP («после загрузки или смены модели
// сервер всегда "Работает"», ТЗ 2.2); из прочих состояний — no-op.
//
// Переход в MODEL_OFF снимает паузу (ТЗ 2.2: «выгрузка модели на паузе
// снимает паузу») — PAUSED сам по себе не сохраняется: состояние одно,
// MODEL_OFF его перезаписывает.
func (h ServerHealth) SetModelOff(on bool) (ServerHealth, bool) {
	if on {
		if h.State == ServerModelOff {
			return h, false
		}
		return ServerHealth{State: ServerModelOff}, true
	}
	if h.State != ServerModelOff {
		return h, false
	}
	return ServerHealth{State: ServerUp}, true
}

// SetPaused — команда владельца: сервер на паузе / с паузы (v0.3.60,
// v0.3.68 ТЗ 2.2 — «Пауза» вместо DRAINING). on=true: UP/OVERLOADED/DOWN →
// PAUSED (модель загружена, новых аренд нет, идущие ходы доделываются).
// on=false: PAUSED → UP (следующие пробы подтвердят живость). Серия
// здоровья при снятии сбрасывается. Из SLEEPING/MODEL_OFF/QUARANTINED и
// прочих — no-op (пауза без загруженной модели бессмысленна: её снимает
// загрузка).
func (h ServerHealth) SetPaused(on bool) (ServerHealth, bool) {
	if on {
		if h.State == ServerPaused {
			return h, false
		}
		if !h.State.Assignable() && h.State != ServerDown {
			return h, false
		}
		return ServerHealth{State: ServerPaused}, true
	}
	if h.State != ServerPaused {
		return h, false
	}
	return ServerHealth{State: ServerUp}, true
}

// Slot — состояние слота сервера (раздел 4 ТЗ):
// FREE / LEASED / COOLDOWN (scheduler.cooldown_sec после освобождения) / EXTERNAL.
//
// Все методы — чистые функции; время передаётся явно (часы координатора).
type Slot struct {
	State SlotState
	// CooldownUntil — когда COOLDOWN истекает; zero = не в cooldown.
	CooldownUntil time.Time
	// ExtSince — с какого момента ext непрерывно > 0; zero = ext = 0.
	ExtSince time.Time
	// Ext0Since — с какого момента ext непрерывно = 0; zero = ext > 0 или нет данных.
	Ext0Since time.Time
}

// NewSlot — слот начинается FREE.
func NewSlot() Slot { return Slot{State: SlotFree} }

// Leased — слот занят арендой.
func (s Slot) Leased() Slot {
	s.State = SlotLeased
	return s
}

// ReleasedAt — освобождение: LEASED → COOLDOWN на cooldown (раздел 4).
func (s Slot) ReleasedAt(now time.Time, cooldown time.Duration) Slot {
	if s.State != SlotLeased {
		return s
	}
	return Slot{State: SlotCooldown, CooldownUntil: now.Add(cooldown)}
}

// TickCooldown — COOLDOWN → FREE после истечения (чистая функция).
func (s Slot) TickCooldown(now time.Time) Slot {
	if s.State == SlotCooldown && !now.Before(s.CooldownUntil) {
		return Slot{State: SlotFree}
	}
	return s
}

// SampleExternal — новый снимок внешней нагрузки (раздел 5).
// extPositive — ext > 0 на этом снимке.
func (s Slot) SampleExternal(extPositive bool, now time.Time) Slot {
	if extPositive {
		if s.ExtSince.IsZero() {
			s.ExtSince = now
		}
		s.Ext0Since = time.Time{}
	} else {
		if s.Ext0Since.IsZero() {
			s.Ext0Since = now
		}
		s.ExtSince = time.Time{}
	}
	return s
}

// ExternalReady — слот вправе перейти в EXTERNAL:
// ext > 0 держится не меньше confirm (scheduler.external_confirm_sec).
func (s Slot) ExternalReady(now time.Time, confirm time.Duration) bool {
	return s.State == SlotFree && !s.ExtSince.IsZero() && now.Sub(s.ExtSince) >= confirm
}

// ExternalCleared — слот вправе вернуться в FREE:
// ext = 0 держится не меньше confirm.
func (s Slot) ExternalCleared(now time.Time, confirm time.Duration) bool {
	return s.State == SlotExternal && !s.Ext0Since.IsZero() && now.Sub(s.Ext0Since) >= confirm
}

// ToExternal — переход в EXTERNAL (вызывает планировщик по ExternalReady).
func (s Slot) ToExternal() Slot {
	s.State = SlotExternal
	return s
}

// ToFree — переход в FREE.
func (s Slot) ToFree() Slot {
	s.State = SlotFree
	return s
}
