package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	runpilotweb "runpilot"
	"runpilot/internal/api"
	"runpilot/internal/backup"
	"runpilot/internal/browser"
	"runpilot/internal/clock"
	"runpilot/internal/gateway"
	"runpilot/internal/logx"
	"runpilot/internal/model"
	"runpilot/internal/monitor"
	"runpilot/internal/notify"
	"runpilot/internal/scheduler"
	"runpilot/internal/store"
	"runpilot/internal/texts"
	"runpilot/internal/web"
	"runpilot/profiles"
)

// httpService — HTTP-слушатель координатора (web/api/gateway) для штатной
// остановки (раздел 14, K1).
type httpService struct {
	name string
	ln   net.Listener
	srv  *http.Server
}

// newHTTPServer — http.Server сервисов координатора (web/api/шлюз).
// ReadTimeout = 0: шлюз удерживает генерирующий запрос молча до
// gateway.hold_max_sec (без байта к клиенту) — клиент на это время не шлёт
// байты; таймаут чтения оборвал бы удержание. WriteTimeout = 0: длинные
// SSE-потоки (раздел 6 ТЗ). readHeader — ReadHeaderTimeout (шлюз — из
// gateway.read_header_timeout_sec, web/api — 0).
func newHTTPServer(h http.Handler, readHeader time.Duration) *http.Server {
	return &http.Server{Handler: h, ReadTimeout: 0, WriteTimeout: 0, ReadHeaderTimeout: readHeader}
}

// shutdownServices — штатная остановка (K1: SIGTERM): Shutdown всех
// HTTP-серверов в пределах grace; активные SSE/запросы дочитываются,
// новые подключения не принимаются. Возвращает true, если останов штатная.
func shutdownServices(services []httpService, grace time.Duration, log *slog.Logger) {
	sctx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	for _, s := range services {
		if err := s.srv.Shutdown(sctx); err != nil {
			log.Warn("serve: shutdown " + s.name + ": " + err.Error())
		}
	}
}

