package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"anvil/internal/config"
	"anvil/internal/forge"
	gitpkg "anvil/internal/git"
	"anvil/internal/safefs"
	"anvil/internal/sandbox"
	"anvil/internal/server"
	taskpkg "anvil/internal/task"
	"anvil/internal/workspace"
)

func createSession(ctx context.Context, req server.CreateSessionRequest, id string, logger *slog.Logger) (*server.Session, error) {
	if req.RepositoryURL == "" {
		return nil, fmt.Errorf("repo is required")
	}
	if err := gitpkg.ValidateRepositoryURL(req.RepositoryURL); err != nil {
		return nil, fmt.Errorf("invalid repo: %w", err)
	}
	mode := req.Mode
	if mode == "" {
		mode = "opencode-tui"
	}
	agent, err := sessionAgent(mode, req.Agent)
	if err != nil {
		return nil, err
	}
	model := strings.TrimSpace(req.Model)
	if agent == "opencode" {
		model = defaultSessionModel(model)
	}

	gitClient := gitpkg.NewClient()
	workspaceManager := workspace.NewManager(sessionWorkspaceRoot(req.WorkspaceRoot))
	workspacePath, err := workspaceManager.Create(id)
	if err != nil {
		return nil, fmt.Errorf("create workspace: %w", err)
	}
	cleanupWorkspace := !req.KeepWorkspace
	defer func() {
		if cleanupWorkspace {
			if err := workspaceManager.Remove(workspacePath); err != nil {
				logger.Warn("remove session workspace", "path", workspacePath, "error", err)
			}
		}
	}()
	repositoryPath := workspace.RepositoryPath(workspacePath)
	logger.Info("cloning session repository", "repo", gitpkg.RedactURL(req.RepositoryURL), "workspace", workspacePath)
	cloneStarted := time.Now()
	if err := gitClient.Clone(ctx, req.RepositoryURL, repositoryPath); err != nil {
		return nil, fmt.Errorf("clone repository: %w", err)
	}
	logger.Info("session repository cloned", "duration", time.Since(cloneStarted))
	if err := workspace.EnsureAgentInstructions(repositoryPath); err != nil {
		return nil, fmt.Errorf("prepare agent instructions: %w", err)
	}
	baseBranch := req.BaseBranch
	if baseBranch == "" {
		baseBranch, err = gitClient.DetectDefaultBranch(ctx, repositoryPath)
		if err != nil {
			return nil, fmt.Errorf("detect default branch: %w", err)
		}
	}
	if err := gitClient.Checkout(ctx, repositoryPath, baseBranch); err != nil {
		return nil, fmt.Errorf("checkout base branch %q: %w", baseBranch, err)
	}

	ports := req.PublishPorts
	if mode == "opencode-web" && !hasSandboxPort(ports, "4096") {
		ports = append(ports, "4096")
	}
	// Publish the editor port now: publishing later is another slow sbx call.
	if !hasSandboxPort(ports, sandbox.VSCodePort) {
		ports = append(ports, sandbox.VSCodePort)
	}
	webURL := ""
	openCodeSessionID := ""
	newSession := func(status string) *server.Session {
		return &server.Session{
			ID:            id,
			Status:        status,
			Mode:          mode,
			Agent:         agent,
			Model:         model,
			Template:      sessionTemplate(req.Template, agent),
			DebugEnabled:  req.DebugEnabled,
			IsMain:        req.IsMain,
			RepositoryURL: req.RepositoryURL,
			WorkspacePath: repositoryPath,
			Sandbox:       sessionSandboxInfo(id, ports, webURL, openCodeSessionID),
		}
	}
	failedSession := func(err error) (*server.Session, error) {
		cleanupWorkspace = false
		return newSession("failed"), err
	}
	sbx := sandbox.NewSBX(os.Stdout, os.Stderr)
	sandboxStarted := time.Now()
	hostPorts, err := sbx.CreateSession(ctx, sandbox.SessionSpec{ID: id, Agent: agent, Template: sessionTemplate(req.Template, agent), WorkspacePath: repositoryPath, PublishPorts: ports})
	if err != nil {
		return failedSession(err)
	}
	logger.Info("docker sandbox created", "duration", time.Since(sandboxStarted))
	// Configure the owner's git host, MCP servers and keys before the agent starts.
	server.SandboxReady(ctx, repositoryPath)
	if mode == "opencode-web" {
		openCodeStarted := time.Now()
		if err := sbx.StartOpenCodeServerWithDebug(ctx, id, repositoryPath, model, defaultSessionSmallModel(), "4096", req.DebugEnabled); err != nil {
			return failedSession(err)
		}
		hostPort := hostPorts["4096"]
		if hostPort == "" {
			hostPort, err = sbx.WaitForPublishedHostPort(ctx, id, "4096")
			if err != nil {
				return failedSession(fmt.Errorf("opencode web port: %w", err))
			}
		}
		webURL = "http://localhost:" + hostPort
		if err := sbx.WaitForOpenCodeServer(ctx, webURL); err != nil {
			return failedSession(fmt.Errorf("wait for opencode web: %w", err))
		}
		logger.Info("opencode web ready", "duration", time.Since(openCodeStarted))
	}
	cleanupWorkspace = false
	return newSession("running"), nil
}

