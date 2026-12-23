package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"anvil/internal/config"
	gitpkg "anvil/internal/git"
	"anvil/internal/runner"
	"anvil/internal/sandbox"
	"anvil/internal/server"
	taskpkg "anvil/internal/task"
	"anvil/internal/workspace"
)

func executeRun(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error {
	gitClient := gitpkg.NewClient()
	workspaceManager := workspace.NewManager(cfg.WorkspaceRoot)
	sandboxClient := sandbox.NewSBX(os.Stdout, os.Stderr)
	runnerClient := runner.New(sandboxClient)

	taskID := cfg.TaskID
	if taskID == "" {
		var err error
		taskID, err = taskpkg.NewID()
		if err != nil {
			return fmt.Errorf("create task id: %w", err)
		}
	}
	workingBranch := taskpkg.WorkingBranch(taskID)
	if cfg.ContinueBranch != "" {
		workingBranch = cfg.ContinueBranch
	}

	workspacePath, err := workspaceManager.Create(taskID)
	if err != nil {
		return fmt.Errorf("create workspace: %w", err)
	}
	cleanupWorkspace := !cfg.KeepWorkspace
	defer func() {
		if cleanupWorkspace {
			if err := workspaceManager.Remove(workspacePath); err != nil {
				logger.Warn("remove workspace", "path", workspacePath, "error", err)
			}
		} else {
			logger.Info("workspace preserved", "path", workspacePath)
		}
	}()

	repositoryPath := workspace.RepositoryPath(workspacePath)
	logger.Info("cloning repository", "repo", gitpkg.RedactURL(cfg.RepositoryURL), "workspace", workspacePath)
	if err := gitClient.Clone(ctx, cfg.RepositoryURL, repositoryPath); err != nil {
		return fmt.Errorf("clone repository: %w", err)
	}

	baseBranch := cfg.BaseBranch
	if baseBranch == "" {
		baseBranch, err = gitClient.DetectDefaultBranch(ctx, repositoryPath)
		if err != nil {
			return fmt.Errorf("detect default branch: %w", err)
		}
	}

	if err := gitClient.Checkout(ctx, repositoryPath, baseBranch); err != nil {
		return fmt.Errorf("checkout base branch %q: %w", baseBranch, err)
	}
	if cfg.ContinueRef != "" {
		// A fork's pull request has no branch in this repository.
		if err := gitClient.CheckoutRef(ctx, repositoryPath, cfg.ContinueRef, cfg.ContinueCommit, workingBranch); err != nil {
			return fmt.Errorf("check out the fork's pull request: %w", err)
		}
	} else if cfg.ContinueBranch != "" {
		// A follow-up continues the branch of an open pull request.
		if err := gitClient.Checkout(ctx, repositoryPath, workingBranch); err != nil {
			return fmt.Errorf("check out branch %q to follow up: %w", workingBranch, err)
		}
	} else if err := gitClient.CreateBranch(ctx, repositoryPath, workingBranch); err != nil {
		return fmt.Errorf("create branch %q: %w", workingBranch, err)
	}

	t := taskpkg.Task{
		ID:            taskID,
		RepositoryURL: cfg.RepositoryURL,
		Description:   cfg.Task,
		BaseBranch:    baseBranch,
		WorkingBranch: workingBranch,
		WorkspacePath: repositoryPath,
		Agent:         cfg.Agent,
		Template:      cfg.Template,
		Model:         cfg.Model,
		Effort:        cfg.Effort,
		ExecutionMode: cfg.ExecutionMode,
		// Validation runs in the agent's sandbox, so it stays until then.
		KeepSandbox:  cfg.KeepSandbox || len(cfg.ValidationCommands) > 0,
		PublishPorts: cfg.PublishPorts,
		Timeout:      cfg.Timeout,
	}

	if !cfg.KeepSandbox && len(cfg.ValidationCommands) > 0 {
		defer func() { _ = sandboxClient.Remove(context.Background(), taskID) }()
	}
	logger.Info("starting docker sandbox", "task_id", taskID, "branch", workingBranch, "timeout", cfg.Timeout)
	server.PrepareTaskBrain2(ctx, repositoryPath)
	agentErr := runnerClient.Run(ctx, t)
	if transcript := readAgentTranscript(repositoryPath); transcript != nil {
		server.ReportTaskTranscript(ctx, transcript)
	}
	server.ReportTaskBrain2(ctx, repositoryPath)
	review := ""
	if cfg.ReviewOutput {
		review = readAgentReview(repositoryPath)
	}
	output := ""
	if cfg.ReturnOutput {
		output = readAgentOutput(repositoryPath)
	}
	if cfg.AllowPushBranch != "" && cfg.AllowPushBranch == workingBranch {
		ctx = gitpkg.WithAllowedPush(ctx, workingBranch)
	}

	status, err := gitClient.Status(ctx, repositoryPath)
	if err != nil {
		return fmt.Errorf("get git status: %w", err)
	}
	changeSummary, err := gitClient.ChangeSummary(ctx, repositoryPath)
	if err != nil {
		return fmt.Errorf("get git change summary: %w", err)
	}

	fmt.Fprintln(os.Stdout, "\nGit status:")
	fmt.Fprint(os.Stdout, status)
	printChangeSummary(os.Stdout, changeSummary)
	if agentErr != nil {
		if noMeaningfulChanges(changeSummary) {
			return fmt.Errorf("run coding agent: %w", agentErr)
		}
		logger.Warn("coding agent exited with an error after changing the repository; continuing with validation and publish", "error", agentErr)
		fmt.Fprintf(os.Stderr, "Coding agent exited with an error after changing the repository; continuing with validation and publish: %v\n", agentErr)
	}
	result, err := handleRepositoryChanges(ctx, cfg, gitClient, repositoryPath, t, changeSummary, readAgentSummary(repositoryPath), sandbox.Name(taskID), &cleanupWorkspace, cfg.ExistingPullRequestURL)
	server.ReportTaskResult(ctx, server.TaskResult{Status: result.Status, Branch: result.Branch, Commit: result.Commit, PullRequestURL: result.PullRequestURL, ChangedFiles: result.ChangedFiles, Review: review, Output: output})
	if err != nil {
		return err
	}

	return nil
}
