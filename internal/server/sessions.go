package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	taskpkg "anvil/internal/task"
)

const (
	sessionCreateTimeout  = 30 * time.Minute
	sessionRestoreTimeout = 10 * time.Minute
)

func (s *Server) publishSession(w http.ResponseWriter, r *http.Request) {
	if s.publisher == nil {
		writeError(w, http.StatusNotImplemented, "session publishing is not configured")
		return
	}
	id := r.PathValue("id")
	session := s.sessionSnapshot(id)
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
	s.gitOps.Lock()
	result, err := s.publisher(r.Context(), session, req, s.logger.With("session_id", id))
	s.gitOps.Unlock()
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
	session := s.sessionSnapshot(id)
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if session.Status != "running" && session.Status != "restoring" {
		writeError(w, http.StatusConflict, "session is not running")
		return
	}
	s.closeSessionTerminals(id)
	if err := s.stopper(r.Context(), session, s.logger.With("session_id", id)); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	endedAt := time.Now().UTC()
	s.updateSession(id, func(session *Session) {
		if session.Status == "deleted" {
			return
		}
		session.Status = "stopped"
		session.Error = ""
		session.EndedAt = endedAt
		if session.Sandbox != nil {
			session.Sandbox.WebURL = ""
			session.Sandbox.OpenCodeSessionID = ""
		}
	})
	session.Status = "stopped"
	session.Error = ""
	session.EndedAt = endedAt
	if session.Sandbox != nil {
		session.Sandbox.WebURL = ""
		session.Sandbox.OpenCodeSessionID = ""
	}
	writeJSON(w, http.StatusOK, session)
}

func (s *Server) restartSession(w http.ResponseWriter, r *http.Request) {
	if s.restarter == nil {
		writeError(w, http.StatusNotImplemented, "session restart is not configured")
		return
	}
	id := r.PathValue("id")
	session := s.sessionSnapshot(id)
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if session.Mode != "opencode-web" && session.Mode != "terminal" {
		writeError(w, http.StatusConflict, "only web and terminal sessions can be restarted")
		return
	}
	if session.WorkspacePath == "" {
		if workspacePath := recoverSessionWorkspace(session.ID); workspacePath != "" {
			session.WorkspacePath = workspacePath
			s.updateSession(id, func(current *Session) { current.WorkspacePath = workspacePath })
		}
	}
	if session.WorkspacePath == "" {
		writeError(w, http.StatusConflict, "session workspace is not available")
		return
	}
	restoreSession := *session
	responseSession := *session
	responseSession.Status = "restoring"
	responseSession.Error = ""
	started := false
	s.updateSession(id, func(session *Session) {
		if session.Status == "deleted" {
			return
		}
		session.Status = "restoring"
		session.Error = ""
		started = true
	})
	if !started {
		writeError(w, http.StatusConflict, "session was deleted before restart")
		return
	}
	s.closeSessionTerminals(id)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), sessionRestoreTimeout)
		defer cancel()
		s.restarter(ctx, &restoreSession, s.logger.With("session_id", id))
	}()
	writeJSON(w, http.StatusAccepted, &responseSession)
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		if session.Status != "deleted" {
			sessions = append(sessions, cloneSession(session))
		}
	}
	s.mu.RUnlock()
	for _, session := range sessions {
		if session.Mode == "opencode-web" && session.Status == "running" && shouldRefreshOpenCodeTitle(session.Title) {
			s.scheduleOpenCodeTitleRefresh(session)
		}
	}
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
	// Leave the title empty until OpenCode has enough activity to generate a useful one.
	session := &Session{ID: id, Status: "creating", Mode: sessionMode(req.Mode), Agent: req.Agent, Model: req.Model, Template: strings.TrimSpace(req.Template), DebugEnabled: req.DebugEnabled, IsMain: req.IsMain, RepositoryURL: req.RepositoryURL, CreatedAt: time.Now().UTC(), Sandbox: sandboxInfo(id, req.PublishPorts)}
	accepted := cloneSession(session)
	s.setSession(session)
	go s.runSessionCreate(id, req)
	writeJSON(w, http.StatusAccepted, accepted)
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	session := s.sessionSnapshot(id)
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	populateSessionUsage(r.Context(), []*Session{session})
	writeJSON(w, http.StatusOK, session)
}

