package scheduler

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"runpilot/internal/model"
	"runpilot/internal/store"
)

// tickComplete — завершение хода и правила снятия аренды посреди хода
// (раздел 8 ТЗ).
func (s *Scheduler) tickComplete(now time.Time) {
	sessions := s.sessionsMap()
	for _, sess := range sessions {
		// JOB (runpilot exec) завершается явно через /finish, а не по
		// детекции IDLE-панели — хода без панели нет (раздел 8.1).
		if isJob(sess) {
			continue
		}
		// Завершение хода — к любой ACTIVE-аренде (RUNNING, DETACHED, IDLE с
		// неявной арендой). DISPATCHING (аренда PENDING) ход НЕ завершает —
		// только путями подтверждения старта (см. tickConfirm).
		lease, err := s.st.LeaseGet(sess.SID)
		if err != nil || lease.State != model.LeaseActive {
			continue
		}
		s.checkTurn(sess, lease, now)
	}
}

// checkTurn — завершение хода (RUNNING и DETACHED) либо снятие аренды
// посреди хода (только RUNNING). Правило завершения — раздел 8 ТЗ.
func (s *Scheduler) checkTurn(sess store.SessionRecord, lease *model.Lease, now time.Time) {
	pr := s.paneRec[sess.SID]
	inflight := s.inflight[sess.SID]
	lastEnd, haveEnd := s.lastReqEnd[sess.SID]

	// Ход без строки (страховка) — создать.
	turn, err := s.st.OpenTurn(sess.SID)
	if err != nil {
		if _, err2 := s.st.TurnStart(sess.SID, now); err2 != nil {
			s.log.Error("scheduler: ход (страховка)", "sid", sess.SID, "err", err2)
		}
		turn, _ = s.st.OpenTurn(sess.SID)
	}
	if turn == nil {
		return
	}

	// --- Снятие аренды посреди хода (к любой ACTIVE-аренде; раздел 8, таблица) ---
	{
		// Панель BUSY, запросов нет tool_hold_max_sec → TOOL_TIMEOUT.
		// v0.3.9: отсчёт — от max(last_request_end, lease.granted_at) и только
		// после завершения хотя бы одного запроса в этой аренде
		// (lease.requests > 0). Своя аренда удержанного запроса не снимается
		// «в ту же миллисекунду» выдачи: до первого завершённого запроса
		// простой ещё не шёл (инцидент 2026-11-30: LEASE_GRANT held:true +
		// LEASE_RELEASE TOOL_TIMEOUT, requests 0, запрос висел 2 ч).
		if pr != nil && pr.state == model.PaneBusy && inflight == 0 && lease.Requests > 0 {
			since := lease.GrantedAt
			if haveEnd && lastEnd.After(since) {
				since = lastEnd
			}
			if now.Sub(since) >= s.toolHoldMax() {
				s.releaseLeaseLocked(sess.SID, model.ReleaseToolTimeout, now)
				s.sessionEvent(sess, model.EvLeaseRevoked, "")
				return
			}
		}

		// Панель PROMPT approval_hold_max_sec → APPROVAL_TIMEOUT
		// (уведомление — сразу при входе в PROMPT, в PaneUpdate).
		// Сессия → HOLD(APPROVAL_TIMEOUT), а не DETACHED: она ждёт
		// разрешения оператора, а не слота. Ре-выдача — когда панель
		// уйдёт из PROMPT (см. grantable/eligible).
		if pr != nil && pr.state == model.PanePrompt {
			if now.Sub(pr.stateSince) >= s.approvalHoldMax() {
				s.releaseLeaseLocked(sess.SID, model.ReleaseApprovalTimeout, now)
				s.sessionEvent(sess, model.EvApprovalTimeout, model.HoldApprovalTimeout)
				return
			}
		}

		// Панель UNKNOWN unknown_max_sec, inflight = 0 → PANE_UNKNOWN.
		// Ход НЕ закрывается: строка turn остаётся открытой.
		// ТЗ v0.3.71 4.1: «снимок не получен» (captureFailed) не ведёт
		// в HOLD(PANE_UNKNOWN) — состояние ждёт следующего снимка;
		// HOLD(PANE_UNKNOWN) — только «экран не распознан».
		if pr != nil && pr.state == model.PaneUnknown && inflight == 0 && !pr.captureFailed {
			if now.Sub(pr.stateSince) >= s.unknownMax() {
				s.releaseLeaseLocked(sess.SID, model.ReleasePaneUnknown, now)
				s.sessionEvent(sess, model.EvErrorFatal, model.HoldPaneUnknown)
				return
			}
		}
	}

	// --- Завершение хода (RUNNING и DETACHED; раздел 8 ТЗ) ---
	// Все условия одновременно:
	//  1. панель IDLE;
	//  2. панель стабильна с момента СТАРТА хода (stable_since ≥ started_at,
	//     а не «стабильна до хода» — это гасит фантомное закрытие после долгого
	//     ожидания в очереди) и ≥ done_stable_sec;
	//  3. тишина: last_request_end только из запросов текущего хода; ход без
	//     запросов — тишина от turn.started_at (≥ done_quiet_sec).
	if !s.turnDone(sess, pr, inflight, lastEnd, haveEnd, turn, now) {
		return
	}
	s.closeTurn(sess, turn, now)
}

