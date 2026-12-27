// Package node — узловой демон runpilot (разделы 7, 11, 13, 14 ТЗ).
//
// Узел: сканер tmux-панелей, снимки управляемых панелей, WebSocket-канал
// к координатору (proto=1) и исполнение команд dispatch/send_keys/capture/
// set_status/set_summary. Узел запускает только tmux, ps и (Э6)
// nvidia-smi/rocm-smi через exec.Command без оболочки.
package node

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/detect"
	"runpilot/internal/proto"
	"runpilot/profiles"
)

// Node — узловой демон.
type Node struct {
	cfg      *config.Config
	prof     *profiles.Qwen
	regexps  detect.Regexps
	ex       Execer
	clk      clock.Clock
	log      *slog.Logger
	agentVer string
	// version/buildTimeUnix — версия и commit timestamp самого бинарника; для
	// защиты self-update (W12): та же версия → no-op, откат → только с
	// downgrade=true. Ставятся из cmd/runpilot (SetVersion/SetBuildTime).
	version       string
	buildTimeUnix int64

	snap *snapshotter
	cmd  *CommandRunner

	// unmanaged — UNMANAGED-панели (8.3 X1) по pane_id: для adopt socketFor
	// находит сокет панели (managed — в snap). Заполняется cycle каждый цикл.
	umMu      sync.Mutex
	unmanaged map[string]PaneInfo

	// projectRoots — из config (14.4); валидация каталогов spawn (13.2).
	roots   []string
	rootsMu sync.Mutex

	// gatewayURL — gateway_url координатора: единое правило «кодер вне
	// очереди» (ScanExternal). Инициализируется из config (встроенный узел —
	// точно; удалённый узел с минимальным конфигом — по умолчанию), обновляется
	// из KindConfig (координатор пушит реальное значение). Чтение/запись под gwMu.
	gatewayURL string
	gwMu       sync.Mutex

	// execRoots — EXEC-корни сессий (PID → {время старта, sid}) от координатора
	// (KindExecRoots): для единого правила «кодер вне очереди» (ScanExternal).
	// Чтение/запись под execRootsMu.
	execRoots   map[int]ExecRoot
	execRootsMu sync.Mutex

	// nodeToken — Bearer-токен узла для загрузки дистрибутива (14.2).
	nodeToken string
	// binPathOverride — путь бинарника узла (подмена в тестах self-update).
	binPathOverride string

	// sentExit — панели, по которым уже отправлен KindAgentExit (7.3 C1):
	// опцию @runpilot_exit снимает respawn, поэтому повтор не нужен (edge-trigger).
	sentExit map[string]bool

	// node_health (N9/N10, 14.4): период и последний снимок.
	healthIv   time.Duration
	lastHealth time.Time
	diskPath   string

	// captureFailCount — подряд неудачные capture-pane по paneID (v0.3.5).
	captureFailCount map[string]int

	// lastScans — статус сканирования каждого сокета последнего полного
	// списка (v0.3.68, ТЗ 1.6): socket → proto.SocketScan*. Узел старой
	// версии поле не шлёт; координатор по nil отсутствию панели не доверяет.
	scansMu   sync.Mutex
	lastScans map[string]string

	// rightsKick (v0.3.71, ТЗ 2.2): сигнал немедленной повторной проверки
	// прав исполнителя после отказа vllm/gpu-команды (RunRights). Буфер 1.
	rightsKick chan struct{}
}

