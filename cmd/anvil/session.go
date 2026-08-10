package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"anvil/internal/config"
	gitpkg "anvil/internal/git"
	"anvil/internal/sandbox"
	"anvil/internal/server"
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

	gitClient := gitpkg.NewClient()
	workspaceManager := workspace.NewManager(req.WorkspaceRoot)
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
	if err := gitClient.Clone(ctx, req.RepositoryURL, repositoryPath); err != nil {
		return nil, fmt.Errorf("clone repository: %w", err)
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
	sbx := sandbox.NewSBX(os.Stdout, os.Stderr)
	if err := sbx.CreateSession(ctx, sandbox.SessionSpec{ID: id, Agent: agent, Template: req.Template, WorkspacePath: repositoryPath, PublishPorts: ports}); err != nil {
		return nil, err
	}
	webURL := ""
	openCodeSessionID := ""
	if mode == "opencode-web" {
		model := strings.TrimSpace(req.Model)
		if model == "" {
			model = strings.TrimSpace(os.Getenv("ANVIL_MODEL"))
		}
		if model == "" {
			model = config.DefaultModel
		}
		if err := sbx.StartOpenCodeWeb(ctx, id, repositoryPath, model, "4096"); err != nil {
			return nil, err
		}
		hostPort, err := sbx.PublishedHostPort(ctx, id, "4096")
		if err != nil {
			return nil, err
		}
		if hostPort != "" {
			webURL = "http://localhost:" + hostPort
			openCodeSessionID, err = sbx.CreateOpenCodeSession(ctx, hostPort, "Anvil session "+id)
			if err != nil {
				logger.Warn("create opencode web session", "error", err)
			}
		}
	}
	cleanupWorkspace = false
	return &server.Session{ID: id, Status: "running", Mode: mode, RepositoryURL: req.RepositoryURL, WorkspacePath: repositoryPath, Sandbox: sessionSandboxInfo(id, ports, webURL, openCodeSessionID)}, nil
}

func removeSession(ctx context.Context, id string, logger *slog.Logger) error {
	sbx := sandbox.NewSBX(os.Stdout, os.Stderr)
	return sbx.Remove(ctx, id)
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
