// Раздел 8.1 ТЗ: runpilot exec — сессии JOB (cron) без tmux-панели.
//
//   POST /api/v1/jobs            — регистрация JOB-сессии + запись в очередь
//   GET  /api/v1/jobs/{sid}/wait — long-poll аренды, возвращает окружение шлюза
//   POST /api/v1/jobs/{sid}/heartbeat — пульс; ответ cancel → SIGTERM qwen
//   POST /api/v1/jobs/{sid}/finish  — завершение; аренда снимается TURN_DONE
//
// Аутентификация (раздел 15.3): токен оператора (стенд/локально) ИЛИ
// валидный токен узла с host_ip = IP узла.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"

	"runpilot/internal/model"
	"runpilot/internal/proto"
	"runpilot/internal/sid"
	"runpilot/internal/store"
)

// jobHostKey — ключ контекста: аутентифицированный host задания.
type ctxKey int

const jobHostKey ctxKey = iota

// jobsAuth — аутентификация каналов runpilot exec (раздел 15.3 ТЗ).
func (s *Server) jobsAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Пустой операторский токен — локальный режим (тесты, стенд).
		if s.token == "" {
			next.ServeHTTP(w, r)
			return
		}
		tok := bearerToken(r)
		// Операторский токен (стенд/тесты): host = "operator".
		if tok == s.token {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), jobHostKey, "operator")))
			return
		}
		// Токен узла: верификация + host_ip = IP узла (раздел 15.3).
		host, _, ok := s.store.VerifyNodeToken(tok)
		if !ok {
			s.logAuthFail(r, http.StatusForbidden, "JOB_AUTH", "неверный или отозванный токен узла", "")
			httpError(w, http.StatusForbidden, "JOB_AUTH", "неверный или отозванный токен узла")
			return
		}
		if n, ok := s.hub.Node(host); ok && n.HostIP != "" && n.HostIP != remoteIP(r) {
			s.logAuthFail(r, http.StatusForbidden, "JOB_IP", "IP запроса не совпадает с узлом", "")
			httpError(w, http.StatusForbidden, "JOB_IP", "IP запроса не совпадает с узлом")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), jobHostKey, host)))
	})
}

// remoteIP — IP источника (без порта).
func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// jobCreateRequest — тело POST /api/v1/jobs.
type jobCreateRequest struct {
	Name   string `json:"name"`
	Prio   string `json:"prio"`
	Pin    string `json:"pin"`
	Prefer string `json:"prefer"`
	Host   string `json:"host"`
	Dir    string `json:"dir"`
	Test   bool   `json:"test"`
	PID    int    `json:"pid"`
	StartTime int64 `json:"start_time"`
}

// jobCreateResponse — ответ POST /api/v1/jobs.
type jobCreateResponse struct {
	SID string `json:"sid"`
}