// turnDone — условие завершения хода (раздел 8 ТЗ). Возвращает false, пока
// ход не завершён. Панель — IDLE. Общее условие (ко ВСЕМ ходам):
//   - анти-фантом: панель стабильна именно ПОСЛЕ старта хода
//     (stable_since ≥ turn.started_at — иначе это «стабильность до хода»,
//     т.е. фантом после долгого ожидания в очереди / кодер не отработал) и
//     стабильность ≥ done_stable_sec.
// Плюс тишина (зависит от запросов хода):
//   - ход С запросами: тишина от last_request_end (запроса текущего хода) ≥
//     done_quiet_sec;
//   - ход БЕЗ запросов: тишина от turn.started_at ≥ done_quiet_sec.
func (s *Scheduler) turnDone(sess store.SessionRecord, pr *paneRec, inflight int,
	lastEnd time.Time, haveEnd bool, turn *model.Turn, now time.Time) bool {
	if pr == nil || pr.state != model.PaneIdle {
		return false
	}
	if inflight != 0 || pr.paneID == "" {
		return false
	}
	// Анти-фантом (ко всем ходам): хеш панели должен измениться ПОСЛЕ старта
	// хода (stable_since ≥ turn.started_at), а не быть стабильным до него.
	if pr.hashSince.Before(turn.StartedAt) {
		return false
	}
	if now.Sub(pr.hashSince) < s.doneStable() {
		return false
	}
	if s.turnRequests(turn.StartedAt, sess.SID) > 0 {
		// Ход с запросами: тишина от last_request_end (запроса хода).
		if !haveEnd || now.Sub(lastEnd) < s.doneQuiet() {
			return false
		}
		return true
	}
	// Ход без запросов: тишина от started_at.
	return now.Sub(turn.StartedAt) >= s.doneQuiet()
}

// closeTurn — завершение хода (раздел 8 ТЗ): исход по последнему
// генерирующему запросу, аренда RELEASED с TURN_DONE, слот → COOLDOWN,
// строка turn закрывается, сессии пишутся last_server/last_turn_end.
func (s *Scheduler) closeTurn(sess store.SessionRecord, turn *model.Turn, now time.Time) {
	// Аренда до освобождения (сервер/слот для COOLDOWN).
	lease, _ := s.st.LeaseGet(sess.SID)

	last, err := s.st.LastGenerative(sess.SID, turn.StartedAt)
	result := model.ResultOK
	if err == nil && last != nil {
		// Исход — по статусу И полю error (ТЗ v0.3.71 1.6): у
		// оборванного потока статус 200, одного статуса недостаточно.
		// Если кодер сам повторил запрос и получил ответ — последняя
		// строка уже чистая, исход определяет повтор.
		switch {
		case last.Status >= http.StatusOK && last.Status < http.StatusMultipleChoices && last.Error == "":
			result = model.ResultOK
		case last.Status >= http.StatusBadRequest && last.Status < http.StatusInternalServerError:
			result = model.ResultErrorClient
		case last.Error == "CLIENT_GONE":
			// Клиент (кодер) ушёл — автоматического продолжения нет.
			result = model.ResultErrorClient
		case last.Error == "UPSTREAM_LOST":
			// Обрыв потока после первого байта: ERROR_TRANSIENT и
			// продолжение по действующим правилам.
			result = model.ResultErrorTransient
		case last.Status >= http.StatusInternalServerError || last.Status == 0:
			// 5xx, runpilot-отсутствие слота, ошибка соединения,
			// оборванный поток (status 0).
			result = model.ResultErrorTransient
		default:
			result = model.ResultErrorTransient
		}
	}
	reqCount, _ := s.st.CountRequestsSince(sess.SID, turn.StartedAt)
	serversCSV, _ := s.st.ServersSince(sess.SID, turn.StartedAt)

	var outcome model.TurnOutcome
	switch result {
	case model.ResultErrorTransient:
		outcome = model.TurnError
	case model.ResultErrorClient:
		outcome = model.TurnError
	default:
		outcome = model.TurnOK
	}
	_ = s.st.TurnClose(turn.ID, now, outcome, reqCount, serversCSV)

	// v0.3.12: пауза в работе — сессия уже HOLD (EvHold во время хода);
	// аренда снимается PAUSED, слот сразу к следующей сессии (без cooldown).
	pausing := false
	if cur, err := s.st.GetSession(sess.SID); err == nil && cur.State == model.SessionHold {
		pausing = true
	}

	releaseReason := model.ReleaseTurnDone
	if pausing {
		releaseReason = model.ReleasePaused
	}
	s.releaseLeaseLocked(sess.SID, releaseReason, now)
	if lease != nil && !pausing {
		s.setCooldown(lease.Server, lease.Slot, now)
	}
	_ = s.st.SetSessionLastTurnEnd(sess.SID, now)
	_ = s.st.SetSessionLastMigratedFromEmpty(sess.SID)

	// S11: предварительная постановка RUNNING — enqueued_at переписывается
	// на время конца хода (общий QueueUpsert: перезапись).
	if e, err := s.st.QueueGet(sess.SID); err == nil {
		if !e.EnqueuedAt.IsZero() && !e.EnqueuedAt.Before(turn.StartedAt) {
			e.EnqueuedAt = now
			_ = s.st.QueueUpsert(*e)
		}
	}

	s.event(model.KindTurnEnd, sess.SID, "", map[string]any{
		"turn_id": turn.ID, "outcome": string(outcome),
		"requests": reqCount, "servers": serversCSV,
	})
	s.wake()

	// v0.3.12: пауза в работе — сессия уже HOLD, переход не нужен.
	if pausing {
		return
	}

	switch result {
	case model.ResultOK:
		_ = s.st.SetSessionAttempts(sess.SID, 0)
		// RUNNING → IDLE (turn_done); DETACHED → IDLE (idle_no_error): из
		// DETACHED нет перехода по EvTurnDone (автомат, раздел 4 ТЗ).
		// IDLE (неявная аренда, ход закрыт) — сессия уже IDLE, переход не нужен.
		switch sess.State {
		case model.SessionDetached:
			s.sessionEvent(sess, model.EvIdleNoError, "")
		case model.SessionRunning:
			s.sessionEvent(sess, model.EvTurnDone, "")
		}
	case model.ResultErrorTransient:
		s.requeueOrHold(sess, now)
	case model.ResultErrorClient:
		// HOLD(UPSTREAM_4XX) + уведомление, без перепостановки.
		// CLIENT_GONE — уход клиента во время запроса (не 4xx): тот же
		// HOLD (автоматического продолжения нет, ТЗ v0.3.71 1.6), но
		// текст уведомления верный.
		text := "апстрим вернул 4xx, ход остановлен (UPSTREAM_4XX)"
		if last != nil && last.Error == "CLIENT_GONE" {
			text = "клиент ушёл во время запроса, ход остановлен"
		}
		s.sessionEvent(sess, model.EvErrorFatal, model.HoldUpstream4XX)
		s.notifyf("runpilot: %s: "+text, sess.Name)
	}
}

