package scheduler

// v0.3.9: сторож (watchdog, каждые 15 с) — несовместимые сочетания
// (состояние сессии × аренда × запись очереди × удержанный запрос в шлюзе).
// Таблица допустимых сочетаний; найдено недопустимое дольше
// watchdog.stuck_sec → восстановление (перевод в QUEUED с удержанным
// запросом или IDLE, повторная попытка выдачи), событие WATCHDOG_REPAIR
// с описанием «было → стало», уведомление STUCK_SESSION.

import (
	"time"

	"runpilot/internal/model"
	"runpilot/internal/store"
)

// watchdogInterval — период проверки сторожа (15 с).
const watchdogInterval = watchdogIntervalSec * time.Second

// combo — сочетание (состояние × аренда × очередь × удержание) для
// таблицы допустимости.
type combo struct {
	state    model.SessionState
	lease    model.LeaseState // "" = аренды нет
	hasQueue bool
	held     bool // true = удержанный запрос (HeldRequest)
}

// allowedCombos — допустимые сочетания (таблица, v0.3.9).
// Всё, что не в таблице — недопустимо; если держится дольше
// watchdog.stuck_sec → восстановление.
var allowedCombos = map[combo]bool{
	// IDLE: нет аренды. Очередь может быть (только что поставили /
	// held-запрос пришёл) — транзитное, разрешено.
	{model.SessionIdle, "", false, false}:        true,
	{model.SessionIdle, "", true, false}:         true,
	{model.SessionIdle, "", true, true}:          true,

	// QUEUED: нет аренды, запись очереди обязательна.
	{model.SessionQueued, "", true, false}:       true,
	{model.SessionQueued, "", true, true}:        true,

	// DISPATCHING: PENDING (или RECOVERING) аренда, очереди нет.
	{model.SessionDispatching, model.LeasePending, false, false}:      true,
	{model.SessionDispatching, model.LeaseRecovering, false, false}:   true,

	// RUNNING: ACTIVE (или RECOVERING) аренда, очереди нет.
	{model.SessionRunning, model.LeaseActive, false, false}:           true,
	{model.SessionRunning, model.LeaseRecovering, false, false}:       true,

	// DETACHED: нет аренды, запись RESUME для ре-выдачи.
	{model.SessionDetached, "", true, false}: true,

	// HOLD: нет аренды. Очередь — APPROVAL_TIMEOUT (ре-выдача, когда
	// панель уйдёт из PROMPT) и удержанный запрос (кодер ждёт слот —
	// запись не снимаем, сессия получает слот при выдаче; владелец
	// 2026-12-16, вариант 1); hold без очереди — оператор решает.
	{model.SessionHold, "", false, false}: true,
	{model.SessionHold, "", true, false}:  true,
	{model.SessionHold, "", true, true}:   true,

	// GONE: терминальное, ничего нет.
	{model.SessionGone, "", false, false}: true,
}

// comboAllowed — сочетание в таблице допустимых.
func comboAllowed(c combo) bool {
	return allowedCombos[c]
}

// tickWatchdog — сторож: каждые 15 с проверяет все сессии на
// несовместимые сочетания. Вызывается из Tick (s.mu уже держится).
func (s *Scheduler) tickWatchdog(now time.Time) {
	if now.Before(s.watchdogNext) {
		return
	}
	s.watchdogNext = now.Add(watchdogInterval)

	stuck := time.Duration(s.cfg.Watchdog.StuckSec) * time.Second
	if stuck <= 0 {
		stuck = time.Duration(defaultStuckSec) * time.Second
	}

	sessions := s.sessionsMap()
	for sid, sess := range sessions {
		if sess.State == model.SessionGone {
			continue
		}
		// Сочетание.
		var leaseState model.LeaseState
		if l, err := s.st.LeaseGet(sid); err == nil {
			leaseState = l.State
		}
		hasQueue, held := false, false
		if e, err := s.st.QueueGet(sid); err == nil {
			hasQueue = true
			held = e.HeldRequest
		}
		c := combo{state: sess.State, lease: leaseState, hasQueue: hasQueue, held: held}
		if comboAllowed(c) {
			continue
		}
		// Недопустимо: сколько держится?
		if now.Sub(sess.StateChangedAt) < stuck {
			continue // ещё не застряло (может быть транзитное)
		}
		s.watchdogRepair(sess, c, now)
	}

	// Отдельно: удержанный запрос ждёт дольше stuck_sec при наличии
	// свободного UP-сервера, на который сессия допущена.
	s.watchdogHeldRequests(now, stuck)
}