// warmUpAndCleanUp starts the sbx daemon early, so the first session after an
// Anvil restart does not pay its cold start, and then finishes session deletions
// that were interrupted (for example by a crash). Cleanups run one at a time so
// they never compete with new sessions for memory.
func warmUpAndCleanUp(ctx context.Context, deleted []*server.Session, logger *slog.Logger) {
	names, err := sandbox.ListSandboxNames(ctx)
	if err != nil {
		logger.Warn("warm up sandbox daemon", "error", err)
	}
	existing := map[string]bool{}
	for _, name := range names {
		existing[name] = true
	}
	for _, session := range deleted {
		if session.WorkspacePath == "" {
			continue
		}
		workspaceDir := filepath.Dir(session.WorkspacePath)
		if filepath.Base(workspaceDir) != "anvil-"+session.ID {
			continue
		}
		if _, statErr := os.Stat(workspaceDir); statErr != nil {
			continue
		}
		sessionLogger := logger.With("session_id", session.ID)
		if err == nil && !existing[sandbox.Name(session.ID)] {
			if removeErr := os.RemoveAll(workspaceDir); removeErr != nil {
				sessionLogger.Warn("finish deleted session cleanup", "error", removeErr)
			}
			continue
		}
		if removeErr := removeSession(ctx, session, sessionLogger); removeErr != nil {
			sessionLogger.Warn("finish deleted session cleanup", "error", removeErr)
		}
	}
	// Fetch code-server once in the background so the first editor opens quickly.
	if _, err := sandbox.EnsureCodeServer(ctx); err != nil {
		logger.Warn("prefetch code-server", "error", err)
	}
}

// sessionWorkspaceRoot falls back to ANVIL_WORKSPACE_ROOT like tasks do. Without
// it, API clients that omit workspaceRoot got workspaces in the OS temp
// directory, which is often a RAM disk that a reboot wipes.
func sessionWorkspaceRoot(requested string) string {
	if root := strings.TrimSpace(requested); root != "" {
		return root
	}
	return strings.TrimSpace(os.Getenv("ANVIL_WORKSPACE_ROOT"))
}

func removeSession(ctx context.Context, session *server.Session, logger *slog.Logger) error {
	sbx := sandbox.NewSBX(os.Stdout, os.Stderr)
	if err := sbx.Remove(ctx, session.ID); err != nil {
		logger.Warn("remove session sandbox", "error", err)
	}
	if session.WorkspacePath != "" {
		if err := os.RemoveAll(filepath.Dir(session.WorkspacePath)); err != nil {
			return fmt.Errorf("remove session workspace: %w", err)
		}
	}
	return nil
}

func stopSessionSandbox(ctx context.Context, session *server.Session, logger *slog.Logger) error {
	sbx := sandbox.NewSBX(os.Stdout, os.Stderr)
	if err := sbx.Remove(ctx, session.ID); err != nil {
		if isMissingSandboxRuntime(err) {
			logger.Warn("stop session sandbox already missing", "error", err)
			return nil
		}
		return fmt.Errorf("stop session sandbox: %w", err)
	}
	return nil
}