// newServeCmd — координатор: API (канал узла WS proto=1, runpilot run,
// state) + шлюз gateway_port (Э3). Планировщик — Э4.
func newServeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Координатор runpilot (API, канал узла, шлюз; планировщик — Э4)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := cfg.ValidateBind(); err != nil {
				return err
			}
			// v2 раздел 2.1/16: веб — только петлевой; пустой/короткий токен
			// запрещён (локальный режим удалён).
			if err := cfg.ValidateWeb(); err != nil {
				return err
			}
			if err := cfg.ValidateToken(os.Getenv(cfg.Coordinator.TokenEnv)); err != nil {
				return err
			}
			logWriter := io.Writer(os.Stderr)
			var logCloser io.Closer
			if cfg.Log.Path != "" {
				logPath, err := expandPath(cfg.Log.Path)
				if err != nil {
					return fmt.Errorf("log.path: %w", err)
				}
				rw, err := logx.NewRotateWriter(logPath,
					int64(cfg.Log.MaxMB)*logx.MiB, cfg.Log.Backups)
				if err != nil {
					return fmt.Errorf("log: %w", err)
				}
				logWriter = rw
				logCloser = rw
			}
			enrich := logx.NewSessEnrich(slog.NewJSONHandler(logWriter, &slog.HandlerOptions{Level: slog.LevelInfo}))
			log := slog.New(enrich)
			defer logCloser.Close()
			dbPath, err := cfg.DBPath()
			if err != nil {
				return err
			}
			clk := clock.NewReal()
			// v2 (K6, раздел 2.1): quick_check перед открытием БД. Повреждена —
			// старт отклонён, [CRIT] в журнал + путь к последней копии.
			if _, serr := os.Stat(dbPath); serr == nil {
				if err := backup.QuickCheck(dbPath); err != nil {
					log.Error("runpilot: [CRIT] БД повреждена", "err", err.Error())
					if b, berr := backup.Latest(dbPath); berr == nil {
						log.Error("runpilot: восстановление из копии", "backup", b, "cmd", "runpilot restore "+b)
					}
					return fmt.Errorf("serve: БД повреждена: %w", err)
				}
			}
			// v2 раздел 4.8: первый старт переносит рабочие секции и серверы
			// из config.yaml в БД (копии файлов, откат при ошибке; второй
			// запуск — no-op). Конфиг переписывается в bootstrap-форму.
			if mig, err := store.MigrateFromYAML(dbPath, resolvedPath, versionInfo.Version, clk); err != nil {
				return fmt.Errorf("serve: миграция настроек: %w", err)
			} else if !mig.Skipped {
				log.Info("serve: настройки перенесены из YAML в БД",
					"keys", mig.MigratedKeys,
					"db_backup", mig.DBBackup, "cfg_backup", mig.ConfigBackup)
			}
			// v2 (раздел 6.6): копия БД перед миграцией схемы.
			if cur, exists, err := store.SchemaVersionOf(dbPath); err == nil && exists && cur < store.LatestMigrationVersion() {
				if b, berr := backup.PreMigrationBackup(dbPath, versionInfo.Version, clk.Now()); berr == nil && b != "" {
					log.Info("serve: копия БД перед миграцией", "backup", b)
				}
			}
			st, err := store.Open(dbPath)
			if err != nil {
				return err
			}
			enrich.SetStore(st)
			defer func() { _ = st.Close() }()
			// v2 раздел 4: рабочие настройки — слой БД поверх defaults;
			// серверы — из таблицы server (если в БД есть).
			if err := st.LoadWorkingInto(cfg); err != nil {
				return fmt.Errorf("serve: настройки из БД: %w", err)
			}
			// v0.3.10 (п.4): рабочие значения Telegram (токен из env, цель,
			// допущенные user_id) сеются в БД один раз (idempotent).
			if seeded, err := st.SeedTelegramWorking(cfg, clk.Now()); err != nil {
				return fmt.Errorf("serve: seed настроек Telegram: %w", err)
			} else if seeded {
				log.Info("serve: рабочие значения Telegram перенесены в БД (миграция)")
			}
			if servers, err := st.ListServers(); err != nil {
				return fmt.Errorf("serve: серверы из БД: %w", err)
			} else if len(servers) > 0 {
				cfg.Servers = servers
			}
			// Инварианты на эффективном конфиге (defaults + DB overrides).
			// Нарушение → код выхода 2.
			if err := cfg.Validate(); err != nil {
				log.Error("serve: нарушение инварианта эффективного конфига", "err", err.Error())
				os.Exit(exitConfigError)
			}
			hub := api.NewHub(clk)
			srv := api.NewServer(cfg, st, hub, clk, log)
			srv.SetVersion(versionInfo.Version)
			srv.SetBuildTime(buildTimeUnix)
			// v2 раздел 2.1: веб-слушатель — те же маршруты /api/v1/*,
			// cookie-аутентификация + CSRF (отдельной логики данных нет).
			webSrv := web.New(cfg, st, srv.Routes(), clk, log)
			webSrv.SetToken(os.Getenv(cfg.Coordinator.TokenEnv))
			webSrv.SetVersion(versionInfo.Version)
			// Подключение узла (14.2): /enroll/<token>/… публично и на вебе
			// (curl -fsSL … | bash с чистой машины не имеет cookie веба).
			webSrv.SetEnrollHandler(srv.EnrollHandler())
			if webFS, err := runpilotweb.FS(); err == nil {
				webSrv.SetStaticFS(webFS)
			}
			// Живой просмотр вкладки (ТЗ Relay §8): /web/ws/browser/view?tab=.
			webSrv.SetBrowserViewHandler(srv.BrowserViewWS)

			// Шлюз (раздел 6 ТЗ): WriteTimeout = 0 — длинные SSE-потоки.
			gw, err := gateway.NewGateway(cfg, st, clk, log)
			if err != nil {
				return fmt.Errorf("serve: шлюз: %w", err)
			}
			// v2 (S11): ключ обязателен (key_env задан), но переменная пуста в
			// окружении службы — [CRIT] + сервер не годится (KEY_MISSING).
			for _, sv := range gw.Servers().All() {
				if sv.State() != model.ServerKeyMissing {
					continue
				}
				env := sv.Cfg.Upstreams.OpenAI.KeyEnv
				log.Error("runpilot: [CRIT] сервер " + sv.Cfg.Name + ": переменная " + env +
					" не задана — добавьте `export " + env + "=…` в ~/.config/runpilot/secrets.env")
			}

			// Планировщик (раздел 5 ТЗ): адаптеры + хуки шлюза.
			prof, err := profiles.LoadQwen()
			if err != nil {
				return fmt.Errorf("serve: профиль: %w", err)
			}
			// Планировщик → монитор (раздел 10 ТЗ): health-серии +
			// метрики vLLM + ext; GPU-телеметрия — в hub (KindGPU).
			srvs := &gwServers{gw: gw.Servers(), hub: hub}
			sch := scheduler.New(scheduler.Options{
				Cfg:        cfg,
				Store:      st,
				Clk:        clk,
				Servers:    srvs,
				Panes:      &hubPanes{h: hub},
				Dispatch:   hub.Dispatch,
				ResumeText: prof.ResumeText,
				CancelKeys: []string{prof.CancelKeys},
				Notify:     func(text string) { log.Info("runpilot: " + text) },
				Wake:       gw.Wake,
				// v0.3.9 (п.2.2): сторож закрывает удержанный запрос (503 +
				// Retry-After), если выдача аренды не удалась за тик.
				HeldClose: gw.CloseHeldWatchdog,
				Log:       log,
				// v2 раздел 4.4: рабочие настройки пере-read'ятся из БД на
				// каждом тике (изменения действуют со следующего тика).
				Reload: func() error { return st.LoadWorkingInto(cfg) },
				// W6 (5.2): сервер, помеченный на удаление, стал свободен.
				OnServerIdle: srv.FinalizeServerRemoval,
			})
			mon := monitor.New(cfg, clk, monitor.HTTPFetcher(), sch,
				gw.Servers(), gw, log)
			srvs.mon = mon // после обоих: List() вызывается только в рантайме
			// v2 (S7/S8): наблюдение моделей — monitor → шлюз (сравнение,
			// SERVER_MODEL_CHANGED / MODEL_PROBLEM).
			mon.SetModelObserver(gateway.NewModelWatch(gw, clk))
			// item 3: наблюдение контекста — monitor → координатор (min по
			// серверам → msg.ContextWindow → qwen contextWindowSize).
			ctxObs := &ctxObserver{}
			mon.SetContextObserver(ctxObs)
			srv.SetMinContextWindow(ctxObs.Min)
			srvs.ctx = ctxObs // W15: max_model_len на карточке сервера
			// v2 (S4/S5): отказы OOM/ENGINE_DEAD — шлюз → монитор (окно
			// отказов + карантин); SERVER_FAULT → журнал.
			gw.SetFaultReporter(mon)
			mon.SetEventSink(faultEventSink{st: st, clk: clk})
			// K4: место на диске БД (каждые monitor.disk_check_sec).
			mon.SetDiskPath(dbPath)
			gw.SetRequestHook(sch.RequestTick)
			gw.Servers().OnChange(sch.ServerState)
			srv.SetScheduler(sch)
			// GONE → отмена идущих запросов sid + аренда после inflight(sid)=0.
			srv.SetGateway(gw)
			// ТЗ Relay §8: менеджер Xvfb+Chrome связей. Запускается по требованию
			// (открытие вкладки / relay check), останавливается при shutdown.
			br := browser.New(cfg.Browser, log, clk)
			srv.SetBrowser(br)
			// П.6(c): пуш строки статуса (set_status/set_summary) координатор
			// → узлы. Источник текста — планировщик (HeldStatus/SummaryText);
			// триггер — планировщик зовёт OnStatus после тика и смены состояния
			// сервера; переподключение узла → handleNodeWS: ResendHost.
			statusPusher := api.NewStatusPusher(hub, sch, log)
			srv.SetStatusPusher(statusPusher)
			// EXEC-корни (KindExecRoots): правило «кодер вне очереди». По тiku
			// (безопасная сетка) + по событию create/finish (jobs.go) + при
			// подключении узла (handleNodeWS/embedded → ExecRootsResend).
			execRootsPusher := api.NewExecRootsPusher(hub, st, log)
			srv.SetExecRootsPusher(execRootsPusher)
			sch.SetOnStatus(func() {
				statusPusher.PushAll()
				execRootsPusher.PushAll()
			})
			srv.SetMonitor(mon)
			srv.SetProfile(prof)
			srv.SetServerReg(gw.Servers())
			// W7 (6.2): аварийная остановка отменяет идущие потоки шлюза;
			// режим безопасности (EMERGENCY/SAFE_MODE) восстанавливается из
			// БД (переживает рестарт).
			sch.SetEmergencyHook(gw.CancelAll)
			if err := sch.LoadMode(); err != nil {
				log.Warn("serve: чтение режима из БД: " + err.Error())
			}
			// W7 (K6): ошибка записи в БД → SAFE_MODE (6.4).
			sch.ArmWriteErrorHook()
			// W7 (6.5): аварийное завершение координатора (kill -9/OOM) —
			// идущие ходы LOST → RESUME. До Start (без конкурентных тиков).
			if lost, err := sch.RecoverFromCrash(); err != nil {
				log.Warn("serve: восстановление после простоя: " + err.Error())
			} else if lost > 0 {
				log.Warn("serve: восстановление: " + strconv.Itoa(lost) + " ходов LOST → RESUME")
			}
			// п.7: удерживающие записи (held_request=true) после рестарта —
			// соединение клиента обрвано, удержание невозможно → resume
			// (enqueued_at сохранён). На каждом старте, независимо от габ-а.
			if held, err := sch.RecoverHeldOnStartup(); err != nil {
				log.Warn("serve: восстановление удержания: " + err.Error())
			} else if held > 0 {
				log.Warn("serve: восстановление: " + strconv.Itoa(held) + " удержаний → resume")
			}
			// v0.3.68 (ТЗ 2.2): «Пауза» заменяет DRAINING — состояние меняет
			// только монитор; маршрут /drain и команда CLI ставят паузу.
			// Пауза переживает рестарт (operator_state server_paused).
			srv.SetServerDrain(func(name string, on bool) error {
				state, found := mon.Pause(name, on)
				if !found {
					return &api.DrainNotReached{Reason: "сервер не найден"}
				}
				// Запрошенное состояние достигнуто только при переходе:
				// on=true — сервер в «Пауза», on=false — сервер «Работает»
				// (из MODEL_OFF/SLEEPING/QUARANTINED пауза — no-op).
				// v0.3.71 ТЗ 3.3: недостижимое состояние — 409 с причиной.
				reached := (on && state == model.ServerPaused) ||
					(!on && state == model.ServerUp)
				if !reached {
					return &api.DrainNotReached{Reason: "запрошенное состояние не достигнуто: сервер в состоянии «" +
						texts.ServerLabel(string(state)) + "»"}
				}
				// Персист в обе стороны (как pauseServer, v0.3.64): снятая
				// пауза не должна возвращаться рестартом координатора.
				return st.SetOperatorState(name, store.OperatorStateServerPaused, on)
			})
			// v0.3.68 (ТЗ 2.2/2.3): MODEL_OFF/UP по факту модели — тоже через
			// монитор (единственный источник состояния сервера).
			srv.SetServerModelOff(func(name string, loaded bool) {
				mon.ModelLoaded(name, loaded)
			})
			// п.1: восстановить операторские состояния (пауза сервера,
			// drain узла, пауза планировщика) из БД. После LoadMode/Recover
			// (активных аренд нет) и до Start.
			paused, n := sch.RestoreOperatorStates()
			// v0.3.64: пауза сервера применяется через монитор — health-
			// автомат должен встать в PAUSED (прилипающее состояние:
			// пробы его не меняют), иначе первая же неудачная проба уронит
			// сервер в DOWN и TG снова начнёт напоминать о «DOWN» у
			// оператора, который сам поставил сервер на паузу.
			for _, name := range paused {
				mon.Pause(name, true)
			}
			if len(paused)+len(n) > 0 {
				log.Info("serve: восстановлены операторские состояния: server-paused "+strconv.Itoa(len(paused))+
					", node-drain "+strconv.Itoa(len(n)))
			}

			var (
				mu       sync.Mutex
				services []httpService
			)
			add := func(s httpService) {
				mu.Lock()
				services = append(services, s)
				mu.Unlock()
			}
			snapshot := func() []httpService {
				mu.Lock()
				defer mu.Unlock()
				out := make([]httpService, len(services))
				copy(out, services)
				return out
			}
			// ReadTimeout/WriteTimeout = 0: шлюз удерживает запрос молча до
			// hold_max_sec; длинные SSE-потоки (раздел 6 ТЗ).
			newHTTP := func(name string, ln net.Listener, h http.Handler, readHeader time.Duration) httpService {
				return httpService{name, ln, newHTTPServer(h, readHeader)}
			}

			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			errCh := make(chan error, serveErrChanLen)

			// Веб: петлевой (web.bind проверен петлевым) — сразу доступен.
			webAddr := net.JoinHostPort(cfg.Web.Bind, strconv.Itoa(cfg.Web.Port))
			webLn, err := net.Listen("tcp", webAddr)
			if err != nil {
				return fmt.Errorf("serve: web listen %s: %w", webAddr, err)
			}
			webSvc := newHTTP("web", webLn, webSrv.Handler(), 0)
			add(webSvc)
			log.Info("serve: слушает", "role", "web", "addr", webLn.Addr().String())
			go func() {
				if err := webSvc.srv.Serve(webLn); err != nil && err != http.ErrServerClosed {
					errCh <- fmt.Errorf("web: %w", err)
				}
			}()

			// API и шлюз: coordinator.bind может появиться с задержкой (v2 2.3) —
			// повтор привязки с интервалом bind_retry_sec; веб при этом отвечает.
			bindRetry := time.Duration(cfg.Coordinator.BindRetrySec) * time.Second
			retryServe := func(name string, port int, h http.Handler, readHeader time.Duration) {
				addr := net.JoinHostPort(cfg.Coordinator.Bind, strconv.Itoa(port))
				ln, err := web.ListenWithRetry(ctx, addr, bindRetry, log)
				if err != nil {
					errCh <- fmt.Errorf("serve: %s listen %s: %w", name, addr, err)
					return
				}
				s := newHTTP(name, ln, h, readHeader)
				add(s)
				log.Info("serve: слушает", "role", name, "addr", ln.Addr().String())
				if err := s.srv.Serve(ln); err != nil && err != http.ErrServerClosed {
					errCh <- fmt.Errorf("%s: %w", name, err)
				}
			}
			go retryServe("api", cfg.Coordinator.APIPort, srv.Handler(), 0)
			// Шлюз: ReadHeaderTimeout из gateway.read_header_timeout_sec (W15).
			go retryServe("gateway", cfg.Coordinator.GatewayPort, gw.Handler(),
				time.Duration(cfg.Gateway.ReadHeaderTimeoutSec)*time.Second)

			// v0.3.68 (ТЗ 1.5): рестарт координатора — узлы с живыми сессиями,
			// не подключившиеся с момента старта, считаются отсутствующими с
			// этого момента; их сессии проходят 1.2 (tickNodeLost →
			// HOLD(NODE_LOST)) и 1.3 (NodeReturn при возврате). До Start —
			// момент старта = сейчас; подключившиеся узлы снимает NodeSeen.
			sch.MarkAbsentFromStartup()
			sch.Start(ctx)
			// W7 (6.5): «сердцебиение» — meta.last_alive_at каждые heartbeat_sec
			// (простой при старте → восстановление раздела 6.5).
			go heartbeatLoop(ctx, st, clk,
				time.Duration(cfg.Coordinator.HeartbeatSec)*time.Second, log)
			go mon.Run(ctx)              // Э6: health + /metrics + ext
			go hub.StartPinger(ctx, log) // Э6: ping координатор→узел
			go srv.RetentionLoop(ctx)    // retention.*: очистка хранилища (раздел 14)
			// v0.3.0 Этап 1: Telegram-форум (канал уведомлений). v0.3.10:
			// токен — из БД (секретная настройка) или env; настройки
			// перечитываются без рестарта. Токен не задан — деградирует до
			// логирования (веб покажет «не задан»).
			forum := notify.NewForum(st, srv.Executor(),
				cfg.Notify.Telegram.BotTokenEnv, cfg.Web.PublicURL, clk, log)
			srv.SetNotifyTest(forum.TestMessage) // Настройки → Уведомления → тест
			srv.SetNotifyForum(forum)            // v0.3.10: статус/проверки/«Найти чаты»
			go forum.Run(ctx)
			// v2 2.5: встроённый узел (embedded_node=true) — сессии хоста
			// координатора видны без отдельного runpilot-node (внутренний транспорт).
			if cfg.Coordinator.EmbeddedNode {
				go embeddedNode(ctx, srv, hub, cfg, prof, clk, log)
			}
			log.Info("serve: координатор запущен", "version", versionInfo.Version)

			select {
			case <-ctx.Done():
				// Штатная остановка (K1: SIGTERM): grace по shutdown_grace_sec.
				shutdownServices(snapshot(),
					time.Duration(cfg.Coordinator.ShutdownGraceSec)*time.Second, log)
				br.Stop()
				log.Info("serve: остановлен")
				return nil
			case err := <-errCh:
				return fmt.Errorf("serve: %w", err)
			}
		},
	}
}

