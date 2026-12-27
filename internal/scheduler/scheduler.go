// Package scheduler — планировщик runpilot (раздел 5 ТЗ).
//
// Тик каждые scheduler.tick_ms и на каждое событие: жадная выдача
// свободных слотов записям очереди в порядке ранга; пропуск записи
// обязан записать ineligible_reason (приложение А) и, при смене
// причины, событие QUEUE_SKIP.
//
// Строгие правила:
//   - все пороги — только из конфигурации (раздел 13); числовые
//     литералы в пакете запрещены scripts/check-literals, кроме 0 и 1;
//   - время «сейчас» — только через internal/clock.

package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/store"
)

// ServerView — сервер в представлении планировщика.
type ServerView struct {
	Name     string
	Priority int
	Slots    int
	Accept   []string
	State    model.ServerState

	// W15: входные модальности (конфиг) + max_model_len (монитор, /v1/models).
	InputModalities []string
	MaxModelLen     int
	// Схема имён v2: публичные имена модели сервера (конфиг) — фрейм
	// /state отдаёт их вебу (карточка/детальная сервера).
	ModelAliases []string

	// v0.3.0 этап 3: внешний клиент прокси занимает слот (конфиг сервера,
	// по умолчанию true). false — внешняя нагрузка показывается, но слоты
	// не выводит в EXTERNAL.
	OccupiesSlot bool

	// Э6 (раздел 10 ТЗ): метрики монитора; nil = «—» в TUI.
	Running *int     // vllm:num_requests_running
	Waiting *int     // vllm:num_requests_waiting
	KV      *float64 // vllm:kv_cache_usage_perc, %
	GenTokS *float64 // tok/s за monitor.rate_window_sec
	Ext     *int     // внешняя нагрузка; nil = metrics_missing
	Missing bool     // metrics_missing (раздел 5 ТЗ)

	// GPU-телеметрия узла (раздел 10 ТЗ): на строке сервера — максимум
	// утилизации; разбивка по картам — в карточке. Power — суммарная
	// мощность (Вт) по картам (nvidia-smi power.draw / rocm power).
	GPUPct   *int
	Power    *int
	GPUCards []proto.GPUCard
}

// Servers — источник сведений о серверах (в порядке убывания priority).
// Продакшн: адаптер gateway.Servers; тесты: фэйк.
type Servers interface {
	List() []ServerView
}

// PaneSnap — снимок панели.
type PaneSnap struct {
	PaneID     string
	SID        string
	State      model.PaneState
	Hash       uint64
	InputEmpty bool
	ReceivedAt time.Time
	Host       string
}

// PaneSource — снимки панелей (продакшн: адаптер api.Hub).
type PaneSource interface {
	PaneBySID(sid string) (PaneSnap, bool)
	// PaneByPaneID — по ключу панели (узел + tmux pane_id).
	PaneByPaneID(key model.PaneKey) (PaneSnap, bool)
}

// DispatchFunc — команда dispatch узлу с ожиданием reply
// (продакшн: Hub.Dispatch; таймаут держит вызывающий). key — ключ панели
// (узел + tmux pane_id) для маршрутизации; m.PaneID — голый tmux pane_id.
type DispatchFunc func(ctx context.Context, key model.PaneKey, m proto.Msg) (proto.Msg, error)

// Options — зависимости планировщика.
type Options struct {
	Cfg        *config.Config
	Store      *store.Store
	Clk        clock.Clock
	Servers    Servers
	Panes      PaneSource
	Dispatch   DispatchFunc
	ResumeText string   // profiles/qwen.yaml: resume_text
	CancelKeys []string // profiles/qwen.yaml: cancel_keys (runpilot cancel)
	Notify     func(text string)
	Wake       func() // разбудить ждущих слота в шлюзе
	// HeldClose — v0.3.9 (п.2.2): закрыть удержанный HTTP-запрос кодера в
	// шлюзе (сторож: выдача аренды не удалась за тик → 503 + Retry-After).
	// Возвращает true, если запрос был в удержании и получил сигнал.
	// nil — закрытие выключено (тесты планировщика).
	HeldClose func(sid string) bool
	Log       *slog.Logger
	// NoAsyncDispatch — тесты: dispatch не спавнит горутины, reply
	// подаётся через InjectReply (детерминизм виртуальных часов).
	NoAsyncDispatch bool
	// Reload — v2 (раздел 4.4): пере-read рабочих настроек из БД перед тиком.
	// nil — настройки статичны (cfg не меняется в работе).
	Reload func() error
	// OnServerIdle — v2 (W6, 5.2): сервер, помеченный на удаление, стал
	// свободен (нет активных ходов) → координатор завершает удаление.
	OnServerIdle func(name string)
	// OnStatus — п.6(c): после тика (состояния сессий/очереди/флага held
	// могли измениться) координатор пересчитывает строки статуса и пушит
	// изменившиеся узлам. Вызывается ВЫНЕ блокировки (координатор читает
	// HeldStatus/SummaryText → s.mu). nil — пуш выключен (тесты).
	OnStatus func()
}

