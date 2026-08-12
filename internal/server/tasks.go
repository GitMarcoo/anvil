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
	s.mu.RLock()
	tasks := make([]*Task, 0, len(s.tasks))
	for _, task := range s.tasks {
		tasks = append(tasks, task)
	}
	s.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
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
	task := &Task{ID: id, Status: "queued", Mode: cfg.ExecutionMode, CreatedAt: time.Now().UTC()}
	if cfg.KeepSandbox {
		task.Sandbox = sandboxInfo(id, cfg.PublishPorts)
	}
	s.setTask(task)
	go s.runTask(id, cfg)
	writeJSON(w, http.StatusAccepted, task)
}

func (s *Server) getTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.RLock()
	task := s.tasks[id]
	s.mu.RUnlock()
	if task == nil {
		writeError(w, http.StatusNotFound, "task not found")
		return
	}
	writeJSON(w, http.StatusOK, task)
}

func (s *Server) runTask(id string, cfg config.RunConfig) {
	s.runs <- struct{}{}
	defer func() { <-s.runs }()

	s.updateTask(id, func(t *Task) {
		t.Status = "running"
		t.StartedAt = time.Now().UTC()
	})
	err := s.executor(context.Background(), cfg, s.logger.With("task_id", id))
	s.updateTask(id, func(t *Task) {
		t.EndedAt = time.Now().UTC()
		if err != nil {
			t.Status = "failed"
			t.Error = err.Error()
			return
		}
		t.Status = "completed"
	})
	if err != nil {
		s.logger.Error("task failed", "task_id", id, "error", err)
	}
}

func (s *Server) setTask(task *Task) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks[task.ID] = task
}

func (s *Server) updateTask(id string, fn func(*Task)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task := s.tasks[id]; task != nil {
		fn(task)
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
