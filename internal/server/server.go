package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"anvil/internal/config"
	taskpkg "anvil/internal/task"
)

type Executor func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error
type SessionCreator func(ctx context.Context, req CreateSessionRequest, id string, logger *slog.Logger) (*Session, error)
type SessionRemover func(ctx context.Context, session *Session, logger *slog.Logger) error
type SessionPublisher func(ctx context.Context, session *Session, req PublishSessionRequest, logger *slog.Logger) (PublishSessionResponse, error)

type SessionStore interface {
	LoadSessions(ctx context.Context) ([]*Session, error)
	SaveSession(ctx context.Context, session *Session) error
}

type Server struct {
	executor  Executor
	creator   SessionCreator
	remover   SessionRemover
	publisher SessionPublisher
	store     SessionStore
	logger    *slog.Logger
	token     string
	uiDir     string

	mu       sync.RWMutex
	tasks    map[string]*Task
	sessions map[string]*Session
	runs     chan struct{}
}

type Task struct {
	ID        string    `json:"id"`
	Status    string    `json:"status"`
	Error     string    `json:"error,omitempty"`
	Mode      string    `json:"mode,omitempty"`
	Sandbox   *Sandbox  `json:"sandbox,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	StartedAt time.Time `json:"startedAt,omitempty"`
	EndedAt   time.Time `json:"endedAt,omitempty"`
}

type Sandbox struct {
	Name              string   `json:"name"`
	SSHHost           string   `json:"sshHost"`
	AttachCommand     string   `json:"attachCommand"`
	ShellCommand      string   `json:"shellCommand"`
	WebURL            string   `json:"webURL,omitempty"`
	OpenCodeSessionID string   `json:"openCodeSessionId,omitempty"`
	PublishedPorts    []string `json:"publishedPorts,omitempty"`
}

type Session struct {
	ID            string    `json:"id"`
	Status        string    `json:"status"`
	Error         string    `json:"error,omitempty"`
	Mode          string    `json:"mode"`
	RepositoryURL string    `json:"repo,omitempty"`
	WorkspacePath string    `json:"workspacePath,omitempty"`
	Sandbox       *Sandbox  `json:"sandbox,omitempty"`
	CreatedAt     time.Time `json:"createdAt"`
	EndedAt       time.Time `json:"endedAt,omitempty"`
}

type CreateSessionRequest struct {
	RepositoryURL string   `json:"repo"`
	BaseBranch    string   `json:"baseBranch,omitempty"`
	Template      string   `json:"template,omitempty"`
	Model         string   `json:"model,omitempty"`
	Mode          string   `json:"mode,omitempty"`
	Agent         string   `json:"agent,omitempty"`
	WorkspaceRoot string   `json:"workspaceRoot,omitempty"`
	PublishPorts  []string `json:"publishPorts,omitempty"`
	KeepWorkspace bool     `json:"keepWorkspace,omitempty"`
}

type CreateTaskRequest struct {
	RepositoryURL      string   `json:"repo"`
	Task               string   `json:"task"`
	BaseBranch         string   `json:"baseBranch,omitempty"`
	Template           string   `json:"template,omitempty"`
	Model              string   `json:"model,omitempty"`
	ExecutionMode      string   `json:"executionMode,omitempty"`
	Timeout            string   `json:"timeout,omitempty"`
	WorkspaceRoot      string   `json:"workspaceRoot,omitempty"`
	KeepWorkspace      bool     `json:"keepWorkspace,omitempty"`
	KeepSandbox        bool     `json:"keepSandbox,omitempty"`
	PublishPorts       []string `json:"publishPorts,omitempty"`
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

type PublishSessionRequest struct {
	BaseBranch         string   `json:"baseBranch,omitempty"`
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

type PublishSessionResponse struct {
	SessionID      string `json:"sessionId"`
	Status         string `json:"status"`
	Branch         string `json:"branch,omitempty"`
	Commit         string `json:"commit,omitempty"`
	PullRequestURL string `json:"pullRequestUrl,omitempty"`
	ChangedFiles   int    `json:"changedFiles,omitempty"`
}

type PublicConfig struct {
	DefaultModel         string `json:"defaultModel"`
	DefaultTemplate      string `json:"defaultTemplate,omitempty"`
	DefaultWorkspaceRoot string `json:"defaultWorkspaceRoot,omitempty"`
	ForgejoConfigured    bool   `json:"forgejoConfigured"`
}

func New(executor Executor, logger *slog.Logger, token string) *Server {
	return NewWithSessions(executor, nil, nil, logger, token)
}

func NewWithSessions(executor Executor, creator SessionCreator, remover SessionRemover, logger *slog.Logger, token string) *Server {
	return NewWithSessionPublisher(executor, creator, remover, nil, logger, token)
}

func NewWithSessionPublisher(executor Executor, creator SessionCreator, remover SessionRemover, publisher SessionPublisher, logger *slog.Logger, token string) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{executor: executor, creator: creator, remover: remover, publisher: publisher, logger: logger, token: token, tasks: map[string]*Task{}, sessions: map[string]*Session{}, runs: make(chan struct{}, 1)}
}

func (s *Server) SetSessionStore(store SessionStore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.store = store
}

func (s *Server) SetUIDir(dir string) {
	s.uiDir = strings.TrimSpace(dir)
}

func (s *Server) SessionsSnapshot() []*Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		copy := *session
		if session.Sandbox != nil {
			sandbox := *session.Sandbox
			copy.Sandbox = &sandbox
		}
		sessions = append(sessions, &copy)
	}
	return sessions
}

func (s *Server) UpdateSession(id string, fn func(*Session)) {
	s.updateSession(id, fn)
}

func (s *Server) LoadSessions(ctx context.Context, store SessionStore) error {
	sessions, err := store.LoadSessions(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, session := range sessions {
		if reconcileSession(session) {
			if err := store.SaveSession(ctx, session); err != nil {
				return err
			}
		}
		s.sessions[session.ID] = session
	}
	return nil
}

func reconcileSession(session *Session) bool {
	if session == nil || (session.Status != "running" && session.Status != "creating") || session.WorkspacePath == "" {
		return false
	}
	if _, err := os.Stat(session.WorkspacePath); err != nil {
		session.Status = "stale"
		session.Error = "workspace no longer exists"
		session.EndedAt = time.Now().UTC()
		return true
	}
	return false
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /tasks", s.createTask)
	mux.HandleFunc("GET /tasks", s.listTasks)
	mux.HandleFunc("GET /tasks/{id}", s.getTask)
	mux.HandleFunc("POST /sessions", s.createSession)
	mux.HandleFunc("GET /sessions", s.listSessions)
	mux.HandleFunc("GET /sessions/{id}", s.getSession)
	mux.HandleFunc("POST /sessions/{id}/publish", s.publishSession)
	mux.HandleFunc("DELETE /sessions/{id}", s.deleteSession)
	mux.HandleFunc("/opencode/{id}", s.proxyOpenCode)
	mux.HandleFunc("/opencode/{id}/{path...}", s.proxyOpenCode)
	for _, path := range openCodeRootProxyPaths() {
		mux.HandleFunc(path, s.proxyOpenCodeFromReferer)
	}
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /config", s.getConfig)
	mux.HandleFunc("GET /openapi.json", s.openapi)
	if s.uiDir != "" {
		mux.Handle("GET /ui/", http.StripPrefix("/ui/", spaFileServer(s.uiDir)))
		mux.Handle("GET /ui", http.RedirectHandler("/ui/", http.StatusFound))
	}
	return s.auth(mux)
}

func openCodeRootProxyPaths() []string {
	return []string{
		"/agent", "/agent/",
		"/api", "/api/",
		"/assets", "/assets/",
		"/command", "/command/",
		"/event", "/event/",
		"/file", "/file/",
		"/find", "/find/",
		"/global", "/global/",
		"/lsp", "/lsp/",
		"/mcp", "/mcp/",
		"/path", "/path/",
		"/project", "/project/",
		"/provider", "/provider/",
		"/server", "/server/",
		"/session", "/session/",
		"/tui", "/tui/",
		"/vcs", "/vcs/",
	}
}

func (s *Server) proxyOpenCodeFromReferer(w http.ResponseWriter, r *http.Request) {
	id := openCodeSessionIDFromReferer(r.Header.Get("Referer"))
	if id == "" {
		id = openCodeSessionIDFromCookie(r)
	}
	if id == "" {
		id = s.anvilSessionIDFromOpenCodeRoute(r.URL.Path)
	}
	if id == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	prefix := "/opencode/" + id
	if openCodeSessionIDFromCookie(r) == id {
		prefix = ""
	}
	s.proxyOpenCodeWithID(w, r, id, prefix)
}

func (s *Server) proxyOpenCodeFromCookie(w http.ResponseWriter, r *http.Request) {
	id := openCodeSessionIDFromCookie(r)
	if id == "" {
		id = s.anvilSessionIDFromOpenCodeRoute(r.URL.Path)
	}
	if id == "" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	s.proxyOpenCodeWithID(w, r, id, "")
}

func openCodeSessionIDFromReferer(referer string) string {
	parsed, err := url.Parse(referer)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "opencode" {
		return ""
	}
	return parts[1]
}

func openCodeSessionIDFromCookie(r *http.Request) string {
	cookie, err := r.Cookie("anvil_opencode_session")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(cookie.Value)
}

func (s *Server) anvilSessionIDFromOpenCodeRoute(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for index, part := range parts {
		if part == "session" && index+1 < len(parts) {
			return s.anvilSessionIDFromOpenCodeSessionID(parts[index+1])
		}
	}
	return ""
}

func (s *Server) anvilSessionIDFromOpenCodeSessionID(openCodeSessionID string) string {
	if openCodeSessionID == "" {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for id, session := range s.sessions {
		if session != nil && session.Sandbox != nil && session.Sandbox.OpenCodeSessionID == openCodeSessionID {
			return id
		}
	}
	return ""
}

func (s *Server) proxyOpenCode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.URL.Path == "/opencode/"+id || r.URL.Path == "/opencode/"+id+"/" {
		http.SetCookie(w, &http.Cookie{Name: "anvil_opencode_session", Value: id, Path: "/", SameSite: http.SameSiteLaxMode})
		s.mu.RLock()
		session := s.sessions[id]
		s.mu.RUnlock()
		if session != nil && session.Sandbox != nil && session.Sandbox.OpenCodeSessionID != "" {
			serverURL := publicURL(r, "")
			encodedServer := base64.StdEncoding.EncodeToString([]byte(serverURL))
			http.Redirect(w, r, "/server/"+encodedServer+"/session/"+session.Sandbox.OpenCodeSessionID, http.StatusFound)
			return
		}
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	s.proxyOpenCodeWithID(w, r, id, "/opencode/"+id)
}

func (s *Server) proxyOpenCodeWithID(w http.ResponseWriter, r *http.Request, id string, prefix string) {
	s.mu.RLock()
	session := s.sessions[id]
	s.mu.RUnlock()
	if session == nil || session.Sandbox == nil || session.Sandbox.WebURL == "" {
		writeError(w, http.StatusNotFound, "opencode web session not found")
		return
	}
	target, err := url.Parse(session.Sandbox.WebURL)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "invalid opencode web url")
		return
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	originalDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		originalDirector(req)
		req.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
		if req.URL.Path == "" {
			req.URL.Path = "/"
		}
		req.URL.RawQuery = r.URL.RawQuery
		req.Host = target.Host
		req.Header.Del("Accept-Encoding")
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		contentType := resp.Header.Get("Content-Type")
		if !isRewritableOpenCodeResponse(contentType) {
			return nil
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		if strings.Contains(contentType, "text/html") {
			resp.Header.Del("Content-Security-Policy")
			body = rewriteOpenCodeHTML(body, prefix)
		} else {
			body = rewriteOpenCodeCSS(body, prefix)
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.ContentLength = int64(len(body))
		resp.Header.Set("Content-Length", fmt.Sprint(len(body)))
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, req *http.Request, err error) {
		s.logger.Warn("opencode proxy", "session_id", id, "path", req.URL.Path, "error", err)
		writeError(w, http.StatusBadGateway, "opencode proxy: "+err.Error())
	}
	proxy.ServeHTTP(w, r)
}

func isRewritableOpenCodeResponse(contentType string) bool {
	return strings.Contains(contentType, "text/html") ||
		strings.Contains(contentType, "text/css")
}

func rewriteOpenCodeHTML(body []byte, prefix string) []byte {
	replacements := map[string]string{
		`href="/`:    `href="` + prefix + `/`,
		`src="/`:     `src="` + prefix + `/`,
		`content="/`: `content="` + prefix + `/`,
	}
	for old, next := range replacements {
		body = bytes.ReplaceAll(body, []byte(old), []byte(next))
	}
	return body
}

func rewriteOpenCodeCSS(body []byte, prefix string) []byte {
	body = bytes.ReplaceAll(body, []byte(`url(/`), []byte(`url(`+prefix+`/`))
	body = bytes.ReplaceAll(body, []byte(`url("/`), []byte(`url("`+prefix+`/`))
	body = bytes.ReplaceAll(body, []byte(`url('/`), []byte(`url('`+prefix+`/`))
	return body
}

func publicURL(r *http.Request, prefix string) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	if forwardedHost := r.Header.Get("X-Forwarded-Host"); forwardedHost != "" {
		return scheme + "://" + forwardedHost + prefix
	}
	return scheme + "://" + r.Host + prefix
}

func spaFileServer(dir string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := filepath.Join(dir, filepath.Clean(r.URL.Path))
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			files.ServeHTTP(w, r)
			return
		}
		http.ServeFile(w, r, filepath.Join(dir, "index.html"))
	})
}

func (s *Server) listTasks(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	tasks := make([]*Task, 0, len(s.tasks))
	for _, task := range s.tasks {
		tasks = append(tasks, task)
	}
	s.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) getConfig(w http.ResponseWriter, r *http.Request) {
	if id := openCodeSessionIDFromReferer(r.Header.Get("Referer")); id != "" {
		s.proxyOpenCodeWithID(w, r, id, "/opencode/"+id)
		return
	}
	writeJSON(w, http.StatusOK, PublicConfig{
		DefaultModel:         firstEnv("ANVIL_MODEL", config.DefaultModel),
		DefaultTemplate:      os.Getenv("ANVIL_TEMPLATE"),
		DefaultWorkspaceRoot: os.Getenv("ANVIL_WORKSPACE_ROOT"),
		ForgejoConfigured:    os.Getenv("ANVIL_FORGEJO_URL") != "" && os.Getenv("ANVIL_FORGEJO_TOKEN") != "",
	})
}

func firstEnv(name string, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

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
	if session.Status != "running" {
		writeError(w, http.StatusConflict, "session is not running")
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
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		if session.Status == "deleted" {
			continue
		}
		sessions = append(sessions, session)
	}
	s.mu.RUnlock()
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
	session := &Session{ID: id, Status: "creating", Mode: sessionMode(req.Mode), RepositoryURL: req.RepositoryURL, CreatedAt: time.Now().UTC(), Sandbox: sandboxInfo(id, req.PublishPorts)}
	s.setSession(session)
	go s.runSessionCreate(id, req)
	writeJSON(w, http.StatusAccepted, session)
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
	writeJSON(w, http.StatusOK, session)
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
		current.Sandbox = session.Sandbox
	})
	if err != nil {
		s.logger.Error("session create failed", "session_id", id, "error", err)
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

func (s *Server) updateTask(id string, fn func(*Task)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if task := s.tasks[id]; task != nil {
		fn(task)
	}
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ui" || strings.HasPrefix(r.URL.Path, "/ui/") {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/opencode/") {
			next.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/" && openCodeSessionIDFromCookie(r) != "" {
			s.proxyOpenCodeFromCookie(w, r)
			return
		}
		if s.isOpenCodeRootProxyRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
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

func (s *Server) isOpenCodeRootProxyRequest(r *http.Request) bool {
	referer := r.Header.Get("Referer")
	if openCodeSessionIDFromReferer(referer) == "" && openCodeSessionIDFromCookie(r) == "" && s.anvilSessionIDFromOpenCodeRoute(r.URL.Path) == "" {
		return false
	}
	if r.URL.Path == "/config" && strings.Contains(referer, "/ui/") {
		return false
	}
	path := r.URL.Path
	for _, prefix := range []string{"/agent", "/api", "/assets", "/command", "/config", "/event", "/file", "/find", "/global", "/lsp", "/mcp", "/path", "/project", "/provider", "/server", "/session", "/tui", "/vcs"} {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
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