func startSessionEditor(ctx context.Context, session *server.Session, knownHostPort string) (string, error) {
	if session == nil || session.Sandbox == nil || session.WorkspacePath == "" {
		return "", fmt.Errorf("session workspace is not available")
	}
	sbx := sandbox.NewSBX(os.Stdout, os.Stderr)
	sandboxName := session.Sandbox.Name
	if sandboxName == "" {
		sandboxName = sandbox.Name(session.ID)
	}
	hostPort := knownHostPort
	if hostPort == "" {
		// Sessions created by this version publish the editor port up front;
		// older ones publish it on first use.
		var err error
		hostPort, err = sbx.PublishPort(ctx, sandboxName, sandbox.VSCodePort)
		if err != nil {
			return "", fmt.Errorf("publish editor port: %w", err)
		}
		if hostPort == "" {
			hostPort, err = sbx.WaitForPublishedHostPort(ctx, session.ID, sandbox.VSCodePort)
			if err != nil {
				return "", fmt.Errorf("resolve editor port: %w", err)
			}
		}
	}
	if hostPort == "" {
		return "", fmt.Errorf("editor port was not published")
	}
	webURL := "http://127.0.0.1:" + hostPort
	if sbx.VSCodeServerAvailable(ctx, webURL) {
		return hostPort, nil
	}
	if err := sandbox.InstallCodeServer(ctx, session.WorkspacePath); err != nil {
		// The sandbox falls back to downloading code-server itself.
		slog.Warn("install cached code-server", "session_id", session.ID, "error", err)
	}
	if err := sbx.StartVSCodeServer(ctx, session.ID, session.WorkspacePath); err != nil {
		return "", err
	}
	if err := sbx.WaitForVSCodeServer(ctx, webURL); err != nil {
		return "", err
	}
	return hostPort, nil
}

// markOpenCodeWebSessionsStoppedOnStartup marks sessions whose sandbox did not
// survive the Anvil restart as stopped. It returns those with auto-start on,
// so they can be started again; sessions the user stopped are never included.
func markOpenCodeWebSessionsStoppedOnStartup(srv *server.Server) []string {
	var autoStart []string
	sessions := srv.SessionsSnapshot()
	healthy := adoptableSessions(sessions)
	for _, session := range sessions {
		if session.Mode != "opencode-web" && session.Mode != "terminal" {
			continue
		}
		if session.Status == "creating" {
			srv.UpdateSession(session.ID, func(current *server.Session) {
				current.Status = "failed"
				current.Error = "session creation interrupted by Anvil restart; delete it and start a new session"
				current.EndedAt = time.Now().UTC()
			})
			continue
		}
		if (session.Status != "running" && session.Status != "restoring") || session.WorkspacePath == "" {
			continue
		}
		// The sandbox daemon runs as its own service, so the sandbox and its
		// OpenCode server outlive an Anvil restart. Keep such a session running,
		// and attach a keep-alive client: sbx stops a sandbox a few minutes after
		// its last attached client (the old Anvil's) goes away.
		if healthy[session.ID] {
			if err := keepSandboxAlive(session.ID); err == nil {
				continue
			}
		}
		srv.UpdateSession(session.ID, func(current *server.Session) {
			current.Status = "stopped"
			if session.Status == "restoring" {
				current.Error = "session restore interrupted by Anvil restart; click Restart to resume"
			} else {
				current.Error = "stopped after Anvil restart; click Restart to resume"
			}
			current.EndedAt = time.Now().UTC()
			if current.Sandbox != nil {
				current.Sandbox.WebURL = ""
				current.Sandbox.OpenCodeSessionID = ""
			}
		})
		if session.AutoStart {
			autoStart = append(autoStart, session.ID)
		}
	}
	return autoStart
}

// autoStartConcurrency limits how many sandboxes start at once after an Anvil
// restart; each start is a slow sbx call that loads the host.
const autoStartConcurrency = 2

