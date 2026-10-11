package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"anvil/internal/config"
	taskpkg "anvil/internal/task"
)

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"tasks": s.tasksSnapshot()})
}

func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	var req CreateTaskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	timeout, err := parseDuration(req.Timeout)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	cfg, err := config.LoadRunConfig(config.RunFlags{
		RepositoryURL:      req.RepositoryURL,
		Task:               req.Task,
		TaskID:             "",
		BaseBranch:         req.BaseBranch,
		Template:           req.Template,
		Model:              req.Model,
		ExecutionMode:      req.ExecutionMode,
		Timeout:            timeout,
		WorkspaceRoot:      req.WorkspaceRoot,
		KeepWorkspace:      req.KeepWorkspace,
		KeepSandbox:        req.KeepSandbox,
		PublishPorts:       req.PublishPorts,
		ValidationCommands: req.ValidationCommands,
		CommitMessage:      req.CommitMessage,
		CreatePR:           req.CreatePR,
		ForgeProvider:      req.ForgeProvider,
		ForgejoURL:         req.ForgejoURL,
		ForgejoToken:       req.ForgejoToken,
		PRReviewers:        req.PRReviewers,
		AuthorName:         req.AuthorName,
		AuthorEmail:        req.AuthorEmail,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := taskpkg.NewID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create task id")
		return
	}
	cfg.TaskID = id
	task := &Task{ID: id, ExternalID: strings.TrimSpace(req.ExternalID), Status: "queued", Phase: "queued", Mode: cfg.ExecutionMode, CreatedAt: time.Now().UTC()}
	if cfg.KeepSandbox {
		task.Sandbox = sandboxInfo(id, cfg.PublishPorts)
	}
	accepted := cloneTask(task)
	s.setTask(task)
	s.emitTaskEvent(id, "task.queued", "queued", "queued", "Task accepted", nil)
	taskCtx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	s.taskCancels[id] = cancel
	s.mu.Unlock()
	go s.runTask(taskCtx, id, cfg)
	writeJSON(w, http.StatusAccepted, accepted)
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	task := s.taskSnapshot(id)
	if task == nil {
		writeError(w, http.StatusNotFound, "task not found")
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) runTask(ctx context.Context, id string, cfg config.RunConfig) {
	finishQueuedCancellation := func(reason error) {
		s.updateTask(id, func(task *Task) {
			task.Status = "cancelled"
			task.Phase = "cancelled"
			task.Message = "Task cancelled"
			task.EndedAt = time.Now().UTC()
		})
		s.emitTaskEvent(id, "task.cancelled", "cancelled", "cancelled", "Task cancelled", reason)
		s.mu.Lock()
		delete(s.taskCancels, id)
		s.mu.Unlock()
	}
	select {
	case s.runs <- struct{}{}:
	case <-ctx.Done():
		finishQueuedCancellation(ctx.Err())
		return
	}
	if err := ctx.Err(); err != nil {
		<-s.runs
		finishQueuedCancellation(err)
		return
	}
	defer func() {
		<-s.runs
		s.mu.Lock()
		delete(s.taskCancels, id)
		s.mu.Unlock()
	}()

	s.updateTask(id, func(t *Task) {
		t.Status = "running"
		t.Phase = "agent"
		t.Message = "Agent is working"
		t.StartedAt = time.Now().UTC()
	})
	s.emitTaskEvent(id, "task.started", "running", "agent", "Agent is working", nil)
	err := s.executor(ctx, cfg, s.logger.With("task_id", id))
	s.updateTask(id, func(t *Task) {
		t.EndedAt = time.Now().UTC()
		t.Message = "Task finished"
		if ctx.Err() != nil {
			t.Status = "cancelled"
			t.Phase = "cancelled"
			t.Message = "Task cancelled"
			return
		}
		if err != nil {
			t.Status = "failed"
			t.Phase = "failed"
			t.Error = err.Error()
			return
		}
		t.Status = "completed"
		t.Phase = "completed"
	})
	if ctx.Err() != nil {
		s.emitTaskEvent(id, "task.cancelled", "cancelled", "cancelled", "Task cancelled", ctx.Err())
	} else if err != nil {
		s.emitTaskEvent(id, "task.failed", "failed", "failed", "Task failed", err)
	} else {
		s.emitTaskEvent(id, "task.completed", "completed", "completed", "Task completed", nil)
	}
	if err != nil {
		s.logger.Error("task failed", "task_id", id, "error", err)
	}
}

func (s *Server) cancelTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	task := s.tasks[id]
	cancel := s.taskCancels[id]
	if task == nil {
		s.mu.Unlock()
		writeError(w, http.StatusNotFound, "task not found")
		return
	}
	if task.Status != "queued" && task.Status != "running" {
		s.mu.Unlock()
		writeError(w, http.StatusConflict, "task is already finished")
		return
	}
	task.Phase = "cancelling"
	task.Message = "Cancellation requested"
	status := task.Status
	response := cloneTask(task)
	event, watchers := s.appendTaskEventLocked(id, "task.cancellation_requested", status, "cancelling", "Cancellation requested", nil)
	s.saveTaskLocked(task)
	if cancel != nil {
		cancel()
	}
	s.mu.Unlock()
	s.deliverTaskEvent(event, watchers)
	writeJSON(w, http.StatusAccepted, response)
}

func (s *Server) setTask(task *Task) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks[task.ID] = task
	s.saveTaskLocked(task)
}

func (s *Server) updateTask(id string, fn func(*Task)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task := s.tasks[id]; task != nil {
		fn(task)
		s.saveTaskLocked(task)
	}
}

func (s *Server) saveTaskLocked(task *Task) {
	if s.taskStore == nil || task == nil {
		return
	}
	if err := s.taskStore.SaveTask(context.Background(), task); err != nil {
		s.logger.Warn("save task", "task_id", task.ID, "error", err)
	}
}

func parseDuration(value string) (time.Duration, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("invalid timeout: %w", err)
	}
	return d, nil
}
