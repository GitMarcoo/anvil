package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	taskpkg "anvil/internal/task"
)

func (s *Server) publishSession(w http.ResponseWriter, r *http.Request) {
	if s.publisher == nil {
		writeError(w, http.StatusNotImplemented, "session publishing is not configured")
		return
	}
	id := r.PathValue("id")
	s.mu.RLock()
	session := s.sessions[id]
	s.mu.RUnlock()
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if !canPublishSession(session) {
		writeError(w, http.StatusConflict, "session cannot be published")
		return
	}
	var req PublishSessionRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json")
			return
		}
	}
	result, err := s.publisher(r.Context(), session, req, s.logger.With("session_id", id))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.updateSession(id, func(session *Session) {
		if result.Branch != "" {
			session.PublishBranch = result.Branch
		}
		if result.PullRequestURL != "" {
			session.PullRequestURL = result.PullRequestURL
		}
		if result.Commit != "" {
			session.LastPublishedCommit = result.Commit
		}
	})
	writeJSON(w, http.StatusOK, result)
}

func canPublishSession(session *Session) bool {
	if session == nil || session.WorkspacePath == "" {
		return false
	}
	return session.Status == "running" || session.Status == "stopped" || session.Status == "stale"
}

func (s *Server) stopSession(w http.ResponseWriter, r *http.Request) {
	if s.stopper == nil {
		writeError(w, http.StatusNotImplemented, "session stop is not configured")
		return
	}
	id := r.PathValue("id")
	s.mu.RLock()
	session := s.sessions[id]
	s.mu.RUnlock()
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if session.Status != "running" && session.Status != "restoring" {
		writeError(w, http.StatusConflict, "session is not running")
		return
	}
	if err := s.stopper(r.Context(), session, s.logger.With("session_id", id)); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.updateSession(id, func(session *Session) {
		session.Status = "stopped"
		session.Error = ""
		session.EndedAt = time.Now().UTC()
		if session.Sandbox != nil {
			session.Sandbox.WebURL = ""
			session.Sandbox.OpenCodeSessionID = ""
		}
	})
	writeJSON(w, http.StatusOK, session)
}

func (s *Server) restartSession(w http.ResponseWriter, r *http.Request) {
	if s.restarter == nil {
		writeError(w, http.StatusNotImplemented, "session restart is not configured")
		return
	}
	id := r.PathValue("id")
	s.mu.RLock()
	session := s.sessions[id]
	s.mu.RUnlock()
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if session.Mode != "opencode-web" && session.Mode != "terminal" {
		writeError(w, http.StatusConflict, "only web and terminal sessions can be restarted")
		return
	}
	if session.WorkspacePath == "" {
		writeError(w, http.StatusConflict, "session workspace is not available")
		return
	}
	s.updateSession(id, func(session *Session) {
		session.Status = "restoring"
		session.Error = ""
	})
	sessionCopy := *session
	if session.Sandbox != nil {
		sandboxCopy := *session.Sandbox
		sessionCopy.Sandbox = &sandboxCopy
	}
	go s.restarter(context.Background(), &sessionCopy, s.logger.With("session_id", id))
	writeJSON(w, http.StatusAccepted, session)
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		if session.Status == "deleted" {
			continue
		}
		copy := *session
		if session.Sandbox != nil {
			sandbox := *session.Sandbox
			copy.Sandbox = &sandbox
		}
		sessions = append(sessions, &copy)
	}
	s.mu.RUnlock()
	for _, session := range sessions {
		if session.Mode != "opencode-web" || session.WorkspacePath == "" || session.Sandbox == nil || session.Sandbox.WebURL == "" {
			continue
		}
		title, err := openCodeSessionTitle(r.Context(), session.Sandbox.WebURL, session.WorkspacePath)
		if err != nil || title == "" || title == session.Title {
			continue
		}
		session.Title = title
		s.updateSession(session.ID, func(current *Session) {
			current.Title = title
		})
	}
	populateSessionUsage(r.Context(), sessions)
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	if s.creator == nil {
		writeError(w, http.StatusNotImplemented, "sessions are not configured")
		return
	}
	var req CreateSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	id, err := taskpkg.NewID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create session id")
		return
	}
	session := &Session{ID: id, Status: "creating", Mode: sessionMode(req.Mode), Agent: req.Agent, Title: sessionOverview(req.RepositoryURL), RepositoryURL: req.RepositoryURL, CreatedAt: time.Now().UTC(), Sandbox: sandboxInfo(id, req.PublishPorts)}
	s.setSession(session)
	go s.runSessionCreate(id, req)
	writeJSON(w, http.StatusAccepted, session)
}