// New — сборка узла из конфига и встроенного/override-профиля qwen.
func New(cfg *config.Config, prof *profiles.Qwen, ex Execer, clk clock.Clock, log *slog.Logger) (*Node, error) {
	re, err := prof.Regexps()
	if err != nil {
		return nil, err
	}
	// v0.3.2: node.tmux_bin — подмена пути к tmux (gpu-node: /usr/local/bin/tmux).
	ex = NewTmuxExecer(ex, cfg.Node.TmuxBin)
	n := &Node{
		cfg:      cfg,
		prof:     prof,
		regexps:  re,
		ex:       ex,
		clk:      clk,
		log:      log,
		agentVer: versionFromCmd(ctxBackground(), prof.VersionCmd),
		roots:    cfg.Node.ProjectRootsDefault,
		gatewayURL: cfg.Coordinator.GatewayURL,
		sentExit:   map[string]bool{},
		unmanaged: map[string]PaneInfo{},
		healthIv: time.Duration(cfg.Node.HealthIntervalSec) * time.Second,
		diskPath: defaultDiskPath(),
		captureFailCount: map[string]int{},
		lastScans:        map[string]string{},
		rightsKick:       make(chan struct{}, rightsKickBuf),
	}
	n.snap = newSnapshotter(clk, n.agentVer, time.Duration(cfg.Node.PulseIntervalSec)*time.Second)
	n.cmd = NewCommandRunner(ex, re, Profile{
		SubmitKeys:            []string{prof.SubmitKeys},
		CancelKeys:            []string{prof.CancelKeys},
		ResumeText:            prof.ResumeText,
		ApprovalOptions:       profileApprovalOptions(prof),
		CompressText:          prof.CompressText,
		QuitText:              prof.QuitText,
		PastePlaceholderRegex: prof.PastePlaceholderRegex,
		DialogKeys:            prof.DialogKeys,
		DialogRegex:           compileOptional(prof.DialogRegex),
		DialogSelectedRegex:   compileOptional(prof.DialogSelectedRegex),
	}, time.Duration(cfg.Dispatch.ResumeKeyDelayMS)*time.Millisecond)
	return n, nil
}

// ctxBackground — фон для разовых вызовов вне цикла (version_cmd).
func ctxBackground() context.Context { return context.Background() }

// compileOptional — regex или nil (пустая строка — nil; ошибка не возможна:
// профиль уже скомпилирован при загрузке).
func compileOptional(pattern string) *regexp.Regexp {
	if pattern == "" {
		return nil
	}
	re, _ := regexp.Compile(pattern)
	return re
}

// coderCommand — команда кодера: profiles.qwen.command из конфига узла
// (абсолютный путь, пишет install.sh), иначе command профиля (qwen.yaml).
func (n *Node) coderCommand() string {
	if n.cfg.Profiles.Qwen.Command != "" {
		return n.cfg.Profiles.Qwen.Command
	}
	return n.prof.Command
}

// AllSockets — все сканируемые сокеты: node.tmux_sockets + node.tests.socket
// (v0.3.5: тестовый сокет сканируется всегда, без ручного добавления в
// tmux_sockets).
func (n *Node) AllSockets() []string {
	out := make([]string, 0, len(n.cfg.Node.TmuxSockets)+1)
	seen := map[string]bool{}
	for _, s := range n.cfg.Node.TmuxSockets {
		out = append(out, s)
		seen[s] = true
	}
	if ts := n.cfg.Node.Tests.Socket; ts != "" && !seen[ts] {
		out = append(out, ts)
	}
	return out
}

// coderPATH — PATH кодера: каталог кодера (там же node из nvm) в начало
// текущего PATH. Только если команда — абсолютный путь; иначе "" (не менять).
func (n *Node) coderPATH() string {
	cmd := n.coderCommand()
	if cmd == "" || !filepath.IsAbs(cmd) {
		return ""
	}
	return filepath.Dir(cmd) + ":" + os.Getenv("PATH")
}

// coderEnv — env кодера: PATH = каталог кодера + текущий PATH. Без абсолютного
// пути — env не меняется (кодер берёт PATH tmux-сервера как есть).
// W13 этап 7: маршрут задан аргументами процесса (CoderArgsFromEnv: --auth-type
// openai, --model, --openai-base-url) — env OPENAI_MODEL подменяем не
// защищаем (qwen выбирает модель в порядке --model > settings.model.name >
// env, поэтому env игнорируется при заданном model.name).
func (n *Node) coderEnv(env map[string]string) map[string]string {
	if p := n.coderPATH(); p != "" {
		if env == nil {
			env = map[string]string{}
		}
		env["PATH"] = p
	}
	return env
}

// gatewayURLValue — текущий gateway_url (для ScanExternal); чтение под gwMu.
func (n *Node) gatewayURLValue() string {
	n.gwMu.Lock()
	defer n.gwMu.Unlock()
	return n.gatewayURL
}