// requeueOrHold — автоперепостановка после ERROR_TRANSIENT
// (раздел 9 ТЗ): attempts += 1; ≤ auto_requeue_max → RESUME-запись с
// not_before = now + resume_backoff_sec × attempts; иначе HOLD(REQUEUE_LIMIT).
func (s *Scheduler) requeueOrHold(sess store.SessionRecord, now time.Time) {
	attempts := sess.Attempts + 1
	_ = s.st.SetSessionAttempts(sess.SID, attempts)
	if attempts <= s.cfg.Scheduler.AutoRequeueMax {
		entry := model.QueueEntry{
			SID:         sess.SID,
			Class:       model.ClassRealtime,
			EnqueuedAt:  now,
			NotBefore:   now.Add(time.Duration(attempts) * s.resumeBackoff()),
			Constraint:  model.Constraint{Kind: sess.ConstraintKind, Server: sess.ConstraintServer},
			Mode:        model.QueueModeResume,
		}
		_ = s.st.QueueUpsert(entry)
		s.event(model.KindQueueEnqueue, sess.SID, "", map[string]any{
			"auto": true, "attempts": attempts,
		})
		s.sessionEvent(sess, model.EvErrorRetryable, "")
		return
	}
	s.sessionEvent(sess, model.EvErrorFatal, model.HoldRequeueLimit)
	s.notifyf("runpilot: %s: лимит автоперепостановок исчерпан (REQUEUE_LIMIT)", sess.Name)
}

// releaseLeaseLocked — снять аренду + событие + LRU-пометка слота.
func (s *Scheduler) releaseLeaseLocked(sid, reason string, now time.Time) {
	lease, err := s.st.LeaseGet(sid)
	if err == nil {
		_ = s.st.LeaseRelease(sid, reason, now)
		s.slotFree(lease.Server, lease.Slot, now)
		s.eventAt(now, model.KindLeaseRelease, sid, lease.Server, map[string]any{
			"reason": reason, "server": lease.Server, "slot": lease.Slot,
		})
		s.wake()
	}
}

// setCooldown — слот → COOLDOWN на scheduler.cooldown_sec (раздел 8 ТЗ).
//
// Граница тика (фикс): окончание COOLDOWN — событие планировщика. При
// освобождении (at) ставится таймер internal/clock на at+cooldown_sec; его
// срабатывание запускает Tick, как любое другое событие. Тогда тик
// (tickCooldown→slotFree, tickGrant→выдача) происходит ровно в
// at+cooldown_sec, а не на следующем периодическом тике (раньше задержка
// выдачи равнялась cooldown + до tick_ms). Периодический тик — сеть
// безопасности (идемпотентен: LeaseCreateIfAbsent + запись уже снята).
// Один now на тик сохраняется (выдача берёт now этого тика).
func (s *Scheduler) setCooldown(server string, slot int, at time.Time) {
	if s.cooldown[server] == nil {
		s.cooldown[server] = map[int]time.Time{}
	}
	s.cooldown[server][slot] = at.Add(s.cooldownDur())
	s.clk.AfterFunc(s.cooldownDur(), func() {
		if s.closed.Load() {
			return
		}
		s.Tick()
	})
}

// tickCooldown — истёкшие COOLDOWN-слоты (для LRU-пометки).
func (s *Scheduler) tickCooldown(now time.Time) {
	for server, slots := range s.cooldown {
		for slot, until := range slots {
			if !now.Before(until) {
				delete(s.cooldown[server], slot)
				s.slotFree(server, slot, until)
			}
		}
		if len(slots) == 0 {
			delete(s.cooldown, server)
		}
	}
}

// serverDownLocked — сервер DOWN: аренды RUNNING-сессий без трафика
// снимаются (SERVER_DOWN), сессии → DETACHED (раздел 8 ТЗ).
func (s *Scheduler) serverDownLocked(server string, now time.Time) {
	sessions := s.sessionsMap()
	for _, sess := range sessions {
		if sess.State != model.SessionRunning {
			continue
		}
		lease, err := s.st.LeaseGet(sess.SID)
		if err != nil || lease.Server != server {
			continue
		}
		if s.inflight[sess.SID] != 0 {
			continue // запросы в полёте: исход по последнему запросу
		}
		s.releaseLeaseLocked(sess.SID, model.ReleaseServerDown, now)
		s.sessionEvent(sess, model.EvLeaseRevoked, "")
	}
}