// handleJobCreate — регистрация JOB-сессии (раздел 8.1, п.2).
func (s *Server) handleJobCreate(w http.ResponseWriter, r *http.Request) {
	var req jobCreateRequest
	_ = json.NewDecoder(r.Body).Decode(&req)

	prio := req.Prio
	if prio == "" {
		prio = model.ClassNormal.String()
	}
	class, ok := model.QueueClassParse(prio)
	if !ok {
		httpError(w, http.StatusBadRequest, "BAD_PRIO", "неизвестный класс очереди: "+prio)
		return
	}
	c := model.NoConstraint
	if req.Pin != "" {
		c = model.Constraint{Kind: model.ConstraintPin, Server: req.Pin}
	} else if req.Prefer != "" {
		c = model.Constraint{Kind: model.ConstraintPrefer, Server: req.Prefer}
	}
	// Тестовая сессия — каталог в allowed_dirs узла (координаторная проверка).
	if req.Test || isTestSessionName(req.Name) {
		if req.Dir == "" {
			httpError(w, http.StatusBadRequest, proto.ResDirRequired, "каталог обязателен для тестовой сессии")
			return
		}
		node, ok := s.hub.Node(req.Host)
		if !ok {
			httpError(w, http.StatusServiceUnavailable, "NO_NODE",
				fmt.Sprintf("узел %s не подключён", req.Host))
			return
		}
		if code, detail := checkTestDir(req.Dir, node.TestDirs); code != "" {
			httpError(w, http.StatusBadRequest, code, detail)
			return
		}
	}

	newSID, err := sid.New()
	if err != nil {
		httpError(w, http.StatusInternalServerError, "SID", err.Error())
		return
	}
	name := req.Name
	if name == "" {
		name = "job-" + newSID
	}
	if live, err := s.store.FindLiveByName(name); err == nil {
		httpError(w, http.StatusConflict, "NAME_IN_USE",
			"имя занято сессией "+live.SID)
		return
	}

	now := s.clk.Now()
	host, _ := r.Context().Value(jobHostKey).(string)
	// EXEC: client присылает имя узла этой машины (os.Hostname) — корень
	// пушится только ему + только он сообщает о смерти корня. Пустой host —
	// дефолт от токена (тесты/стенд).
	if req.Host != "" {
		host = req.Host
	}
	rec := store.SessionRecord{
		SID: newSID, Name: name, Host: host, HostIP: remoteIP(r),
		Profile: "qwen", Kind: model.KindJob,
		State: model.SessionIdle, StateChangedAt: now,
		Class: class, ConstraintKind: c.Kind, ConstraintServer: c.Server,
		CreatedAt: now, ExecPID: req.PID, ExecStarttime: req.StartTime,
	}
	if err := s.store.CreateSession(rec); err != nil {
		s.log.Error("api: jobs: создание: " + err.Error())
		httpError(w, http.StatusInternalServerError, "STORE", err.Error())
		return
	}
	// Ставим в очередь (проверки панели для JOB не выполняются). Mode —
	// явно (submit): enqueueLocked выводит класс из приоритета только для
	// пустой записи; явный уровень (вкл. realtime=0) сохраняется.
	if err := s.sched.Enqueue(newSID, model.QueueEntry{
		SID: newSID, Class: class, Constraint: c, Mode: model.QueueModeSubmit,
	}, false); err != nil {
		// Сессия создана; очередь не поставлена — 500, клиент увидит ошибку.
		s.log.Error("api: jobs: enqueue: " + err.Error())
		httpError(w, http.StatusInternalServerError, "ENQUEUE", err.Error())
		return
	}
	s.log.Info("api: jobs: задание зарегистрировано", "sid", newSID, "name", name, "host", host)
	// EXEC-корень стал живым: разослать узлам (правило «кодер вне очереди») —
	// до запуска кодера, чтобы узел увидел корень при первом скане.
	s.ExecRootsPush()
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(jobCreateResponse{SID: newSID})
}

// jobWaitResponse — ответ GET /jobs/{sid}/wait (аренда выдана).
type jobWaitResponse struct {
	SID    string            `json:"sid"`
	Server string            `json:"server"`
	Slot   int               `json:"slot"`
	Env    map[string]string `json:"env"`
}

// handleJobWait — long-poll аренды (раздел 8.1, п.3).
// Возвращает окружение шлюза при выдаче аренды; 204 — ещё ждём;
// 410 — сессия GONE/HOLD(EMERGENCY) (клиент прекращает ожидание).
func (s *Server) handleJobWait(w http.ResponseWriter, r *http.Request) {
	si := r.PathValue("sid")
	if _, err := s.store.GetSession(si); errors.Is(err, store.ErrNotFound) {
		httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сессии")
		return
	}

	waitSec := jobWaitDefaultSec
	if v := r.URL.Query().Get("wait_sec"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			waitSec = n
			if waitSec > jobWaitMaxSec {
				waitSec = jobWaitMaxSec
			}
		}
	}
	deadline := time.Now().Add(time.Duration(waitSec) * time.Second)

	for {
		if l, err := s.store.LeaseGet(si); err == nil && l.State != model.LeaseReleased {
			s.writeJobEnv(w, si, l)
			return
		}
		// Сессия уже не в очереди (GONE / HOLD(EMERGENCY) / GONE) — стоп.
		if sess, err := s.store.GetSession(si); err == nil {
			if sess.State == model.SessionGone || sess.State == model.SessionHold {
				w.WriteHeader(http.StatusGone)
				return
			}
		}
		if time.Now().After(deadline) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(jobWaitPollMS * time.Millisecond):
		}
	}
}

// writeJobEnv — окружение шлюза для runpilot exec (раздел 8.1, п.4).
func (s *Server) writeJobEnv(w http.ResponseWriter, si string, l *model.Lease) {
	gw := s.cfg.Coordinator.GatewayURL
	env := map[string]string{
		"OPENAI_BASE_URL": gw + "/s/" + si + "/v1",
		"OPENAI_API_KEY":  "runpilot",
		"OPENAI_MODEL":    s.cfg.Profiles.Qwen.ModelAlias,
		"RUNPILOT_SID":         si,
	}
	_ = json.NewEncoder(w).Encode(jobWaitResponse{
		SID: si, Server: l.Server, Slot: l.Slot, Env: env,
	})
}

