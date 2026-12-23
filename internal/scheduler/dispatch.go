package scheduler

import (
	"context"
	"errors"
	"sort"
	"time"

	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/store"
)

// tickGrant — основной цикл тика (раздел 5 ТЗ, псевдокод):
//
//	free := freeSlots()
//	for e in queue.sortedByRank():
//	    cand := [s in free if eligible(e, s)]
//	    if len(cand) == 0 { e.ineligible_reason = primaryReason(e, free); continue }
//	    s := choose(e, cand)
//	    grant(e, s)
//	    free.take(s)
//	    if free.empty(): break
//
// Исключение (владелец 2026-12-23): свободных слотов нет, а запись
// overbookable (realtime API-клиент) — cand := все допустимые
// Assignable-серверы, s := chooseByLoad(cand) (меньшая нагрузка),
// слот := overbookSlot(s) (сверх настроенных).
// grantable — запись рассматривается в тике выдачи: плановая — только
// QUEUED; held_request (неявная аренда) — IDLE/DETACHED/QUEUED/HOLD
// (HOLD: выход из него — EvResumeRequest, ветка held-аренды в grant;
// сторож удержанную запись в HOLD не снимает — владелец 2026-12-16).
func grantable(e model.QueueEntry, sess store.SessionRecord) bool {
	if e.HeldRequest {
		switch sess.State {
		case model.SessionIdle, model.SessionDetached, model.SessionQueued,
			model.SessionHold:
			return true
		}
		return false
	}
	// DETACHED: аренда снята в ходе — при свободном слоте ре-выдаём
	// (иначе сессия стаит в «Выполняется без слота» до нового запроса).
	// HOLD(APPROVAL_TIMEOUT): ре-выдача, когда панель уйдёт из PROMPT
	// (проверка в eligible).
	return sess.State == model.SessionQueued || sess.State == model.SessionDetached ||
		(sess.State == model.SessionHold && sess.HoldReason == model.HoldApprovalTimeout)
}

func (s *Scheduler) tickGrant(now time.Time) {
	entries, err := s.st.QueueList()
	if err != nil || len(entries) == 0 {
		return
	}
	// Раздел 8.1: число активных JOB-аренд (потолок jobs.slots).
	s.jobUsed = s.activeJobLeases()
	sessions := s.sessionsMap()
	sort.SliceStable(entries, func(i, j int) bool {
		return s.rankLess(entries[i], entries[j], now)
	})

	free := s.freeSlots(now)
	for _, e := range entries {
		sess, ok := sessions[e.SID]
		if !ok || !grantable(e, sess) {
			continue
		}
		// Свободных слотов нет: сверхслотовая выдача только у
		// overbookable-записей (realtime API-клиент, владелец
		// 2026-12-23) — кандидаты все допустимые серверы, выбор по
		// нагрузке. Остальные записи дойдут до cand==0 и получат
		// ineligible_reason (каждый SKIP пишет причину).
		if !anyFreeSlot(free) && overbookable(e, sess) {
			var cand []slotRec
			for _, v := range s.src.List() {
				if !v.State.Assignable() {
					continue
				}
				if s.eligible(e, sess, v, s.paneRec[e.SID], now) {
					cand = append(cand, slotRec{Name: v.Name})
				}
			}
			if len(cand) > 0 {
				chosen, rule := s.chooseByLoad(cand)
				chosen.Slot = s.overbookSlot(chosen.Name)
				s.grant(e, sess, chosen, now, rule, candNames(cand))
				continue
			}
		}
		// Кандидаты: свободные слоты, сервер допустим для записи.
		var cand []slotRec
		for _, f := range free {
			if f.taken {
				continue
			}
			v, ok := s.viewOf(f.Name)
			if !ok {
				continue
			}
			if s.eligible(e, sess, v, s.paneRec[e.SID], now) {
				cand = append(cand, f)
			}
		}
		if len(cand) == 0 {
			s.recordSkip(e, sess, free, s.paneRec[e.SID], now)
			continue
		}
		chosen, rule := s.choose(e, sess, cand, now)
		s.grant(e, sess, chosen, now, rule, candNames(cand))
		// Помечаем занятый слот в самом списке (копия не сработает).
		for i := range free {
			if free[i].Name == chosen.Name && free[i].Slot == chosen.Slot {
				free[i].taken = true
				break
			}
		}
		// Свободных слотов нет — остальные записи дойдут до cand==0 и
		// получат ineligible_reason (каждый SKIP пишет причину).
	}
}

// anyFreeSlot — есть ли в списке свободный (не занятый в этом тике) слот.
func anyFreeSlot(free []slotRec) bool {
	for _, f := range free {
		if !f.taken {
			return true
		}
	}
	return false
}

