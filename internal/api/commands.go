// Ввод оператора (разделы 13.1/13.3 ТЗ, v2). Только по запросу оператора (R6);
// текст задания никуда не сохраняется (R5) — в audit только sid/bytes/lines/operator.
//
// v0.3.1: вставка задания (CmdPaste) и сжатие (CmdCompress) убраны — текст
// набирается оператором/тестом напрямую в панели, узел нажимает Enter.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"runpilot/internal/command"
	"runpilot/internal/launchcmd"
	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/store"
)

// operatorKey — ключ контекста с идентификатором оператора (ставит эндпоинт).
type operatorKey struct{}

// WithOperator — контекст с оператором (для audit).
func WithOperator(ctx context.Context, op string) context.Context {
	return context.WithValue(ctx, operatorKey{}, op)
}

// operatorFrom — оператор из контекста ("" если нет).
func operatorFrom(ctx context.Context) string {
	if v, ok := ctx.Value(operatorKey{}).(string); ok {
		return v
	}
	return ""
}

// CmdLaunchCommand — буфер «команды для запуска» (раздел постановки в очередь):
// сохраняет заряд сессии (авторитетно гарантируя завершающий Enter) и, при
// enqueue, ставит сессию в очередь. Заряд воспроизводится узлом только при
// dispatch. Пустая команда → просто Enter.
func (s *Server) CmdLaunchCommand(ctx context.Context, sid, launch string, enqueue bool) (command.Outcome, error) {
	if !utf8.ValidString(launch) {
		return command.Outcome{Code: "LAUNCH_INVALID", Text: "команда не UTF-8"}, nil
	}
	if len(launch) > s.cfg.Web.PasteMaxKB*kbInBytes {
		return command.Outcome{
			Code:  "LAUNCH_TOO_LONG",
			Text:  fmt.Sprintf("команда %d байт > web.paste_max_kb (%d КБ)", len(launch), s.cfg.Web.PasteMaxKB),
			Details: map[string]any{"bytes": len(launch), "limit_bytes": s.cfg.Web.PasteMaxKB * kbInBytes},
		}, nil
	}
	if _, err := s.store.GetSession(sid); err != nil {
		return command.Outcome{Code: "NOT_FOUND", Text: "нет такой сессии"}, nil
	}
	// Авторитетно: завершающий Enter (пусто → просто [Enter]).
	launch = launchcmd.EnsureTrailingEnter(launch)
	if err := s.store.SetSessionLaunchCommand(sid, launch); err != nil {
		return command.Outcome{Code: "STORE", Text: err.Error()}, nil
	}
	s.auditLaunchCommand(ctx, sid, launch)
	if enqueue {
		if e := s.sched.Enqueue(sid, model.QueueEntry{SID: sid}, false); e != nil {
			return command.Outcome{Code: "ENQUEUE", Text: e.Error()}, nil
		}
	}
	return command.Outcome{Code: "OK", Text: "команда для запуска сохранена"}, nil
}

// auditLaunchCommand — журнал: LAUNCH_COMMAND (sid, bytes, operator; текст уже
// в БД, в журнал не дублируем — R5).
func (s *Server) auditLaunchCommand(ctx context.Context, sid, launch string) {
	payload, _ := json.Marshal(map[string]any{
		"bytes":    len(launch),
		"operator": operatorFrom(ctx),
	})
	_ = s.store.EventRecord(model.Event{
		TS: s.clk.Now(), Kind: "launch_command", SID: sid, Payload: payload,
	})
}

