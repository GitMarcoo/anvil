package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Auto-sleep: a running sandbox stops on its own once nothing has used it for
// the idle timeout. Files, branches and agent history stay; opening the
// workspace again wakes it. Anything that touches a session counts as use:
// an attached terminal, terminal output (an agent working), and requests to
// its preview, chat, editor, API routes or the credential broker.

const (
	defaultIdleTimeout = 30 * time.Minute
	sleepCheckInterval = time.Minute
	maxKeepAwake       = 12 * time.Hour
	SleepReasonIdle    = "idle"
)

type activityTracker struct {
	mu      sync.Mutex
	last    map[string]time.Time
	started time.Time
}

func newActivityTracker() *activityTracker {
	return &activityTracker{last: map[string]time.Time{}, started: time.Now()}
}

// idleTimeout reads ANVIL_IDLE_TIMEOUT ("45m", "2h"); "0" or "off" disables sleep.
func idleTimeout() time.Duration {
	value := strings.TrimSpace(os.Getenv("ANVIL_IDLE_TIMEOUT"))
	if value == "" {
		return defaultIdleTimeout
	}
	if value == "0" || strings.EqualFold(value, "off") {
		return 0
	}
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed < time.Minute {
		return defaultIdleTimeout
	}
	return parsed
}

func (s *Server) activity() *activityTracker {
	s.activityOnce.Do(func() {
		if s.activityLog == nil {
			s.activityLog = newActivityTracker()
		}
	})
	return s.activityLog
}

// touchSession records that something used the session just now.
func (s *Server) touchSession(id string) {
	if id == "" {
		return
	}
	tracker := s.activity()
	tracker.mu.Lock()
	tracker.last[id] = time.Now()
	tracker.mu.Unlock()
}

// lastActivity is the latest use, counting Anvil's own start as use so a
// restart never puts everything to sleep at once.
func (s *Server) lastActivity(id string) time.Time {
	tracker := s.activity()
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	last := tracker.last[id]
	if last.Before(tracker.started) {
		last = tracker.started
	}
	return last
}

// sessionActivityPath finds the session a request is about, for routes that
// count as using it. The session list does not: the dashboard polls it.
func sessionActivityPath(path string) string {
	parts := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 3)
	if len(parts) < 2 || parts[1] == "" {
		return ""
	}
	switch parts[0] {
	case "sessions", "terminal", "preview", "opencode":
		return parts[1]
	}
	return ""
}

func (s *Server) trackActivity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := sessionActivityPath(r.URL.Path); id != "" {
			s.touchSession(id)
		}
		next.ServeHTTP(w, r)
	})
}

// hasAttachedTerminal reports whether a browser has a terminal of the session
// open. Browsers that only watch (the Studio page) don't count.
func (s *Server) hasAttachedTerminal(id string) bool {
	s.terminalsMu.Lock()
	defer s.terminalsMu.Unlock()
	for key, process := range s.terminals {
		if !strings.HasPrefix(key, id+":") {
			continue
		}
		process.mu.Lock()
		attached := false
		for client := range process.clients {
			attached = attached || (!client.watching && !process.exited)
		}
		process.mu.Unlock()
		if attached {
			return true
		}
	}
	return false
}

// sleepsAt is when the session will sleep if nothing uses it; zero when it
// isn't running or sleep is off.
func (s *Server) sleepsAt(session *Session) time.Time {
	timeout := idleTimeout()
	if timeout == 0 || session.Status != "running" || session.Sandbox == nil || s.stopper == nil {
		return time.Time{}
	}
	at := s.lastActivity(session.ID).Add(timeout)
	if session.KeepAwakeUntil.After(at) {
		at = session.KeepAwakeUntil
	}
	return at
}

