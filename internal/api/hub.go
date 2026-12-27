// Package api — API координатора (раздел 13 ТЗ).
//
// Э2: канал узла (WS proto=1), регистрация сессий (runpilot run) с коллизиями
// раздела 8, снимки панелей с received_at координатора, dispatch с
// измерением задержки. Шлюз и планировщик — Э3/Э4.
package api

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/store"

	"github.com/gorilla/websocket"
)

// PaneInfo — снимок панели, известный координатору.
// ReceivedAt ставит координатор по часам координатора (строгое правило ТЗ).
type PaneInfo struct {
	Pane       proto.Pane
	Host       string
	ReceivedAt time.Time
}

// Age — возраст снимка по received_at.
func (p *PaneInfo) Age(now time.Time) time.Duration { return now.Sub(p.ReceivedAt) }

// NodeConn — транспорт команды «координатор → узел» (hub.Dispatch):
// WS-соединение (реальный узел) или внутренний канал (встроенный узел,
// v2 раздел 2.5). *websocket.Conn удовлетворяет интерфейсу.
type NodeConn interface {
	WriteJSON(v any) error
	WriteControl(messageType int, data []byte, deadline time.Time) error
}

// lockedNodeConn — WS-соединение узла с мьютексом записи: команды (WriteJSON)
// и кадры PTY (writeBinary) не пишутся параллельно — gorilla/websocket
// допускает одного писателя. WriteControl (ping) безопасен и без мьютекса.
type lockedNodeConn struct {
	*websocket.Conn
	wmu sync.Mutex
}

// WriteJSON реализует NodeConn под мьютексом записи.
func (c *lockedNodeConn) WriteJSON(v any) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.Conn.WriteJSON(v)
}

// NodeInfo — узел, подключённый к координатору.
type NodeInfo struct {
	Host        string
	// OsUser — пользователь ОС узла. Идентичность узла = host:os_user:
	// два узла с одним host и разными os_user сосуществуют.
	OsUser      string
	HostIP      string
	RUNPILOTVersion  string
	TmuxVersion string
	// TmuxBin — путь к tmux-бинарнику узла (hello, node.tmux_bin): веб строит
	// команду «Подключиться снаружи» с этим бинарником.
	TmuxBin string
	OS          string
	Sockets     []string
	// TestDirs — разрешённые каталоги тестовых сессий узла (hello).
	TestDirs    []string
	// GpuServer — gpu_server узла (hello, node.gpu_server): имя GPU-сервера,
	// который узел обслуживает. По нему координатор выбирает узла-исполнителя
	// vllm-команд сервера (ТЗ v0.3.68 3.2).
	GpuServer   string
	Conn        NodeConn
}

// ID — идентичность узла: host:os_user (ТЗ «запуск сессий на узле выбранного
// пользователя»). Пустой OsUser (старые узлы) → host.
func (n *NodeInfo) ID() string {
	if n.OsUser == "" {
		return n.Host
	}
	return n.Host + ":" + n.OsUser
}

// NodesWithGPUServer — подключённые узлы, у которых gpu_server равен name,
// по возрастанию nodeID (детерминизм выбора). Основа маршрутизации vllm-
// команд и обнаружения дублей gpu_server (ТЗ v0.3.68 3.2).
func (h *Hub) NodesWithGPUServer(name string) []*NodeInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []*NodeInfo
	for _, n := range h.nodes {
		if n.GpuServer == name {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID() < out[j].ID() })
	return out
}

// GPUInfo — телеметрия GPU от узла (раздел 10 ТЗ): карты сервера
// по последнему сообщению gpu.
type GPUInfo struct {
	Server string
	Host   string
	Cards  []proto.GPUCard
	At     time.Time
}

// ProxyLoadInfo — нагрузка локального прокси узла (v0.3.0 этап 3 / v0.3.1):
// InFlight — vllm:num_requests_running, External — vllm:num_requests_waiting,
// Tenants — «последние клиенты» из access.log. По последнему сообщению
// proxy_load; At — время приёма координатором.
type ProxyLoadInfo struct {
	Server   string
	InFlight int
	External int
	Tenants  []string
	At       time.Time
}