// SetGatewayURL — принять gateway_url из KindConfig (координатор пушит
// реальное значение; удалённый узел с минимальным конфигом иначе бы видел
// дефолт 127.0.0.1).
func (n *Node) SetGatewayURL(u string) {
	if u == "" {
		return
	}
	n.gwMu.Lock()
	defer n.gwMu.Unlock()
	n.gatewayURL = u
}

// SetExecRoots — принять EXEC-корни от координатора (KindExecRoots): полная
// замена (PID → {время старта, sid}). Пустая карта = сброс (нет живых EXEC).
func (n *Node) SetExecRoots(roots map[int]ExecRoot) {
	n.execRootsMu.Lock()
	defer n.execRootsMu.Unlock()
	if roots == nil {
		roots = map[int]ExecRoot{}
	}
	n.execRoots = roots
}

// execRootsValue — текущая копия EXEC-корней (для ScanExternal).
func (n *Node) execRootsValue() map[int]ExecRoot {
	n.execRootsMu.Lock()
	defer n.execRootsMu.Unlock()
	out := make(map[int]ExecRoot, len(n.execRoots))
	for k, v := range n.execRoots {
		out[k] = v
	}
	return out
}

// reportDeadExecRoots — проверка живости EXEC-корней узла (PID + время старта):
// если PID исчез (ProcStartTime=0) или время старта не совпало (PID
// переиспользован другим процессом на этом хосте) — корень мёртв. Шлёт
// KindExecRootDead координатору (T17: слот свободен ≤ 3 с при scan=2с).
// Каждый цикл, пока корень в map; координатор идемпотентен (сверяет state).
func (n *Node) reportDeadExecRoots(send func(proto.Msg) error) {
	for pid, root := range n.execRootsValue() {
		if root.Starttime <= 0 {
			continue // нештатный корень без времени старта — не проверяем
		}
		if procStartTimeFn(pid) != root.Starttime {
			// Корень мёртв: убить процессы кодера (pgrp == PGID И
			// RUNPILOT_SID == sid в environ). Внучатый qwen (relaunch)
			// держит соединение со шлюзом — без kill FIN не придёт.
			killCoderGroup(root.PGID, root.SID)
			m := proto.New(proto.KindExecRootDead)
			m.SID = root.SID
			m.PID = pid
			if err := send(m); err != nil {
				return // не отправлено — повторим в следующем цикле
			}
		}
	}
}

// applyExecRoots — KindExecRoots: принять EXEC-корни (PID → {время старта,
// sid}). Fire-and-forget: ответ отбрасывается координатором (пустой CmdID).
func (n *Node) applyExecRoots(m proto.Msg) (*Reply, error) {
	roots := make(map[int]ExecRoot, len(m.ExecRoots))
	for _, r := range m.ExecRoots {
		roots[r.PID] = ExecRoot{Starttime: r.Starttime, SID: r.SID, PGID: r.PGID}
	}
	n.SetExecRoots(roots)
	return &Reply{CmdID: m.CmdID, Result: ResSent}, nil
}

