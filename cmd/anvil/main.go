package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"anvil/internal/config"
	gitpkg "anvil/internal/git"
	"anvil/internal/runner"
	taskpkg "anvil/internal/task"
	"anvil/internal/workspace"

	"github.com/spf13/cobra"
)

func main() {
	if err := newRootCommand().Execute(); err != nil {
		os.Exit(1)
	}
}

func newRootCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "anvil",
		Short: "Run coding agents against Git repositories in isolated containers",
	}
	cmd.AddCommand(newRunCommand())
	return cmd
}

func newRunCommand() *cobra.Command {
	flags := config.RunFlags{}

	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run a coding agent against a repository",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cfg, err := config.LoadRunConfig(flags)
			if err != nil {
				return cliError(err)
			}

			level := slog.LevelInfo
			if cfg.Verbose {
				level = slog.LevelDebug
			}
			logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

			if err := executeRun(ctx, cfg, logger); err != nil {
				logger.Error("run failed", "error", err)
				return err
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&flags.RepositoryURL, "repo", "", "Git clone URL")
	cmd.Flags().StringVar(&flags.Task, "task", "", "Natural-language coding task")
	cmd.Flags().StringVar(&flags.BaseBranch, "base-branch", "", "Base branch, default determined from remote")
	cmd.Flags().StringVar(&flags.Image, "image", "", "Docker image used for execution")
	cmd.Flags().StringVar(&flags.Model, "model", "", "OpenCode model used for execution")
	cmd.Flags().DurationVar(&flags.Timeout, "timeout", 0, "Maximum task duration")
	cmd.Flags().StringVar(&flags.WorkspaceRoot, "workspace-root", "", "Parent directory for task workspaces")
	cmd.Flags().BoolVar(&flags.KeepWorkspace, "keep-workspace", false, "Do not delete the workspace after execution")
	cmd.Flags().BoolVar(&flags.Verbose, "verbose", false, "Enable debug logging")

	return cmd
}

func executeRun(ctx context.Context, cfg config.RunConfig, logger *slog.Logger) error {
	gitClient := gitpkg.NewClient()
	workspaceManager := workspace.NewManager(cfg.WorkspaceRoot)
	runnerClient, err := runner.NewDockerRunner(os.Stdout, os.Stderr, logger)
	if err != nil {
		return fmt.Errorf("create docker runner: %w", err)
	}

	taskID, err := taskpkg.NewID()
	if err != nil {
		return fmt.Errorf("create task id: %w", err)
	}
	workingBranch := taskpkg.WorkingBranch(taskID)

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
	if err := gitClient.CreateBranch(ctx, repositoryPath, workingBranch); err != nil {
		return fmt.Errorf("create branch %q: %w", workingBranch, err)
	}

	t := taskpkg.Task{
		ID:             taskID,
		RepositoryURL:  cfg.RepositoryURL,
		Description:    cfg.Task,
		BaseBranch:     baseBranch,
		WorkingBranch:  workingBranch,
		WorkspacePath:  repositoryPath,
		ContainerImage: cfg.Image,
		Model:          cfg.Model,
		Timeout:        cfg.Timeout,
	}

	logger.Info("starting container", "task_id", taskID, "branch", workingBranch, "image", cfg.Image, "timeout", cfg.Timeout)
	if err := runnerClient.Run(ctx, t); err != nil {
		return fmt.Errorf("run coding agent: %w", err)
	}

	status, err := gitClient.Status(ctx, repositoryPath)
	if err != nil {
		return fmt.Errorf("get git status: %w", err)
	}
	diffStat, err := gitClient.DiffStat(ctx, repositoryPath)
	if err != nil {
		return fmt.Errorf("get git diff summary: %w", err)
	}

	fmt.Fprintln(os.Stdout, "\nGit status:")
	fmt.Fprint(os.Stdout, status)
	fmt.Fprintln(os.Stdout, "\nGit diff summary:")
	if diffStat == "" {
		fmt.Fprintln(os.Stdout, "No changes")
	} else {
		fmt.Fprint(os.Stdout, diffStat)
	}

	return nil
}

func cliError(err error) error {
	fmt.Fprintln(os.Stderr, err)
	return errors.New("command failed")
}

var _ = time.Duration(0)