// tickNodeLost — узел отключился без трафика: ≥ node_lost_release_sec все
// его сессии (IDLE/QUEUED/DISPATCHING/RUNNING/DETACHED) → HOLD(NODE_LOST).
// Аренды снимаются и у RUNNING, и у DISPATCHING (v0.3.68, ТЗ 1.2).
//
// v0.3.68 (1.1): стадия GONE по таймауту удалена — инвариант: сессия
// переходит в GONE только когда её закрыл владелец или узел успешно
// просканировал сокет и панели там нет. HOLD(NODE_LOST) держится до
// возврата узла (1.3) или решения оператора. NodeSeen сбрасывает таймер —
// см. NodeLost/NodeSeen.
func (s *Scheduler) tickNodeLost(now time.Time) {
	sessions := s.sessionsMap()
	for host, down := range s.nodeDown {
		if now.Sub(down) < s.nodeLostRelease() {
			continue
		}
		var names []string
		for _, sess := range sessions {
			if sess.NodeID() != host || sess.State == model.SessionGone {
				continue
			}
			if s.inflight[sess.SID] != 0 {
				continue // запросы в полёте: узел ещё отвечает
			}
			if sess.State == model.SessionHold {
				continue // уже в HOLD (другая причина или предыдущий тик) — не дублируем
			}
			if sess.State == model.SessionRunning || sess.State == model.SessionDispatching {
				s.releaseLeaseLocked(sess.SID, model.ReleaseNodeLost, now)
			}
			// ТЗ 1.2: прежнее состояние — в БД; переживает рестарт
			// координатора, при возврате узла сессия возвращается по нему
			// (ТЗ 1.3). Пишется до перехода — sessionEvent меняет state.
			if err := s.st.SetSessionNodeLostPrev(sess.SID, string(sess.State)); err != nil {
				s.log.Error("scheduler: node_lost_prev_state", "sid", sess.SID, "err", err)
			}
			// ТЗ 1.3: resume_text — не более одного раза на обрыв: новый
			// обрыв сбрасывает счётчик (подтверждение старта тоже сбрасывает).
			_ = s.st.SetSessionNodeLostResumeSent(sess.SID, false)
			s.sessionEvent(sess, model.EvNodeLost, model.HoldNodeLost)
			names = append(names, sess.Name)
		}
		// ТЗ 1.2: уведомление ОДНО на узел со списком имён, а не по
		// одному на сессию. При возврате узла сообщение обновляется
		// (Forum: NODE_OFFLINE → resolve по UP-событию).
		if len(names) > 0 {
			sort.Strings(names)
			s.notifyf("runpilot: узел %s не отвечает (NODE_LOST): %s",
				host, strings.Join(names, ", "))
		}
	}
}

// tickPaneUnknownRelease — ТЗ v0.3.71 4.2/4.3: HOLD(PANE_UNKNOWN) снимается
// сам, когда панель РАСПОЗНАНА (снимок получен, состояние ≠ UNKNOWN и без
// признака «снимок не получен») и состояние стабильно turn.done_stable_sec.
// Дальше — строки 3–6 таблицы 1.3 ТЗ v0.3.68 для RUNNING (ход к этому
// моменту открыт): nodeReturnRunningLocked.
//
// 4.3: снимок должен быть свежим (snapshot_max_age). Узел, пропавший во
// время HOLD(PANE_UNKNOWN), не помечает сессию NODE_LOST (tickNodeLost
// сессии в HOLD не трогает) — HOLD(PANE_UNKNOWN) переживает обрыв, а после
// возврата узла условие «панель распознана и стабильна» проверяется заново
// по свежим снимкам.
//
// 4.4: паузу владельца и прочие причины HOLD не трогает (фильтр — только
// HOLD(PANE_UNKNOWN)); выдача при паузе блокируется tickGrant, не здесь.
func (s *Scheduler) tickPaneUnknownRelease(now time.Time) {
	for sid, sess := range s.sessionsMap() {
		if sess.State != model.SessionHold || sess.HoldReason != model.HoldPaneUnknown {
			continue
		}
		pr := s.paneRec[sid]
		if pr == nil {
			continue // снимка нет
		}
		// Задача Б: маркер завершения кодера (@runpilot_exit) на нераспознанном
		// экране — кодера нет: HOLD(AGENT_EXITED) без ожидания распознанного
		// снимка (7.3 C1).
		if pr.agentExit != "" {
			code, _ := strconv.Atoi(pr.agentExit)
			s.agentExitLocked(sid, code)
			continue
		}
		if pr.captureFailed || pr.state == model.PaneUnknown {
			continue // «снимок не получен» / экран не распознан
		}
		if now.Sub(pr.receivedAt) > s.snapshotMaxAge() {
			continue // снимок устарел — ждём следующего (узел пропал: 4.3)
		}
		if now.Sub(pr.stateSince) < s.doneStable() {
			continue // состояние ещё не стабильно turn.done_stable_sec
		}
		s.nodeReturnRunningLocked(sess, pr, now)
	}
}