// autoStartSessions restarts sessions like the Restart button does.
func autoStartSessions(ctx context.Context, srv *server.Server, ids []string, logger *slog.Logger) {
	if len(ids) == 0 {
		return
	}
	logger.Info("auto-starting sessions", "count", len(ids))
	slots := make(chan struct{}, autoStartConcurrency)
	var wg sync.WaitGroup
	for _, id := range ids {
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case slots <- struct{}{}:
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			if err := srv.RestartSessionAndWait(ctx, id); err != nil {
				logger.Warn("auto-start session", "session_id", id, "error", err)
			}
		}()
	}
	wg.Wait()
}

// adoptableSessions health-checks running OpenCode sessions in parallel. A
// memory-starved host can answer slowly right after a restart, so each session
// gets a few attempts before it is treated as stopped.
//
// Terminal sessions (Claude Code and other terminal agents) run their agent in
// tmux inside the sandbox, so they survive too as long as the sandbox still
// runs; the next terminal connection reattaches to it.
func adoptableSessions(sessions []*server.Session) map[string]bool {
	healthy := map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var terminalSessions []*server.Session
	for _, session := range sessions {
		if session.Status == "running" && session.Mode == "terminal" && session.Sandbox != nil {
			terminalSessions = append(terminalSessions, session)
		}
	}
	if len(terminalSessions) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			running := runningSandboxNames()
			mu.Lock()
			defer mu.Unlock()
			for _, session := range terminalSessions {
				if running[sandbox.Name(session.ID)] {
					healthy[session.ID] = true
				}
			}
		}()
	}
	for _, session := range sessions {
		if session.Status != "running" || session.Mode != "opencode-web" || session.Sandbox == nil || session.Sandbox.WebURL == "" {
			continue
		}
		wg.Add(1)
		go func(session *server.Session) {
			defer wg.Done()
			if openCodeServerHealthy(session.Sandbox.WebURL) {
				mu.Lock()
				healthy[session.ID] = true
				mu.Unlock()
			}
		}(session)
	}
	wg.Wait()
	return healthy
}

// keepSandboxAlive and runningSandboxNames are variables so startup recovery
// can be tested without sbx.
var keepSandboxAlive = func(id string) error {
	return sandbox.NewSBX(os.Stdout, os.Stderr).KeepAlive(id)
}

var runningSandboxNames = func() map[string]bool {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	entries, err := sandbox.ReadInventory(ctx, sandbox.RunMonitorCommand)
	if err != nil {
		slog.Warn("list sandboxes for startup recovery", "error", err)
		return nil
	}
	running := map[string]bool{}
	for _, entry := range entries {
		if status := strings.ToLower(entry.Status); status == "" || strings.Contains(status, "running") {
			running[entry.Name] = true
		}
	}
	return running
}

func openCodeServerHealthy(webURL string) bool {
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Second)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(webURL, "/")+"/global/health", nil)
		if err != nil {
			cancel()
			return false
		}
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		cancel()
		if err == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return true
		}
	}
	return false
}

func restoreOpenCodeWebSession(ctx context.Context, srv *server.Server, session *server.Session, logger *slog.Logger) {
	if err := workspace.EnsureAgentInstructions(session.WorkspacePath); err != nil {
		logger.Warn("prepare agent instructions", "error", err)
		srv.UpdateSession(session.ID, func(current *server.Session) {
			if current.Status == "deleted" {
				return
			}
			current.Status = "stale"
			current.Error = "prepare agent instructions: " + err.Error()
		})
		return
	}
	sbx := sandbox.NewSBX(os.Stdout, os.Stderr)
	var hostPort string
	var err error
	recreate := func(removeFirst bool) {
		var hostPorts map[string]string
		hostPorts, err = recreateOpenCodeWebSandbox(ctx, sbx, session, removeFirst)
		if err == nil {
			hostPort, err = restoreOpenCodeWebRuntime(ctx, sbx, session, hostPorts["4096"])
		}
	}
	// A user stop (status "stopped" without an error) removes the sandbox, and a
	// failed session gets a clean one, so create it directly: this skips sbx
	// queries that would only report it missing, and each sbx call costs seconds
	// on a small host. Sessions stopped by an Anvil restart may still have a
	// sandbox, so they look it up first.
	removedByStop := session.Status == "stopped" && session.Error == ""
	if removedByStop || session.Status == "failed" {
		recreate(session.Status == "failed")
	} else {
		hostPort, err = restoreOpenCodeWebRuntime(ctx, sbx, session, "")
		if err != nil && isMissingSandboxRuntime(err) {
			logger.Warn("restore opencode web runtime missing; recreating sandbox", "error", err)
			recreate(true)
		}
	}
	if err != nil {
		logger.Warn("restore opencode web", "error", err)
		deleted := false
		srv.UpdateSession(session.ID, func(current *server.Session) {
			if current.Status == "deleted" {
				deleted = true
				return
			}
			current.Status = "stale"
			current.Error = "restore opencode web: " + err.Error()
		})
		if deleted {
			if removeErr := sbx.Remove(ctx, session.ID); removeErr != nil {
				logger.Warn("remove sandbox after concurrent delete", "error", removeErr)
			}
		}
		return
	}
	deleted := false
	srv.UpdateSession(session.ID, func(current *server.Session) {
		if current.Status == "deleted" {
			deleted = true
			return
		}
		current.Status = "running"
		current.Error = ""
		if current.Sandbox == nil {
			current.Sandbox = sessionSandboxInfo(current.ID, sessionPublishedPorts(session), "", "")
		}
		current.Sandbox.WebURL = "http://localhost:" + hostPort
	})
	if deleted {
		if removeErr := sbx.Remove(ctx, session.ID); removeErr != nil {
			logger.Warn("remove sandbox after concurrent delete", "error", removeErr)
		}
	}
}