// ModelStateInfo — состояние модели сервера по факту (v0.3.68, ТЗ 2.3):
// Fact — LOADED/LOADING/UNLOADED/UNKNOWN, Node — узел-исполнитель, который
// сообщил факт (строка «Исполнитель», ТЗ 2.6), Detail — пояснение для
// страницы сервера (в том числе текст ошибки docker при UNKNOWN). At —
// время приёма координатором.
//
// Факт НЕ снимается при обрыве узла: состояние сервера от него не зависит
// критично (пауза и MODEL_OFF переживают обрыв — ТЗ 2.2), а узел
// переподключится и сообщит заново.
type ModelStateInfo struct {
	Server string
	Node   string
	Fact   model.ModelFact
	Detail string
	At     time.Time
}

// RightsInfo — права исполнителя, сообщённые узлом (v0.3.71, ТЗ 2.2):
// Node — сообщивший узел, Missing — недостающие права (имена node.Right*),
// Detail — пояснение по каждой проверке, Reasons — причина отказа по каждому
// праву (ТЗ 3.4), Sudoers — готовая строка sudoers для недостающих sudo-прав
// (ТЗ 2.3), At — время приёма координатором.
//
// Результат НЕ снимается при обрыве узла: узел-исполнитель проверит права
// снова при переподключении; последний известный результат нужен doctor и
// дедупликации уведомлений (одно уведомление — только при смене результата).
type RightsInfo struct {
	Node    string
	Missing []string
	Detail  string
	Reasons map[string]string
	Sudoers string
	At      time.Time
}

// equalRights — два результата прав совпадают (для дедупликации уведомления).
func equalRights(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// NodeHealthView — здоровье узла (N9/N10, 14.4): проблемы, расхождение часов
// с координатором, место на диске, версия qwen — для страницы узла и [WARN].
type NodeHealthView struct {
	Host        string    `json:"host"`
	Problems    []string  `json:"problems,omitempty"`
	TimeSkewMS  int64     `json:"time_skew_ms,omitempty"`
	DiskFreeMB  int       `json:"disk_free_mb,omitempty"`
	QwenVersion string    `json:"qwen_version,omitempty"`
	At          time.Time `json:"at"`
}

// Hub — реестр узлов, снимков панелей, GPU-телеметрии и ожидателей reply.
// Панели ключуются model.PaneKey (узел + tmux pane_id): голый pane_id
// уникален только в пределах tmux-сервера, а у каждого узла свой сервер.
type Hub struct {
	clk clock.Clock

	mu        sync.Mutex
	nodes     map[string]*NodeInfo             // host:os_user → узел
	panes     map[model.PaneKey]*PaneInfo      // ключ панели → снимок
	bySID     map[string]model.PaneKey         // sid → ключ панели
	replies   map[string]chan proto.Msg        // cmd_id → канал ответа
	gpus      map[string]*GPUInfo              // server → последняя телеметрия
	proxyLoads map[string]*ProxyLoadInfo       // server → нагрузка прокси (v0.3.0)
	proxyNode  map[string]string               // server → nodeID (кто шлёт proxy_load)
	modelStates map[string]*ModelStateInfo      // server → состояние модели по факту (v0.3.68)
	rights      map[string]*RightsInfo          // node → права исполнителя (v0.3.71, ТЗ 2.2)
	unmanaged map[model.PaneKey]*PaneInfo      // ключ панели → отцепленная панель (узел удалён, J7)
	// unmanagedLive — живые UNMANAGED-панели по узлам (8.3 X1): полный
	// список каждого цикла узла; в отличие от unmanaged (J7) узлы онлайн.
	unmanagedLive map[string][]proto.UnmanagedPane
	healths   map[string]*NodeHealthView // host → node_health (N9/N10)
	// nodeGen — поколение соединения узла (v0.3.68, ТЗ 1.4): nodeID →
	// поколение текущего соединения. Register увеличивает; завершающие
	// действия (снятие с учёта, панели, NodeLost, external, auto-SLEEPING)
	// выполняет только текущее поколение — старое соединение, закрывшись
	// позже, не снимает с учёта уже переподключившийся узел.
	nodeGen map[string]int64
	// finMu — мьютекс завершения на узел (ТЗ 1.4): завершение старого
	// соединения и регистрация нового взаимоисключаются — Register
	// нового узла ждёт, пока завершение предыдущего не закончит.
	finMu map[string]*sync.Mutex
	cmdSeq    int
}

// NewHub создаёт hub.
func NewHub(clk clock.Clock) *Hub {
	return &Hub{
		clk:             clk,
		nodes:           map[string]*NodeInfo{},
		panes:           map[model.PaneKey]*PaneInfo{},
		bySID:           map[string]model.PaneKey{},
		replies:         map[string]chan proto.Msg{},
		gpus:            map[string]*GPUInfo{},
		proxyLoads:      map[string]*ProxyLoadInfo{},
		proxyNode:       map[string]string{},
		modelStates:     map[string]*ModelStateInfo{},
		rights:          map[string]*RightsInfo{},
		unmanaged:       map[model.PaneKey]*PaneInfo{},
		unmanagedLive:   map[string][]proto.UnmanagedPane{},
		healths:         map[string]*NodeHealthView{},
		nodeGen:         map[string]int64{},
		finMu:           map[string]*sync.Mutex{},
	}
}

// SetNodeHealth — node_health узла (N9/N10): сохраняет снимок здоровья.
func (h *Hub) SetNodeHealth(nodeID string, v NodeHealthView) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v.Host = nodeID
	v.At = h.clk.Now()
	h.healths[nodeID] = &v
}