// NodeReturn — возврат узла (v0.3.68, ТЗ 1.3). Триггер — ПЕРВЫЙ успешный
// полный список панелей соединения, а не само подключение (NodeSeen не
// вызывает). По каждой сессии HOLD(NODE_LOST), чья панель есть в списке,
// возврат по таблице 1.3:
//
//	Было до обрыва        Панель сейчас            Стало
//	IDLE                  любая                    IDLE
//	QUEUED, DISPATCHING   любая                    QUEUED с прежними местом и приоритетом
//	RUNNING, DETACHED;    кодер в простое          IDLE, ход закрыт как OK
//	  ход успел завершиться
//	RUNNING, DETACHED;    кодер в простое/ошибка   QUEUED resume (кодер продолжит сам)
//	  ход не завершён
//	RUNNING, DETACHED     кодер занят              QUEUED; удержанный запрос получает аренду
//	RUNNING, DETACHED     ждёт подтверждения       HOLD(APPROVAL_TIMEOUT)
//	любое                 кодера нет, терм. жив    HOLD(AGENT_EXITED), «Восстановить»
//
// «Показывает ошибку» — по фикстурам detect (after_api_error → Idle).
// resume_text отправляется не более одного раза на один обрыв
// (node_lost_resume_sent). Сессии, чья панель не пришла, остаются в
// HOLD(NODE_LOST): GONE решает сверка успешного скана без панели (1.6).
func (s *Scheduler) NodeReturn(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nodeReturnLocked(host, s.clk.Now())
}

func (s *Scheduler) nodeReturnLocked(host string, now time.Time) {
	for _, sess := range s.sessionsMap() {
		if sess.NodeID() != host || sess.State != model.SessionHold ||
			sess.HoldReason != model.HoldNodeLost {
			continue
		}
		pr := s.paneRec[sess.SID]
		if pr == nil {
			continue // панели в списке нет — GONE решает сверка (1.6)
		}
		s.nodeReturnSessionLocked(sess, pr, now)
		// Прежнее состояние отработало — очищается (ТЗ 1.3).
		_ = s.st.SetSessionNodeLostPrev(sess.SID, "")
	}
}

func (s *Scheduler) nodeReturnSessionLocked(sess store.SessionRecord, pr *paneRec, now time.Time) {
	// Строка 7: кодера нет, терминал жив (@runpilot_exit в полном списке).
	if pr.agentExit != "" {
		code, _ := strconv.Atoi(pr.agentExit)
		s.agentExitLocked(sess.SID, code) // HOLD(NODE_LOST) → HOLD(AGENT_EXITED)
		return
	}
	switch sess.NodeLostPrevState {
	case string(model.SessionIdle):
		// IDLE → IDLE (панель любая).
		s.sessionEvent(sess, model.EvUnhold, "")
	case string(model.SessionQueued), string(model.SessionDispatching):
		// QUEUED → QUEUED с прежними местом и приоритетом (запись очереди
		// сохраняется целиком).
		s.nodeLostRequeueLocked(sess, false, now)
	case string(model.SessionRunning), string(model.SessionDetached), "":
		// Ход не завершён / прежнее состояние неизвестно — по панели.
		s.nodeReturnRunningLocked(sess, pr, now)
	default:
		s.log.Warn("scheduler: node_lost_prev_state: неизвестно",
			"sid", sess.SID, "state", sess.NodeLostPrevState)
		s.nodeReturnRunningLocked(sess, pr, now)
	}
}

// RestoreSession — состояние после «Восстановить» (v0.3.68, ТЗ 1.8):
// таблица 1.3 по состоянию до обрыва (NodeLostPrevState). Узел уже
// подтвердил панель (кодер жив со своим sid — метка возвращена; либо кодер
// перезапущен с --resume), поэтому ветка «кодера нет» (agentExit →
// HOLD(AGENT_EXITED)) сюда не применяется. Вызывается координатором после
// успешного KindRestore и привязки панели (PaneUpdate → панель IDLE в
// paneRec; следующий снимок узла уточнит состояние панели).
//
// GONE — терминальное состояние автомата (исходящих переходов нет):
// переходы выполняются напрямую (SetSessionState), как requeue/approval
// в строках 2/4/5/6 таблицы 1.3.
func (s *Scheduler) RestoreSession(sess store.SessionRecord, now time.Time) {
	pr := s.paneRec[sess.SID]
	switch sess.NodeLostPrevState {
	case string(model.SessionIdle):
		// Строка 1: IDLE → IDLE (панель любая).
		s.restoreIdleLocked(sess, now)
	case string(model.SessionQueued), string(model.SessionDispatching):
		// Строка 2: QUEUED с прежними местом и приоритетом (запись очереди
		// не пересоздаётся).
		s.nodeLostRequeueLocked(sess, false, now)
	default:
		// RUNNING/DETACHED — строки 3–6 по панели; прежнее состояние
		// неизвестно — консервативно по панели (как nodeReturnSessionLocked).
		if pr == nil {
			pr = &paneRec{state: model.PaneUnknown}
		}
		s.nodeReturnRunningLocked(sess, pr, now)
	}
	// Прежнее состояние отработало — очищается (ТЗ 1.3/1.8).
	_ = s.st.SetSessionNodeLostPrev(sess.SID, "")
}

// restoreIdleLocked — строка 1 таблицы 1.3 для GONE-сессии: переход
// напрямую (sessionEvent с EvUnhold из GONE невозможен — терминал).
func (s *Scheduler) restoreIdleLocked(sess store.SessionRecord, now time.Time) {
	if err := s.st.SetSessionState(sess.SID, model.SessionIdle, "", now); err != nil {
		s.log.Error("scheduler: restore idle", "sid", sess.SID, "err", err)
		return
	}
	s.eventAt(now, model.KindSessionState, sess.SID, "", map[string]any{
		"from": string(sess.State), "to": string(model.SessionIdle),
	})
}

