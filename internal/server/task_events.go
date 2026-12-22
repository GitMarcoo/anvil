package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

func (s *Server) emitTaskEvent(id string, eventType string, status string, phase string, message string, eventErr error) {
	s.mu.Lock()
	event, watchers := s.appendTaskEventLocked(id, eventType, status, phase, message, eventErr)
	s.mu.Unlock()
	s.deliverTaskEvent(event, watchers)
}

func (s *Server) appendTaskEventLocked(id string, eventType string, status string, phase string, message string, eventErr error) (TaskEvent, []chan TaskEvent) {
	task := s.tasks[id]
	if task == nil {
		return TaskEvent{}, nil
	}
	event := TaskEvent{
		Type:       eventType,
		TaskID:     id,
		ExternalID: task.ExternalID,
		Status:     status,
		Phase:      phase,
		Message:    message,
		Timestamp:  time.Now().UTC(),
	}
	if eventErr != nil {
		event.Error = eventErr.Error()
	}
	s.taskEventLog[id] = append(s.taskEventLog[id], event)
	s.events.publish(Event{Type: eventType, Labels: task.Labels, Task: &event, owner: task.OwnerID})
	watchers := make([]chan TaskEvent, 0, len(s.taskWatchers[id]))
	for watcher := range s.taskWatchers[id] {
		watchers = append(watchers, watcher)
	}
	return event, watchers
}

func (s *Server) deliverTaskEvent(event TaskEvent, watchers []chan TaskEvent) {
	if event.Type == "" {
		return
	}
	for _, watcher := range watchers {
		select {
		case watcher <- event:
		default:
			// A slow consumer must not block task execution.
		}
	}
	if isTerminalTaskEvent(event) {
		s.deliverTaskWebhook(event)
	}
}

func (s *Server) taskEventsHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	if s.tasks[id] == nil {
		s.mu.Unlock()
		writeError(w, http.StatusNotFound, "task not found")
		return
	}
	replay := append([]TaskEvent(nil), s.taskEventLog[id]...)
	watcher := make(chan TaskEvent, 16)
	if s.taskWatchers[id] == nil {
		s.taskWatchers[id] = map[chan TaskEvent]struct{}{}
	}
	s.taskWatchers[id][watcher] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.taskWatchers[id], watcher)
		s.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming is not supported")
		return
	}
	writeTaskEvents(w, replay)
	flusher.Flush()
	if len(replay) > 0 && isTerminalTaskEvent(replay[len(replay)-1]) {
		return
	}
	for {
		select {
		case event := <-watcher:
			writeTaskEvents(w, []TaskEvent{event})
			flusher.Flush()
			if isTerminalTaskEvent(event) {
				return
			}
		case <-r.Context().Done():
			return
		}
	}
}

func isTerminalTaskEvent(event TaskEvent) bool {
	return event.Type == "task.completed" || event.Type == "task.failed" || event.Type == "task.cancelled"
}

func writeTaskEvents(w http.ResponseWriter, events []TaskEvent) {
	for _, event := range events {
		body, err := json.Marshal(event)
		if err != nil {
			continue
		}
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.Type, body)
	}
}