// killCoderGroup — убить процессы кодера: pgrp == PGID И RUNPILOT_SID == sid
// в environ. Процессы без совпадения не трогаем (безопасность: не убиваем
// чужие процессы в той же группе).
func killCoderGroup(pgid int, sid string) {
	if pgid <= 0 || sid == "" {
		return
	}
	entries, err := os.ReadDir(procDir)
	if err != nil {
		return
	}
	targetEnv := "RUNPILOT_SID=" + sid
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		// pgrp из /proc/<pid>/stat: после «)» поля state,ppid,pgrp,…
		stat, err := os.ReadFile(procDir + "/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(stat)
		i := strings.LastIndexByte(s, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(s[i+1:])
		if len(f) < statFieldPgrp+1 {
			continue
		}
		pgrp, err := strconv.Atoi(f[statFieldPgrp])
		if err != nil || pgrp != pgid {
			continue
		}
		// RUNPILOT_SID из /proc/<pid>/environ (null-separated).
		env, err := os.ReadFile(procDir + "/" + e.Name() + "/environ")
		if err != nil {
			continue
		}
		if !hasEnvPair(env, targetEnv) {
			continue
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			slog.Default().Warn("node: killCoderGroup: kill", "pid", pid, "err", err)
		}
	}
}

// hasEnvPair — environ (null-separated KEY=VALUE) содержит точное совпадение.
func hasEnvPair(env []byte, pair string) bool {
	for _, p := range bytes.Split(env, []byte{0}) {
		if string(p) == pair {
			return true
		}
	}
	return false
}

// profileApprovalOptions — варианты подтверждения профиля → Profile узла.
func profileApprovalOptions(prof *profiles.Qwen) []ApprovalOption {
	out := make([]ApprovalOption, 0, len(prof.ApprovalOptions))
	for _, o := range prof.ApprovalOptions {
		out = append(out, ApprovalOption{ID: o.ID, Label: o.Label, Keys: o.Keys})
	}
	return out
}

// versionFromCmd — версия агента из version_cmd (последний токен вывода).
func versionFromCmd(ctx context.Context, versionCmd string) string {
	parts := strings.Fields(versionCmd)
	if len(parts) == 0 {
		return ""
	}
	out, err := exec.CommandContext(ctx, parts[0], parts[1:]...).Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return ""
	}
	return fields[len(fields)-1]
}

// HostIP — локальный адрес интерфейса, через который узел достаёт
// координатор (по нему координатор сверяет host_ip в hello, раздел 14 ТЗ).
func HostIP(remote string) string {
	conn, err := net.Dial("udp", remote)
	if err != nil {
		return ""
	}
	defer conn.Close()
	l, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		return ""
	}
	return l.IP.String()
}

// Run — главный цикл узла: сканер + снимки; send — отправка сообщений
// координатору. ctx отменяет узел.
func (n *Node) Run(ctx context.Context, send func(proto.Msg) error) error {
	iv := time.Duration(n.cfg.Node.ScanIntervalSec) * time.Second
	t := time.NewTicker(iv)
	defer t.Stop()

	// node_health сразу при старте (N9/N10, 14.4).
	n.lastHealth = n.clk.Now()
	n.sendHealth(ctx, send)

	// Первый цикл сразу (обнаружение ≤ scan_interval_sec, раздел 7 ТЗ).
	if err := n.cycle(ctx, send); err != nil {
		n.log.Warn("node: первый цикл: " + err.Error())
	}
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("node: остановлен: %w", ctx.Err())
		case <-t.C:
			if err := n.cycle(ctx, send); err != nil {
				n.log.Warn("node: цикл: " + err.Error())
			}
			n.maybeHealth(ctx, send)
		}
	}
}