// nodeReturnRunningLocked — строки 3–6 таблицы 1.3: прежнее RUNNING/
// DETACHED, панель есть. Маппинг: IDLE/UNKNOWN/WAIT_UI — «кодер в простое
// или показывает ошибку» (UNKNOWN — снимка нет, WAIT_UI — ожидание ввода:
// консервативно тот же путь); BUSY — «кодер занят»; PROMPT — «ждёт
// подтверждения».
func (s *Scheduler) nodeReturnRunningLocked(sess store.SessionRecord, pr *paneRec, now time.Time) {
	switch pr.state {
	case model.PaneBusy:
		// «Кодер занят»: QUEUED; удержанный запрос кодера получает аренду
		// (held-ветка grant), resume_text не отправляется.
		s.nodeLostRequeueLocked(sess, true, now)
	case model.PanePrompt:
		// «Ждёт подтверждения»: HOLD(APPROVAL_TIMEOUT) — дальше по
		// действующим правилам (ре-выдача, когда панель уйдёт из PROMPT).
		s.nodeLostApprovalLocked(sess, now)
	default:
		if s.turnFinishedOK(sess.SID, now) {
			// Ход успел завершиться (последний запрос 2xx): ход закрыт как
			// OK, сессия IDLE (аренду снял обрыв — 1.2).
			s.nodeLostTurnOKLocked(sess, now)
		} else {
			// QUEUED в режиме resume: после выдачи аренды кодер
			// продолжает сам (resume_text — не более раза на обрыв).
			s.nodeLostRequeueLocked(sess, true, now)
		}
	}
}

// nodeLostTurnOKLocked — строка 3 таблицы 1.3: ход успел завершиться →
// ход закрыт как OK + сессия IDLE.
func (s *Scheduler) nodeLostTurnOKLocked(sess store.SessionRecord, now time.Time) {
	if t, err := s.st.OpenTurn(sess.SID); err == nil && t != nil {
		// t.Requests — 0 до TurnClose: считаем из таблицы request, как штатный путь.
		reqs := s.turnRequests(t.StartedAt, sess.SID)
		_ = s.st.TurnClose(t.ID, now, model.TurnOK, reqs, sess.LastServer)
		s.eventAt(now, model.KindTurnEnd, sess.SID, sess.LastServer, map[string]any{
			"turn_id": t.ID, "outcome": string(model.TurnOK), "requests": reqs,
		})
	}
	_ = s.st.SetSessionLastTurnEnd(sess.SID, now)
	// Переход напрямую — sessionEvent(EvUnhold) не работает из GONE
	// (терминальное состояние автомата; ТЗ 1.8 восстанавливает и GONE-
	// сессии этой же строкой 3 таблицы 1.3).
	if err := s.st.SetSessionState(sess.SID, model.SessionIdle, "", now); err != nil {
		s.log.Error("scheduler: turn OK idle", "sid", sess.SID, "err", err)
		return
	}
	s.eventAt(now, model.KindSessionState, sess.SID, "", map[string]any{
		"from": string(sess.State), "to": string(model.SessionIdle),
	})
}

// nodeLostApprovalLocked — строка 6 таблицы 1.3: панель ждёт подтверждения
// → HOLD(APPROVAL_TIMEOUT); запись очереди — как в sessionEvent (ре-выдача,
// когда панель уйдёт из PROMPT).
func (s *Scheduler) nodeLostApprovalLocked(sess store.SessionRecord, now time.Time) {
	if err := s.st.SetSessionState(sess.SID, model.SessionHold, model.HoldApprovalTimeout, now); err != nil {
		s.log.Error("scheduler: node_lost approval", "sid", sess.SID, "err", err)
		return
	}
	s.eventAt(now, model.KindSessionState, sess.SID, "", map[string]any{
		"from": string(sess.State), "to": string(model.SessionHold),
	})
	s.eventAt(now, model.KindHold, sess.SID, "", map[string]any{"reason": string(model.HoldApprovalTimeout)})
	if _, err := s.st.QueueGet(sess.SID); err != nil {
		_ = s.st.QueueUpsert(model.QueueEntry{
			SID:        sess.SID,
			Class:      sess.Class,
			Priority:   sess.Priority,
			EnqueuedAt: now,
			Constraint: model.Constraint{Kind: sess.ConstraintKind, Server: sess.ConstraintServer},
			Mode:       model.QueueModeResume,
		})
		s.eventAt(now, model.KindQueueEnqueue, sess.SID, "", nil)
	}
}