type dispatchRec struct {
	paneKey     model.PaneKey // роутинг dispatch
	paneID      string        // голый tmux pane_id (провод/события)
	mode        string
	expectHash  uint64
	entry       model.QueueEntry
	grantedAt   time.Time
	leaseServer string
}

type confirmRec struct {
	deadline  time.Time
	entry     model.QueueEntry
	grantedAt time.Time
}

type paneRec struct {
	// paneKey — ключ панели (узел + tmux pane_id): роутинг dispatch.
	paneKey model.PaneKey
	// paneID — голый tmux pane_id: провод (m.PaneID).
	paneID     string
	host       string
	state      model.PaneState
	hash       uint64
	hashSince  time.Time
	stateSince time.Time
	receivedAt time.Time
	// captureFailed — последний снимок панели — сбой capture-pane
	// («снимок не получен», ТЗ v0.3.71 4.1): отличается от «экран не
	// распознан» (capture удался, состояние UNKNOWN без признака).
	// «Снимок не получен» не ведёт в HOLD(PANE_UNKNOWN) — состояние
	// ждёт следующего снимка.
	captureFailed bool
	// agentExit — код завершения кодера в панели (@runpilot_exit, 7.3 C1);
	// пусто — кодер жив. v0.3.68 (ТЗ 1.3 строка 7): по непустому маркеру в
	// полном списке возврат узла ставит HOLD(AGENT_EXITED).
	agentExit string
}

type whyRec struct {
	reason     string
	candidates []string
	predicates map[string]any
	ts         time.Time
}