// NodeHealth — последнее node_health узла.
func (h *Hub) NodeHealth(nodeID string) (NodeHealthView, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.healths[nodeID]
	if !ok {
		return NodeHealthView{}, false
	}
	cp := *v
	cp.Problems = append([]string(nil), v.Problems...)
	return cp, true
}

// SetGPU — сообщение gpu узла (раздел 10 ТЗ): server → карты.
func (h *Hub) SetGPU(server, host string, cards []proto.GPUCard) {
	if server == "" || len(cards) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.gpus[server] = &GPUInfo{Server: server, Host: host, Cards: cards, At: h.clk.Now()}
}

// GPU — последняя телеметрия сервера.
func (h *Hub) GPU(server string) (GPUInfo, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	g, ok := h.gpus[server]
	if !ok {
		return GPUInfo{}, false
	}
	cp := *g
	cp.Cards = append([]proto.GPUCard(nil), g.Cards...)
	return cp, true
}

// SetProxyLoad — proxy_load узла (v0.3.0 этап 3 / v0.3.1): server →
// InFlight + External + Tenants. nodeID — идентичность узла (host:os_user),
// шлющего сообщение; сохраняется в proxyNode для auto-SLEEPING при
// отключении узла.
func (h *Hub) SetProxyLoad(nodeID, server string, inFlight, external int, tenants []string) {
	if server == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.proxyLoads[server] = &ProxyLoadInfo{
		Server:   server,
		InFlight: inFlight,
		External: external,
		Tenants:  append([]string(nil), tenants...),
		At:       h.clk.Now(),
	}
	if nodeID != "" {
		h.proxyNode[server] = nodeID
	}
}

// DropProxyLoadOfNode — снять proxy_load всех серверов, чей прокси шёл
// через этот узел. Возвращает имена серверов (для auto-SLEEPING).
func (h *Hub) DropProxyLoadOfNode(nodeID string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var removed []string
	for srv, nID := range h.proxyNode {
		if nID == nodeID {
			delete(h.proxyLoads, srv)
			delete(h.proxyNode, srv)
			removed = append(removed, srv)
		}
	}
	return removed
}