// watchdogRepair — восстановление: перевод в QUEUED (с удержанным запросом
// или RESUME) или IDLE, повторная попытка выдачи, событие WATCHDOG_REPAIR,
// уведомление STUCK_SESSION.
//
// Логика целевого состояния:
//   - RUNNING/DISPATCHING: сессия работала → QUEUED (RESUME, ре-выдача).
//   - QUEUED: запись очереди потеряна → QUEUED (создать запись).
//   - DETACHED: ре-выдача не происходит → QUEUED (RESUME).
//   - HOLD с записью очереди (или удержанным запросом) → QUEUED:
//     позиция сохраняется (владелец 2026-12-16, вариант 2).
//   - IDLE/HOLD без записи: не работала → IDLE (просто снять лишнее).
func (s *Scheduler) watchdogRepair(sess store.SessionRecord, c combo, now time.Time) {
	was := describeCombo(c)

	// Аренда есть, но сессия не в DISPATCHING/RUNNING → снять.
	if c.lease != "" {
		s.releaseLeaseLocked(sess.SID, model.ReleaseInconsistent, now)
	}

	// Целевое состояние.
	var to model.SessionState
	switch sess.State {
	case model.SessionRunning, model.SessionDispatching, model.SessionDetached:
		// Была активна → ре-выдача (QUEUED + RESUME).
		to = model.SessionQueued
	case model.SessionQueued:
		// Уже в очереди, но запись потеряна → остаёмся QUEUED.
		to = model.SessionQueued
	case model.SessionHold:
		// HOLD с записью очереди (или удержанным запросом) → QUEUED:
		// позиция сохраняется, сессия остаётся в очереди (владелец
		// 2026-12-16, вариант 2). HOLD без записи → IDLE.
		if c.hasQueue || c.held {
			to = model.SessionQueued
		} else {
			to = model.SessionIdle
		}
	default:
		// IDLE: не работала → IDLE.
		to = model.SessionIdle
	}

	// Прямая установка (сторож — аварийное восстановление, не штатный путь).
	if err := s.st.SetSessionState(sess.SID, to, "", now); err != nil {
		s.log.Error("watchdog: установка состояния", "sid", sess.SID, "to", string(to), "err", err)
		return
	}

	// Запись очереди: QUEUED — обязательно (RESUME или SUBMIT).
	if to == model.SessionQueued {
		mode := model.QueueModeResume
		if c.held {
			mode = model.QueueModeSubmit
		}
		entry := model.QueueEntry{
			SID:        sess.SID,
			Class:      model.ClassRealtime,
			EnqueuedAt: now,
			Constraint: model.Constraint{Kind: sess.ConstraintKind, Server: sess.ConstraintServer},
			Mode:       mode,
		}
		if c.held {
			entry.HeldRequest = true
			entry.HeldSince = now
		}
		_ = s.st.QueueUpsert(entry)
	} else {
		// IDLE: запись очереди не нужна (если есть — снять).
		_ = s.st.QueueDelete(sess.SID)
	}

	became := string(to)
	s.eventAt(now, model.KindWatchdogRepair, sess.SID, "", map[string]any{
		"was": was, "became": became, "sid": sess.SID,
	})
	s.notifyf("runpilot: %s: сторож — было %s, стало %s (STUCK_SESSION)",
		sess.Name, was, became)
	s.log.Warn("watchdog: восстановление", "sid", sess.SID, "was", was, "became", became)
	s.wake()
}