// jobHeartbeatResponse — ответ POST /jobs/{sid}/heartbeat.
type jobHeartbeatResponse struct {
	Cancel bool `json:"cancel"`
}

// handleJobHeartbeat — пульс задания (раздел 8.1, п.5; X5).
// cancel — аварийная остановка (EMERGENCY) или «Прервать» из веба.
func (s *Server) handleJobHeartbeat(w http.ResponseWriter, r *http.Request) {
	si := r.PathValue("sid")
	if _, err := s.store.GetSession(si); errors.Is(err, store.ErrNotFound) {
		httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сессии")
		return
	}
	_ = s.store.JobBeat(si, s.clk.Now())
	cancel := s.store.JobCancel(si)
	if !cancel {
		if m, err := s.store.Mode(); err == nil && m == string(model.ModeEmergency) {
			cancel = true
		}
	}
	_ = json.NewEncoder(w).Encode(jobHeartbeatResponse{Cancel: cancel})
}

// jobFinishRequest — тело POST /jobs/{sid}/finish.
type jobFinishRequest struct {
	ExitCode int    `json:"exit_code"`
	Signal   string `json:"signal"`
}

// handleJobFinish — завершение задания (раздел 8.1, п.7): аренда TURN_DONE,
// исход OK (код 0) / ERROR (не 0), сессия GONE. Без авто-перепостановки.
func (s *Server) handleJobFinish(w http.ResponseWriter, r *http.Request) {
	si := r.PathValue("sid")
	sess, err := s.store.GetSession(si)
	if errors.Is(err, store.ErrNotFound) {
		httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сессии")
		return
	}
	var req jobFinishRequest
	_ = json.NewDecoder(r.Body).Decode(&req)

	now := s.clk.Now()
	outcome := "ERROR"
	if req.ExitCode == 0 && req.Signal == "" {
		outcome = "OK"
	}
	// Аренда снимает шлюз TURN_DONE (идемпотентно; после inflight(sid)=0).
	s.releaseOnGone(si, model.ReleaseTurnDone)
	_ = s.store.QueueDelete(si)
	_ = s.store.JobDelete(si)
	_ = s.store.EventRecord(model.Event{
		TS: now, Kind: model.KindJobState, SID: si,
		Payload: mustJSON(map[string]any{
			"outcome":   outcome,
			"exit_code": req.ExitCode,
			"signal":    req.Signal,
		}),
	})
	_ = s.store.SetSessionState(si, model.SessionGone, "", now)
	_ = s.store.SetSessionGoneReason(si, string(model.GoneDone)) // ТЗ 1.7
	_ = sess.Name // имя для лога
	s.log.Info("api: jobs: задание завершено", "sid", si, "outcome", outcome,
		"exit_code", req.ExitCode, "signal", req.Signal)
	// EXEC-корень больше не живой (GONE): разослать узлам (снимем корень).
	s.ExecRootsPush()
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "outcome": outcome})
}

// jobExecPGIDRequest — тело POST /jobs/{sid}/exec_pgid.
type jobExecPGIDRequest struct {
	PGID int `json:"pgid"`
}

// handleJobExecPGID — exec сообщил PGID кодера (PID кодера, Setpgid=true).
// Узел убивает группу kill(-PGID, SIGKILL) при смерти корня.
func (s *Server) handleJobExecPGID(w http.ResponseWriter, r *http.Request) {
	si := r.PathValue("sid")
	sess, err := s.store.GetSession(si)
	if errors.Is(err, store.ErrNotFound) {
		httpError(w, http.StatusNotFound, "NOT_FOUND", "нет сессии")
		return
	}
	var req jobExecPGIDRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.PGID <= 0 {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", "pgid <= 0")
		return
	}
	if err := s.store.SetSessionExecPGID(si, req.PGID); err != nil {
		httpError(w, http.StatusInternalServerError, "INTERNAL", err.Error())
		return
	}
	s.log.Info("api: jobs: exec_pgid", "sid", si, "pgid", req.PGID,
		"state", sess.State)
	// PGID изменился — переслать EXEC-корни узлу (узнает PGID для kill группы).
	s.ExecRootsPush()
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

// mustJSON — JSON-мarshal без ошибки (payload события).
func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