// ProxyLoad — последняя нагрузка прокси сервера.
func (h *Hub) ProxyLoad(server string) (ProxyLoadInfo, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.proxyLoads[server]
	if !ok {
		return ProxyLoadInfo{}, false
	}
	cp := *v
	cp.Tenants = append([]string(nil), v.Tenants...)
	return cp, true
}

// SetModelState — сообщение model_fact узла (v0.3.68, ТЗ 2.3): server →
// состояние модели по факту; node — узел-исполнитель (строка «Исполнитель»,
// ТЗ 2.6). Возвращает ПРЕЖДНОЕ состояние модели сервера ("" — факта
// координатор ещё не видел): по смене факта вызывающий определяет, загрузка
// это или выгрузка.
func (h *Hub) SetModelState(server, node string, fact model.ModelFact, detail string) model.ModelFact {
	if server == "" {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	prev := model.ModelFact("")
	if old, ok := h.modelStates[server]; ok {
		prev = old.Fact
	}
	h.modelStates[server] = &ModelStateInfo{
		Server: server, Node: node, Fact: fact, Detail: detail, At: h.clk.Now(),
	}
	return prev
}

// ModelState — последнее состояние модели сервера по факту.
func (h *Hub) ModelState(server string) (ModelStateInfo, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.modelStates[server]
	if !ok {
		return ModelStateInfo{}, false
	}
	return *v, true
}

// SetExecutorRights — сообщение executor_rights узла (v0.3.71, ТЗ 2.2):
// nodeID → результат проверки прав исполнителя. Возвращает ПРЕЖДНИЙ
// результат (nil — координатор ещё не видел): по смене результата вызывающий
// дедуплицирует уведомление (ТЗ 2.3: «повтор — только после изменения
// результата»).
func (h *Hub) SetExecutorRights(nodeID string, missing []string, detail, sudoers string, reasons map[string]string) *RightsInfo {
	if nodeID == "" {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var prev *RightsInfo
	if old, ok := h.rights[nodeID]; ok {
		prev = old
	}
	h.rights[nodeID] = &RightsInfo{
		Node: nodeID, Missing: missing, Detail: detail,
		Reasons: reasons, Sudoers: sudoers, At: h.clk.Now(),
	}
	return prev
}

// ExecutorRights — последний известный результат прав узла-исполнителя
// (doctor, карточка сервера).
func (h *Hub) ExecutorRights(nodeID string) (RightsInfo, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.rights[nodeID]
	if !ok {
		return RightsInfo{}, false
	}
	return *v, true
}

// NewCmdID — уникальный идентификатор команды.
func (h *Hub) NewCmdID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cmdSeq++
	return fmt.Sprintf("c%d-%d", time.Now().UnixNano(), h.cmdSeq)
}

// Register — узел прошёл hello. Ключ реестра — идентичность узла (host:os_user).
// Возвращает поколение соединения (v0.3.68, ТЗ 1.4): регистрация нового
// соединения закрывает предыдущее — старое соединение, закрывшись позже,
// завершающих действий не выполняет (FinishConnection сверяет поколение).
// Регистрация ждёт завершения предыдущего соединения (finMu) — снимки и
// NodeLost старого не накладываются на новую регистрацию.
func (h *Hub) Register(info *NodeInfo) int64 {
	id := info.ID()
	fin := h.finLock(id)
	fin.Lock()
	defer fin.Unlock()
	h.mu.Lock()
	h.nodeGen[id]++
	gen := h.nodeGen[id]
	old := h.nodes[id]
	h.nodes[id] = info
	h.mu.Unlock()
	// Предыдущее соединение закрыть (горутина: Close пишет кадр и может
	// блокироваться; внутренний транспорт без Close — встроенный узел —
	// не трогаем).
	if old != nil && old.Conn != nil && old.Conn != info.Conn {
		if c, ok := old.Conn.(interface{ Close() error }); ok {
			go func() { _ = c.Close() }()
		}
	}
	return gen
}

// finLock — мьютекс завершения на узел (создаётся под h.mu; ТЗ 1.4).
func (h *Hub) finLock(nodeID string) *sync.Mutex {
	h.mu.Lock()
	defer h.mu.Unlock()
	m, ok := h.finMu[nodeID]
	if !ok {
		m = &sync.Mutex{}
		h.finMu[nodeID] = m
	}
	return m
}

// FinishConnection — завершающие действия отключившегося соединения
// (v0.3.68, ТЗ 1.4): снимает узел с учёта, только если поколение текущее —
// старое соединение, закрывшись позже, не снимает с учёта уже
// переподключившийся узел. Возвращает мьютекс завершения, ЗАХВАЧЕННЫЙ
// вызывающим (разблокировать defer'ом): оставшиеся завершающие действия
// (панели, NodeLost, external, auto-SLEEPING) должны закончиться раньше
// регистрации нового соединения этого узла. nil — соединение устарело.
func (h *Hub) FinishConnection(nodeID string, gen int64) *sync.Mutex {
	fin := h.finLock(nodeID)
	fin.Lock()
	h.mu.Lock()
	if h.nodeGen[nodeID] != gen {
		h.mu.Unlock()
		fin.Unlock()
		return nil
	}
	delete(h.nodes, nodeID)
	delete(h.unmanagedLive, nodeID)
	h.mu.Unlock()
	return fin
}

// Unregister — узел отключился: его снимки панелей остаются (стареют по
// received_at), узла в реестре больше нет. Живые UNMANAGED-панели
// очищаем (стали неживыми; придут снова при переподключении).
func (h *Hub) Unregister(nodeID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.nodes, nodeID)
	delete(h.unmanagedLive, nodeID)
}

