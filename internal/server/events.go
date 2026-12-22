package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GET /events streams what happens to an account's tasks and sessions, so a
// program can react without asking for every one of them. Recent events are
// kept in memory: a reader that reconnects with Last-Event-ID misses nothing,
// and one that was away too long (or while Anvil restarted) gets a "reset"
// event, after which it should list the tasks and sessions again.

const eventLogSize = 2000

var (
	eventHeartbeat  = 25 * time.Second
	agentStateCheck = 2 * time.Second
)

// Event is one entry of the stream: Task or Session is set, by its type.
type Event struct {
	ID        string            `json:"id"`
	Type      string            `json:"type"`
	Timestamp time.Time         `json:"timestamp"`
	Labels    map[string]string `json:"labels,omitempty"`
	Task      *TaskEvent        `json:"task,omitempty"`
	Session   *SessionEvent     `json:"session,omitempty"`

	owner string
}

type SessionEvent struct {
	SessionID string `json:"sessionId"`
	// Thread is set when the event is about one of the workspace's extra sessions.
	Thread         string `json:"thread,omitempty"`
	Repo           string `json:"repo,omitempty"`
	Status         string `json:"status"`
	Error          string `json:"error,omitempty"`
	PullRequestURL string `json:"pullRequestUrl,omitempty"`
	// AgentState and AgentWaitingFor are as in the session list.
	AgentState      string `json:"agentState,omitempty"`
	AgentWaitingFor string `json:"agentWaitingFor,omitempty"`
}

// eventHub keeps the recent events. Its zero value is ready to use. It has its
// own lock and never takes the server's, so it can be used while that is held.
type eventHub struct {
	mu sync.Mutex
	// run tells this start of Anvil apart, as numbering starts again with it.
	run     string
	last    int64
	log     []Event
	changed chan struct{}

	readers   int
	stopWatch chan struct{}
	// watchDone closes when the last started watcher has returned.
	watchDone   chan struct{}
	agentStates map[string]agentActivity
}

func (h *eventHub) initLocked() {
	if h.changed == nil {
		h.changed = make(chan struct{})
		h.run = strconv.FormatInt(time.Now().UnixMilli(), 36)
		h.agentStates = map[string]agentActivity{}
	}
}

func (h *eventHub) publish(event Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.initLocked()
	h.last++
	event.ID = h.idLocked(h.last)
	event.Timestamp = time.Now().UTC()
	h.log = append(h.log, event)
	if len(h.log) > eventLogSize {
		h.log = append([]Event(nil), h.log[len(h.log)-eventLogSize:]...)
	}
	close(h.changed)
	h.changed = make(chan struct{})
}

func (h *eventHub) idLocked(number int64) string {
	return h.run + "-" + strconv.FormatInt(number, 10)
}

// position is where a reader starts: after the event it last saw, or at the
// end. known is false when that event is no longer kept.
func (h *eventHub) position(lastEventID string) (after int64, id string, known bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.initLocked()
	run, number, _ := strings.Cut(lastEventID, "-")
	seen, err := strconv.ParseInt(number, 10, 64)
	if err == nil && run == h.run && seen >= h.last-int64(len(h.log)) && seen <= h.last {
		return seen, h.idLocked(seen), true
	}
	return h.last, h.idLocked(h.last), false
}

// next returns the events after a position, and a channel that closes when
// there are more. missed is set when some are no longer kept.
func (h *eventHub) next(after int64) (events []Event, last int64, missed bool, more <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	first := h.last - int64(len(h.log))
	if after < first {
		return nil, h.last, true, h.changed
	}
	return append([]Event(nil), h.log[after-first:]...), h.last, false, h.changed
}

// addReader starts watch for the first reader and stops it after the last.
// For the first reader, seed first records the agents' states as they are,
// so only what changes after it connects becomes an event. Call it before
// position.
func (h *eventHub) addReader(seed func(), watch func(stop <-chan struct{})) (remove func()) {
	h.mu.Lock()
	h.readers++
	var stop, done, previous chan struct{}
	if h.readers == 1 {
		stop, done, previous = make(chan struct{}), make(chan struct{}), h.watchDone
		h.stopWatch, h.watchDone = stop, done
	}
	h.mu.Unlock()
	if stop != nil {
		// The last reader's watcher may still be in a pass; once it has
		// returned, the states it kept are stale and start again from now.
		if previous != nil {
			<-previous
		}
		h.mu.Lock()
		h.agentStates = map[string]agentActivity{}
		h.mu.Unlock()
		seed()
		go func() {
			defer close(done)
			watch(stop)
		}()
	}
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.readers--; h.readers == 0 {
			close(h.stopWatch)
		}
	}
}