func sessionOverview(repositoryURL string) string {
	path := strings.TrimSpace(repositoryURL)
	if at := strings.LastIndex(path, "@"); at >= 0 {
		path = path[at+1:]
	}
	path = strings.TrimPrefix(path, "https://")
	path = strings.TrimPrefix(path, "http://")
	path = strings.TrimPrefix(path, "ssh://")
	path = strings.TrimPrefix(path, "git://")
	path = strings.Trim(path, "/")
	path = strings.TrimSuffix(path, ".git")
	if path == "" {
		return "Interactive coding session"
	}
	return "Interactive coding session for " + path
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.RLock()
	session := s.sessions[id]
	s.mu.RUnlock()
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	copy := *session
	if session.Sandbox != nil {
		sandbox := *session.Sandbox
		copy.Sandbox = &sandbox
	}
	populateSessionUsage(r.Context(), []*Session{&copy})
	writeJSON(w, http.StatusOK, &copy)
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.RLock()
	session := s.sessions[id]
	s.mu.RUnlock()
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	s.updateSession(id, func(session *Session) {
		session.Status = "deleted"
		session.EndedAt = time.Now().UTC()
	})
	if s.remover != nil {
		sessionCopy := *session
		if session.Sandbox != nil {
			sandboxCopy := *session.Sandbox
			sessionCopy.Sandbox = &sandboxCopy
		}
		go func() {
			if err := s.remover(context.Background(), &sessionCopy, s.logger.With("session_id", id)); err != nil {
				s.logger.Warn("delete session cleanup", "session_id", id, "error", err)
			}
		}()
	}
	writeJSON(w, http.StatusOK, session)
}

func sandboxInfo(id string, ports []string) *Sandbox {
	name := "anvil-" + id
	return &Sandbox{
		Name:           name,
		SSHHost:        name + ".sbx",
		AttachCommand:  "sbx run --name " + name,
		ShellCommand:   "sbx exec -it " + name + " bash",
		PublishedPorts: ports,
	}
}

func sessionMode(mode string) string {
	mode = strings.TrimSpace(mode)
	if mode == "" {
		return "opencode-tui"
	}
	return mode
}

func (s *Server) runSessionCreate(id string, req CreateSessionRequest) {
	s.runs <- struct{}{}
	defer func() { <-s.runs }()

	session, err := s.creator(context.Background(), req, id, s.logger.With("session_id", id))
	s.updateSession(id, func(current *Session) {
		if err != nil {
			current.Status = "failed"
			current.Error = err.Error()
			current.EndedAt = time.Now().UTC()
			return
		}
		current.Status = "running"
		current.WorkspacePath = session.WorkspacePath
		current.Agent = session.Agent
		current.Sandbox = session.Sandbox
	})
	if err != nil {
		s.logger.Error("session create failed", "session_id", id, "error", err)
	}
}

func (s *Server) setSession(session *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[session.ID] = session
	s.saveSessionLocked(session)
}

func (s *Server) updateSession(id string, fn func(*Session)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if session := s.sessions[id]; session != nil {
		fn(session)
		s.saveSessionLocked(session)
	}
}

func (s *Server) saveSessionLocked(session *Session) {
	if s.store == nil || session == nil {
		return
	}
	copy := *session
	if session.Sandbox != nil {
		sandbox := *session.Sandbox
		copy.Sandbox = &sandbox
	}
	if err := s.store.SaveSession(context.Background(), &copy); err != nil {
		s.logger.Warn("save session", "session_id", copy.ID, "error", err)
	}
}