func restoreTerminalSession(ctx context.Context, srv *server.Server, session *server.Session, logger *slog.Logger) {
	if err := workspace.EnsureAgentInstructions(session.WorkspacePath); err != nil {
		logger.Warn("prepare agent instructions", "error", err)
		srv.UpdateSession(session.ID, func(current *server.Session) {
			if current.Status == "deleted" {
				return
			}
			current.Status = "stale"
			current.Error = "prepare agent instructions: " + err.Error()
		})
		return
	}
	sbx := sandbox.NewSBX(os.Stdout, os.Stderr)
	if session.Status == "failed" {
		if err := sbx.Remove(ctx, session.ID); err != nil {
			logger.Warn("remove partial terminal sandbox before retry", "error", err)
		}
	}
	var ports []string
	if session.Sandbox != nil {
		ports = session.Sandbox.PublishedPorts
	}
	_, err := sbx.CreateSession(ctx, sandbox.SessionSpec{ID: session.ID, Agent: session.Agent, Template: restoreTemplate(session), WorkspacePath: session.WorkspacePath, PublishPorts: ports})
	if err != nil && sandboxExists(ctx, session.ID) {
		// The sandbox outlived an Anvil restart; the terminal reattaches to it.
		err = nil
	}
	if err != nil {
		logger.Warn("restore terminal", "error", err)
		deleted := false
		srv.UpdateSession(session.ID, func(current *server.Session) {
			if current.Status == "deleted" {
				deleted = true
				return
			}
			current.Status = "stale"
			current.Error = "restore terminal: " + err.Error()
		})
		if deleted {
			if removeErr := sbx.Remove(ctx, session.ID); removeErr != nil {
				logger.Warn("remove sandbox after concurrent delete", "error", removeErr)
			}
		}
		return
	}
	server.SandboxReady(ctx, session.WorkspacePath)
	deleted := false
	srv.UpdateSession(session.ID, func(current *server.Session) {
		if current.Status == "deleted" {
			deleted = true
			return
		}
		current.Status = "running"
		current.Error = ""
	})
	if deleted {
		if removeErr := sbx.Remove(ctx, session.ID); removeErr != nil {
			logger.Warn("remove sandbox after concurrent delete", "error", removeErr)
		}
	}
}