// Registered — узел уже в реестре (N7: конфликт имени хоста).
func (h *Hub) Registered(nodeID string) (NodeInfo, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n, ok := h.nodes[nodeID]
	if !ok {
		return NodeInfo{}, false
	}
	cp := *n
	return cp, true
}

// HasHost — есть ли в реестре узел с данным host (любой os_user). Для N7:
// конфликт имени хоста (реестр ключируется по host:os_user).
func (h *Hub) HasHost(host string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, n := range h.nodes {
		if n.Host == host {
			return true
		}
	}
	return false
}

// DetachHost — узел удалён: его панели становятся UNMANAGED (кодеры живут в
// tmux, runpilot больше не управляет — J7). SID снимается, снимок сохраняется.
func (h *Hub) DetachHost(nodeID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, p := range h.panes {
		if p.Host != nodeID {
			continue
		}
		up := *p
		up.Pane.SID = ""
		up.Pane.State = string(model.PaneUnmanaged)
		h.unmanaged[id] = &up
		delete(h.panes, id)
		for s, k := range h.bySID {
			if k == id {
				delete(h.bySID, s)
			}
		}
	}
	delete(h.unmanagedLive, nodeID)
}

// UnmanagedCount — число отцепленных панелей узла.
func (h *Hub) UnmanagedCount(nodeID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, p := range h.unmanaged {
		if p.Host == nodeID {
			n++
		}
	}
	return n
}

// UnmanagedOfHost — отцепленные панели узла (для UI).
func (h *Hub) UnmanagedOfHost(nodeID string) []PaneInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []PaneInfo
	for _, p := range h.unmanaged {
		if p.Host == nodeID {
			out = append(out, *p)
		}
	}
	return out
}

// SetPanes — полный список панелей узла (сообщение panes). nodeID —
// идентичность узла (host:os_user), берётся из аутентифицированного соединения.
func (h *Hub) SetPanes(nodeID string, list []proto.Pane) {
	now := h.clk.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range list {
		if p.SID == "" {
			continue
		}
		k := model.PaneKeyOf(nodeID, p.PaneID)
		h.panes[k] = &PaneInfo{Pane: p, Host: nodeID, ReceivedAt: now}
		h.bySID[p.SID] = k
	}
}

