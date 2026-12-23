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
	if err := s.sessionForgejo(r.Context(), session, &req); err != nil {
		writeError(w, http.StatusForbidden, err.Error())
		return
	}
	s.gitOps.Lock()
	result, err := s.publisher(s.gitContext(r.Context(), session.OwnerID, id, session.RepositoryURL), session, req, s.logger.With("session_id", id))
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
			session.addPullRequest(result.PullRequestURL)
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
	if session.Status == "running" && session.Sandbox != nil && session.WorkspacePath != "" {
		s.reopenQueuedNotes(r.Context(), session, "", "agent")
		for _, thread := range session.Threads {
			s.reopenQueuedNotes(r.Context(), session, thread.ID, threadAgentKind(thread.ID))
		}
	}
	s.closeSessionTerminals(id)
	if err := s.stopper(r.Context(), session, s.logger.With("session_id", id)); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.revokeSessionTokens(id)
	endedAt := time.Now().UTC()
	s.updateSession(id, func(session *Session) {
		if session.Status == "deleted" {
			return
		}
		session.Status = "stopped"
		session.Error = ""
		session.SleepReason = ""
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
	id := r.PathValue("id")
	restore, status, err := s.beginSessionRestart(id)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), sessionRestoreTimeout)
		defer cancel()
		s.restarter(s.sessionContext(ctx, id), restore, s.logger.With("session_id", id))
	}()
	response := *restore
	response.Status = "restoring"
	response.Error = ""
	writeJSON(w, http.StatusAccepted, &response)
}

// RestartSessionAndWait restarts a session like the Restart button and
// returns when the restore has finished, so callers can limit how many
// sandboxes start at once.
func (s *Server) RestartSessionAndWait(ctx context.Context, id string) error {
	restore, _, err := s.beginSessionRestart(id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, sessionRestoreTimeout)
	defer cancel()
	s.restarter(s.sessionContext(ctx, id), restore, s.logger.With("session_id", id))
	return nil
}

// beginSessionRestart checks that the session can be restarted and marks it
// restoring. It returns the session to restore, or an HTTP status and error.
func (s *Server) beginSessionRestart(id string) (*Session, int, error) {
	if s.restarter == nil {
		return nil, http.StatusNotImplemented, fmt.Errorf("session restart is not configured")
	}
	session := s.sessionSnapshot(id)
	if session == nil {
		return nil, http.StatusNotFound, fmt.Errorf("session not found")
	}
	if session.Mode != "opencode-web" && session.Mode != "terminal" {
		return nil, http.StatusConflict, fmt.Errorf("only web and terminal sessions can be restarted")
	}
	if session.WorkspacePath == "" {
		if workspacePath := recoverSessionWorkspace(session.ID); workspacePath != "" {
			session.WorkspacePath = workspacePath
			s.updateSession(id, func(current *Session) { current.WorkspacePath = workspacePath })
		}
	}
	if session.WorkspacePath == "" {
		return nil, http.StatusConflict, fmt.Errorf("session workspace is not available")
	}
	started := false
	s.updateSession(id, func(session *Session) {
		if session.Status == "deleted" {
			return
		}
		session.Status = "restoring"
		session.Error = ""
		session.SleepReason = ""
		started = true
	})
	if !started {
		return nil, http.StatusConflict, fmt.Errorf("session was deleted before restart")
	}
	s.closeSessionTerminals(id)
	return session, 0, nil
}

