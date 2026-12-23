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
	filter, err := labelFilterFrom(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	tasks := []*Task{}
	for _, task := range s.tasksSnapshot() {
		if s.canSee(r, task.OwnerID) && filter.matches(task.Labels) {
			task.Output = ""
			tasks = append(tasks, task)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) createTask(w http.ResponseWriter, r *http.Request) {
	var req CreateTaskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if !s.requireGitAccess(w, r, req.RepositoryURL) {
		return
	}
	task, status, err := s.submitTaskFor(req, "", ownerOf(r))
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, task)
}

// taskRunConfig validates a task request and resolves it into a run configuration.
func taskRunConfig(req CreateTaskRequest) (config.RunConfig, error) {
	if err := validateLabels(req.Labels); err != nil {
		return config.RunConfig{}, err
	}
	timeout, err := parseDuration(req.Timeout)
	if err != nil {
		return config.RunConfig{}, err
	}
	cfg, err := config.LoadRunConfig(config.RunFlags{
		RepositoryURL:      req.RepositoryURL,
		Task:               req.Task,
		TaskID:             "",
		BaseBranch:         req.BaseBranch,
		Agent:              req.Agent,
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
		return cfg, err
	}
	cfg.ContinueBranch = strings.TrimSpace(req.ContinueBranch)
	cfg.ExistingPullRequestURL = strings.TrimSpace(req.PullRequestURL)
	cfg.AllowPushBranch = req.allowPushBranch
	cfg.ContinueRef, cfg.ContinueCommit = req.continueRef, req.continueCommit
	cfg.ReviewOutput = req.reviewOutput
	cfg.ReturnOutput = req.ReturnOutput
	return cfg, nil
}

// submitTask queues a task and starts it in the background. It returns the
// accepted task, or an HTTP status and error when the request is invalid.
func (s *Server) submitTask(req CreateTaskRequest, scheduleID string) (*Task, int, error) {
	return s.submitTaskFor(req, scheduleID, "")
}

// submitTaskFor is submitTask for a given owner; schedules run as theirs.
func (s *Server) submitTaskFor(req CreateTaskRequest, scheduleID string, ownerID string) (*Task, int, error) {
	if req.PullRequest != 0 {
		if status, err := s.onPullRequest(context.Background(), &req, ownerID); err != nil {
			return nil, status, err
		}
	}
	configured := req
	if ownerID != "" && strings.TrimSpace(req.ForgejoToken) == "" {
		// Tasks use their owner's git host connection, for cloning and for
		// opening the pull request. Members never use the server's token.
		if access, ok := s.ownGitHost(context.Background(), ownerID, "", req.RepositoryURL); ok {
			configured.ForgeProvider, configured.ForgejoURL, configured.ForgejoToken = access.Provider, access.BaseURL, access.Token
		} else if req.CreatePR && s.mustUseOwnGit(context.Background(), ownerID) {
			return nil, http.StatusForbidden, errNoOwnForgejo
		}
	}
	cfg, err := taskRunConfig(configured)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	if cfg.Agent == "claude" {
		model, effort := s.claudeDefaults(ownerID)
		if cfg.Model == "" {
			cfg.Model = model
		}
		cfg.Effort = effort
	}
	if s.mustUseOwnGit(context.Background(), ownerID) {
		if connection, err := s.gitConnectionFor(context.Background(), ownerID, "", cfg.RepositoryURL); err != nil || connection == nil {
			return nil, http.StatusForbidden, fmt.Errorf("the task's owner has no git host connection for this repository; connect it under Settings → Keys & connections")
		}
	}
	id, err := taskpkg.NewID()
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("create task id")
	}
	cfg.TaskID = id
	task := &Task{ID: id, OwnerID: ownerID, ExternalID: strings.TrimSpace(req.ExternalID), Status: "queued", Phase: "queued", Mode: cfg.ExecutionMode, CreatedAt: time.Now().UTC(), TaskDetails: TaskDetails{
		Repo:              cfg.RepositoryURL,
		Prompt:            cfg.Task,
		BaseBranch:        cfg.BaseBranch,
		Agent:             cfg.Agent,
		Model:             cfg.Model,
		ScheduleID:        scheduleID,
		ReviewStep:        req.reviewStep,
		ReviewPullRequest: req.reviewPullRequest,
		Labels:            req.Labels,
	}}
	if cfg.KeepSandbox {
		task.Sandbox = sandboxInfo(id, cfg.PublishPorts)
	}
	accepted := cloneTask(task)
	s.setTask(task)
	s.emitTaskEvent(id, "task.queued", "queued", "queued", "Task accepted", nil)
	taskCtx, cancel := context.WithCancel(s.gitContext(context.Background(), ownerID, "", cfg.RepositoryURL))
	s.mu.Lock()
	s.taskCancels[id] = cancel
	s.mu.Unlock()
	go s.runTask(taskCtx, id, cfg)
	return accepted, http.StatusAccepted, nil
}

// TaskResult is what a task run produced, reported by the executor.
type TaskResult struct {
	Status         string
	Branch         string
	Commit         string
	PullRequestURL string
	ChangedFiles   int
	// Review is what the agent wrote to .git/ANVIL_REVIEW.json, for runs
	// with ReviewOutput.
	Review string
	// Output is what the agent wrote to .git/ANVIL_OUTPUT, for runs with
	// ReturnOutput.
	Output string
}

type taskResultKey struct{}

// ReportTaskResult records the outcome of the task running under ctx. The
// executor calls it; outside a server task it does nothing.
func ReportTaskResult(ctx context.Context, result TaskResult) {
	if report, ok := ctx.Value(taskResultKey{}).(func(TaskResult)); ok {
		report(result)
	}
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
	ctx = context.WithValue(ctx, taskResultKey{}, func(result TaskResult) {
		s.updateTask(id, func(t *Task) {
			t.Result = result.Status
			t.Branch = result.Branch
			t.Commit = result.Commit
			t.PullRequestURL = result.PullRequestURL
			t.ChangedFiles = result.ChangedFiles
			t.Review = result.Review
			t.Output = result.Output
		})
	})
	ctx = context.WithValue(ctx, taskTranscriptKey{}, func(data []byte) { s.saveTaskTranscript(id, data) })
	ctx = s.taskBrain2Context(ctx, id)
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