// candNames — имена серверов-кандидатов (для LEASE_GRANT, W13 этап 2).
func candNames(cand []slotRec) []string {
	out := make([]string, 0, len(cand))
	seen := map[string]bool{}
	for _, f := range cand {
		if !seen[f.Name] {
			seen[f.Name] = true
			out = append(out, f.Name)
		}
	}
	return out
}

// grant — выдача: аренда (PENDING плановая / ACTIVE held), сессия,
// события, dispatch узлу (раздел 8 ТЗ). rule — правило выбора
// (pin|prefer|warm_cache|priority|lru|load), candidates — кандидаты
// (W13 этап 2).
func (s *Scheduler) grant(e model.QueueEntry, sess store.SessionRecord, f slotRec, now time.Time, rule string, candidates []string) {
	if e.HeldRequest ||
		(sess.State == model.SessionHold && sess.HoldReason == model.HoldApprovalTimeout) {
		// Удержанный запрос: неявная аренда, без dispatch (Enter уже
		// нажат оператором / ход продолжен).
		// HOLD(APPROVAL_TIMEOUT): кодер уже разрешил и работает (панель
		// BUSY) — неявная аренда, без dispatch (не слать resume_text).
		l, err := s.st.LeaseCreateIfAbsent(model.Lease{
			SID: sess.SID, Server: f.Name, Slot: f.Slot,
			State: model.LeaseActive, Origin: model.LeaseOriginImplicit,
			GrantedAt: now, Rule: rule,
		}, s.leaseSlots(f.Name, f.Slot), true)
		if err != nil {
			s.grantErr(sess.SID, f, "held-аренда", err)
			return
		}
		// Гонку выиграл другой участник (шлюз): аренду выдал не этот слот.
		if l.Server != f.Name {
			s.wake()
			return
		}
		s.slotLeased(f.Name, f.Slot)
		// Запись очереди: неявная аренда выдана — запрос больше не
		// удерживается. Без этого RUNNING-сессия несла held_request и
		// висела и в «В работе», и в «Очередь» в вебе (held_since из
		// неснятой записи). Аналог JOB-ветки и confirmNowLocked.
		_ = s.st.QueueDelete(sess.SID)
		switch sess.State {
		case model.SessionIdle:
			s.sessionEvent(sess, model.EvEnterHasSlot, "")
		case model.SessionDetached, model.SessionHold:
			s.sessionEvent(sess, model.EvResumeRequest, "")
		case model.SessionQueued:
			// v0.3.9: held-запрос у QUEUED-сессии — та же последовательность,
			// что и в шлюзе (sessionGrantedEvents): DISPATCHING → RUNNING.
			s.sessionEvent(sess, model.EvLeaseGranted, "")
			if fresh, err := s.st.GetSession(sess.SID); err == nil {
				s.sessionEvent(fresh, model.EvStartConfirmed, "")
			}
		}
		// Неявная аренда: ход создан атомарно с выдачей (идемпотентно).
		s.ensureTurn(sess.SID, now, now)
		s.eventAt(now, model.KindLeaseGrant, sess.SID, f.Name, map[string]any{
			"server": f.Name, "slot": l.Slot, "origin": "IMPLICIT", "held": true,
			"rule": rule, "candidates": candidates,
		})
		s.wake()
		delete(s.why, sess.SID)
		return
	}

	// Раздел 8.1: JOB (runpilot exec) — без dispatch узлу: аренда сразу ACTIVE,
	// сессия DISPATCHING → RUNNING (клиент сам ведёт запросы к шлюзу).
	// v0.3.58: то же для API-псевдосессий (Kind=API) — у них нет панели,
	// «исполнение» ведёт клиент через шлюз. Плановая запись API-сессии
	// раньше застревала навсегда: eligible() требовал снимок панели
	// («нет снимка панели»), а при выдаче runDispatch зацикливался
	// errNoPane → release+requeue.
	if isJob(sess) || isAPI(sess) {
		l, err := s.st.LeaseCreateIfAbsent(model.Lease{
			SID: sess.SID, Server: f.Name, Slot: f.Slot,
			State: model.LeaseActive, Origin: model.LeaseOriginDispatch,
			GrantedAt: now, Rule: rule,
		}, s.leaseSlots(f.Name, f.Slot), false)
		if err != nil {
			s.grantErr(sess.SID, f, "JOB/API-аренда", err)
			return
		}
		if l.State != model.LeaseActive {
			s.wake()
			return
		}
		s.slotLeased(f.Name, f.Slot)
		// Потолок jobs.slots — только у JOB; API-аренды его не потребляют.
		if isJob(sess) {
			s.jobUsed++
		}
		s.sessionEvent(sess, model.EvLeaseGranted, "") // QUEUED→DISPATCHING
		sess.State = model.SessionDispatching
		s.sessionEvent(sess, model.EvStartConfirmed, "") // DISPATCHING→RUNNING
		// Запись очереди: аренда выдана — она больше не в очереди.
		_ = s.st.QueueDelete(sess.SID)
		if !isJob(sess) {
			// API-псевдосессия: ход создан с выдачей — как в held-ветке
			// (идемпотентно); RESUME-запись = продолжение работы.
			s.ensureTurn(sess.SID, now, now)
		}
		leaseGrant := map[string]any{
			"server": f.Name, "slot": f.Slot, "origin": "DISPATCH",
			"rule": rule, "candidates": candidates,
		}
		if isJob(sess) {
			leaseGrant["job"] = true
		} else {
			leaseGrant["api"] = true
		}
		s.eventAt(now, model.KindLeaseGrant, sess.SID, f.Name, leaseGrant)
		s.wake()
		delete(s.why, sess.SID)
		return
	}

	// Плановая выдача: аренда PENDING, сессия DISPATCHING.
	l, err := s.st.LeaseCreateIfAbsent(model.Lease{
		SID: sess.SID, Server: f.Name, Slot: f.Slot,
		State: model.LeasePending, Origin: model.LeaseOriginDispatch,
		GrantedAt: now, Rule: rule,
	}, s.leaseSlots(f.Name, f.Slot), false)
	if err != nil {
		s.grantErr(sess.SID, f, "аренда", err)
		return
	}
	if l.State != model.LeasePending {
		// Аренду уже выдал шлюз (гонка) — не дублируем dispatch.
		return
	}
	s.slotLeased(f.Name, f.Slot)
	s.sessionEvent(sess, model.EvLeaseGranted, "")
	s.eventAt(now, model.KindLeaseGrant, sess.SID, f.Name, map[string]any{
		"server": f.Name, "slot": f.Slot, "origin": "DISPATCH",
		"rule": rule, "candidates": candidates,
	})

	// Dispatch узлу: снимок панели → expect_hash; resume → resume_text.
	var paneKey model.PaneKey
	paneID := ""
	expectHash := uint64(0)
	if pr := s.paneRec[sess.SID]; pr != nil {
		paneKey = pr.paneKey
		paneID = pr.paneID
		expectHash = pr.hash
	}
	mode := string(e.Mode)
	rec := &dispatchRec{
		paneKey: paneKey, paneID: paneID, mode: mode, expectHash: expectHash,
		entry: e, grantedAt: now, leaseServer: f.Name,
	}
	s.dispatched[sess.SID] = rec
	s.event(model.KindDispatch, sess.SID, f.Name, map[string]any{
		"pane_id": paneID, "mode": mode, "expect_hash": expectHash,
	})
	delete(s.why, sess.SID)

	msg := proto.New(proto.KindDispatch)
	msg.SID, msg.PaneID, msg.Mode, msg.ExpectHash = sess.SID, paneID, mode, expectHash
	if e.Mode == model.QueueModeResume && !sess.NodeLostResumeSent {
		// ТЗ 1.3 (v0.3.68): resume_text — не более одного раза на один
		// обрыв (сброс — новый обрыв либо подтверждение старта).
		msg.ResumeText = s.resumeText
	}
	if e.Mode == model.QueueModeSubmit {
		// «Команда для запуска» (раздел постановки в очередь): заряд
		// воспроизводится узлом атомарно. Пусто = старое поведение (ввод,
		// представленный заранее + Enter).
		msg.LaunchCommand = sess.LaunchCommand
	}
	if s.noAsyncDispatch {
		return // тест: reply инжектится через InjectReply
	}
	go s.runDispatch(sess.SID, paneKey, msg, now)
}