// SetPane — один снимок (сообщение pane). nodeID — идентичность узла.
func (h *Hub) SetPane(nodeID string, p proto.Pane) {
	if p.SID == "" {
		return
	}
	now := h.clk.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	k := model.PaneKeyOf(nodeID, p.PaneID)
	h.panes[k] = &PaneInfo{Pane: p, Host: nodeID, ReceivedAt: now}
	h.bySID[p.SID] = k
}

// Pane — снимок панели по ключу.
func (h *Hub) Pane(key model.PaneKey) (*PaneInfo, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p, ok := h.panes[key]
	return p, ok
}

// PanesOfHost — все снимки панелей узла (diff для PaneGone, Э4). nodeID —
// идентичность узла (host:os_user).
func (h *Hub) PanesOfHost(nodeID string) []PaneInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []PaneInfo
	for _, p := range h.panes {
		if p.Host == nodeID {
			out = append(out, *p)
		}
	}
	return out
}

// DropPanesOfHost — панели узла, исчезнувшие из полного нового списка:
// убрать их снимки, вернуть их sids (PaneGone, Э4). newIDs — голые pane_id
// из полного скана узла.
func (h *Hub) DropPanesOfHost(nodeID string, newIDs map[string]bool) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var sids []string
	for k, p := range h.panes {
		if p.Host != nodeID || newIDs[p.Pane.PaneID] {
			continue
		}
		if p.Pane.SID != "" {
			sids = append(sids, p.Pane.SID)
		}
		delete(h.panes, k)
		for s, pk := range h.bySID {
			if pk == k {
				delete(h.bySID, s)
			}
		}
	}
	return sids
}

// MarkUnmanaged — C10: панели, у которых снят @runpilot_sid. Ранее управляемая
// панель (SID) в новом скане без SID → сессия ведётся в GONE (PaneGone),
// панель — UNMANAGED. Возвращает такие SID.
func (h *Hub) MarkUnmanaged(nodeID string, list []proto.Pane) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	unmanagedNow := map[string]bool{}
	for _, p := range list {
		if p.SID == "" {
			unmanagedNow[p.PaneID] = true
		}
	}
	var sids []string
	for k, p := range h.panes {
		if p.Host != nodeID || !unmanagedNow[p.Pane.PaneID] || p.Pane.SID == "" {
			continue
		}
		sids = append(sids, p.Pane.SID)
		delete(h.panes, k)
		for s, pk := range h.bySID {
			if pk == k {
				delete(h.bySID, s)
			}
		}
	}
	return sids
}

// DropPane — снять снимок панели (pane_gone / удаление узла): вернуть SID,
// если панель была управляемой.
func (h *Hub) DropPane(key model.PaneKey) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var sid string
	if p, ok := h.panes[key]; ok {
		sid = p.Pane.SID
		delete(h.panes, key)
	}
	for s, k := range h.bySID {
		if k == key {
			delete(h.bySID, s)
		}
	}
	return sid
}

// SetUnmanaged — полный список UNMANAGED-панелей узла (8.3 X1): живое
// множество заменяется (пустой список очищает — панель стала управляемой
// или умерла). Ключ — идентичность узла (host:os_user).
func (h *Hub) SetUnmanaged(nodeID string, list []proto.UnmanagedPane) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.unmanagedLive[nodeID] = list
}

// Unmanaged — живые UNMANAGED-панели всех узлов (для /state и карточек
// «Вне runpilot» в вебе).
func (h *Hub) Unmanaged() []UnmanagedView {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []UnmanagedView
	for host, list := range h.unmanagedLive {
		for _, p := range list {
			out = append(out, UnmanagedView{UnmanagedPane: p, Host: host})
		}
	}
	return out
}

// UnmanagedView — UNMANAGED-панель с узлом (для /state). Host = идентичность
// узла (host:os_user). Ignored — панель скрыта правилом «Скрыть» (node+session):
// веб ведёт её в свёрнутый список «Скрыте».
type UnmanagedView struct {
	proto.UnmanagedPane
	Host    string `json:"host"`
	Ignored bool   `json:"ignored,omitempty"`
}