// cycle — один цикл: list-panes + ps (один), снимки управляемых, внешние
// кодеры (8.2), отправка.
func (n *Node) cycle(ctx context.Context, send func(proto.Msg) error) error {
	panes, table, scans, err := ScanWithTable(ctx, n.ex, n.AllSockets(), n.prof.Cmdline())
	if err != nil {
		return err
	}
	// v0.3.68 (ТЗ 1.6): статусы сканирования сокетов — в LastScans (первый
	// полный список) и в дельту pane_gone ниже.
	n.setLastScans(scans)
	now := n.clk.Now()
	// панель → sid (managed: sid, unmanaged: "") для единого правила «кодер
	// вне очереди»: по потомству панели определяем, сессия ли процесс и какой sid.
	panePIDToSID := map[int]string{}
	seen := map[string]bool{}
	for _, p := range panes {
		if p.Dead {
			continue
		}
		panePIDToSID[p.PanePID] = p.SID
		if p.SID != "" {
			// 7.3 C1: кодер в панели завершился (@runpilot_exit не пусто).
			// v0.3.68 (ТЗ 1.3): до проверки Managed — панель с вышедшим
			// кодером (exec bash -l) уже не Managed, но KindAgentExit
			// обязан уйти координатору.
			n.reportAgentExit(p, send)
		}
		if p.SID != "" && p.Exit != "" {
			// v0.3.68 (ТЗ 1.3 строка 7): кодера нет, терминал жив — панель
			// остаётся в списке (UNKNOWN + маркер выхода): дельта pane_gone
			// не уходит, сверка не делает сессию GONE, координатор по
			// маркеру ставит HOLD(AGENT_EXITED).
			seen[p.PaneID] = true
			if pane, ok := n.snap.captureFailed(p, now); ok {
				if sendErr := send(proto.PaneOf(pane)); sendErr != nil {
					return sendErr
				}
			}
			continue
		}
		if !p.Managed() {
			continue
		}
		seen[p.PaneID] = true
		st, hash, input, err := capturePane(ctx, n.ex, n.regexps, p)
		if err != nil {
			// v0.3.5: capture-pane не удался — шлём State=UNKNOWN (а не
			// heartbeat со старым состоянием): координатор не диспетчеризирует
			// и не Enter'ит панель с неизвестным содержимым.
			// v0.3.6: после N подряд неудач узел дополнительно шлёт сигнал
			// CaptureFailed — координатор пишет событие capture_failed
			// (KindNotify) и уведомляет оператора (CAPTURE_FAILED).
			n.captureFailCount[p.PaneID]++
			n.log.Warn("node: capture-pane не удался",
				"pane", p.PaneID, "sid", p.SID, "socket", p.Socket,
				"err", err.Error(), "count", n.captureFailCount[p.PaneID])
			if pane, ok := n.snap.captureFailed(p, now); ok {
				// ТЗ v0.3.71 4.1: причина — на КАЖДОМ снимке-сбое
				// («снимок не получен»): координатор различает его с
				// «экраном не распознанным». Порог N подряд — только
				// для ERROR-лога узла; событие/уведомление координатор
				// считает сам (один раз на серию).
				pane.CaptureFailed = true
				pane.CaptureErr = err.Error()
				if n.captureFailCount[p.PaneID] == captureFailMax {
					n.log.Error("node: capture_failed (N подряд) → координатору",
						"pane", p.PaneID, "sid", p.SID, "node", n.cfg.Node.Host,
						"err", err.Error())
				}
				if sendErr := send(proto.PaneOf(pane)); sendErr != nil {
					return sendErr
				}
			}
			continue
		}
		// Успешный capture — сброс счётчика.
		delete(n.captureFailCount, p.PaneID)
		if pane, changed := n.snap.sync(p, st, hash, input, now); changed {
			// смена состояния — отправлено.
			if err := send(proto.PaneOf(pane)); err != nil {
				return err
			}
		} else if st != detect.Busy {
			// non-Busy (QUEUED/DISPATCHING): снимок каждый scan-цикл
			// (W13 этап 4) — иначе снимок устаревает (snapshot_max_age).
			if pane, ok := n.snap.heartbeat(p, now); ok {
				if err := send(proto.PaneOf(pane)); err != nil {
					return err
				}
			}
		} else if pane, ok := n.snap.pulse(p, now); ok {
			// Busy: пульс по периоду из конфига.
			if err := send(proto.PaneOf(pane)); err != nil {
				return err
			}
		}
	}
	// Панель исчезла (убили tmux-сессию, кодер закрыл окно): дельта
	// pane_gone координатору — снимок снимается, сессия ведётся в GONE
	// (N2/N3). Без дельты координатор знает о гибели панели только при
	// полном списке на hello (переподключении узла).
	// v0.3.68 (ТЗ 1.6): сокеты в состоянии «ошибка» — их панели сохранены:
	// pane_gone не отправляется, system-settings не удаляются (живость
	// панелей неизвестна — list-panes этого сокета не удался).
	errSock := n.errorSockets()
	for id := range n.snap.panes {
		if !seen[id] {
			if ps := n.snap.panes[id]; ps != nil && errSock[ps.info.Socket] {
				continue
			}
			if ps := n.snap.panes[id]; ps != nil && ps.info.SID != "" {
				gm := proto.New(proto.KindPaneGone)
				gm.PaneID, gm.SID = id, ps.info.SID
				if err := send(gm); err != nil {
					return err
				}
				// W15 этап 3: GONE → удалить per-сессии system-settings.json.
				n.deleteSystemSettings(ps.info.SID)
			}
			n.snap.forget(id)
			// v0.3.6: панель исчезла — сброс счётчика capture_failed (иначе
			// «призрачный» счётчик по убитой панели уйдёт за пределы captureFailMax).
			delete(n.captureFailCount, id)
		}
	}
	// UNMANAGED-панели (8.3 X1): кодер без @runpilot_sid — полный список каждого
	// цикла (включая пустой — координатор сверяет живое множество). Реестр
	// по pane_id держит и узел: adopt находит сокет панели (socketFor).
	unmanaged := []proto.UnmanagedPane{}
	umSet := make(map[string]PaneInfo, len(panes))
	osUser := OSUser()
	tmuxBin := n.cfg.Node.TmuxBin
	cmdlineRe := n.prof.Cmdline()
	for _, p := range panes {
		if p.Dead || !p.Match || p.SID != "" {
			continue
		}
		umSet[p.PaneID] = p
		// v0.3.68 (ТЗ 1.9): адрес шлюза кодера (sid — дефект 3: «Восстановить»
		// вместо adopt) и uuid из аргументов кодера (идентификатор
		// «Сохранить контекст», дефект 1).
		gs, rid := "", ""
		if coderPID := coderPIDInTable(table, p.PanePID, cmdlineRe); coderPID > 0 {
			gs = gatewaySIDFromURL(readOpenAIBaseURL(coderPID))
			rid = resumeIDFromArgs(table.args[coderPID])
		}
		unmanaged = append(unmanaged, proto.UnmanagedPane{
			PaneID: p.PaneID, Session: p.Session, Dir: p.Dir,
			Cmd: p.Command, Socket: p.Socket,
			// v0.3.8: окно/панель + удалённость cwd (readlink /proc/<pid>/cwd)
			// для команды «Подключиться снаружи» и кнопки «Завершить»;
			// os_user/tmux_bin — настройки узла для той же команды.
			Window: p.Window, PaneIndex: p.PaneIndex,
			CWDDeleted: cwdDeleted(p.PanePID),
			OsUser: osUser, TmuxBin: tmuxBin,
			GatewaySID: gs, ResumeID: rid,
		})
	}
	n.umMu.Lock()
	n.unmanaged = umSet
	n.umMu.Unlock()
	um := proto.New(proto.KindUnmanaged)
	um.Unmanaged = unmanaged
	if err := send(um); err != nil {
		return err
	}
	// Внешние кодеры вне очереди (8.2 ТЗ, единое правило CoderOutOfQueue):
	// полный список каждого цикла, включая пустой (как UNMANAGED выше) —
	// координатор сверяет живое множество и помечает исчезнувшие GONE.
	// Пустой список не отбрасываем: иначе «труп» после перезапуска кодера
	// оставался ACTIVE в БД вечно.
	ext := ScanExternal(table, panePIDToSID, n.prof.Cmdline(), n.gatewayURLValue(), readOpenAIBaseURL, n.execRootsValue(), readProcCwd, os.Geteuid())
	em := proto.New(proto.KindExternal)
	em.Externals = ext
	if err := send(em); err != nil {
		return err
	}
	// EXEC-корни: проверка живости (PID + starttime). Мёртвый корень без finish
	// (kill -9/падение) → KindExecRootDead: координатор снимает аренду (T17).
	n.reportDeadExecRoots(send)
	return nil
}