// grantErr — ошибка выдачи аренды: ErrSlotFull — обычная гонка (слот между
// проверкой и вставкой занял другой участник: шлюз/миграция) → DEBUG;
// прочее — ошибка записи → ERROR. Запись остаётся в очереди (повтор в
// следующем тике).
func (s *Scheduler) grantErr(sid string, f slotRec, what string, err error) {
	if errors.Is(err, store.ErrSlotFull) {
		s.log.Debug("scheduler: "+what+": слот занят другим участником (гонка)",
			"sid", sid, "server", f.Name, "slot", f.Slot)
		return
	}
	s.log.Error("scheduler: "+what, "sid", sid, "err", err)
}

// runDispatch — команда узлу + ожидание reply (таймаут держим сами:
// dispatch.node_reply_timeout_sec).
func (s *Scheduler) runDispatch(sid string, paneKey model.PaneKey, msg proto.Msg, grantedAt time.Time) {
	ctx, cancel := context.WithDeadline(context.Background(),
		s.clk.Now().Add(s.nodeReplyTimeout()))
	defer cancel()
	var reply proto.Msg
	var err error
	if paneKey.Pane != "" && s.dispatch != nil {
		reply, err = s.dispatch(ctx, paneKey, msg)
	} else {
		err = errNoPane
	}
	s.onDispatchReply(sid, reply, err, grantedAt)
}