// decorateSleep fills in the computed sleep fields for API responses.
func (s *Server) decorateSleep(session *Session) {
	if session == nil {
		return
	}
	session.LastActivityAt = s.lastActivity(session.ID)
	session.SleepsAt = s.sleepsAt(session)
	if !session.SleepsAt.IsZero() && s.hasAttachedTerminal(session.ID) {
		// An open terminal keeps it awake; the countdown starts when it closes.
		session.SleepsAt = time.Time{}
	}
}

// RunSleeper puts idle sandboxes to sleep until ctx ends.
func (s *Server) RunSleeper(ctx context.Context) {
	ticker := time.NewTicker(sleepCheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.sleepIdleSessions(ctx, now)
		}
	}
}

func (s *Server) sleepIdleSessions(ctx context.Context, now time.Time) {
	if idleTimeout() == 0 || s.stopper == nil {
		return
	}
	for _, session := range s.SessionsSnapshot() {
		at := s.sleepsAt(session)
		if at.IsZero() || now.Before(at) || s.hasAttachedTerminal(session.ID) {
			continue
		}
		s.putToSleep(ctx, session, true)
	}
}

// putToSleep stops a session's sandbox; with idle only if nothing used it
// since. Whoever wakes it meanwhile waits until that is over.
func (s *Server) putToSleep(ctx context.Context, session *Session, idle bool) {
	logger := s.logger.With("session_id", session.ID)
	done := make(chan struct{})
	if _, already := s.sleeping.LoadOrStore(session.ID, done); already {
		return
	}
	defer func() {
		s.sleeping.Delete(session.ID)
		close(done)
	}()
	unread := s.unreadNotes(session)
	if idle {
		// That can take a while. A message counts as use before it looks
		// whether the workspace is going to sleep, so none is missed.
		current := s.sessionSnapshot(session.ID)
		if current == nil {
			return
		}
		if at := s.sleepsAt(current); at.IsZero() || time.Now().Before(at) || s.hasAttachedTerminal(session.ID) {
			return
		}
	}
	// Only now that the agents really stop: one that goes on still reads them.
	s.reopenNotes(unread)
	s.closeSessionTerminals(session.ID)
	stopCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := s.stopper(stopCtx, session, logger); err != nil {
		logger.Warn("put idle sandbox to sleep", "error", err)
		return
	}
	s.revokeSessionTokens(session.ID)
	s.updateSession(session.ID, func(current *Session) {
		if current.Status != "running" {
			return
		}
		current.Status = "stopped"
		current.Error = ""
		current.SleepReason = SleepReasonIdle
		current.EndedAt = time.Now().UTC()
		if current.Sandbox != nil {
			current.Sandbox.WebURL = ""
			current.Sandbox.OpenCodeSessionID = ""
		}
	})
	logger.Info("sandbox went to sleep after being idle", "idle_timeout", idleTimeout())
}

// keepAwake keeps a running session awake for up to 12 hours.
func (s *Server) keepAwake(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Hours float64 `json:"hours"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	duration := time.Duration(req.Hours * float64(time.Hour))
	if duration < 0 || duration > maxKeepAwake {
		writeError(w, http.StatusBadRequest, "hours must be between 0 and 12")
		return
	}
	id := r.PathValue("id")
	found := false
	s.updateSession(id, func(current *Session) {
		found = true
		if duration == 0 {
			current.KeepAwakeUntil = time.Time{}
		} else {
			current.KeepAwakeUntil = time.Now().Add(duration).UTC()
		}
	})
	if !found {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	session := s.sessionSnapshot(id)
	s.decorateSleep(session)
	writeJSON(w, http.StatusOK, session)
}

// sleepNow puts a running session to sleep immediately.
func (s *Server) sleepNow(w http.ResponseWriter, r *http.Request) {
	session := s.sessionSnapshot(r.PathValue("id"))
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if session.Status != "running" || s.stopper == nil {
		writeError(w, http.StatusConflict, "session is not running")
		return
	}
	s.putToSleep(r.Context(), session, false)
	writeJSON(w, http.StatusOK, s.sessionSnapshot(session.ID))
}