// reportAgentExit — 7.3 C1: управляемая панель с не-пустым @runpilot_exit — кодер
// завершился/убит. Шлёт KindAgentExit{sid, exit_code} координатору один раз
// (edge-trigger): опцию снимает respawn. exit_code > 128 — сигнал (код-128).
func (n *Node) reportAgentExit(p PaneInfo, send func(proto.Msg) error) {
	if p.Exit == "" {
		delete(n.sentExit, p.PaneID)
		return
	}
	if n.sentExit[p.PaneID] {
		return
	}
	code, _ := strconv.Atoi(p.Exit)
	m := proto.New(proto.KindAgentExit)
	m.SID = p.SID
	m.ExitCode = code
	if err := send(m); err != nil {
		return // не помечено — повторим в следующем цикле
	}
	n.sentExit[p.PaneID] = true
}

// Prefill — первичный скан до стартового «полного списка панелей» (KindPanes):
// наполняет снапшот управляемых панелей. Без него узел шлёт ПУСТОЙ список
// (цикл ещё не отработал), а координатор сверкой с БД помечает живые сессии
// GONE — ложная потеря на чистом рестарте (панель жива, а список пуст).
func (n *Node) Prefill(ctx context.Context) error {
	panes, _, scans, err := ScanWithTable(ctx, n.ex, n.AllSockets(), n.prof.Cmdline())
	if err != nil {
		return err
	}
	// v0.3.68 (ТЗ 1.6): статусы сканирования — в первый полный список (hello).
	n.setLastScans(scans)
	now := n.clk.Now()
	for _, p := range panes {
		if p.Dead {
			continue
		}
		// v0.3.68 (ТЗ 1.3 строка 7): кодера нет, терминал жив — панель в
		// первичном снимке (UNKNOWN + маркер выхода): иначе первый полный
		// список приходит уже без панели и сверка делает сессию GONE.
		if p.SID != "" && p.Exit != "" {
			n.snap.captureFailed(p, now)
			continue
		}
		if !p.Managed() {
			continue
		}
		st, hash, input, err := capturePane(ctx, n.ex, n.regexps, p)
		if err != nil {
			// v0.3.68 (ТЗ 1.6): панель без снимка входит в список с состоянием
			// UNKNOWN — иначе первый полный список приходит уже без панели и
			// сверка делает сессию GONE.
			n.snap.captureFailed(p, now)
			continue
		}
		n.snap.sync(p, st, hash, input, now)
	}
	return nil
}