// Scheduler — планировщик (раздел 5 ТЗ).
type Scheduler struct {
	cfg        *config.Config
	st         *store.Store
	clk        clock.Clock
	src        Servers
	panes      PaneSource
	dispatch   DispatchFunc
	resumeText string
	cancelKeys []string
	notify     func(text string)
	wake       func()
	// heldClose — v0.3.9 (п.2.2): закрыть удержанный запрос в шлюзе
	// (сторож: выдача не удалась). nil — закрытие выключено (тесты).
	heldClose func(sid string) bool
	log       *slog.Logger
	// reload — v2 (раздел 4.4): источник рабочих настроек (БД); вызывается
	// в начале тика. nil — настройки статичны.
	reload func() error
	// W6 (5.2): серверы, ожидающие удаления; onServerIdle — хук завершения.
	onServerIdle   func(name string)
	serverRemoving map[string]bool

	// onStatus — п.6(c): пуш строки статуса/сводки координатор → узлы после
	// тика и смены состояния сервера (вне блокировки). nil — выключен.
	onStatus func()

	mu sync.Mutex

	// Серверы: момент ухода в DOWN (pin_down / PIN_UNAVAILABLE).
	downSince map[string]time.Time

	// Узлы: видимость, момент отключения, режим drain.
	nodeSeen  map[string]time.Time
	nodeDown  map[string]time.Time
	nodeDrain map[string]bool

	// Слоты: COOLDOWN (server → slot → до какого времени),
	// момент освобождения (LRU, правило 4), EXTERNAL.
	cooldown  map[string]map[int]time.Time
	freeSince map[string]map[int]time.Time
	extTarget map[string]int
	extCount  map[string]int
	extSince  map[string]time.Time
	// v0.3.12 (фрейм сервера): подтверждённая НАБЛЮДЕННАЯ внешняя нагрузка
	// (сырой target, без усечения externalWant по свободным слотам).
	// Только для отображения (ServersView): extCount усекается до числа
	// свободных слотов — при полностью занятых слотах он 0 и внешняя
	// нагрузка невидима. На выдачу слотов не влияет.
	extObs map[string]int

	// Диспетчеризация и подтверждение старта.
	dispatched map[string]*dispatchRec
	confirm    map[string]*confirmRec

	// Панели (правила снятия аренды, стабильность, автопостановка).
	paneRec map[string]*paneRec

	// Запросы (завершение хода: inflight и last_request_end).
	inflight   map[string]int
	lastReqEnd map[string]time.Time

	// Автопостановка: момент, с которого условия непрерывно выполняются.
	autoSince map[string]time.Time

	// queueWaitNotified (C14): sid → enqueued_at, за которую уже отправлено
	// уведомление «Ждёт N мин» (раз по постановке в очередь).
	queueWaitNotified map[string]time.Time

	// staleSnapNotified (v0.3.4): sid → enqueued_at, за которую уже отправлено
	// уведомление stale_snapshot с именем узла (раз по постановке).
	staleSnapNotified map[string]time.Time

	// why: последний результат оценки записи.
	why map[string]*whyRec

	// Пауза (runpilot pause).
	paused bool

	// jobUsed — число активных JOB-аренд (раздел 8.1): вычисляется в начале
	// tickGrant, растёт на каждую JOB-выдачу; потолок = jobs.slots.
	jobUsed int

	// ModeForced — принудительный режим (стенд/тесты; W7 — аварийный режим).
	// Пусто — режим вычисляется из safety-mode и паузы.
	modeForced string

	// mode — режим безопасности (W7, 6.2/6.4): "" | EMERGENCY | SAFE_MODE.
	// Загружается из meta.mode при старте (LoadMode); меняет выдачу аренд
	// и, при EMERGENCY, снимает идущие (emergencyStopLocked).
	mode string

	// safeSince — вход в SAFE_MODE (6.4): для интервала safe_probe_sec.
	safeSince time.Time

	// W7 (6.2): хук аварийной остановки — координатор зовёт
	// gateway.CancelAll() (отмена идущих потоков к апстримам).
	emergencyHook func()

	// Тесты: без async-горутины dispatch.
	noAsyncDispatch bool

	// apiAging — per-client aging_sec API-клиентов (name → aging_sec, кэш).
	apiAging map[string]int

	// Задержки диспетчеризации, мс (grant → SENT): приёмка p95.
	latencies []int64

	// v0.3.9: сторож — момент следующей проверки (каждые 15 с).
	watchdogNext time.Time

	// closed — остановка (Start ctx done): таймеры COOLDOWN не тикают после
	// остановки (страховка от тика после shutdown).
	closed atomic.Bool
}

// New создаёт планировщик.
func New(o Options) *Scheduler {
	if o.Notify == nil {
		o.Notify = func(string) {}
	}
	if o.Wake == nil {
		o.Wake = func() {}
	}
	if o.HeldClose == nil {
		o.HeldClose = func(string) bool { return false }
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Scheduler{
		cfg:               o.Cfg,
		st:                o.Store,
		clk:               o.Clk,
		src:               o.Servers,
		panes:             o.Panes,
		dispatch:          o.Dispatch,
		resumeText:        o.ResumeText,
		cancelKeys:        o.CancelKeys,
		notify:            o.Notify,
		wake:              o.Wake,
		heldClose:         o.HeldClose,
		log:               o.Log,
		reload:            o.Reload,
		onServerIdle:      o.OnServerIdle,
		onStatus:          o.OnStatus,
		serverRemoving:    map[string]bool{},
		downSince:         map[string]time.Time{},
		nodeSeen:          map[string]time.Time{},
		nodeDown:          map[string]time.Time{},
		nodeDrain:         map[string]bool{},
		cooldown:          map[string]map[int]time.Time{},
		freeSince:         map[string]map[int]time.Time{},
		extTarget:         map[string]int{},
		extCount:          map[string]int{},
		extSince:          map[string]time.Time{},
		extObs:            map[string]int{},
		dispatched:        map[string]*dispatchRec{},
		confirm:           map[string]*confirmRec{},
		paneRec:           map[string]*paneRec{},
		inflight:          map[string]int{},
		lastReqEnd:        map[string]time.Time{},
		autoSince:         map[string]time.Time{},
		queueWaitNotified: map[string]time.Time{},
		staleSnapNotified: map[string]time.Time{},
		why:               map[string]*whyRec{},
		apiAging:          map[string]int{},
		noAsyncDispatch:   o.NoAsyncDispatch,
	}
}

// Start — цикл тиков (каждый scheduler.tick_ms) до отмены ctx.
// В тестах Ticks вызываются вручную (виртуальные часы).
func (s *Scheduler) Start(ctx context.Context) {
	tick := time.Duration(s.cfg.Scheduler.TickMS) * time.Millisecond
	go func() {
		defer s.closed.Store(true)
		t := time.NewTicker(tick)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.Tick()
			}
		}
	}()
}

