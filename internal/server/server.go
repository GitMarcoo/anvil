package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"anvil/internal/config"
	taskpkg "anvil/internal/task"
)

type Executor func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error

type Server struct {
	executor Executor
	logger   *slog.Logger
	token    string

	mu    sync.RWMutex
	tasks map[string]*Task
	runs  chan struct{}
}

type Task struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	StartedAt time.Time `json:"startedAt,omitempty"`
	EndedAt   time.Time `json:"endedAt,omitempty"`
}

type CreateTaskRequest struct {
	RepositoryURL      string   `json:"repo"`
	Task               string   `json:"task"`
	BaseBranch         string   `json:"baseBranch,omitempty"`
	Template           string   `json:"template,omitempty"`
	Model              string   `json:"model,omitempty"`
	Timeout            string   `json:"timeout,omitempty"`
	WorkspaceRoot      string   `json:"workspaceRoot,omitempty"`
	KeepWorkspace      bool     `json:"keepWorkspace,omitempty"`
	ValidationCommands []string `json:"validationCommands,omitempty"`
	CommitMessage      string   `json:"commitMessage,omitempty"`
	CreatePR           bool     `json:"createPR,omitempty"`
	ForgeProvider      string   `json:"forgeProvider,omitempty"`
	ForgejoURL         string   `json:"forgejoURL,omitempty"`
	ForgejoToken       string   `json:"forgejoToken,omitempty"`
	PRReviewers        []string `json:"prReviewers,omitempty"`
	AuthorName         string   `json:"authorName,omitempty"`
	AuthorEmail        string   `json:"authorEmail,omitempty"`
}

func New(executor Executor, logger *slog.Logger, token string) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{executor: executor, logger: logger, token: token, tasks: map[string]*Task{}, runs: make(chan struct{}, 1)}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /tasks", s.createTask)
	mux.HandleFunc("GET /tasks/{id}", s.getTask)
	mux.HandleFunc("GET /healthz", s.healthz)
	return s.auth(mux)
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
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
		BaseBranch:         req.BaseBranch,
		Template:           req.Template,
		Model:              req.Model,
		Timeout:            timeout,
		WorkspaceRoot:      req.WorkspaceRoot,
		KeepWorkspace:      req.KeepWorkspace,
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
	task := &Task{ID: id, Status: "queued", CreatedAt: time.Now().UTC()}
	s.setTask(task)
	go s.runTask(id, cfg)
	writeJSON(w, http.StatusAccepted, task)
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

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.token != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if got == "" || got != s.token {
				writeError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func ListenAndServe(ctx context.Context, address string, handler http.Handler) error {
	srv := &http.Server{Addr: address, Handler: handler}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("listen and serve: %w", err)
	}
	return nil
}
