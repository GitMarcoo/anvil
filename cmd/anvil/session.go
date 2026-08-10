package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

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

	sbx := sandbox.NewSBX(os.Stdout, os.Stderr)
	if err := sbx.CreateSession(ctx, sandbox.SessionSpec{ID: id, Agent: agent, Template: req.Template, WorkspacePath: repositoryPath, PublishPorts: req.PublishPorts}); err != nil {
		return nil, err
	}
	cleanupWorkspace = false
	return &server.Session{ID: id, Status: "running", Mode: mode, RepositoryURL: req.RepositoryURL, WorkspacePath: repositoryPath, Sandbox: sessionSandboxInfo(id, req.PublishPorts)}, nil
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
	case "shell":
		return "shell", nil
	default:
		return "", fmt.Errorf("unsupported session mode %q", mode)
	}
}

func sessionSandboxInfo(id string, ports []string) *server.Sandbox {
	name := sandbox.Name(id)
	return &server.Sandbox{
		Name:           name,
		SSHHost:        name + ".sbx",
		AttachCommand:  "sbx run --name " + name,
		ShellCommand:   "sbx exec -it " + name + " bash",
		PublishedPorts: ports,
	}
}