// Tick — один проход планировщика: таймеры + основной цикл выдачи.
func (s *Scheduler) Tick() {
	s.mu.Lock()
	fn := s.onStatus
	// П.6(c): после разблокировки пушим строки статуса, изменившиеся за тик.
	// onStatus читает HeldStatus/SummaryText → s.mu, поэтому вызов ВНЕ
	// блокировки. defer зарегистрирован ДО defer-unlock → по LIFO работает
	// ПОСЛЕ него; при панике unlock отработает первым (panic-safety).
	defer func() {
		if fn != nil {
			fn()
		}
	}()
	defer s.mu.Unlock()
	// v2 (раздел 4.4): свежие рабочие настройки из БД — со следующего тика
	// действуют новые пороги scheduler/monitor/notify и новые значения
	// dispatch/turn/gateway для новых диспетчеризаций.
	if s.reload != nil {
		if err := s.reload(); err != nil {
			s.log.Error("scheduler: пере-read настроек", "err", err)
		}
	}
	now := s.clk.Now()
	s.tickExternal(now)
	s.tickCooldown(now)
	s.tickDependencyAndPin(now)
	if s.mode == string(model.ModeSafeMode) {
		s.tickSafeProbe(now)
	}
	s.tickGrant(now)
	s.tickConfirm(now)
	s.tickComplete(now)
	s.tickQueueWait(now)
	s.tickStaleSnapshot(now)
	s.tickNodeLost(now)
	s.tickPaneUnknownRelease(now)
	s.tickJobStale(now)
	s.tickAutoEnqueue(now)
	s.tickServerRemoval(now)
	s.tickGoneLeases(now)
	s.tickWatchdog(now)
}

// --- События извне (узел, шлюз, оператор) ---

// RequestTick — генерирующий запрос начался (true) или закончился
// (false). Хуки шлюза; вне блокировок шлюза.
func (s *Scheduler) RequestTick(sid string, started bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if started {
		s.inflight[sid]++
	} else {
		s.inflight[sid]--
		if s.inflight[sid] <= 0 {
			delete(s.inflight, sid)
		}
		s.lastReqEnd[sid] = s.clk.Now()
	}
}

// PaneUpdate — новый снимок панели (узел). key (узел + tmux pane_id) или
// sid — один из них обязателен. agentExit — код завершения кодера в панели
// (@runpilot_exit; пусто — кодер жив, v0.3.68 ТЗ 1.3 строка 7).
// captureFailed — «снимок не получен» (capture-pane не удался;
// ТЗ v0.3.71 4.1): координатор различает его с «экраном не распознанным».
func (s *Scheduler) PaneUpdate(key model.PaneKey, sid string, st model.PaneState, hash uint64, receivedAt time.Time, agentExit string, captureFailed bool) {
	s.mu.Lock()
	now := s.clk.Now()
	pr := s.paneRec[sid]
	if pr == nil {
		pr = &paneRec{}
		if snap, ok := s.panes.PaneByPaneID(key); ok && snap.SID != "" {
			sid = snap.SID
		}
		s.paneRec[sid] = pr
		pr = s.paneRec[sid]
	}
	pr.paneKey = key
	pr.paneID = key.Pane
	pr.captureFailed = captureFailed
	if st != pr.state {
		pr.state = st
		pr.stateSince = now
		// Вход в PROMPT: уведомление сразу (раздел 8 ТЗ), до таймаута.
		if st == model.PanePrompt {
			if sess, err := s.st.GetSession(sid); err == nil && sess.State == model.SessionRunning {
				s.notifyf("runpilot: %s: ожидает подтверждения (PROMPT)", sess.Name)
			}
		}
	}
	if hash != pr.hash {
		pr.hash = hash
		pr.hashSince = now
		// Оператор печатает — отсчёт автопостановки сбрасывается.
		delete(s.autoSince, sid)
	}
	pr.receivedAt = receivedAt
	pr.agentExit = agentExit
	if host, ok := s.panes.PaneByPaneID(key); ok && host.Host != "" {
		pr.host = host.Host
	}
	s.mu.Unlock()
}