// renameSession sets a user-chosen title. An empty title returns the session to
// automatic naming from its conversation.
func (s *Server) renameSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title *string `json:"title"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Title == nil {
		writeError(w, http.StatusBadRequest, "title is required")
		return
	}
	title := strings.Join(strings.Fields(*req.Title), " ")
	if len([]rune(title)) > 80 {
		title = string([]rune(title)[:80])
	}
	id := r.PathValue("id")
	found := false
	s.updateSession(id, func(session *Session) {
		if session.Status == "deleted" {
			return
		}
		found = true
		session.Title = title
	})
	if !found {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if title == "" {
		s.mu.Lock()
		delete(s.titleRefreshAfter, id)
		s.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, s.sessionSnapshot(id))
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	session := s.sessionSnapshot(id)
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	endedAt := time.Now().UTC()
	s.updateSession(id, func(session *Session) {
		if session.Status == "deleted" {
			return
		}
		session.Status = "deleted"
		session.IsMain = false
		session.EndedAt = endedAt
	})
	session.Status = "deleted"
	session.EndedAt = endedAt
	s.closeSessionTerminals(id)
	if s.remover != nil {
		sessionCopy := *session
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

func recoverSessionWorkspace(id string) string {
	roots := []string{os.Getenv("ANVIL_WORKSPACE_ROOT"), "/var/lib/anvil/workspaces", os.TempDir()}
	seen := map[string]bool{}
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" || seen[root] {
			continue
		}
		seen[root] = true
		path := filepath.Join(root, "anvil-"+id, "repo")
		info, err := os.Stat(path)
		if err == nil && info.IsDir() {
			return path
		}
	}
	return ""
}

func (s *Server) runSessionCreate(id string, req CreateSessionRequest) {
	ctx, cancel := context.WithTimeout(context.Background(), sessionCreateTimeout)
	defer cancel()
	select {
	case s.runs <- struct{}{}:
	case <-ctx.Done():
		err := fmt.Errorf("session creation timed out waiting for an available runner after %s", sessionCreateTimeout)
		s.updateSession(id, func(current *Session) {
			if current.Status != "deleted" {
				current.Status = "failed"
				current.Error = err.Error()
				current.EndedAt = time.Now().UTC()
			}
		})
		s.logger.Error("session create timed out in queue", "session_id", id, "error", err)
		return
	}
	defer func() { <-s.runs }()

	session, err := s.creator(ctx, req, id, s.logger.With("session_id", id))
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("session creation timed out after %s: %w", sessionCreateTimeout, ctx.Err())
	}
	deleted := false
	s.updateSession(id, func(current *Session) {
		if current.Status == "deleted" {
			deleted = true
			return
		}
		if err != nil {
			current.Status = "failed"
			current.Error = err.Error()
			current.EndedAt = time.Now().UTC()
			if session != nil {
				current.WorkspacePath = session.WorkspacePath
				if session.Agent != "" {
					current.Agent = session.Agent
				}
				if session.Model != "" {
					current.Model = session.Model
				}
				if session.Sandbox != nil {
					current.Sandbox = session.Sandbox
				}
			}
			return
		}
		current.Status = "running"
		current.WorkspacePath = session.WorkspacePath
		current.Agent = session.Agent
		current.Model = session.Model
		if session.Template != "" {
			current.Template = session.Template
		}
		current.IsMain = session.IsMain
		current.Sandbox = session.Sandbox
	})
	if deleted && session != nil && s.remover != nil {
		if cleanupErr := s.remover(context.Background(), session, s.logger.With("session_id", id)); cleanupErr != nil {
			s.logger.Warn("clean up session created after deletion", "session_id", id, "error", cleanupErr)
		}
	}
	if err != nil {
		s.logger.Error("session create failed", "session_id", id, "error", err)
	}
}

func (s *Server) setSession(session *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unmarkOtherMainSessionsLocked(session)
	s.sessions[session.ID] = session
	s.saveSessionLocked(session)
}

func (s *Server) unmarkOtherMainSessionsLocked(session *Session) {
	if session == nil || !session.IsMain {
		return
	}
	for _, existing := range s.sessions {
		if existing.ID == session.ID || !existing.IsMain || strings.TrimSpace(existing.RepositoryURL) != strings.TrimSpace(session.RepositoryURL) {
			continue
		}
		existing.IsMain = false
		s.saveSessionLocked(existing)
	}
}

func (s *Server) setSessionMain(id string, isMain bool) *Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.sessions[id]
	if session == nil || session.Status == "deleted" {
		return nil
	}
	if isMain {
		s.unmarkOtherMainSessionsLocked(&Session{ID: session.ID, RepositoryURL: session.RepositoryURL, IsMain: true})
	}
	session.IsMain = isMain
	s.saveSessionLocked(session)
	return cloneSession(session)
}

func (s *Server) updateSession(id string, fn func(*Session)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if session := s.sessions[id]; session != nil {
		before := sandboxRuntimeKey(session)
		fn(session)
		s.unmarkOtherMainSessionsLocked(session)
		// Port lookups cost an sbx call, so only drop them when the sandbox changed.
		if sandboxRuntimeKey(session) != before {
			delete(s.previewPortCache, id)
		}
		if session.Status == "deleted" {
			delete(s.titleRefreshAfter, id)
		}
		s.saveSessionLocked(session)
	}
}

func sandboxRuntimeKey(session *Session) string {
	if session.Sandbox == nil {
		return session.Status
	}
	return session.Status + "|" + session.Sandbox.Name + "|" + session.Sandbox.WebURL + "|" + strings.Join(session.Sandbox.PublishedPorts, ",")
}

func (s *Server) saveSessionLocked(session *Session) {
	if s.store == nil || session == nil {
		return
	}
	if err := s.store.SaveSession(context.Background(), cloneSession(session)); err != nil {
		s.logger.Warn("save session", "session_id", session.ID, "error", err)
	}
}