// setAutoStartHandler sets whether a session's sandbox is started again when
// Anvil starts after it was running.
func (s *Server) setAutoStartHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AutoStart *bool `json:"autoStart"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AutoStart == nil {
		writeError(w, http.StatusBadRequest, "autoStart is required")
		return
	}
	id := r.PathValue("id")
	found := false
	s.updateSession(id, func(session *Session) {
		if session.Status == "deleted" {
			return
		}
		found = true
		session.AutoStart = *req.AutoStart
	})
	if !found {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	writeJSON(w, http.StatusOK, s.sessionSnapshot(id))
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	filter, err := labelFilterFrom(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mu.RLock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		if session.Status != "deleted" && s.canSee(r, session.OwnerID) && filter.matches(session.Labels) {
			copy := cloneSession(session)
			s.decorateSleep(copy)
			sessions = append(sessions, copy)
		}
	}
	s.mu.RUnlock()
	for _, session := range sessions {
		// The dashboard lists every workspace's state without asking each one.
		s.decorateAgents(session)
		if session.Mode == "opencode-web" && session.Status == "running" && shouldRefreshOpenCodeTitle(session.Title) {
			s.scheduleOpenCodeTitleRefresh(session)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

// decorateAgents fills in what the workspace's agents are doing.
func (s *Server) decorateAgents(session *Session) {
	activity := s.terminalActivity(terminalKey(session.ID, false))
	session.AgentState, session.AgentWaitingFor, session.AgentStateReported = activity.State, activity.WaitingFor, activity.Reported
	session.AgentWorkingSince, session.AgentOutputRate, session.AgentSubagents = activity.WorkingSince, activity.OutputRate, activity.Subagents
	for i := range session.Threads {
		s.decorateThread(session.ID, &session.Threads[i])
	}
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
	if err := validateLabels(req.Labels); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.requireGitAccess(w, r, req.RepositoryURL) {
		return
	}
	accepted, err := s.newSession(ownerOf(r), req, nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, accepted)
}

// newSession registers a workspace for owner and creates it in the background.
// prepare, when set, fills in the workspace before it is saved.
func (s *Server) newSession(owner string, req CreateSessionRequest, prepare func(*Session)) (*Session, error) {
	id, err := taskpkg.NewID()
	if err != nil {
		return nil, errors.New("create session id")
	}
	// Main sandboxes start with Anvil unless the request says otherwise.
	autoStart := req.IsMain
	if req.AutoStart != nil {
		autoStart = *req.AutoStart
	}
	// Leave the title empty until OpenCode has enough activity to generate a useful one.
	session := &Session{ID: id, OwnerID: owner, Status: "creating", Mode: sessionMode(req.Mode), Agent: req.Agent, Model: req.Model, Template: strings.TrimSpace(req.Template), DebugEnabled: req.DebugEnabled, IsMain: req.IsMain, AutoStart: autoStart, RepositoryURL: req.RepositoryURL, Labels: req.Labels, CreatedAt: time.Now().UTC(), Sandbox: sandboxInfo(id, req.PublishPorts)}
	if prepare != nil {
		prepare(session)
	}
	accepted := cloneSession(session)
	s.setSession(session)
	go s.runSessionCreate(id, req)
	return accepted, nil
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	session := s.sessionSnapshot(id)
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	populateSessionUsage(r.Context(), []*Session{session})
	s.decorateAgents(session)
	s.decorateSleep(session)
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
	running := session.Status == "running"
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
	s.revokeSessionTokens(id)
	if s.remover != nil {
		sessionCopy := *session
		go func() {
			if running {
				s.brain2BeforeStop(context.Background(), &sessionCopy)
			}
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

	session, err := s.creator(s.sessionContext(ctx, id), req, id, s.logger.With("session_id", id))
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
		return
	}
	if req.StartAgent && !deleted {
		if startErr := s.startAgent(id, "", req.Instruction); startErr != nil {
			s.logger.Warn("start agent after create", "session_id", id, "error", startErr)
		}
	}
}

func (s *Server) setSession(session *Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unmarkOtherMainSessionsLocked(session)
	s.sessions[session.ID] = session
	s.saveSessionLocked(session)
	s.events.publish(sessionEvent("session.created", session))
}

func (s *Server) unmarkOtherMainSessionsLocked(session *Session) {
	if session == nil || !session.IsMain {
		return
	}
	for _, existing := range s.sessions {
		// One Main sandbox per repository per person.
		if existing.ID == session.ID || !existing.IsMain || existing.OwnerID != session.OwnerID || strings.TrimSpace(existing.RepositoryURL) != strings.TrimSpace(session.RepositoryURL) {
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
		s.unmarkOtherMainSessionsLocked(&Session{ID: session.ID, OwnerID: session.OwnerID, RepositoryURL: session.RepositoryURL, IsMain: true})
		// A newly pinned Main sandbox starts with Anvil, like a new one.
		if !session.IsMain {
			session.AutoStart = true
		}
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
		status, pullRequest := session.Status, session.PullRequestURL
		fn(session)
		s.publishSessionChange(status, pullRequest, session)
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