// PaneList — полный список панелей последнего скана (сообщение panes).
func (n *Node) PaneList() []proto.Pane {
	var list []proto.Pane
	for _, ps := range n.snap.panes {
		list = append(list, paneMsg(ps.info, ps.state, ps.hash, ps.input, ps.sentAt, n.agentVer))
	}
	return list
}

// LastScans — копия статусов сканирования сокетов последнего полного списка
// (v0.3.68, ТЗ 1.6): socket → proto.SocketScan*. Уходит в KindPanes (hello
// WS-узла и стартовый список встроенного узла).
func (n *Node) LastScans() map[string]string {
	n.scansMu.Lock()
	defer n.scansMu.Unlock()
	out := make(map[string]string, len(n.lastScans))
	for k, v := range n.lastScans {
		out[k] = v
	}
	return out
}

// setLastScans — принять статусы сканирования сокета цикла или Prefill.
func (n *Node) setLastScans(scans map[string]string) {
	n.scansMu.Lock()
	defer n.scansMu.Unlock()
	n.lastScans = scans
}

// errorSockets — сокеты в состоянии «ошибка» последнего скана (v0.3.68,
// ТЗ 1.6): их панели сохранены, pane_gone по ним не отправляется.
func (n *Node) errorSockets() map[string]bool {
	n.scansMu.Lock()
	defer n.scansMu.Unlock()
	out := map[string]bool{}
	for s, st := range n.lastScans {
		if st == proto.SocketScanError {
			out[s] = true
		}
	}
	return out
}

