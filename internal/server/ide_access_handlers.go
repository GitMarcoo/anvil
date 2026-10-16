package server

import (
	"net/http"
	"os"
	"strings"
)

func (s *Server) grantSessionIDEAccess(w http.ResponseWriter, r *http.Request) {
	if s.token == "" {
		writeError(w, http.StatusServiceUnavailable, "IDE access grants require ANVIL_API_TOKEN to be configured")
		return
	}
	if s.ideAccessManager == nil {
		writeError(w, http.StatusServiceUnavailable, "IDE access grants are not configured")
		return
	}
	username := strings.TrimSpace(os.Getenv("ANVIL_IDE_USER"))
	if username == "" {
		writeError(w, http.StatusServiceUnavailable, "ANVIL_IDE_USER is not configured")
		return
	}

	id := r.PathValue("id")
	session := s.sessionSnapshot(id)
	if session == nil || session.Status == "deleted" {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if session.WorkspacePath == "" {
		writeError(w, http.StatusConflict, "session workspace is not available")
		return
	}
	if session.IDEAccessUser != "" && session.IDEAccessUser != username {
		writeError(w, http.StatusConflict, "IDE access is already granted to a different host account")
		return
	}
	if err := s.ideAccessManager.Grant(r.Context(), session, username); err != nil {
		writeError(w, http.StatusInternalServerError, "grant IDE access: "+err.Error())
		return
	}
	s.updateSession(id, func(current *Session) { current.IDEAccessUser = username })
	updated := s.sessionSnapshot(id)
	if updated == nil {
		writeError(w, http.StatusNotFound, "session was removed while granting IDE access")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) revokeSessionIDEAccess(w http.ResponseWriter, r *http.Request) {
	if s.token == "" {
		writeError(w, http.StatusServiceUnavailable, "IDE access grants require ANVIL_API_TOKEN to be configured")
		return
	}
	if s.ideAccessManager == nil {
		writeError(w, http.StatusServiceUnavailable, "IDE access grants are not configured")
		return
	}

	id := r.PathValue("id")
	session := s.sessionSnapshot(id)
	if session == nil || session.Status == "deleted" {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if session.IDEAccessUser == "" {
		writeJSON(w, http.StatusOK, session)
		return
	}
	if session.WorkspacePath == "" {
		writeError(w, http.StatusConflict, "session workspace is not available")
		return
	}
	if err := s.ideAccessManager.Revoke(r.Context(), session, session.IDEAccessUser); err != nil {
		writeError(w, http.StatusInternalServerError, "revoke IDE access: "+err.Error())
		return
	}
	s.updateSession(id, func(current *Session) { current.IDEAccessUser = "" })
	updated := s.sessionSnapshot(id)
	if updated == nil {
		writeError(w, http.StatusNotFound, "session was removed while revoking IDE access")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}
