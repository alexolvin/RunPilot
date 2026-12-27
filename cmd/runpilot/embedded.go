package main

// Встроенный узел хоста координатора (v2 раздел 2.5): тот же цикл runpilot-node
// (node.New + node.Run + node.RunGPU), но транспорт внутренний — снимки и
// команды ходят напрямую в api.Hub, без WS. Сессии хоста координатора видны
// в панели без отдельного сервиса runpilot-node.

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"runpilot/internal/api"
	"runpilot/internal/clock"
	"runpilot/internal/config"
	"runpilot/internal/node"
	"runpilot/internal/proto"
	"runpilot/profiles"
)

// memConn — внутренний транспорт команды «координатор → узел»: hub.Dispatch
// пишет proto.Msg через WriteJSON, он уходит в канал; reply — через send()
// обратно в hub (ApplyNodeMsg → DeliverReply). Удовлетворяет api.NodeConn.
type memConn struct {
	cmds chan proto.Msg
	done <-chan struct{}
}

func (c *memConn) WriteJSON(v any) error {
	m, ok := v.(proto.Msg)
	if !ok {
		return fmt.Errorf("memConn: ожидаю proto.Msg, а не %T", v)
	}
	select {
	case c.cmds <- m:
		return nil
	case <-c.done:
		return context.Canceled
	}
}

// WriteControl — WS-пинг координатора (hub.StartPinger); для внутреннего
// транспорта не нужен read deadline — ничего не делаем.
func (c *memConn) WriteControl(messageType int, data []byte, deadline time.Time) error {
	return nil
}

// embeddedNode — запускает встроённый узел: регистрация в hub + полный
// список панелей + цикл node.Run (снимки) + цикл команд + GPU. Завершается
// по отмене ctx.
func embeddedNode(ctx context.Context, srv *api.Server, hub *api.Hub,
	cfg *config.Config, prof *profiles.Qwen, clk clock.Clock, log *slog.Logger) {

	ex := node.CmdExecer{}
	n, err := node.New(cfg, prof, ex, clk, log)
	if err != nil {
		log.Warn("embedded: node: " + err.Error())
		return
	}
	// Имя узла = node.host из конфига, иначе os.Hostname (то же, что WS hello).
	host := node.HostnameOrDefault(cfg.Node.Host)
	im := &memConn{cmds: make(chan proto.Msg, embeddedCmdChanLen), done: ctx.Done()}
	info := &api.NodeInfo{
		Host:        host,
		// OsUser — пользователь ОС координатора: идентичность узла = host:os_user.
		OsUser: node.OSUser(),
		// host_ip встроенного узла = coordinator.bind: кодеры узла ходят в шлюз
		// через хост gateway_url (= coordinator.bind, валидация конфига), и
		// источником их соединений становится этот адрес — шлюз сверяет его
		// с host_ip сессии (remoteIP == sess.HostIP).
		HostIP:            cfg.Coordinator.Bind,
		RUNPILOTVersion:   versionInfo.Version,
		TmuxVersion: node.TmuxVersion(ctx, ex),
		OS:          node.OS(),
		Sockets:     n.AllSockets(),
		TestDirs:      cfg.Node.Tests.AllowedDirs,
		Conn:        im,
		// v0.3.68 (ТЗ 3.2): gpu_server узла — выбор исполнителя vllm-команд
		// (как у WS-узла из hello); у узла без gpu_server поле пустое.
		GpuServer: cfg.Node.GPUServer,
	}
	nodeID := info.ID()
	hub.Register(info)
	srv.NodeSeen(nodeID)
	defer func() {
		srv.NodeLost(nodeID)
		hub.Unregister(nodeID)
	}()
	log.Info("embedded: узел хоста подключен", "node", nodeID, "sockets", n.AllSockets())

	// node → координатор: тот же путь, что и WS-транспорт (ApplyNodeMsg).
	send := func(m proto.Msg) error {
		srv.ApplyNodeMsg(nodeID, m)
		return nil
	}

	// Стартовый полный список панелей (как KindPanes после hello в WS).
	// Prefill ДО списка: без первичного скана список пуст (цикл ещё не
	// отработал) → координатор сверкой с БД помечает живые сессии GONE
	// (ложная потеря на чистом рестарте).
	if err := n.Prefill(ctx); err != nil {
		log.Warn("embedded: prefill: " + err.Error())
	}
	_ = send(proto.Msg{Type: proto.KindPanes, Panes: n.PaneList(), SocketScans: n.LastScans()})
	// ТЗ 1.3 (v0.3.68): стартовый полный список — возврат узла: сессии
	// HOLD(NODE_LOST) хоста возвращаются по таблице 1.3.
	srv.NodeReturn(nodeID)
	// ТЗ v0.3.71 2.5: после подключения узла-исполнителя заданное
	// ограничение мощности применяется снова (как и у WS-узла).
	go srv.ReapplyGpuPower(cfg.Node.GPUServer)

	// Координатор → узел: команды (dispatch/keys/…) → node.Handle → reply.
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-im.cmds:
				if err := n.HandleAndSend(ctx, m, send); err != nil {
					log.Warn("embedded: команда: " + err.Error())
				}
			}
		}
	}()

	// EXEC-корни (KindExecRoots): при подключении встроенного узла — актуальный
	// набор (правило «кодер вне очереди»).
	srv.ExecRootsResend(nodeID)

	// GPU-телеметрия (раздел 10 ТЗ), если включена.
	if n.GPUEnabled() {
		go func() { _ = n.RunGPU(ctx, send) }()
	}

	// proxy_load (v0.3.0 этап 3): узел читает у локального прокси запросы в
	// работе и их абонентов → карточка сервера.
	if n.ProxyLoadEnabled() {
		go func() { _ = n.RunProxyLoad(ctx, send) }()
	}

	if err := n.Run(ctx, send); err != nil && ctx.Err() == nil {
		log.Warn("embedded: цикл: " + err.Error())
	}
}