// PaneGone — панель исчезла: аренда, очередь, сессия → GONE.
func (s *Scheduler) PaneGone(key model.PaneKey, sid string) {
	s.mu.Lock()
	now := s.clk.Now()
	if sid == "" && key.Pane != "" {
		if snap, ok := s.panes.PaneByPaneID(key); ok {
			sid = snap.SID
		}
	}
	s.releaseAndGoneLocked(sid, now)
	s.mu.Unlock()
}

// NodeSeen — узел зарегистрирован / шлёт трафик.
func (s *Scheduler) NodeSeen(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clk.Now()
	_, wasDown := s.nodeDown[host]
	_, wasSeen := s.nodeSeen[host]
	s.nodeSeen[host] = now
	delete(s.nodeDown, host)
	// UP — и для нового узла (первое подключение), и после DOWN (реконнект).
	// Веб резинсит /state по NODE_STATE, чтобы список узлов обновился.
	if wasDown || !wasSeen {
		s.event(model.KindNodeState, "", host, map[string]any{"host": host, "state": "UP"})
	}
}

// NodeLost — узел отключился: аренды его RUNNING-сессий снимаются
// через turn.node_lost_release_sec без трафика (раздел 8 ТЗ).
func (s *Scheduler) NodeLost(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, isDown := s.nodeDown[host]; !isDown {
		s.event(model.KindNodeState, "", host, map[string]any{"host": host, "state": "DOWN"})
	}
	s.nodeDown[host] = s.clk.Now()
}

// NodeDownSince — время потери связи узла (v0.3.68, ТЗ 1.10): подпись
// «Узел недоступен с ЧЧ:ММ» в вебе берётся из состояния узла, а не из
// записи сессии. Ключ — идентичность узла host[:os_user] (та же, что
// SessionRecord.NodeID). ok=false — узел на связи (NodeSeen сбрасывает
// отсутствие) или никогда не терялся с момента запуска координатора.
func (s *Scheduler) NodeDownSince(node string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ts, ok := s.nodeDown[node]
	return ts, ok
}

// MarkAbsentFromStartup — рестарт координатора (v0.3.68, ТЗ 1.5): узлы с
// живыми сессиями (не GONE), которые не подключились с момента старта,
// считаются отсутствующими с момента старта — таймер обрыва (nodeDown)
// ставится сейчас, а не в момент первого тика. Их сессии проходят 1.2
// (tickNodeLost → HOLD(NODE_LOST) через node_lost_release_sec) и 1.3
// (NodeReturn при возврате узла). Подключившиеся узлы снимаются NodeSeen;
// узлы, уже известные как seen/down, не трогаем. Вызывается из serve.go
// до Start (без конкурентных тиков).
func (s *Scheduler) MarkAbsentFromStartup() {
	s.mu.Lock()
	defer s.mu.Unlock()
	sessions, err := s.st.ListSessions(false) // includeGone=false — только живые
	if err != nil {
		s.log.Error("scheduler: узлы при старте", "err", err)
		return
	}
	hosts := map[string]bool{}
	for _, sess := range sessions {
		if host := sess.NodeID(); host != "" {
			hosts[host] = true
		}
	}
	now := s.clk.Now()
	for host := range hosts {
		if _, seen := s.nodeSeen[host]; seen {
			continue
		}
		if _, down := s.nodeDown[host]; down {
			continue
		}
		s.event(model.KindNodeState, "", host, map[string]any{"host": host, "state": "DOWN"})
		s.nodeDown[host] = now
	}
}

