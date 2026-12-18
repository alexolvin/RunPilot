package api

// Административное снятие аренды (v2): POST /api/v1/leases/release.
// Причина OPERATOR, событие LEASE_RELEASE.

import (
	"encoding/json"
	"net/http"

	"runpilot/internal/model"
)

// handleLeaseRelease — POST /api/v1/leases/release: снять аренду по sid.
func (s *Server) handleLeaseRelease(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SID string `json:"sid"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", err.Error())
		return
	}
	if req.SID == "" {
		httpError(w, http.StatusBadRequest, "BAD_REQUEST", "sid обязателен")
		return
	}
	// Аренда должна быть ACTIVE или PENDING.
	l, err := s.store.LeaseGet(req.SID)
	if err != nil {
		httpError(w, http.StatusNotFound, "NOT_FOUND", "аренда не найдена")
		return
	}
	if l.State != model.LeaseActive && l.State != model.LeasePending {
		httpError(w, http.StatusConflict, "BAD_STATE",
			"аренда в состоянии "+string(l.State)+", только ACTIVE/PENDING")
		return
	}
	if err := s.store.LeaseRelease(req.SID, model.ReleaseOperator, s.clk.Now()); err != nil {
		httpError(w, http.StatusInternalServerError, "STORE", err.Error())
		return
	}
	// Событие LEASE_RELEASE.
	payload, _ := json.Marshal(map[string]any{
		"server": l.Server, "reason": model.ReleaseOperator,
	})
	_ = s.store.EventRecord(model.Event{
		TS: s.clk.Now(), Kind: model.KindLeaseRelease, SID: req.SID, Payload: payload,
	})
	// v0.3.9 (инвариант: RUNNING/DISPATCHING без аренды не остаётся):
	// штатный переход по автомату + SESSION_STATE (веб ресинчится).
	// RUNNING → DETACHED (RESUME-запись, если её нет); DISPATCHING → QUEUED
	// (запись, поставленная до выдачи, сохраняется).
	if sess, err := s.store.GetSession(req.SID); err == nil {
		if to, terr := model.NextSessionState(sess.State, model.EvLeaseRevoked); terr == nil {
			now := s.clk.Now()
			_ = s.store.SetSessionState(req.SID, to, "", now)
			evPayload, _ := json.Marshal(map[string]any{"from": string(sess.State), "to": string(to)})
			_ = s.store.EventRecord(model.Event{
				TS: now, Kind: model.KindSessionState, SID: req.SID, Payload: evPayload,
			})
			if to == model.SessionDetached || to == model.SessionQueued {
				if _, qerr := s.store.QueueGet(req.SID); qerr != nil {
					_ = s.store.QueueUpsert(model.QueueEntry{
						SID:        req.SID,
						Class:      model.ClassRealtime,
						EnqueuedAt: now,
						Constraint: model.Constraint{Kind: sess.ConstraintKind, Server: sess.ConstraintServer},
						Mode:       model.QueueModeResume,
					})
				}
			}
		}
	}
	s.log.Info("api: аренда снята оператором", "sid", req.SID, "server", l.Server)
	writeJSON(w, map[string]any{"released": true, "sid": req.SID, "server": l.Server})
}