// gwServers — scheduler.Servers поверх gateway.Servers (Э4) + метрики
// монитора и GPU-телеметрия hub (Э6).
type gwServers struct {
	gw  *gateway.Servers
	mon *monitor.Monitor
	hub *api.Hub
	ctx *ctxObserver // W15: max_model_len по серверам
}

func (a *gwServers) List() []scheduler.ServerView {
	all := a.gw.All()
	out := make([]scheduler.ServerView, 0, len(all))
	for _, s := range all {
		v := scheduler.ServerView{
			Name:            s.Cfg.Name,
			Priority:        s.Cfg.Priority,
			Slots:           s.Cfg.Slots,
			Accept:          s.Cfg.Accept,
			State:           s.State(),
			InputModalities: s.Cfg.InputModalities,
			ModelAliases:    s.Cfg.ModelAliases,
			OccupiesSlot:    s.Cfg.OccupiesSlot(),
		}
		if a.ctx != nil {
			v.MaxModelLen = a.ctx.Len(s.Cfg.Name)
		}
		if a.mon != nil {
			sm := a.mon.Sample(s.Cfg.Name)
			v.Running, v.Waiting, v.KV, v.GenTokS, v.Ext, v.Missing =
				sm.Running, sm.Waiting, sm.KV, sm.GenTokS, sm.Ext, sm.Missing
		}
		if a.hub != nil {
			if g, ok := a.hub.GPU(s.Cfg.Name); ok {
				v.GPUCards = g.Cards
				maxUtil := g.Cards[0].UtilPercent
				var power int
				for _, c := range g.Cards {
					if c.UtilPercent > maxUtil {
						maxUtil = c.UtilPercent
					}
					power += c.PowerW
				}
				u := maxUtil
				v.GPUPct = &u
				v.Power = &power
			}
		}
		out = append(out, v)
	}
	return out
}

