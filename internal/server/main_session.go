package server

import (
	"encoding/json"
	"net/http"
)

type setMainSessionRequest struct {
	IsMain bool `json:"isMain"`
}

func (s *Server) setMainSessionHandler(w http.ResponseWriter, r *http.Request) {
	var req setMainSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	session := s.sessionSnapshot(r.PathValue("id"))
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if !canPublishSession(session) {
		writeError(w, http.StatusConflict, "session workspace is not available")
		return
	}
	updated := s.setSessionMain(session.ID, req.IsMain)
	if updated == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}