// forgetAgentsExcept drops the states of agents that no longer exist.
func (h *eventHub) forgetAgentsExcept(live map[string]bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for key := range h.agentStates {
		if !live[key] {
			delete(h.agentStates, key)
		}
	}
}

// agentChanged records an agent's state and reports whether it is new.
func (h *eventHub) agentChanged(key string, now agentActivity) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.initLocked()
	before, ok := h.agentStates[key]
	if !ok {
		before.State = "not-started"
	}
	if before.State == now.State && before.WaitingFor == now.WaitingFor {
		return false
	}
	if now.State == "not-started" {
		delete(h.agentStates, key)
	} else {
		h.agentStates[key] = agentActivity{State: now.State, WaitingFor: now.WaitingFor}
	}
	return true
}

func sessionEvent(eventType string, session *Session) Event {
	return Event{Type: eventType, Labels: session.Labels, owner: session.OwnerID, Session: &SessionEvent{
		SessionID: session.ID, Repo: session.RepositoryURL, Status: session.Status, Error: session.Error, PullRequestURL: session.PullRequestURL,
	}}
}

// publishSessionChange publishes what an update changed about a session.
func (s *Server) publishSessionChange(beforeStatus, beforePullRequest string, session *Session) {
	if session.Status != beforeStatus {
		eventType := "session.status"
		if session.Status == "deleted" {
			eventType = "session.deleted"
		}
		s.events.publish(sessionEvent(eventType, session))
	}
	if session.PullRequestURL != beforePullRequest && session.PullRequestURL != "" {
		s.events.publish(sessionEvent("session.pull_request", session))
	}
}

// watchAgentStates publishes when a terminal agent starts, finishes or waits
// for someone. The agents only leave their state in a file, so it is read
// every few seconds, and only while someone reads events.
func (s *Server) watchAgentStates(stop <-chan struct{}) {
	ticker := time.NewTicker(agentStateCheck)
	defer ticker.Stop()
	for {
		s.publishAgentStates(true)
		select {
		case <-ticker.C:
		case <-stop:
			return
		}
	}
}

// publishAgentStates records each terminal agent's state, and with publish
// set publishes those that changed.
func (s *Server) publishAgentStates(publish bool) {
	live := map[string]bool{}
	defer func() { s.events.forgetAgentsExcept(live) }()
	for _, session := range s.SessionsSnapshot() {
		if session.Status == "deleted" {
			continue
		}
		check := func(key, thread string) {
			live[key] = true
			activity := s.terminalActivity(key)
			if !s.events.agentChanged(key, activity) || !publish {
				return
			}
			event := sessionEvent("session.agent", session)
			event.Session.Thread, event.Session.AgentState, event.Session.AgentWaitingFor = thread, activity.State, activity.WaitingFor
			s.events.publish(event)
		}
		check(terminalKey(session.ID, false), "")
		for _, thread := range session.Threads {
			check(threadTerminalKey(session.ID, false, thread.ID), thread.ID)
		}
	}
}

// eventsHandler is GET /events, optionally with ?label= as for the lists.
func (s *Server) eventsHandler(w http.ResponseWriter, r *http.Request) {
	filter, err := labelFilterFrom(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming is not supported")
		return
	}
	asked := r.Header.Get("Last-Event-ID")
	if asked == "" {
		asked = r.URL.Query().Get("lastEventId")
	}
	defer s.events.addReader(func() { s.publishAgentStates(false) }, s.watchAgentStates)()
	after, id, known := s.events.position(asked)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	// The first event says where the reader is, so it can come back to it.
	first := "ready"
	if asked != "" && !known {
		first = "reset"
	}
	writeEvent(w, id, first, map[string]string{"id": id, "type": first})
	flusher.Flush()

	heartbeat := time.NewTicker(eventHeartbeat)
	defer heartbeat.Stop()
	for {
		events, last, missed, more := s.events.next(after)
		if missed {
			_, id, _ := s.events.position("")
			writeEvent(w, id, "reset", map[string]string{"id": id, "type": "reset"})
		}
		for _, event := range events {
			scope := ScopeTasks
			if event.Session != nil {
				scope = ScopeSessions
			}
			if s.canSee(r, event.owner) && scopesCover(r.Context(), scope) && filter.matches(event.Labels) {
				writeEvent(w, event.ID, event.Type, event)
			}
		}
		after = last
		if missed || len(events) > 0 {
			flusher.Flush()
		}
		select {
		case <-more:
		case <-heartbeat.C:
			// A revoked token or disabled account must not keep reading.
			if !s.stillSignedIn(r) {
				return
			}
			_, _ = fmt.Fprint(w, ": still here\n\n")
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func writeEvent(w http.ResponseWriter, id, eventType string, data any) {
	body, err := json.Marshal(data)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", id, eventType, body)
}