var errNoPane = errString("нет снимка панели")

type errString string

func (e errString) Error() string { return string(e) }

// InjectReply — ответ узла на dispatch (тесты: вместо async-вызова).
func (s *Scheduler) InjectReply(sid string, reply proto.Msg, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.dispatched[sid]
	if !ok {
		return
	}
	s.dispatchReplyLocked(sid, reply, err, rec.grantedAt)
}

// onDispatchReply — обработка ответа узла из async-пути (таблица раздела 8 ТЗ).
func (s *Scheduler) onDispatchReply(sid string, reply proto.Msg, err error, grantedAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dispatchReplyLocked(sid, reply, err, grantedAt)
}

// dispatchReplyLocked — тело обработки ответа (блокировка уже взята).
func (s *Scheduler) dispatchReplyLocked(sid string, reply proto.Msg, err error, grantedAt time.Time) {
	now := s.clk.Now()
	rec, ok := s.dispatched[sid]
	if !ok {
		return // аренда уже снята (панель ушла, drain)
	}
	delete(s.dispatched, sid)
	sess, errGet := s.st.GetSession(sid)
	if errGet != nil || sess.State != model.SessionDispatching {
		return
	}

	switch {
	case err != nil:
		// Нет ответа узла за node_reply_timeout_sec: аренда снята,
		// запись возвращается с прежним рангом.
		s.releaseLeaseLocked(sid, model.ReleaseDispatchNoReply, now)
		s.requeueEntry(rec.entry, now)
		s.sessionEvent(sess, model.EvPaneChanged, "")
		s.log.Warn("scheduler: нет ответа узла на dispatch", "sid", sid, "err", err)

	case reply.Result == proto.ResSent:
		// ТЗ 1.3 (v0.3.68): resume_text дослан — в пределах этого обрыва
		// повторно не отправляется (сброс: новый обрыв / подтверждение).
		if rec.entry.Mode == model.QueueModeResume {
			_ = s.st.SetSessionNodeLostResumeSent(sid, true)
		}
		// SENT: ждём подтверждения в start_confirm_sec.
		s.confirm[sid] = &confirmRec{
			deadline:  now.Add(s.startConfirm()),
			entry:     rec.entry,
			grantedAt: grantedAt,
		}
		s.event(model.KindDispatch, sid, "", map[string]any{
			"result": proto.ResSent, "dispatch_ms": now.Sub(grantedAt).Milliseconds(),
		})

	case reply.Result == proto.ResAlreadyBusy:
		// ALREADY_BUSY: старт подтверждён (клавиши не отправлялись).
		s.recordLatency(grantedAt, now)
		s.confirmNowLocked(sid, now, rec.entry, grantedAt)

	case reply.Result == proto.ResPaneChanged, reply.Result == proto.ResPaneWaitUI:
		// Аренда снята, запись в очередь с прежним рангом, attempts
		// без изменения.
		reason := model.ReleasePaneChanged
		if reply.Result == proto.ResPaneWaitUI {
			reason = model.ReleasePaneWaitUI
		}
		s.releaseLeaseLocked(sid, reason, now)
		s.requeueEntry(rec.entry, now)
		s.sessionEvent(sess, model.EvPaneChanged, "")

	case reply.Result == proto.ResEmptyInput:
		// Аренда снята, HOLD(EMPTY_INPUT).
		s.releaseLeaseLocked(sid, model.ReleaseEmptyInput, now)
		s.sessionEvent(sess, model.EvEmptyInput, model.HoldEmptyInput)

	case reply.Result == proto.ResPaneGone:
		// Аренда снята, GONE.
		s.releaseLeaseLocked(sid, model.ReleasePaneGone, now)
		s.goneLocked(sess, now)

	default:
		s.releaseLeaseLocked(sid, model.ReleaseDispatchNoReply, now)
		s.requeueEntry(rec.entry, now)
		s.sessionEvent(sess, model.EvPaneChanged, "")
	}
}

