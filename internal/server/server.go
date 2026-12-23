package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"anvil/internal/config"
	gitpkg "anvil/internal/git"
	"anvil/internal/sandbox"
)

type Executor func(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error
type SessionCreator func(ctx context.Context, req CreateSessionRequest, id string, logger *slog.Logger) (*Session, error)
type SessionRemover func(ctx context.Context, session *Session, logger *slog.Logger) error
type SessionPublisher func(ctx context.Context, session *Session, req PublishSessionRequest, logger *slog.Logger) (PublishSessionResponse, error)
type SessionRestarter func(ctx context.Context, session *Session, logger *slog.Logger)
type SessionStopper func(ctx context.Context, session *Session, logger *slog.Logger) error

type IDEAccessManager interface {
	Grant(ctx context.Context, session *Session, username string) error
	Revoke(ctx context.Context, session *Session, username string) error
}

type SessionStore interface {
	LoadSessions(ctx context.Context) ([]*Session, error)
	SaveSession(ctx context.Context, session *Session) error
}

type TaskStore interface {
	LoadTasks(ctx context.Context) ([]*Task, error)
	SaveTask(ctx context.Context, task *Task) error
}

type Server struct {
	pullRequestStates      pullRequestStateCache
	executor               Executor
	creator                SessionCreator
	remover                SessionRemover
	publisher              SessionPublisher
	restarter              SessionRestarter
	stopper                SessionStopper
	editorStarter          SessionEditorStarter
	ideAccessManager       IDEAccessManager
	store                  SessionStore
	taskStore              TaskStore
	transcriptDir          string
	scheduleStore          ScheduleStore
	reviewsOnce            sync.Once
	reviewState            *reviewManager
	brain2Once             sync.Once
	notesOnce              sync.Once
	preferencesOnce        sync.Once
	preferenceState        *preferenceState
	notes                  *noteState
	brain2State            *brain2State
	reviewPoll             time.Duration
	events                 eventHub
	agentMessageLog        agentMessageLog
	agentLocks             keyedLocks
	sleeping               sync.Map // workspaces being put to sleep; see wakeSession
	workspaceTemplateStore WorkspaceTemplateStore
	secrets                SecretManager
	auth                   *authState
	connections            *connectionState
	integrations           integrationState
	oauth                  *oauthState
	sandboxConfigurator    SandboxConfigurator
	brokerServers          sync.Map
	activityOnce           sync.Once
	activityLog            *activityTracker
	envBuilder             EnvironmentBuilder
	envProber              EnvironmentProber
	envBuilds              sync.Map
	sandboxInspector       SandboxInspector
	mcpServers             sync.Map
	settings               settingsCache
	mcpHandler             http.Handler
	gitClient              *gitpkg.Client
	taskWebhookURL         string
	taskWebhookSecret      string
	logger                 *slog.Logger
	version                string
	updates                updateState
	uiDir                  string
	systemMu               sync.Mutex
	diagnoseMu             sync.Mutex
	systemCache            *systemSnapshot
	systemCommand          sandbox.CommandRunner
	codexCommand           sandbox.CommandRunner
	codexLoginExec         func(context.Context, string) *exec.Cmd
	codexLogins            sync.Map
	systemHost             func(context.Context) hostStats
	systemStorage          func(context.Context, []sandbox.InventoryEntry) map[string]sandboxStorage
	lastDiagnose           time.Time
	storageMu              sync.Mutex
	storage                map[string]sandboxStorage
	storageCheckedAt       time.Time
	storageRunning         bool

	mu                  sync.RWMutex
	editorMu            sync.Mutex
	gitOps              sync.Mutex
	tasks               map[string]*Task
	taskCancels         map[string]context.CancelFunc
	taskEventLog        map[string][]TaskEvent
	taskWatchers        map[string]map[chan TaskEvent]struct{}
	sessions            map[string]*Session
	schedules           map[string]*Schedule
	workspaceTemplates  map[string]*WorkspaceTemplate
	previewPortCache    map[string]previewPortCacheEntry
	titleRefreshPending map[string]bool
	titleRefreshAfter   map[string]time.Time
	runs                chan struct{}

	terminalsMu sync.Mutex
	terminals   map[string]*terminalProcess
}

type Task struct {
	ID         string    `json:"id"`
	OwnerID    string    `json:"ownerId,omitempty"`
	ExternalID string    `json:"externalId,omitempty"`
	Status     string    `json:"status"`
	Phase      string    `json:"phase,omitempty"`
	Message    string    `json:"message,omitempty"`
	Error      string    `json:"error,omitempty"`
	Mode       string    `json:"mode,omitempty"`
	Sandbox    *Sandbox  `json:"sandbox,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	StartedAt  time.Time `json:"startedAt,omitempty"`
	EndedAt    time.Time `json:"endedAt,omitempty"`
	TaskDetails
}

// TaskDetails describes what a task was asked to do and what it produced.
type TaskDetails struct {
	Repo       string `json:"repo,omitempty"`
	Prompt     string `json:"prompt,omitempty"`
	BaseBranch string `json:"baseBranch,omitempty"`
	Agent      string `json:"agent,omitempty"`
	Model      string `json:"model,omitempty"`
	ScheduleID string `json:"scheduleId,omitempty"`
	// ScheduleName is the schedule's name when the run started.
	ScheduleName   string `json:"scheduleName,omitempty"`
	Result         string `json:"result,omitempty"`
	Branch         string `json:"branch,omitempty"`
	Commit         string `json:"commit,omitempty"`
	PullRequestURL string `json:"pullRequestUrl,omitempty"`
	// Review is a review loop run's findings (.git/ANVIL_REVIEW.json).
	Review       string `json:"review,omitempty"`
	ChangedFiles int    `json:"changedFiles,omitempty"`
	// ReviewStep is review or fix for a review loop's run (the loop is
	// ExternalID), on pull request ReviewPullRequest.
	ReviewStep        string `json:"reviewStep,omitempty"`
	ReviewPullRequest int64  `json:"reviewPullRequest,omitempty"`
	// Labels are the creator's own; see validateLabels.
	Labels map[string]string `json:"labels,omitempty"`
	// Output is what the agent wrote to .git/ANVIL_OUTPUT, for tasks created
	// with returnOutput. Lists leave it out.
	Output string `json:"output,omitempty"`
	// FollowUpOf is the earlier task whose open pull request this run continued.
	FollowUpOf string `json:"followUpOf,omitempty"`
}

type TaskEvent struct {
	Type       string    `json:"type"`
	TaskID     string    `json:"taskId"`
	ExternalID string    `json:"externalId,omitempty"`
	Status     string    `json:"status"`
	Phase      string    `json:"phase,omitempty"`
	Message    string    `json:"message,omitempty"`
	Error      string    `json:"error,omitempty"`
	Timestamp  time.Time `json:"timestamp"`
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
	ID                  string   `json:"id"`
	OwnerID             string   `json:"ownerId,omitempty"`
	Status              string   `json:"status"`
	Error               string   `json:"error,omitempty"`
	Mode                string   `json:"mode"`
	Agent               string   `json:"agent,omitempty"`
	Model               string   `json:"model,omitempty"`
	Template            string   `json:"template,omitempty"`
	DebugEnabled        bool     `json:"debugEnabled,omitempty"`
	IDEAccessUser       string   `json:"ideAccessUser,omitempty"`
	IsMain              bool     `json:"isMain,omitempty"`
	AutoStart           bool     `json:"autoStart,omitempty"`
	Title               string   `json:"title,omitempty"`
	RepositoryURL       string   `json:"repo,omitempty"`
	WorkspacePath       string   `json:"workspacePath,omitempty"`
	Sandbox             *Sandbox `json:"sandbox,omitempty"`
	PublishBranch       string   `json:"publishBranch,omitempty"`
	PullRequestURL      string   `json:"pullRequestUrl,omitempty"`
	LastPublishedCommit string   `json:"lastPublishedCommit,omitempty"`
	// PullRequestURLs are all it opened, the latest (PullRequestURL) last, so
	// a review can go back to the agent that made the pull request.
	PullRequestURLs []string  `json:"pullRequestUrls,omitempty"`
	Usage           *Usage    `json:"usage,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
	EndedAt         time.Time `json:"endedAt,omitempty"`
	// Labels are the creator's own; see validateLabels.
	Labels map[string]string `json:"labels,omitempty"`
	// SleepReason is "idle" when Anvil stopped the sandbox because nothing used it.
	SleepReason string `json:"sleepReason,omitempty"`
	// Threads are the workspace's extra sessions, each on its own worktree.
	Threads        []Thread  `json:"threads,omitempty"`
	KeepAwakeUntil time.Time `json:"keepAwakeUntil,omitempty"`
	// Computed for responses.
	LastActivityAt time.Time `json:"lastActivityAt,omitempty"`
	// AgentSubagents are what the Main agent's subagents are doing, while it works.
	AgentSubagents []string `json:"agentSubagents,omitempty"`
	// AgentState is the Main agent terminal's state; see agentActivity.
	AgentState         string `json:"agentState,omitempty"`
	AgentWaitingFor    string `json:"agentWaitingFor,omitempty"`
	AgentStateReported bool   `json:"agentStateReported,omitempty"`
	// AgentWorkingSince and AgentOutputRate (bytes per second) are set while
	// the Main agent is working.
	AgentWorkingSince time.Time `json:"agentWorkingSince,omitempty"`
	AgentOutputRate   float64   `json:"agentOutputRate,omitempty"`
	SleepsAt          time.Time `json:"sleepsAt,omitempty"`
}

type Usage struct {
	Cost       float64 `json:"cost,omitempty"`
	Input      int64   `json:"input,omitempty"`
	Output     int64   `json:"output,omitempty"`
	Reasoning  int64   `json:"reasoning,omitempty"`
	CacheRead  int64   `json:"cacheRead,omitempty"`
	CacheWrite int64   `json:"cacheWrite,omitempty"`
}

type UsageByModel struct {
	ProviderID string  `json:"providerId"`
	ModelID    string  `json:"modelId"`
	Agent      string  `json:"agent,omitempty"`
	Cost       float64 `json:"cost,omitempty"`
	Input      int64   `json:"input,omitempty"`
	Output     int64   `json:"output,omitempty"`
	Reasoning  int64   `json:"reasoning,omitempty"`
	CacheRead  int64   `json:"cacheRead,omitempty"`
	CacheWrite int64   `json:"cacheWrite,omitempty"`
}

type UsageMessage struct {
	MessageID  string  `json:"messageId"`
	ProviderID string  `json:"providerId,omitempty"`
	ModelID    string  `json:"modelId,omitempty"`
	Agent      string  `json:"agent,omitempty"`
	Cost       float64 `json:"cost,omitempty"`
	Input      int64   `json:"input,omitempty"`
	Output     int64   `json:"output,omitempty"`
	Reasoning  int64   `json:"reasoning,omitempty"`
	CacheRead  int64   `json:"cacheRead,omitempty"`
	CacheWrite int64   `json:"cacheWrite,omitempty"`
}

type UsageReport struct {
	SessionID         string         `json:"sessionId"`
	OpenCodeSessionID string         `json:"openCodeSessionId,omitempty"`
	Totals            Usage          `json:"totals"`
	ByModel           []UsageByModel `json:"byModel,omitempty"`
	Messages          []UsageMessage `json:"messages,omitempty"`
}

type CreateSessionRequest struct {
	RepositoryURL string   `json:"repo"`
	BaseBranch    string   `json:"baseBranch,omitempty"`
	Template      string   `json:"template,omitempty"`
	Model         string   `json:"model,omitempty"`
	DebugEnabled  bool     `json:"debugEnabled,omitempty"`
	IsMain        bool     `json:"isMain,omitempty"`
	AutoStart     *bool    `json:"autoStart,omitempty"`
	Mode          string   `json:"mode,omitempty"`
	Agent         string   `json:"agent,omitempty"`
	WorkspaceRoot string   `json:"workspaceRoot,omitempty"`
	PublishPorts  []string `json:"publishPorts,omitempty"`
	KeepWorkspace bool     `json:"keepWorkspace,omitempty"`
	// StartAgent starts a terminal workspace's agent as soon as the sandbox
	// is ready, without waiting for a browser to open its terminal, so it can
	// be followed from the Claude or ChatGPT app. Instruction is the agent's
	// first message (Claude Code and Codex).
	StartAgent  bool   `json:"startAgent,omitempty"`
	Instruction string `json:"instruction,omitempty"`
	// Labels are kept with the session, for its creator to find it by.
	Labels map[string]string `json:"labels,omitempty"`
}

type CreateTaskRequest struct {
	ExternalID    string `json:"externalId,omitempty"`
	RepositoryURL string `json:"repo"`
	Task          string `json:"task"`
	BaseBranch    string `json:"baseBranch,omitempty"`
	// Agent is opencode (default) or claude.
	Agent              string   `json:"agent,omitempty"`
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
	// Set by schedule follow-ups: continue this branch and update its pull request.
	ContinueBranch string `json:"continueBranch,omitempty"`
	PullRequestURL string `json:"pullRequestUrl,omitempty"`
	// PullRequest is the number of an open pull request to work on: the task
	// starts from its branch and, with createPR, pushes to it.
	PullRequest int64 `json:"pullRequest,omitempty"`
	// ReturnOutput keeps what the agent writes to .git/ANVIL_OUTPUT.
	ReturnOutput bool              `json:"returnOutput,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	// Set by Anvil itself, never from a request body.
	allowPushBranch   string
	continueRef       string
	continueCommit    string
	reviewOutput      bool
	reviewStep        string
	reviewPullRequest int64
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
	DefaultSmallModel    string `json:"defaultSmallModel"`
	DefaultTemplate      string `json:"defaultTemplate,omitempty"`
	DefaultWorkspaceRoot string `json:"defaultWorkspaceRoot,omitempty"`
	IDEAccessUser        string `json:"ideAccessUser,omitempty"`
	IDEAccessEnabled     bool   `json:"ideAccessEnabled"`
	ForgejoConfigured    bool   `json:"forgejoConfigured"`
	ForgejoURL           string `json:"forgejoUrl,omitempty"`
	IdleTimeoutMinutes   int    `json:"idleTimeoutMinutes"`
}

type PublicRepository struct {
	FullName string `json:"fullName"`
	CloneURL string `json:"cloneUrl"`
	HTMLURL  string `json:"htmlUrl,omitempty"`
	// Source is the host the repository was listed from, such as gitlab.com.
	Source   string `json:"source,omitempty"`
	Provider string `json:"provider,omitempty"`
}

// SessionEditorStarter starts the session's VS Code web editor and returns the
// host port it is published on. knownHostPort is passed when Anvil already
// knows it, so the starter can skip slow sbx port queries.
type SessionEditorStarter func(ctx context.Context, session *Session, knownHostPort string) (string, error)

func New(executor Executor, logger *slog.Logger) *Server {
	return NewWithSessions(executor, nil, nil, logger)
}

func NewWithSessions(executor Executor, creator SessionCreator, remover SessionRemover, logger *slog.Logger) *Server {
	return NewWithSessionPublisher(executor, creator, remover, nil, logger)
}

func NewWithSessionPublisher(executor Executor, creator SessionCreator, remover SessionRemover, publisher SessionPublisher, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{executor: executor, creator: creator, remover: remover, publisher: publisher, ideAccessManager: systemIDEAccessManager{}, logger: logger, tasks: map[string]*Task{}, taskCancels: map[string]context.CancelFunc{}, taskEventLog: map[string][]TaskEvent{}, taskWatchers: map[string]map[chan TaskEvent]struct{}{}, sessions: map[string]*Session{}, schedules: map[string]*Schedule{}, workspaceTemplates: map[string]*WorkspaceTemplate{}, previewPortCache: map[string]previewPortCacheEntry{}, titleRefreshPending: map[string]bool{}, titleRefreshAfter: map[string]time.Time{}, runs: make(chan struct{}, 1)}
}

func (s *Server) SetSessionEditorStarter(starter SessionEditorStarter) {
	s.editorStarter = starter
}

func (s *Server) SetSessionRestarter(restarter SessionRestarter) {
	s.restarter = restarter
}

func (s *Server) SetSessionStopper(stopper SessionStopper) {
	if stopper == nil {
		s.stopper = nil
		return
	}
	s.stopper = func(ctx context.Context, session *Session, logger *slog.Logger) error {
		// Brain2 gets the workspace's sessions while the sandbox is there.
		if session.Status == "running" {
			s.brain2BeforeStop(ctx, session)
		}
		return stopper(ctx, session, logger)
	}
}

func (s *Server) SetIDEAccessManager(manager IDEAccessManager) {
	s.ideAccessManager = manager
}

func (s *Server) SetGitClient(client *gitpkg.Client) {
	s.gitClient = client
}

func (s *Server) SetSessionStore(store SessionStore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.store = store
}

func (s *Server) SetTaskStore(store TaskStore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.taskStore = store
}

func (s *Server) SetTaskWebhook(url string, secret string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.taskWebhookURL = strings.TrimSpace(url)
	s.taskWebhookSecret = strings.TrimSpace(secret)
}

func (s *Server) LoadTasks(ctx context.Context, store TaskStore) error {
	tasks, err := store.LoadTasks(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, task := range tasks {
		if task == nil {
			continue
		}
		if task.Status == "queued" || task.Status == "running" {
			task.Status = "failed"
			task.Phase = "failed"
			task.Message = "Anvil restarted before task completed"
			task.Error = "task interrupted by Anvil restart"
			task.EndedAt = time.Now().UTC()
			if err := store.SaveTask(ctx, task); err != nil {
				return err
			}
		}
		s.tasks[task.ID] = task
	}
	return nil
}

func (s *Server) SetUIDir(dir string) {
	s.uiDir = strings.TrimSpace(dir)
}

const keptPullRequests = 50

// addPullRequest makes url the workspace's latest pull request.
func (session *Session) addPullRequest(url string) {
	urls := []string{}
	for _, known := range append(append([]string(nil), session.PullRequestURLs...), session.PullRequestURL) {
		if known != "" && known != url && !slices.Contains(urls, known) {
			urls = append(urls, known)
		}
	}
	urls = append(urls, url)
	// A new slice each time: snapshots share the old one.
	session.PullRequestURL, session.PullRequestURLs = url, urls[max(0, len(urls)-keptPullRequests):]
}

func cloneSession(session *Session) *Session {
	if session == nil {
		return nil
	}
	copy := *session
	if session.Sandbox != nil {
		sandbox := *session.Sandbox
		copy.Sandbox = &sandbox
	}
	copy.Threads = append([]Thread(nil), session.Threads...)
	return &copy
}

func cloneTask(task *Task) *Task {
	if task == nil {
		return nil
	}
	copy := *task
	if task.Sandbox != nil {
		sandbox := *task.Sandbox
		copy.Sandbox = &sandbox
	}
	return &copy
}

func (s *Server) sessionSnapshot(id string) *Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneSession(s.sessions[id])
}

func (s *Server) taskSnapshot(id string) *Task {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneTask(s.tasks[id])
}

func (s *Server) tasksSnapshot() []*Task {
	s.mu.RLock()
	defer s.mu.RUnlock()
	tasks := make([]*Task, 0, len(s.tasks))
	for _, task := range s.tasks {
		tasks = append(tasks, cloneTask(task))
	}
	return tasks
}

func (s *Server) SessionsSnapshot() []*Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		sessions = append(sessions, cloneSession(session))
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

func (s *Server) getConfig(w http.ResponseWriter, r *http.Request) {
	if id := openCodeSessionIDFromReferer(r.Header.Get("Referer")); id != "" {
		s.proxyOpenCodeWithID(w, r, id, "/opencode/"+id)
		return
	}
	ideAccessUser := strings.TrimSpace(os.Getenv("ANVIL_IDE_USER"))
	writeJSON(w, http.StatusOK, PublicConfig{
		DefaultModel:         firstEnv("ANVIL_MODEL", config.DefaultModel),
		DefaultSmallModel:    firstEnv("ANVIL_SMALL_MODEL", config.DefaultSmallModel),
		DefaultTemplate:      os.Getenv("ANVIL_TEMPLATE"),
		DefaultWorkspaceRoot: os.Getenv("ANVIL_WORKSPACE_ROOT"),
		IDEAccessUser:        ideAccessUser,
		IDEAccessEnabled:     ideAccessUser != "" && s.ideAccessManager != nil,
		ForgejoConfigured:    os.Getenv("ANVIL_FORGEJO_URL") != "" && os.Getenv("ANVIL_FORGEJO_TOKEN") != "",
		ForgejoURL:           strings.TrimSpace(os.Getenv("ANVIL_FORGEJO_URL")),
		IdleTimeoutMinutes:   int(idleTimeout() / time.Minute),
	})
}

func firstEnv(name string, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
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
		return err
	}
	return nil
}