// AllPanes — все снимки панелей всех узлов (для пуша статусов, п.6c).
func (h *Hub) AllPanes() []PaneInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]PaneInfo, 0, len(h.panes))
	for _, p := range h.panes {
		out = append(out, *p)
	}
	return out
}

// PushPane — fire-and-forget команда панели (через её узел) БЕЗ ожидания
// reply (set_status/set_summary, п.6c: ответ не нужен). Ошибка — узел/панель
// недоступны (вызывающий логгирует; узел переподключится и попросит заново).
func (h *Hub) PushPane(key model.PaneKey, m proto.Msg) error {
	h.mu.Lock()
	info, ok := h.panes[key]
	host := ""
	if ok {
		host = info.Host
	}
	node, okNode := h.nodes[host]
	h.mu.Unlock()
	if !ok || !okNode || node.Conn == nil {
		return fmt.Errorf("hub: панель %s/%s или узел недоступны", key.Node, key.Pane)
	}
	return node.Conn.WriteJSON(m)
}

// PushToNode — fire-and-forget сообщение узлу по идентичности (host:os_user)
// БЕЗ ожидания reply (EXEC-корни, KindExecRoots) — по модели PushPane.
// Ошибка — узел недоступен. Reply узла отбрасывается координатором (пустой CmdID).
func (h *Hub) PushToNode(nodeID string, m proto.Msg) error {
	h.mu.Lock()
	node, ok := h.nodes[nodeID]
	h.mu.Unlock()
	if !ok || node.Conn == nil {
		return fmt.Errorf("hub: узел %s недоступен", nodeID)
	}
	return node.Conn.WriteJSON(m)
}

// PaneBySID — снимок панели сессии.
func (h *Hub) PaneBySID(sid string) (*PaneInfo, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	id, ok := h.bySID[sid]
	if !ok {
		return nil, false
	}
	p, ok := h.panes[id]
	return p, ok
}

// Node — узел по идентичности (host:os_user).
func (h *Hub) Node(nodeID string) (*NodeInfo, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n, ok := h.nodes[nodeID]
	return n, ok
}

// Nodes — список узлов.
func (h *Hub) Nodes() []NodeInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]NodeInfo, 0, len(h.nodes))
	for _, n := range h.nodes {
		cp := *n
		cp.Conn = nil
		out = append(out, cp)
	}
	return out
}