// Handle — команда координатора. Узловые операции (spawn/list_dirs/update/
// uninstall/config/kill_process) работают без панели; kill_session/restore
// ищут панель сами (опрос настроенных сокетов, ops.go); respawn/
// release_pane получают сокет из последнего скана; остальное —
// в CommandRunner (dispatch/send_keys/capture/…).
func (n *Node) Handle(ctx context.Context, m proto.Msg) (*Reply, error) {
	switch m.Type {
	case proto.KindSpawn:
		return n.spawn(ctx, m)
	case proto.KindListDirs:
		return n.listDirs(ctx, m)
	case proto.KindCheckSettings:
		return n.checkSettings(ctx, m)
	case proto.KindUpdate:
		return n.update(ctx, m)
	case proto.KindUninstall:
		return n.uninstall(ctx, m)
	case proto.KindConfig:
		return n.config(ctx, m)
	case proto.KindExecRoots:
		return n.applyExecRoots(m)
	case proto.KindAdopt:
		return n.adopt(ctx, m)
	case proto.KindKillProcess:
		return n.killProcess(ctx, m)
	case proto.KindKillCoderPane:
		return n.killCoderPane(ctx, m)
	case proto.KindGPUPowerLimit:
		// Отказ команды — немедленная повторная проверка прав (ТЗ v0.3.71 2.2).
		rep, err := n.gpuPowerLimit(ctx, m)
		n.rightsKickOnFailure(rep)
		return rep, err
	case proto.KindVllmControl:
		rep, err := n.vllmControl(ctx, m)
		n.rightsKickOnFailure(rep)
		return rep, err
	case proto.KindTurnReport:
		return n.turnReport(ctx, m)
	case proto.KindReadReportFile:
		return n.readReportFile(ctx, m)
	case proto.KindKillSession:
		// kill_session ищет сокет сам (опрос настроенных сокетов, ops.go):
		// снимок узла отставал от tmux сразу после spawn, и kill уходил в
		// PANE_GONE без попытки — tmux-сессия выживала удаление (владелец
		// 2026-12-05). Остальные панельные команды работают по снимку.
		return n.killSession(ctx, m)
	case proto.KindRestore:
		// restore (ТЗ 1.8) ищет панель сам: по pane_id (socketFor) либо по
		// имени tmux-сессии опросом настроенных сокетов — PaneID пуст у
		// сессий до учёта pane_id (как kill_session, v0.3.65).
		socket, info, ok := n.restorePane(ctx, m)
		if !ok {
			return &Reply{CmdID: m.CmdID, Result: ResPaneGone}, nil
		}
		return n.restore(ctx, socket, info, m)
	case proto.KindRespawn, proto.KindReleasePane:
		socket, ok := n.socketFor(m.PaneID)
		if !ok {
			return &Reply{CmdID: m.CmdID, Result: ResPaneGone}, nil
		}
		switch m.Type {
		case proto.KindRespawn:
			return n.respawn(ctx, socket, m)
		case proto.KindReleasePane:
			return n.releasePane(ctx, socket, m)
		}
	}
	socket, ok := n.socketFor(m.PaneID)
	if !ok {
		return &Reply{CmdID: m.CmdID, Result: ResPaneGone}, nil
	}
	return n.cmd.HandleCommand(ctx, socket, m)
}

// HandleAndSend — команда координатора: обработать и отправить ответ через
// send (v2 раздел 2.5: встроенный узел использует это вместо WS-out).
func (n *Node) HandleAndSend(ctx context.Context, m proto.Msg, send func(proto.Msg) error) error {
	rep, err := n.Handle(ctx, m)
	if err != nil {
		return err
	}
	return send(rep.msg())
}

// socketFor — сокет панели: managed — по последнему скану (snap), unmanaged —
// из реестра (adopt, 8.3 X1). Реестр заполняет cycle; без него adopt всегда
// падал в PANE_GONE (unmanaged-панелей не было в snap).
func (n *Node) socketFor(paneID string) (string, bool) {
	if ps := n.snap.panes[paneID]; ps != nil {
		return ps.info.Socket, true
	}
	n.umMu.Lock()
	defer n.umMu.Unlock()
	if p, ok := n.unmanaged[paneID]; ok {
		return p.Socket, true
	}
	return "", false
}

// TmuxVersion — версия tmux (для hello).
func TmuxVersion(ctx context.Context, ex Execer) string {
	out, err := ex.Output(ctx, "tmux", "-V")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// OS — операционная система (для hello).
func OS() string { return runtime.GOOS }

// OSUser — пользователь ОС узла (user.Current). Идентичность узла =
// host:os_user (ТЗ: два узла с одним host и разными os_user сосуществуют).
func OSUser() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return u.Username
}

// Hostname — имя машины (для hello).
func Hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return h
}

// HostnameOrDefault — имя узла на этой машине: node.host из конфига, иначе
// os.Hostname. Единая функция для имени узла (hello/embedded) и host
// EXEC-сессии (runpilot exec) — чтобы корень пушился узлу с тем же именем.
func HostnameOrDefault(cfgHost string) string {
	if cfgHost != "" {
		return cfgHost
	}
	return Hostname()
}