// watchdogHeldRequests — v0.3.9 (п.2.2): удержанный запрос ждёт дольше
// stuck_sec при наличии свободного UP-сервера, на который сессия допущена.
// Сначала попытка выдать аренду (та же выдача, что и в тике). Если выдача
// не удалась за тик — закрыть удержанный HTTP-запрос кодера ответом
// 503 + Retry-After (кодер повторит). Снимать флаг held БЕЗ ответа
// запрещено: HTTP-запрос кодера должен получить ответ.
func (s *Scheduler) watchdogHeldRequests(now time.Time, stuck time.Duration) {
	entries, err := s.st.QueueList()
	if err != nil {
		return
	}
	sessions := s.sessionsMap()
	for _, e := range entries {
		if !e.HeldRequest {
			continue
		}
		sess, ok := sessions[e.SID]
		if !ok || !grantable(e, sess) {
			continue
		}
		// Сколько ждёт: от HeldSince (или EnqueuedAt).
		since := e.HeldSince
		if since.IsZero() {
			since = e.EnqueuedAt
		}
		if now.Sub(since) < stuck {
			continue
		}
		// Есть ли свободный сервер в выдаче (UP/OVERLOADED), на который
		// сессия допущена?
		free := s.freeSlots(now)
		var cand []slotRec
		for _, f := range free {
			if f.taken {
				continue
			}
			v, ok := s.viewOf(f.Name)
			if !ok || !v.State.Assignable() {
				continue
			}
			if !s.eligible(e, sess, v, s.paneRec[e.SID], now) {
				continue
			}
			cand = append(cand, f)
		}
		if len(cand) == 0 {
			continue
		}
		// Застрял: есть свободный сервер, но запрос не выдан тиком.
		// Пытаемся выдать аренду прямо сейчас (та же выдача, что в тике).
		chosen, rule := s.choose(e, sess, cand, now)
		s.grant(e, sess, chosen, now, rule, candNames(cand))
		for i := range free {
			if free[i].Name == chosen.Name && free[i].Slot == chosen.Slot {
				free[i].taken = true
				break
			}
		}
		// Аренда выдана? Тогда шлюз проксирует удержанный запрос (200).
		if _, err := s.st.LeaseGet(e.SID); err == nil {
			s.wake()
			s.eventAt(now, model.KindWatchdogRepair, e.SID, chosen.Name, map[string]any{
				"was":      "удержанный запрос > " + stuck.String(),
				"became":   "аренда выдана (" + chosen.Name + ")",
				"sid":      e.SID,
				"server":   chosen.Name,
			})
			s.notifyf("runpilot: %s: сторож — выдана аренда удержанному запросу %s (STUCK_SESSION)",
				sess.Name, chosen.Name)
			s.log.Warn("watchdog: удержанный запрос — аренда выдана", "sid", e.SID,
				"server", chosen.Name, "waited", now.Sub(since).String())
			continue
		}
		// Выдача не удалась за тик (гонка слота / ErrSlotFull): закрыть
		// удержанный HTTP-запрос кодера (503 + Retry-After), запись остаётся
		// held — кодер повторит, планировщик выдает в следующем тике.
		s.heldClose(e.SID)
		s.eventAt(now, model.KindWatchdogRepair, e.SID, "", map[string]any{
			"was":    "удержанный запрос > " + stuck.String() + ", слот не выдан",
			"became": "закрыт (503 + Retry-After, кодер повторит)",
			"sid":    e.SID,
		})
		s.notifyf("runpilot: %s: сторож — удержанный запрос без слота >%ds (503, STUCK_SESSION)",
			sess.Name, int(stuck.Seconds()))
		s.log.Warn("watchdog: удержанный запрос закрыт (503)", "sid", e.SID,
			"waited", now.Sub(since).String())
	}
}

// describeCombo — человекочитаемое описание сочетания (для WATCHDOG_REPAIR).
func describeCombo(c combo) string {
	lease := "нет аренды"
	if c.lease != "" {
		lease = "аренда " + string(c.lease)
	}
	queue := "нет очереди"
	if c.hasQueue {
		queue = "запись очереди"
		if c.held {
			queue = "удержанный запрос"
		}
	}
	return string(c.state) + " + " + lease + " + " + queue
}