// WaitReply — канал ответа на cmd_id (вызывается ДО отправки команды).
func (h *Hub) WaitReply(cmdID string) <-chan proto.Msg {
	ch := make(chan proto.Msg, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.replies[cmdID] = ch
	return ch
}

// DeliverReply — reply от узла.
func (h *Hub) DeliverReply(m proto.Msg) {
	h.mu.Lock()
	ch := h.replies[m.CmdID]
	delete(h.replies, m.CmdID)
	h.mu.Unlock()
	if ch != nil {
		ch <- m
	}
}

// Dispatch — отправить команду dispatch узлу и дождаться reply
// (таймаут dispatch.node_reply_timeout_sec держит вызывающий). key — ключ
// панели (узел + tmux pane_id); m.PaneID — голый tmux pane_id для узла.
func (h *Hub) Dispatch(ctx context.Context, key model.PaneKey, m proto.Msg) (proto.Msg, error) {
	h.mu.Lock()
	info, ok := h.panes[key]
	host := ""
	if ok {
		host = info.Host
	}
	node, okNode := h.nodes[host]
	h.mu.Unlock()
	if !ok || !okNode || node.Conn == nil {
		return proto.Msg{}, fmt.Errorf("hub: панель %s/%s или узел недоступны", key.Node, key.Pane)
	}
	m.CmdID = h.NewCmdID()
	wait := h.WaitReply(m.CmdID)
	if err := node.Conn.WriteJSON(m); err != nil {
		h.mu.Lock()
		delete(h.replies, m.CmdID)
		h.mu.Unlock()
		return proto.Msg{}, fmt.Errorf("hub: отправка dispatch: %w", err)
	}
	select {
	case r := <-wait:
		return r, nil
	case <-ctx.Done():
		return proto.Msg{}, ctx.Err()
	}
}

// DispatchToNode — команда узлу по идентичности (host:os_user; spawn/
// list_dirs/update/uninstall/config — не зависят от панели, раздел 13.2/14.2 v2).
// Ответ приходит как KindReply и доставляется в WaitReply.
func (h *Hub) DispatchToNode(ctx context.Context, nodeID string, m proto.Msg) (proto.Msg, error) {
	h.mu.Lock()
	node, ok := h.nodes[nodeID]
	h.mu.Unlock()
	if !ok || node.Conn == nil {
		return proto.Msg{}, fmt.Errorf("hub: узел %s недоступен", nodeID)
	}
	m.CmdID = h.NewCmdID()
	wait := h.WaitReply(m.CmdID)
	if err := node.Conn.WriteJSON(m); err != nil {
		h.mu.Lock()
		delete(h.replies, m.CmdID)
		h.mu.Unlock()
		return proto.Msg{}, fmt.Errorf("hub: отправка узлу %s: %w", nodeID, err)
	}
	select {
	case r := <-wait:
		return r, nil
	case <-ctx.Done():
		return proto.Msg{}, ctx.Err()
	}
}

// Sessions — для GET /api/v1/state (Э2: минимальный срез; v2: mode).
type State struct {
	Mode      string                `json:"mode"`
	Sessions  []store.SessionRecord `json:"sessions"`
	Panes     []PaneInfo            `json:"panes"`
	Nodes     []NodeInfo            `json:"nodes"`
	Unmanaged []UnmanagedView       `json:"unmanaged,omitempty"` // 8.3 X1
}

// State — текущее состояние координатора.
func (h *Hub) State(sessions []store.SessionRecord) State {
	h.mu.Lock()
	panes := make([]PaneInfo, 0, len(h.panes))
	for _, p := range h.panes {
		panes = append(panes, *p)
	}
	nodes := make([]NodeInfo, 0, len(h.nodes))
	for _, n := range h.nodes {
		cp := *n
		cp.Conn = nil
		nodes = append(nodes, cp)
	}
	unmanaged := h.unmanagedAll()
	h.mu.Unlock()
	return State{Sessions: sessions, Panes: panes, Nodes: nodes, Unmanaged: unmanaged}
}

// unmanagedAll — живые UNMANAGED-панели всех узлов (вызывать под h.mu).
func (h *Hub) unmanagedAll() []UnmanagedView {
	var out []UnmanagedView
	for host, list := range h.unmanagedLive {
		for _, p := range list {
			out = append(out, UnmanagedView{UnmanagedPane: p, Host: host})
		}
	}
	return out
}

// PaneStates — состояния панелей (для статусных строк, Э4/Э5). Ключ —
// «узел/pane_id».
func (h *Hub) PaneStates() map[string]model.PaneState {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string]model.PaneState{}
	for k, p := range h.panes {
		out[k.Node+"/"+k.Pane] = model.PaneState(p.Pane.State)
	}
	return out
}

// StartPinger — периодические WS ping-кадры всем подключённым узлам
// (раздел 13 ТЗ: узел автоматически отвечает pong). Ошибка записи —
// WARN: само соединение обрывается, read-цикл узла/координатора
// разобьётся и переподключится.
func (h *Hub) StartPinger(ctx context.Context, log *slog.Logger) {
	t := time.NewTicker(nodePingInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.pingAll(log)
		}
	}
}

func (h *Hub) pingAll(log *slog.Logger) {
	h.mu.Lock()
	nodes := make([]*NodeInfo, 0, len(h.nodes))
	for _, n := range h.nodes {
		nodes = append(nodes, n)
	}
	h.mu.Unlock()
	deadline := time.Now().Add(pingWriteDeadlineSec * time.Second)
	for _, n := range nodes {
		if err := n.Conn.WriteControl(websocket.PingMessage, nil, deadline); err != nil {
			log.Warn("api: ping: отправка не удалась", "host", n.Host, "err", err)
		}
	}
}