// recreateOpenCodeWebSandbox creates a fresh sandbox for the session and returns
// the host ports sbx reported. Without removeFirst it only removes an existing
// sandbox when creation fails, which saves an sbx call in the common case.
func recreateOpenCodeWebSandbox(ctx context.Context, sbx *sandbox.SBX, session *server.Session, removeFirst bool) (map[string]string, error) {
	remove := func() error {
		if err := sbx.Remove(ctx, session.ID); err != nil && !isMissingSandboxRuntime(err) {
			return fmt.Errorf("remove sandbox before recreate: %w", err)
		}
		return nil
	}
	if removeFirst {
		if err := remove(); err != nil {
			return nil, err
		}
	}
	spec := sandbox.SessionSpec{ID: session.ID, Agent: "opencode", Template: restoreTemplate(session), WorkspacePath: session.WorkspacePath, PublishPorts: sessionPublishedPorts(session)}
	hostPorts, err := sbx.CreateSession(ctx, spec)
	if err != nil && !removeFirst {
		// A sandbox with this name may survive from an older Anvil or a crash; replace it once.
		if removeErr := remove(); removeErr != nil {
			return nil, fmt.Errorf("recreate sandbox: %w", err)
		}
		hostPorts, err = sbx.CreateSession(ctx, spec)
	}
	if err != nil {
		return nil, fmt.Errorf("recreate sandbox: %w", err)
	}
	return hostPorts, nil
}

// restoreOpenCodeWebRuntime starts OpenCode in an existing sandbox. knownHostPort
// skips the port lookup when the caller already learned it from sbx create.
func restoreOpenCodeWebRuntime(ctx context.Context, sbx *sandbox.SBX, session *server.Session, knownHostPort string) (string, error) {
	hostPort := knownHostPort
	if hostPort == "" {
		var err error
		hostPort, err = sbx.PublishedHostPort(ctx, session.ID, "4096")
		if err != nil {
			return "", fmt.Errorf("published port: %w", err)
		}
		if hostPort == "" {
			hostPort, err = sbx.PublishPort(ctx, sandbox.Name(session.ID), "4096")
			if err != nil {
				return "", fmt.Errorf("publish port: %w", err)
			}
		}
		if hostPort == "" {
			hostPort, err = sbx.WaitForPublishedHostPort(ctx, session.ID, "4096")
			if err != nil {
				return "", fmt.Errorf("published port: %w", err)
			}
		}
	}
	if hostPort == "" {
		return "", fmt.Errorf("published port: no published port")
	}
	server.SandboxReady(ctx, session.WorkspacePath)
	if err := sbx.StartOpenCodeServerWithDebug(ctx, session.ID, session.WorkspacePath, defaultSessionModel(session.Model), defaultSessionSmallModel(), "4096", session.DebugEnabled); err != nil {
		return "", err
	}
	webURL := "http://localhost:" + hostPort
	if err := sbx.WaitForOpenCodeServer(ctx, webURL); err != nil {
		return "", fmt.Errorf("wait for opencode web: %w", err)
	}
	return hostPort, nil
}

func isMissingSandboxRuntime(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "runtime not found") || strings.Contains(message, "sandbox not found") || strings.Contains(message, "no such sandbox") || strings.Contains(message, "no container endpoint with ip address found")
}

func defaultSessionModel(model string) string {
	model = strings.TrimSpace(model)
	if model != "" {
		return model
	}
	model = strings.TrimSpace(os.Getenv("ANVIL_MODEL"))
	if model != "" {
		return model
	}
	return config.DefaultModel
}

func defaultSessionSmallModel() string {
	model := strings.TrimSpace(os.Getenv("ANVIL_SMALL_MODEL"))
	if model != "" {
		return model
	}
	return config.DefaultSmallModel
}

func sandboxExists(ctx context.Context, id string) bool {
	names, err := sandbox.ListSandboxNames(ctx)
	return err == nil && slices.Contains(names, sandbox.Name(id))
}

// restoreTemplate is the template a session was created with, so restarts keep
// custom workspace images. Sessions created before templates were recorded use
// the configured default.
func restoreTemplate(session *server.Session) string {
	if template := strings.TrimSpace(session.Template); template != "" {
		return template
	}
	return configuredTemplate(session.Agent)
}

// configuredTemplate is the default template for restoring a session. ANVIL_TEMPLATE is
// an OpenCode image, so other agents keep their own default template.
func configuredTemplate(agent string) string {
	if agent == "" || agent == "opencode" {
		return sessionTemplate(os.Getenv("ANVIL_TEMPLATE"), agent)
	}
	return sessionTemplate("", agent)
}