// NodeDrain — режим drain узла (runpilot node drain): новые выдачи не
// выдаются; идущие ходы живут (раздел 8, приложение Д).
func (s *Scheduler) NodeDrain(host string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clk.Now()
	if on {
		s.nodeDrain[host] = true
	} else {
		delete(s.nodeDrain, host)
	}
	// п.1: drain узла переживает рестарт (operator_state).
	_ = s.st.SetOperatorState(host, store.OperatorStateNodeDrain, on)
	s.event(model.KindNodeState, "", host, map[string]any{"host": host, "drain": on, "ts": now})
	sessions, err := s.st.ListSessions(false)
	if err != nil {
		return
	}
	for _, sess := range sessions {
		if sess.NodeID() != host {
			continue
		}
		if on && (sess.State == model.SessionIdle || sess.State == model.SessionQueued) {
			s.sessionEvent(sess, model.EvNodeDrain, model.HoldNodeDrain)
		}
	}
}

// RestoreOperatorStates — п.1: восстановить операторские состояния при старте
// координатора (до Start). Вызывается после LoadMode/RecoverFromCrash (активных
// аренд нет — serverDownLocked безопасен):
//   - пауза планировщика — s.paused (meta) + событие в журнал;
//   - пауза сервера (v0.3.64) — в списке pause: применяет монитор
//     (health-автомат должен встать в PAUSED — прилипающее состояние),
//     вызывающий — см. serve.go;
//   - drain узла — NodeDrain (→ журнал).
//
// v0.3.68 (ТЗ 2.2/2.7): вида server_drain больше нет — DRAINING заменён на
// PAUSED, поэтому запись одна (operator_state server_paused) и
// applyServerState не нужен: состояние меняет только монитор.
// Возвращает списки восстановленных (для лога).
func (s *Scheduler) RestoreOperatorStates() (pause, nodes []string) {
	if on, _ := s.st.SchedulerPaused(); on {
		s.mu.Lock()
		s.paused = true
		s.mu.Unlock()
		s.event(model.KindMode, "", "", map[string]any{"mode": string(model.ModePaused), "restored": true})
	}
	// v0.3.64: только список — применит монитор (см. документацию метода
	// и serve.go): gw.Servers().SetState без health.SetPaused оставило бы
	// автомат в UP, и первая же неудачная проба уронила бы сервер в DOWN.
	pause, _ = s.st.OperatorStates(store.OperatorStateServerPaused)
	nodes, _ = s.st.OperatorStates(store.OperatorStateNodeDrain)
	for _, host := range nodes {
		s.NodeDrain(host, true)
	}
	return pause, nodes
}

// ServerState — смена состояния сервера (шлюз/монитор).
func (s *Scheduler) ServerState(name string, st model.ServerState) {
	s.mu.Lock()
	now := s.clk.Now()
	if st == model.ServerDown {
		s.downSince[name] = now
	} else {
		delete(s.downSince, name)
	}
	s.event(model.KindServerState, "", name, map[string]any{"server": name, "state": string(st)})
	// PAUSED не снимает идущие ходы (владелец поставил паузу, чтобы
	// доделать текущие; DOWN/QUARANTINED — снимают). OVERLOADED — то же:
	// сервер жив, только отстаёт (v0.3.59). MODEL_OFF — снимает: модели нет,
	// доделать ходы она не может (v0.3.68).
	if st != model.ServerPaused && st != model.ServerOverloaded {
		s.serverDownLocked(name, now)
	}
	fn := s.onStatus
	s.mu.Unlock()
	if fn != nil {
		// П.6(c): состояния серверов изменились → пересчитать сводку.
		fn()
	}
}

// CancelServerTurns — оператор: снять ходы с сервера (раздел 7.1 С4):
// аренды RUNNING-сессий сервера (inflight = 0) снимаются (SERVER_DOWN),
// сессии → DETACHED (в очередь на resume). Возвращает число снятых.
func (s *Scheduler) CancelServerTurns(server string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clk.Now()
	n := 0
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
		n++
	}
	return n
}

// MarkServerRemoving — сервер помечен на удаление (5.2, after_turns): новые
// ходы не выдаются; удаление завершится, когда активных ходов не останется.
func (s *Scheduler) MarkServerRemoving(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.serverRemoving[name] = true
	s.event(model.KindServerState, "", name, map[string]any{"server": name, "state": "REMOVING"})
}

// ServerRemoving — помечен ли сервер на удаление (для вида/веба).
func (s *Scheduler) ServerRemoving(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.serverRemoving[name]
}

