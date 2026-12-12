// Код в этом файле: v0.3.10 (п.3) — полная настройка Telegram из веба.
//
//   - GET  /api/v1/notifications/telegram/status — токен: задан/не задан,
//     source («из настроек» / «из окружения»), последние 4 (без сырого
//     токена — он не в GET /settings, не в логах, не в ошибках).
//   - POST /api/v1/notifications/telegram/check-token — getMe: имя бота.
//   - POST /api/v1/notifications/telegram/check-target — тестовое сообщение
//     именно в одну цель (chat_id + thread_id).
//   - POST /api/v1/notifications/telegram/find-chats — бот запоминает
//     группы/темы из getUpdates (сообщения и нажатия); выбор заполняет цель.
//
// Кнопка-действия /myid — в Bot API (forum.go: бот отвечает user_id).
package api

import (
	"encoding/json"
	"net/http"
	"os"

	"runpilot/internal/config"
	"runpilot/internal/notify"
)

// tgStatus — статус токена для веба (без сырого значения).
type tgStatus struct {
	Set   bool   `json:"set"`
	Last4 string `json:"last4,omitempty"`
	// Source — откуда берётся токен: settings (БД) | env (окружение) |
	// none (не задан ни в БД, ни в env).
	Source string `json:"source"`
}

// handleTgStatus — GET /api/v1/notifications/telegram/status.
// Без обращения к Bot API (чистое чтение настроек + env).
func (s *Server) handleTgStatus(w http.ResponseWriter, r *http.Request) {
	cfg := config.Defaults()
	_ = s.store.LoadWorkingInto(cfg)
	dbTok := cfg.Notify.Telegram.Token
	envVar := cfg.Notify.Telegram.BotTokenEnv
	if envVar == "" {
		envVar = "RUNPILOT_TG_TOKEN"
	}
	envTok := os.Getenv(envVar)
	st := tgStatus{Source: "none"}
	switch {
	case dbTok != "":
		st.Set, st.Source = true, "settings"
		st.Last4 = last4(dbTok)
	case envTok != "":
		st.Set, st.Source = true, "env"
		st.Last4 = last4(envTok)
	}
	json.NewEncoder(w).Encode(st)
}

func last4(s string) string {
	if len(s) <= tgTokenTail {
		return ""
	}
	return s[len(s)-tgTokenTail:]
}

// handleTgCheckToken — POST …/check-token: getMe → имя бота.
func (s *Server) handleTgCheckToken(w http.ResponseWriter, r *http.Request) {
	if s.notifyForum == nil {
		httpError(w, http.StatusServiceUnavailable, "NO_BOT", "Telegram-бот не поднят")
		return
	}
	bot, err := s.notifyForum.CheckToken(r.Context())
	if err != nil {
		httpError(w, http.StatusBadGateway, "TG_ERROR", err.Error())
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "bot": bot})
}

// handleTgCheckTarget — POST …/check-target {chat_id, thread_id}: тест в
// одну конкретную цель.
func (s *Server) handleTgCheckTarget(w http.ResponseWriter, r *http.Request) {
	if s.notifyForum == nil {
		httpError(w, http.StatusServiceUnavailable, "NO_BOT", "Telegram-бот не поднят")
		return
	}
	var body struct {
		ChatID   int64 `json:"chat_id"`
		ThreadID int64 `json:"thread_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ChatID == 0 {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", "нужен chat_id (и опционально thread_id)")
		return
	}
	if err := s.notifyForum.TestTarget(r.Context(), body.ChatID, body.ThreadID); err != nil {
		httpError(w, http.StatusBadGateway, "TG_ERROR", err.Error())
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// handleTgFindChats — POST …/find-chats: группы/темы, куда боту писали или
// где жали его кнопки (getUpdates: message + callback_query).
func (s *Server) handleTgFindChats(w http.ResponseWriter, r *http.Request) {
	if s.notifyForum == nil {
		httpError(w, http.StatusServiceUnavailable, "NO_BOT", "Telegram-бот не поднят")
		return
	}
	chats, err := s.notifyForum.FindChats(r.Context())
	if err != nil {
		httpError(w, http.StatusBadGateway, "TG_ERROR", err.Error())
		return
	}
	if chats == nil {
		chats = []notify.FoundChat{}
	}
	json.NewEncoder(w).Encode(map[string]any{"chats": chats})
}

var _ notify.Forum // notify — реальный тип (SetNotifyForum в server.go)
