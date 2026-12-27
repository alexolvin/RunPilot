package api

// «Восстановить» (v0.3.68, ТЗ 1.8): завершённая сессия (GONE) или сессия
// HOLD(AGENT_EXITED) возвращается под управление тем же sid, именем,
// приоритетом и настройками. Узловая операция KindRestore: живой кодер со
// своим адресом шлюза — метка @runpilot_sid + system-settings.json без
// перезапуска процесса; кодера нет — respawn-pane с --resume <uuid>.
// Состояние после восстановления — таблица 1.3 (scheduler.RestoreSession).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"runpilot/internal/command"
	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/store"
)

// handleRestore — POST /api/v1/sessions/{sid}/restore. Тело
// {qwen_session_id} — выбранная запись разговора (409 CONTEXT_UNKNOWN:
// кодера нет, qwen_session_id пуст; в ответе — список записей разговоров
// каталога). Коды: OK → 200 {sid, pane}; NOT_FOUND → 404; PANE_GONE,
// PANE_FOREIGN, NAME_IN_USE, CONTEXT_UNKNOWN, NO_PANE → 409; прочее → 502.
func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	var body struct {
		QwenSessionID string `json:"qwen_session_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	out, err := s.CmdRestoreOpt(r.Context(), r.PathValue("sid"), body.QwenSessionID)
	if err != nil {
		httpError(w, http.StatusInternalServerError, "RESTORE", err.Error())
		return
	}
	switch out.Code {
	case "OK":
		writeJSON(w, map[string]string{"sid": r.PathValue("sid"), "pane": out.Text})
	case "NOT_FOUND":
		httpError(w, http.StatusNotFound, out.Code, out.Text)
	case "CONTEXT_UNKNOWN":
		// Список записей разговоров каталога — для выбора владельцем.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": out.Code, "detail": out.Text, "chats": out.Details["chats"],
		})
	case "PANE_GONE", "PANE_FOREIGN", "NAME_IN_USE", "NO_PANE":
		httpError(w, http.StatusConflict, out.Code, out.Text)
	default:
		httpError(w, http.StatusBadGateway, out.Code, out.Text)
	}
}

// CmdRestore — восстановление сессии (CLI /restore): без выбора записи
// разговора (CONTEXT_UNKNOWN — код с пустым выбором).
func (s *Server) CmdRestore(ctx context.Context, sidv string) (command.Outcome, error) {
	return s.CmdRestoreOpt(ctx, sidv, "")
}

// CmdRestoreOpt — восстановление сессии тем же sid, именем, приоритетом и
// настройками (ТЗ 1.8). qwenPick — выбранная запись разговора (параметр
// CONTEXT_UNKNOWN; пусто — сохраняется qwen_session_id сессии).
// Возвращает Outcome (Text = pane ID при OK).
func (s *Server) CmdRestoreOpt(ctx context.Context, sidv string, qwenPick string) (command.Outcome, error) {
	sess, err := s.store.GetSession(sidv)
	if errors.Is(err, store.ErrNotFound) {
		return command.Outcome{Code: "NOT_FOUND", Text: "нет сессии"}, nil
	}
	if err != nil {
		return command.Outcome{Code: "STORE", Text: err.Error()}, nil
	}
	// Повторный вызов на восстановленной сессии — 200 без действий.
	restorable := sess.State == model.SessionGone ||
		(sess.State == model.SessionHold && sess.HoldReason == model.HoldAgentExited)
	if !restorable {
		return command.Outcome{Code: "OK", Text: sess.PaneID,
			Details: map[string]any{"noop": true}}, nil
	}
	if sess.Host == "" || (sess.PaneID == "" && sess.TmuxSession == "") {
		return command.Outcome{Code: "NO_PANE", Text: "нет панели (сессия не на узле?)"}, nil
	}
	// Имя занято другой живой сессией (GONE-дублики имени не мешают).
	if live, err := s.store.FindLiveByName(sess.Name); err == nil && live.SID != sidv {
		return command.Outcome{Code: "NAME_IN_USE", Text: "имя занято сессией " + live.Name}, nil
	}
	qsid := sess.QwenSessionID
	if qsid == "" {
		qsid = qwenPick
	}
	env, err := s.spawnEnv(sidv, sess.Model)
	if err != nil {
		return command.Outcome{Code: "ENV", Text: err.Error()}, nil
	}
	m := proto.New(proto.KindRestore)
	m.SID = sidv
	m.PaneID = sess.PaneID
	m.TmuxSession = sess.TmuxSession
	m.Env = env
	m.ContextWindow = s.MinContextWindow()
	m.InputModalities = s.IntersectionModalities()
	m.QwenSessionID = qsid
	nodeID := sess.Host
	if sess.OsUser != "" {
		nodeID = sess.Host + ":" + sess.OsUser
	}
	rep, err := s.dispatchToNodeTimeout(ctx, nodeID, m, restartAgentTimeout)
	if err != nil {
		return command.Outcome{Code: "NODE", Text: err.Error()}, nil
	}
	switch rep.Result {
	case proto.ResRestored, proto.ResRespawned:
		now := s.clk.Now()
		// Панель привязывается сразу (как adopt): следующий полный список
		// узла уточнит состояние. Respawn/метка выполнялись по pane_id
		// найденной панели — при пустом pane_id сессии сохраняем его.
		paneID := rep.Detail
		if sess.PaneID == "" && paneID != "" {
			_ = s.store.UpdateSessionPane(sidv, sess.TmuxSession, paneID, sess.AgentVersion, sess.Window)
		}
		if qsid != "" && qsid != sess.QwenSessionID {
			// Выбор записи разговора (CONTEXT_UNKNOWN) сохраняется в сессии.
			_ = s.store.SetSessionQwenSessionID(sidv, qsid)
		}
		s.hub.SetPane(nodeID, proto.Pane{PaneID: paneID, SID: sidv, State: "IDLE"})
		if s.sched != nil {
			s.sched.PaneUpdate(model.PaneKeyOf(nodeID, paneID), sidv, model.PaneIdle, 0, now, "", false)
			// Состояние после восстановления — таблица 1.3 по состоянию
			// до обрыва (NodeLostPrevState).
			s.sched.RestoreSession(sess, now)
		}
		s.log.Info("api: restore: сессия восстановлена", "sid", sidv, "pane", paneID,
			"node", nodeID, "result", rep.Result)
		return command.Outcome{Code: "OK", Text: paneID}, nil
	case proto.ResContextUnknown:
		return command.Outcome{Code: "CONTEXT_UNKNOWN",
			Text:    "контекст неизвестен — выберите запись разговора",
			Details: map[string]any{"chats": rep.Chats}}, nil
	default:
		return command.Outcome{Code: rep.Result, Text: rep.Detail}, nil
	}
}