// nodeLostRequeueLocked — HOLD(NODE_LOST) → QUEUED (строки 2/4/5 таблицы
// 1.3). Состояние — напрямую (sessionEvent с EvRequeue создала бы запись с
// ClassRealtime и без приоритета — для «прежнего места и приоритета» запись
// не пересоздаётся). forceResume — строки 4/5 («QUEUED в режиме resume»):
// режим записи → resume. Held-запись не трогается: grant выдаст неявную
// аренду (resume_text не отправляется).
func (s *Scheduler) nodeLostRequeueLocked(sess store.SessionRecord, forceResume bool, now time.Time) {
	if err := s.st.SetSessionState(sess.SID, model.SessionQueued, "", now); err != nil {
		s.log.Error("scheduler: node_lost requeue", "sid", sess.SID, "err", err)
		return
	}
	s.eventAt(now, model.KindSessionState, sess.SID, "", map[string]any{
		"from": string(sess.State), "to": string(model.SessionQueued),
	})
	e, err := s.st.QueueGet(sess.SID)
	if err != nil {
		// Записи нет (подтверждение старта её стёрло): создать RESUME с
		// классом и приоритетом сессии.
		_ = s.st.QueueUpsert(model.QueueEntry{
			SID:        sess.SID,
			Class:      sess.Class,
			Priority:   sess.Priority,
			EnqueuedAt: now,
			Constraint: model.Constraint{Kind: sess.ConstraintKind, Server: sess.ConstraintServer},
			Mode:       model.QueueModeResume,
		})
		s.eventAt(now, model.KindQueueEnqueue, sess.SID, "", nil)
		return
	}
	if e.HeldRequest || !forceResume {
		return // удержанный запрос — grant held-веткой; прежний режим сохранён
	}
	if e.Mode != model.QueueModeResume {
		e.Mode = model.QueueModeResume
		_ = s.st.QueueUpsert(*e) // enqueued_at, ранг и класс — прежние
	}
}

// tickJobStale — X5 (раздел 8.1): клиент runpilot exec пропал — нет пульса
// jobs.heartbeat_timeout_sec. Аренда снимается (CLIENT_LOST), исход LOST,
// без перепостановки (повтор — дело cron). Вызывается из Tick (s.mu держится).
func (s *Scheduler) tickJobStale(now time.Time) {
	if s.cfg.Jobs.HeartbeatTimeoutSec <= 0 {
		return
	}
	cutoff := now.Add(-time.Duration(s.cfg.Jobs.HeartbeatTimeoutSec) * time.Second)
	sids, err := s.st.JobStale(cutoff)
	if err != nil || len(sids) == 0 {
		return
	}
	for _, sid := range sids {
		sess, err := s.st.GetSession(sid)
		if err != nil || !isJob(sess) || sess.State != model.SessionRunning {
			continue
		}
		if _, err := s.st.LeaseGet(sid); err != nil {
			continue // аренды нет — уже снята
		}
		s.releaseLeaseLocked(sid, model.ReleaseClientLost, now)
		_ = s.st.JobDelete(sid)
		delete(s.inflight, sid)
		s.event(model.KindJobState, sid, "", map[string]any{"outcome": "LOST"})
		s.sessionEvent(sess, model.EvPaneGone, "") // RUNNING → GONE
		_ = s.st.SetSessionGoneReason(sess.SID, string(model.GoneClientLost))
		s.notifyf("runpilot: задание %s прервано: клиент пропал (CLIENT_LOST)", sess.Name)
	}
}

// releaseAndGoneLocked — панель исчезла: аренда, запись очереди,
// сессия → GONE (раздел 8 ТЗ: слот свободен).
func (s *Scheduler) releaseAndGoneLocked(sid string, now time.Time) {
	if sid == "" {
		return
	}
	sess, err := s.st.GetSession(sid)
	if err != nil {
		delete(s.paneRec, sid)
		return
	}
	if sess.State == model.SessionGone {
		return
	}
	s.releaseLeaseLocked(sid, model.ReleasePaneGone, now)
	_ = s.st.QueueDelete(sid)
	s.goneLocked(sess, now)
}

// goneLocked — сессия → GONE + очистка.
func (s *Scheduler) goneLocked(sess store.SessionRecord, now time.Time) {
	s.sessionEvent(sess, model.EvPaneGone, "")
	delete(s.paneRec, sess.SID)
	delete(s.dispatched, sess.SID)
	delete(s.confirm, sess.SID)
	delete(s.why, sess.SID)
	delete(s.inflight, sess.SID)
	delete(s.autoSince, sess.SID)
}

// tickDependencyAndPin — переходы из очереди, не зависящие от выдачи:
//   - --after: зависимость в HOLD/GONE → HOLD(DEPENDENCY_FAILED);
//   - pin: сервер DOWN дольше pin_unavailable_sec →
//     HOLD(PIN_UNAVAILABLE) + уведомление (не вечный пропуск).
//     v0.3.68 ТЗ 2.5: пауза и MODEL_OFF в HOLD не переводят — сессия
//     ждёт с причиной pin_paused/pin_model_off, загрузку запускает
//     владелец.
func (s *Scheduler) tickDependencyAndPin(now time.Time) {
	entries, err := s.st.QueueList()
	if err != nil {
		return
	}
	sessions := s.sessionsMap()
	for _, e := range entries {
		sess, ok := sessions[e.SID]
		if !ok || sess.State != model.SessionQueued {
			continue
		}
		if e.AfterSID != "" {
			if dep, err := s.st.GetSession(e.AfterSID); err == nil &&
				(dep.State == model.SessionHold || dep.State == model.SessionGone) {
				_ = s.st.QueueDelete(e.SID)
				s.sessionEvent(sess, model.EvDependencyFailed, model.HoldDependencyFailed)
				s.notifyf("runpilot: %s: зависимость %s недоступна (DEPENDENCY_FAILED)", sess.Name, e.AfterSID)
				continue
			}
		}
		if e.Constraint.Kind == model.ConstraintPin {
			v, ok := s.viewOf(e.Constraint.Server)
			if ok && !v.State.Assignable() &&
				v.State != model.ServerPaused && v.State != model.ServerModelOff {
				if since, ok := s.downSince[e.Constraint.Server]; ok &&
					now.Sub(since) >= s.pinUnavailable() {
					_ = s.st.QueueDelete(e.SID)
					s.sessionEvent(sess, model.EvPinUnavailable, model.HoldPinUnavailable)
					s.notifyf("runpilot: %s: сервер %s недоступен дольше %d с (PIN_UNAVAILABLE)",
						sess.Name, e.Constraint.Server, s.cfg.Scheduler.PinUnavailableSec)
				}
			}
		}
	}
}