// hubPanes — scheduler.PaneSource поверх api.Hub (Э4).
type hubPanes struct{ h *api.Hub }

func (a *hubPanes) PaneBySID(sid string) (scheduler.PaneSnap, bool) {
	p, ok := a.h.PaneBySID(sid)
	if !ok {
		return scheduler.PaneSnap{}, false
	}
	return toSnap(p), true
}

func (a *hubPanes) PaneByPaneID(key model.PaneKey) (scheduler.PaneSnap, bool) {
	p, ok := a.h.Pane(key)
	if !ok {
		return scheduler.PaneSnap{}, false
	}
	return toSnap(p), true
}

func toSnap(p *api.PaneInfo) scheduler.PaneSnap {
	return scheduler.PaneSnap{
		PaneID:     p.Pane.PaneID,
		SID:        p.Pane.SID,
		State:      model.PaneState(p.Pane.State),
		Hash:       p.Pane.Hash,
		InputEmpty: p.Pane.InputEmpty,
		ReceivedAt: p.ReceivedAt,
		Host:       p.Host,
	}
}

// ctxObserver — item 3: наблюдатель контекста модели (monitor.ContextObserver).
// На каждом успешном GET /v1/models монитор сообщает max_model_len настроенной
// модели сервера. Держим последнее известное значение по каждому серверу и
// отдаём минимум по всем (>0) — именно меньший из доступных контекстов
// объявляется Qwen Code (чтобы не обещать лишнего).
type ctxObserver struct {
	mu     sync.Mutex
	byName map[string]int
}