// serverUsedLocked — активные ходы сервера (аренды) — вызывается с mu.
func (s *Scheduler) serverUsedLocked(name string) int {
	leases, _ := s.st.LeaseListActive()
	n := 0
	for _, l := range leases {
		if l.Server == name {
			n++
		}
	}
	return n
}

// tickServerRemoval — завершить удаление помеченных серверов, у которых нет
// активных ходов (W6, 5.2). Вызывается из Tick (s.mu уже держится); хук
// (удаление из БД/реестра) вызывается вне блокировки.
func (s *Scheduler) tickServerRemoval(now time.Time) {
	var idle []string
	for name := range s.serverRemoving {
		if s.serverUsedLocked(name) == 0 {
			idle = append(idle, name)
			delete(s.serverRemoving, name)
		}
	}
	hook := s.onServerIdle
	if len(idle) == 0 || hook == nil {
		return
	}
	s.mu.Unlock() // Tick отпустит через defer после re-lock
	for _, name := range idle {
		hook(name)
	}
	s.mu.Lock()
}

// SetExternal — внешняя нагрузка сервера (monitor, раздел 5 ТЗ):
// ext = max(0, running + waiting − inflight_gw(s)). EXTERNAL — после
// scheduler.external_confirm_sec, обратно — после того же интервала.
//
// v0.3.0 этап 3: external_occupies_slot=false (конфиг сервера) — внешняя
// нагрузка показывается на карточке, но не выводит слоты в EXTERNAL
// (extTarget = 0). По умолчанию (true) — занимает слоты, как и раньше.
func (s *Scheduler) SetExternal(name string, ext int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sv, ok := s.viewOf(name); ok && !sv.OccupiesSlot {
		ext = 0
	}
	s.extTarget[name] = ext
	s.tickExternal(s.clk.Now())
}

// Pause — пауза (runpilot pause): submit/resume-записи не выдаются; неявные
// аренды и held-запросы выдаются.
func (s *Scheduler) Pause(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = on
	// п.1: пауза планировщика переживает рестарт (meta.scheduler_paused).
	_ = s.st.SetSchedulerPaused(on)
	s.event(model.KindMode, "", "", map[string]any{"mode": string(model.ModePaused), "on": on})
}

// Mode — режим координатора (v2 раздел 3.1). Приоритет (W7): принудительный
// (ModeForced, стенд/тест) > EMERGENCY > SAFE_MODE > PAUSED > NORMAL.
func (s *Scheduler) Mode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.modeForced != "" {
		return s.modeForced
	}
	if s.mode == string(model.ModeEmergency) {
		return string(model.ModeEmergency)
	}
	if s.mode == string(model.ModeSafeMode) {
		return string(model.ModeSafeMode)
	}
	if s.paused {
		return string(model.ModePaused)
	}
	return string(model.ModeNormal)
}

// SetModeForced — принудительный режим (стенд/тесты). Пустая строка снимает
// принудительный режим (режим из safety-mode и паузы).
func (s *Scheduler) SetModeForced(m string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.modeForced = m
}

// LoadMode — режим безопасности из БД (meta.mode) при старте (6.2: EMERGENCY
// переживает рестарт; 6.4 — SAFE_MODE). Вызывается до Start.
func (s *Scheduler) LoadMode() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.st.Mode()
	if err != nil {
		return err
	}
	s.mode = m
	return nil
}

// SetEmergencyHook — хук аварийной остановки (W7 6.2): координатор зовёт
// gateway.CancelAll() для отмены идущих потоков к апстримам.
func (s *Scheduler) SetEmergencyHook(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.emergencyHook = fn
}

// SetOnStatus — п.6(c): хук пуша строки статуса координатор → узлы. Ставится
// после создания планировщика и пушера (serve.go). nil — пуш выключен.
func (s *Scheduler) SetOnStatus(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onStatus = fn
}

// grantsBlocked — не выдавать НОВЫХ аренд (6.2: EMERGENCY — никаких, вкл.
// неявные; 6.4: SAFE_MODE — нет новых, идущие обслуживаются).
func (s *Scheduler) grantsBlocked() bool {
	return s.mode == string(model.ModeEmergency) || s.mode == string(model.ModeSafeMode)
}

// --- Вспомогательные ---