// CmdApprove — ответ на запрос подтверждения (13.3): hub.Dispatch(KindApprove) →
// APPROVED / APPROVE_NO_EFFECT.
func (s *Server) CmdApprove(ctx context.Context, sid, option string) (command.Outcome, error) {
	info, ok := s.hub.PaneBySID(sid)
	if !ok {
		return command.Outcome{Code: "PANE_NOT_FOUND", Text: "нет панели сессии"}, nil
	}
	key := model.PaneKeyOf(info.Host, info.Pane.PaneID)
	m := proto.New(proto.KindApprove)
	m.PaneID, m.SID, m.TmuxSession, m.Text = info.Pane.PaneID, sid, info.Pane.Session, option
	cctx, cancel := context.WithTimeout(ctx, time.Duration(s.cfg.Web.PasteVerifySec)*time.Second)
	defer cancel()
	reply, err := s.hub.Dispatch(cctx, key, m)
	if err != nil {
		return command.Outcome{Code: "DISPATCH", Text: err.Error()}, nil
	}
	switch reply.Result {
	case proto.ResApproved:
		return command.Outcome{Code: "OK", Text: "разрешено: " + option}, nil
	case proto.ResApproveNoEffect:
		return command.Outcome{Code: "APPROVE_NO_EFFECT", Text: "панель не вышла из PROMPT: " + reply.Detail}, nil
	case proto.ResPaneGone:
		return command.Outcome{Code: "PANE_GONE", Text: "панель исчезла"}, nil
	default:
		return command.Outcome{Code: reply.Result, Text: "неизвестный результат"}, nil
	}
}

// CmdClose — закрытие сессии (5.4): owned-сессия → kill tmux-сессии на узле,
// затем GONE. Панели в hub нет (потерянная: координатор перезапускался) —
// GONE без операции узла.
//
// v0.3.65: GONE-сессия (или запись, удалённая retention) с выжившей панелью
// — «Закрыть» обязано завершить и панель: node_lost завершает сессию по
// таймауту узла, а tmux-панель выживает и блокирует одноимённый спавн.
func (s *Server) CmdClose(ctx context.Context, sid string) (command.Outcome, error) {
	rec, err := s.store.GetSession(sid)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return command.Outcome{Code: "NOT_FOUND", Text: "сессия не найдена"}, nil
	}
	if out, handled := s.killPaneOfSID(ctx, sid); handled {
		return out, nil
	}
	if err == nil && rec.State != model.SessionGone {
		// Живая сессия без панели (потерянная) — GONE без операции узла.
		s.sched.PaneGone(model.PaneKey{}, sid)
		_ = s.store.SetSessionGoneReason(sid, string(model.GoneOwner)) // ТЗ 1.7
		return command.Outcome{Code: "OK", Text: "закрыта (панель отсутствовала)"}, nil
	}
	return command.Outcome{Code: "OK", Text: "сессия уже закрыта"}, nil
}

// killPaneOfSID — kill_session на узле для панели сессии sid (5.4): панель
// есть в hub → убита tmux-сессия, снимок снят. handled=false — панели в hub
// нет (решает вызывающий: GONE или PaneGone).
func (s *Server) killPaneOfSID(ctx context.Context, sid string) (command.Outcome, bool) {
	p, ok := s.hub.PaneBySID(sid)
	if !ok {
		return command.Outcome{}, false
	}
	key := model.PaneKeyOf(p.Host, p.Pane.PaneID)
	m := proto.New(proto.KindKillSession)
	m.PaneID, m.SID, m.TmuxSession = p.Pane.PaneID, sid, p.Pane.Session
	cctx, cancel := context.WithTimeout(ctx, nodeCmdTimeout)
	defer cancel()
	reply, err := s.hub.Dispatch(cctx, key, m)
	if err != nil {
		return command.Outcome{Code: "DISPATCH", Text: err.Error()}, true
	}
	switch reply.Result {
	case proto.ResKilled, proto.ResPaneGone:
		s.hub.DropPane(key)
		s.sched.PaneGone(key, sid)
		// ТЗ 1.7: владельца панель закрыла — причина OWNER (метка сироты
		// снимается releaseOrphanPanes). После PaneGone: store пишет только
		// GONE-запись.
		_ = s.store.SetSessionGoneReason(sid, string(model.GoneOwner))
		return command.Outcome{Code: "OK", Text: "закрыта: " + reply.Detail}, true
	default:
		return command.Outcome{Code: reply.Result, Text: "не удалось закрыть: " + reply.Detail}, true
	}
}