// OnModelContext — max_model_len настроенной модели сервера.
func (o *ctxObserver) OnModelContext(name string, maxModelLen int) {
	if maxModelLen <= 0 {
		return
	}
	o.mu.Lock()
	if o.byName == nil {
		o.byName = map[string]int{}
	}
	o.byName[name] = maxModelLen
	o.mu.Unlock()
}

// Min — наименьший известный max_model_len по серверам (0 — ещё неизвестен).
func (o *ctxObserver) Min() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	min := 0
	for _, v := range o.byName {
		if v > 0 && (min == 0 || v < min) {
			min = v
		}
	}
	return min
}

// Len — известный max_model_len конкретного сервера (0 — ещё неизвестен;
// W15: показывается на карточке сервера).
func (o *ctxObserver) Len(name string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.byName[name]
}

// heartbeatLoop — W7 (6.5): meta.last_alive_at каждые interval (монотонные
// часы internal/clock). При старте интервал [last_alive_at, now] > heartbeat
// даёт простой после аварийного завершения → восстановление 6.5.
func heartbeatLoop(ctx context.Context, st *store.Store, clk clock.Clock,
	interval time.Duration, log *slog.Logger) {
	if interval <= 0 {
		interval = time.Second
	}
	_ = st.SetLastAliveAt(clk.Now())
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := st.SetLastAliveAt(clk.Now()); err != nil {
				log.Warn("serve: heartbeat: " + err.Error())
			}
		}
	}
}

// faultEventSink — v2 (S4/S5): запись SERVER_FAULT (журнал) при переходе
// сервера в карантин. Реализует monitor.EventSink.
type faultEventSink struct {
	st  *store.Store
	clk clock.Clock
}

func (f faultEventSink) RecordServerFault(name string, fc model.FaultClass, count int) {
	payload, _ := json.Marshal(map[string]any{"class": string(fc), "count": count})
	_ = f.st.EventRecord(model.Event{
		TS: f.clk.Now(), Kind: model.KindServerFault, Server: name, Payload: payload,
	})
}

// expandPath — ~ → $HOME.
func expandPath(p string) (string, error) {
	if len(p) > 0 && p[0] == '~' {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, p[twoArgs:]), nil
	}
	return p, nil
}
