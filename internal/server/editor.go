package server

import (
	"context"
	"net/http"
	"net/url"
	"time"

	"anvil/internal/sandbox"
)

func (s *Server) sessionEditor(w http.ResponseWriter, r *http.Request) {
	s.serveSessionEditor(w, r, false)
}

func (s *Server) openSessionEditor(w http.ResponseWriter, r *http.Request) {
	s.serveSessionEditor(w, r, true)
}

func (s *Server) serveSessionEditor(w http.ResponseWriter, r *http.Request, redirect bool) {
	id := r.PathValue("id")
	session := s.sessionSnapshot(id)
	if session == nil || session.Status == "deleted" {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if session.Status != "running" || session.Sandbox == nil || session.WorkspacePath == "" {
		writeError(w, http.StatusConflict, "session workspace is not running")
		return
	}
	if s.editorStarter == nil {
		writeError(w, http.StatusServiceUnavailable, "VS Code web editor is not configured")
		return
	}

	s.editorMu.Lock()
	defer s.editorMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	if err := s.editorStarter(ctx, session); err != nil {
		writeError(w, http.StatusBadGateway, "start VS Code web editor: "+err.Error())
		return
	}
	stillRunning := false
	s.updateSession(id, func(current *Session) {
		if current.Status != "running" || current.Sandbox == nil {
			return
		}
		stillRunning = true
		for _, port := range current.Sandbox.PublishedPorts {
			if port == sandbox.VSCodePort {
				return
			}
		}
		current.Sandbox.PublishedPorts = append(current.Sandbox.PublishedPorts, sandbox.VSCodePort)
	})
	if !stillRunning {
		writeError(w, http.StatusConflict, "session stopped while starting editor")
		return
	}

	editorURL := "/preview/" + url.PathEscape(id) + "/" + sandbox.VSCodePort + "/"
	if redirect {
		http.Redirect(w, r, editorURL, http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": editorURL})
}