// tickQueueWait — C14: запись в очереди дольше notify.alerts.queue_wait_min →
// уведомление «Ждёт N мин: why.text» (раз по постановке). Вызывается из Tick
// (s.mu держится).
func (s *Scheduler) tickQueueWait(now time.Time) {
	lim := s.cfg.Notify.Alerts.QueueWaitMin
	if lim <= 0 {
		return
	}
	threshold := time.Duration(lim) * time.Minute
	entries, err := s.st.QueueList()
	if err != nil {
		return
	}
	sessions := s.sessionsMap()
	for _, e := range entries {
		sess, ok := sessions[e.SID]
		if !ok || sess.State != model.SessionQueued {
			delete(s.queueWaitNotified, e.SID)
			continue
		}
		waited := now.Sub(e.EnqueuedAt)
		if waited < threshold {
			delete(s.queueWaitNotified, e.SID)
			continue
		}
		// Уже уведомляли за эту постановку (enqueued_at совпадает).
		if at, done := s.queueWaitNotified[e.SID]; done && at.Equal(e.EnqueuedAt) {
			continue
		}
		why := e.IneligibleReason
		if why == "" {
			why = "нет причины"
		}
		s.notifyf("runpilot: %s: ждёт в очереди %d мин: %s", sess.Name, int(waited/(secPerMinute*time.Second)), why)
		s.queueWaitNotified[e.SID] = e.EnqueuedAt
	}
}

// tickStaleSnapshot — v0.3.4 (srv-a): сессия в очереди с причиной
// stale_snapshot дольше notify.alerts.stale_snapshot_warn_sec → уведомление
// с именем узла (раз по постановке). Событие уходит в Telegram (вид
// stale_snapshot, notify.telegram.kinds) — оператор видит, чей узел отдаёт
// устаревшие снимки панелей. Вызывается из Tick (s.mu держится).
func (s *Scheduler) tickStaleSnapshot(now time.Time) {
	lim := s.cfg.Notify.Alerts.StaleSnapshotWarnSec
	if lim <= 0 {
		return
	}
	threshold := time.Duration(lim) * time.Second
	entries, err := s.st.QueueList()
	if err != nil {
		return
	}
	sessions := s.sessionsMap()
	for _, e := range entries {
		sess, ok := sessions[e.SID]
		if !ok || sess.State != model.SessionQueued ||
			e.IneligibleReason != model.ReasonStaleSnapshot {
			delete(s.staleSnapNotified, e.SID)
			continue
		}
		waited := now.Sub(e.EnqueuedAt)
		if waited < threshold {
			continue
		}
		// Уже уведомляли за эту постановку.
		if at, done := s.staleSnapNotified[e.SID]; done && at.Equal(e.EnqueuedAt) {
			continue
		}
		node := sess.NodeID()
		s.event(model.KindNotify, sess.SID, "", map[string]any{
			"action": "stale_snapshot", "node": node,
			"sid": sess.SID, "waited_sec": int(waited.Seconds()),
		})
		s.notifyf("runpilot: %s: stale_snapshot на узле %s (%d с) — снимок панели не обновляется",
			sess.Name, node, int(waited.Seconds()))
		s.staleSnapNotified[e.SID] = e.EnqueuedAt
	}
}

// tickAutoEnqueue — автопостановка нового задания (раздел 9 ТЗ):
// сессия IDLE, панель IDLE, ввод не пуст, хеш не меняется
// turn.auto_enqueue_stable_sec.
func (s *Scheduler) tickAutoEnqueue(now time.Time) {
	sessions := s.sessionsMap()
	for _, sess := range sessions {
		if !sess.AutoEnqueue || sess.State != model.SessionIdle {
			continue
		}
		pr := s.paneRec[sess.SID]
		if pr == nil || pr.state != model.PaneIdle || pr.paneID == "" {
			delete(s.autoSince, sess.SID)
			continue
		}
		snap, snapOK := s.panes.PaneBySID(sess.SID)
		if !snapOK || snap.InputEmpty {
			delete(s.autoSince, sess.SID)
			continue
		}
		if since, ok := s.autoSince[sess.SID]; !ok {
			s.autoSince[sess.SID] = now
			continue
		} else if now.Sub(since) < s.autoEnqueueStable() {
			continue
		}
		delete(s.autoSince, sess.SID)
		// Mode задаётся явно (submit): enqueueLocked выводит класс из
		// приоритета только для пустой записи; уровень сессии (вкл.
		// realtime=0) сохраняется как задан.
		if err := s.enqueueLocked(sess.SID, model.QueueEntry{
			Class:      sess.Class,
			Constraint: model.Constraint{Kind: sess.ConstraintKind, Server: sess.ConstraintServer},
			Mode:       model.QueueModeSubmit,
		}, false); err != nil {
			s.log.Warn("autoenqueue: Enqueue ошибка", "sid", sess.SID, "err", err.Error())
		}
	}
}

// turnRequests — число запросов хода с момента его старта.
func (s *Scheduler) turnRequests(since time.Time, sid string) int {
	n, err := s.st.CountRequestsSince(sid, since)
	if err != nil {
		return 0
	}
	return n
}