// confirmNowLocked — подтверждение старта: аренда ACTIVE, сессия
// RUNNING, ход создан.
func (s *Scheduler) confirmNowLocked(sid string, now time.Time, entry model.QueueEntry, grantedAt time.Time) {
	lease, err := s.st.LeaseGet(sid)
	if err == nil && lease.State == model.LeasePending {
		_ = s.st.LeaseSetActive(sid)
	}
	sess, err := s.st.GetSession(sid)
	if err != nil {
		return
	}
	if sess.State == model.SessionDispatching {
		s.sessionEvent(sess, model.EvStartConfirmed, "")
	}
	// Запись очереди: подтверждение — она не нужна.
	_ = s.st.QueueDelete(sid)
	// «Команда для запуска» потреблена: заряд воспроизведён при подтверждении.
	// (При сбое/перепостановке до подтверждения она сохраняется для повтора.)
	_ = s.st.SetSessionLaunchCommand(sid, "")
	// ТЗ 1.3 (v0.3.68): старт подтверждён — обрыв «закрыт»: при следующем
	// обрыве resume_text снова может быть отправлен.
	_ = s.st.SetSessionNodeLostResumeSent(sid, false)
	s.ensureTurn(sid, now, grantedAt)
	s.wake()
	_ = entry
}

// ensureTurn — ход создан (идемпотентно): при подтверждении старта и
// как страховка для неявных аренд.
func (s *Scheduler) ensureTurn(sid string, now, startedHint time.Time) {
	if _, err := s.st.OpenTurn(sid); err == nil {
		return
	}
	id, err := s.st.TurnStart(sid, startedHint)
	if err != nil {
		s.log.Error("scheduler: ход", "sid", sid, "err", err)
		return
	}
	s.event(model.KindDispatch, sid, "", map[string]any{"turn_started": id})
	_ = now
}

// tickConfirm — подтверждение старта по первому генерирующему запросу
// (аренда перестала быть PENDING — шлюз подтвердил) или по BUSY-панели;
// нет подтверждения за start_confirm_sec → HOLD(START_NOT_CONFIRMED).
func (s *Scheduler) tickConfirm(now time.Time) {
	for sid, rec := range s.confirm {
		lease, err := s.st.LeaseGet(sid)
		if err == nil && lease.State != model.LeasePending {
			// Первый запрос в шлюз: старт подтверждён.
			s.recordLatency(rec.grantedAt, now)
			s.confirmNowLocked(sid, now, rec.entry, rec.grantedAt)
			delete(s.confirm, sid)
			continue
		}
		// Панель BUSY — тоже подтверждение (раздел 8 ТЗ).
		if pr := s.paneRec[sid]; pr != nil && pr.state == model.PaneBusy {
			s.recordLatency(rec.grantedAt, now)
			s.confirmNowLocked(sid, now, rec.entry, rec.grantedAt)
			delete(s.confirm, sid)
			continue
		}
		if now.Before(rec.deadline) {
			continue
		}
		// Нет подтверждения за start_confirm_sec.
		delete(s.confirm, sid)
		s.releaseLeaseLocked(sid, model.ReleaseStartNotConf, now)
		sess, err := s.st.GetSession(sid)
		if err == nil && sess.State == model.SessionDispatching {
			s.sessionEvent(sess, model.EvStartNotConfirmed, model.HoldStartNotConfirmed)
		}
	}
}

// recordLatency — задержка диспетчеризации (grant → SENT/подтверждение).
func (s *Scheduler) recordLatency(grantedAt, now time.Time) {
	s.latencies = append(s.latencies, now.Sub(grantedAt).Milliseconds())
}

// DispatchLatency — выборка задержек диспетчеризации, мс (приёмка p95).
func (s *Scheduler) DispatchLatency() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]int64, len(s.latencies))
	copy(out, s.latencies)
	return out
}

// requeueEntry — возврат записи в очередь с прежним рангом.
func (s *Scheduler) requeueEntry(e model.QueueEntry, now time.Time) {
	e.IneligibleReason = ""
	e.IneligibleSince = time.Time{}
	_ = s.st.QueueUpsert(e)
	s.event(model.KindQueueEnqueue, e.SID, "", map[string]any{"requeue": true})
	_ = now
}

// sessionsMap — живые сессии (кроме GONE).
func (s *Scheduler) sessionsMap() map[string]store.SessionRecord {
	out := map[string]store.SessionRecord{}
	sessions, err := s.st.ListSessions(false)
	if err != nil {
		return out
	}
	for _, sess := range sessions {
		out[sess.SID] = sess
	}
	return out
}