func (s *Scheduler) notifyf(format string, args ...any) {
	// text-only уведомления (Э7: Telegram). Аргументы ОБЯЗАТЕЛЬНЫ для
	// форматирования: до фикса CRIT шёл с дословным «(%s)» и реальная
	// ошибка записи терялась (W9 доп-3b, репорт оператора).
	s.notify(fmt.Sprintf(format, args...))
}

func (s *Scheduler) sessionEvent(sess store.SessionRecord, ev model.SessionEvent, hold model.HoldReason) {
	to, err := model.NextSessionState(sess.State, ev)
	if err != nil {
		s.log.Warn("scheduler: недопустимый переход", "sid", sess.SID,
			"state", string(sess.State), "event", string(ev), "err", err)
		return
	}
	if err := s.st.SetSessionState(sess.SID, to, hold, s.clk.Now()); err != nil {
		s.log.Error("scheduler: состояние сессии", "sid", sess.SID, "err", err)
		return
	}
	s.event(model.KindSessionState, sess.SID, "", map[string]any{
		"from": string(sess.State), "to": string(to),
	})
	if to == model.SessionHold && hold != "" {
		s.event(model.KindHold, sess.SID, "", map[string]any{"reason": string(hold)})
	}
	// DETACHED: аренда снята в ходе — ставим в очередь (RESUME), чтобы при
	// свободном слоте планировщик ре-выдал (иначе стаит в «без слота»).
	// HOLD(APPROVAL_TIMEOUT): то же — ре-выдача, когда панель уйдёт из PROMPT.
	// QUEUED (v0.3.9: снята PENDING-аренда до старта): запись уже есть
	// (поставлена в очередь до выдачи); создаём RESUME, только если её
	// потеряли — иначе сессия висит в «очередь» без записи.
	if to == model.SessionDetached || to == model.SessionQueued ||
		(to == model.SessionHold && hold == model.HoldApprovalTimeout) {
		if _, err := s.st.QueueGet(sess.SID); err != nil {
			_ = s.st.QueueUpsert(model.QueueEntry{
				SID:        sess.SID,
				Class:      model.ClassRealtime,
				EnqueuedAt: s.clk.Now(),
				Constraint: model.Constraint{Kind: sess.ConstraintKind, Server: sess.ConstraintServer},
				Mode:       model.QueueModeResume,
			})
		}
	}
}

// event — запись события (приложение Б ТЗ). TS — свежий снимок часов; для
// событий из тика (LEASE_GRANT/LEASE_RELEASE) использовать eventAt, чтобы метка
// была из now тика (инвариант «один now на тик», Б).
func (s *Scheduler) event(kind, sid, server string, payload map[string]any) {
	data, _ := json.Marshal(payload)
	_ = s.st.EventRecord(model.Event{TS: s.clk.Now(), Kind: kind, SID: sid, Server: server, Payload: data})
}

// eventAt — как event, но с меткой now (для событий, издаваемых внутри тика).
func (s *Scheduler) eventAt(now time.Time, kind, sid, server string, payload map[string]any) {
	data, _ := json.Marshal(payload)
	_ = s.st.EventRecord(model.Event{TS: now, Kind: kind, SID: sid, Server: server, Payload: data})
}

// tickGoneLeases — самовосстановление: аренды PENDING/ACTIVE/RECOVERING у
// сессий GONE снимаются с причиной INCONSISTENT (сессия мертва, аренда — артефакт).
func (s *Scheduler) tickGoneLeases(now time.Time) {
	leases, err := s.st.LeaseListActive()
	if err != nil {
		s.log.Error("scheduler: tickGoneLeases: список аренд", "err", err)
		return
	}
	for _, l := range leases {
		sess, err := s.st.GetSession(l.SID)
		if err != nil {
			continue // сессия удалена — аренда тоже неактуальна
		}
		if sess.State != model.SessionGone {
			continue
		}
		if err := s.st.LeaseRelease(l.SID, model.ReleaseInconsistent, now); err != nil {
			s.log.Error("scheduler: tickGoneLeases: снятие аренды", "sid", l.SID, "err", err)
			continue
		}
		s.log.Info("scheduler: аренда снята (GONE сессия)", "sid", l.SID, "server", l.Server)
		s.eventAt(now, model.KindLeaseRelease, l.SID, l.Server, map[string]any{
			"reason": model.ReleaseInconsistent,
		})
	}
}