func sessionTemplate(template string, agent string) string {
	if strings.TrimSpace(template) != "" {
		return strings.TrimSpace(template)
	}
	switch agent {
	case "claude":
		return "docker/sandbox-templates:claude-code"
	case "gemini":
		return "docker/sandbox-templates:gemini"
	case "codex":
		return "docker/sandbox-templates:codex"
	default:
		return "docker/sandbox-templates:opencode"
	}
}

func publishSession(ctx context.Context, session *server.Session, req server.PublishSessionRequest, logger *slog.Logger) (server.PublishSessionResponse, error) {
	if session.WorkspacePath == "" {
		return server.PublishSessionResponse{}, fmt.Errorf("session workspace is not available")
	}
	cfg, err := config.LoadRunConfig(config.RunFlags{
		TaskID:             "session-" + session.ID,
		RepositoryURL:      session.RepositoryURL,
		Task:               sessionPublishDescription(session),
		BaseBranch:         req.BaseBranch,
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
		return server.PublishSessionResponse{}, err
	}

	gitClient := gitpkg.NewClient()
	baseBranch := cfg.BaseBranch
	if baseBranch == "" {
		baseBranch, err = gitClient.DetectDefaultBranch(ctx, session.WorkspacePath)
		if err != nil {
			return server.PublishSessionResponse{}, fmt.Errorf("detect default branch: %w", err)
		}
	}
	workingBranch := session.PublishBranch
	if workingBranch == "" {
		workingBranch = taskpkg.WorkingBranch("session-" + session.ID)
	}
	mergedPR := false
	if session.PublishBranch != "" && session.PullRequestURL != "" && cfg.CreatePR {
		host, hostErr := forge.NewHost(cfg.ForgeProvider, cfg.ForgejoURL, cfg.ForgejoToken, nil)
		if hostErr != nil {
			return server.PublishSessionResponse{}, hostErr
		}
		repo, parseErr := forge.RepositoryAt(cfg.ForgejoURL, session.RepositoryURL)
		if parseErr != nil {
			return server.PublishSessionResponse{}, parseErr
		}
		number, numberErr := forge.PullRequestNumber(session.PullRequestURL)
		if numberErr != nil {
			return server.PublishSessionResponse{}, fmt.Errorf("check existing pull request: %w", numberErr)
		}
		pull, statusErr := host.PullRequest(ctx, repo, number)
		if statusErr != nil {
			return server.PublishSessionResponse{}, fmt.Errorf("check existing pull request: %w", statusErr)
		}
		mergedPR = pull.State == "merged"
	}
	if mergedPR {
		followUpID, idErr := taskpkg.NewID()
		if idErr != nil {
			return server.PublishSessionResponse{}, fmt.Errorf("create follow-up branch id: %w", idErr)
		}
		workingBranch = taskpkg.WorkingBranch("session-" + session.ID + "-" + followUpID)
		if err := gitClient.CreateBranch(ctx, session.WorkspacePath, workingBranch); err != nil {
			return server.PublishSessionResponse{}, fmt.Errorf("create follow-up branch %q: %w", workingBranch, err)
		}
	} else {
		if err := gitClient.Checkout(ctx, session.WorkspacePath, baseBranch); err != nil {
			return server.PublishSessionResponse{}, fmt.Errorf("checkout base branch %q: %w", baseBranch, err)
		}
		if session.PublishBranch == "" {
			if err := gitClient.CreateBranch(ctx, session.WorkspacePath, workingBranch); err != nil {
				return server.PublishSessionResponse{}, fmt.Errorf("create branch %q: %w", workingBranch, err)
			}
		} else if err := gitClient.Checkout(ctx, session.WorkspacePath, workingBranch); err != nil {
			return server.PublishSessionResponse{}, fmt.Errorf("checkout publish branch %q: %w", workingBranch, err)
		}
	}

	status, err := gitClient.Status(ctx, session.WorkspacePath)
	if err != nil {
		return server.PublishSessionResponse{}, fmt.Errorf("get git status: %w", err)
	}
	summary, err := gitClient.ChangeSummary(ctx, session.WorkspacePath)
	if err != nil {
		return server.PublishSessionResponse{}, fmt.Errorf("get git change summary: %w", err)
	}
	fmt.Fprintln(os.Stdout, "\nSession git status:")
	fmt.Fprint(os.Stdout, status)
	printChangeSummary(os.Stdout, summary)

	cleanupWorkspace := false
	existingPullRequestURL := session.PullRequestURL
	if mergedPR {
		existingPullRequestURL = ""
	}
	result, err := handleRepositoryChanges(ctx, cfg, gitClient, session.WorkspacePath, taskpkg.Task{ID: "session-" + session.ID, RepositoryURL: session.RepositoryURL, Description: cfg.Task, WorkingBranch: workingBranch, BaseBranch: baseBranch}, summary, agentSummary{}, sessionSandboxName(session), &cleanupWorkspace, existingPullRequestURL)
	if err != nil {
		logger.Error("session publish failed", "error", err)
		return server.PublishSessionResponse{}, err
	}
	pullRequestURL := result.PullRequestURL
	if pullRequestURL == "" {
		pullRequestURL = session.PullRequestURL
	}
	return server.PublishSessionResponse{SessionID: session.ID, Status: result.Status, Branch: result.Branch, Commit: result.Commit, PullRequestURL: pullRequestURL, ChangedFiles: result.ChangedFiles}, nil
}

func sessionPublishDescription(session *server.Session) string {
	var description strings.Builder
	title := strings.TrimSpace(session.Title)
	if title == "" {
		title = "Publish interactive Anvil session " + session.ID
	}
	description.WriteString(title)
	summaryPath := filepath.Join(session.WorkspacePath, ".git", "ANVIL_MERGE_REQUEST.md")
	if summary, err := safefs.ReadGitFile(summaryPath, 64*1024); err == nil && strings.TrimSpace(string(summary)) != "" {
		description.WriteString("\n\n")
		description.WriteString(strings.TrimSpace(string(summary)))
	}
	if publicURL := strings.TrimRight(os.Getenv("ANVIL_PUBLIC_URL"), "/"); publicURL != "" {
		description.WriteString("\n\n## Anvil Session\n\n")
		description.WriteString("- Anvil UI: ")
		description.WriteString(publicURL)
		description.WriteString("/ui/?session=")
		description.WriteString(session.ID)
		description.WriteString("\n")
		description.WriteString("- Anvil chat: ")
		description.WriteString(publicURL)
		description.WriteString("/ui/?session=")
		description.WriteString(session.ID)
		description.WriteString("\n")
	}
	return description.String()
}

func sessionAgent(mode, agent string) (string, error) {
	if agent != "" {
		return agent, nil
	}
	switch mode {
	case "opencode-tui":
		return "opencode", nil
	case "opencode-web":
		return "opencode", nil
	case "terminal":
		return "opencode", nil
	case "shell":
		return "shell", nil
	default:
		return "", fmt.Errorf("unsupported session mode %q", mode)
	}
}

func hasSandboxPort(ports []string, sandboxPort string) bool {
	for _, port := range ports {
		if port == sandboxPort || strings.HasSuffix(port, ":"+sandboxPort) {
			return true
		}
	}
	return false
}

func sessionPublishedPorts(session *server.Session) []string {
	var ports []string
	if session != nil && session.Sandbox != nil {
		ports = append(ports, session.Sandbox.PublishedPorts...)
	}
	if !hasSandboxPort(ports, "4096") {
		ports = append(ports, "4096")
	}
	if !hasSandboxPort(ports, sandbox.VSCodePort) {
		ports = append(ports, sandbox.VSCodePort)
	}
	return ports
}

func sessionSandboxInfo(id string, ports []string, webURL string, openCodeSessionID string) *server.Sandbox {
	name := sandbox.Name(id)
	return &server.Sandbox{
		Name:              name,
		SSHHost:           name + ".sbx",
		AttachCommand:     "sbx run --name " + name,
		ShellCommand:      "sbx exec -it " + name + " bash",
		WebURL:            webURL,
		OpenCodeSessionID: openCodeSessionID,
		PublishedPorts:    ports,
	}
}

// sessionSandboxName is the sandbox a session's validation commands run in.
func sessionSandboxName(session *server.Session) string {
	if session.Sandbox != nil && session.Sandbox.Name != "" {
		return session.Sandbox.Name
	}
	return sandbox.Name(session.ID)
}
