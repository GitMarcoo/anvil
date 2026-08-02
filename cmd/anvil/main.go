package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"anvil/internal/config"
	gitpkg "anvil/internal/git"
	"anvil/internal/policy"
	"anvil/internal/runner"
	taskpkg "anvil/internal/task"
	"anvil/internal/validation"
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
	cmd.Flags().StringArrayVar(&flags.ValidationCommands, "validation-command", nil, "Validation command to run inside the repository; may be supplied multiple times")
	cmd.Flags().StringVar(&flags.CommitMessage, "commit-message", "", "Git commit message")
	cmd.Flags().BoolVar(&flags.CreatePR, "create-pr", false, "Commit and push the agent branch for manual pull-request creation")
	cmd.Flags().StringVar(&flags.AuthorName, "author-name", "", "Anvil bot commit author name")
	cmd.Flags().StringVar(&flags.AuthorEmail, "author-email", "", "Anvil bot commit author email")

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
	changeSummary, err := gitClient.ChangeSummary(ctx, repositoryPath)
	if err != nil {
		return fmt.Errorf("get git change summary: %w", err)
	}

	fmt.Fprintln(os.Stdout, "\nGit status:")
	fmt.Fprint(os.Stdout, status)
	printChangeSummary(os.Stdout, changeSummary)
	if err := handleRepositoryChanges(ctx, cfg, gitClient, repositoryPath, t, changeSummary, &cleanupWorkspace); err != nil {
		return err
	}

	return nil
}

func handleRepositoryChanges(ctx context.Context, cfg config.RunConfig, gitClient *gitpkg.Client, repositoryPath string, t taskpkg.Task, summary gitpkg.ChangeSummary, cleanupWorkspace *bool) error {
	if summary.ChangedFileCount() == 0 && strings.TrimSpace(summary.DiffStat) == "" {
		fmt.Fprintln(os.Stdout, "No meaningful repository changes detected; skipping validation, commit, push, and pull request.")
		return nil
	}
	if err := policy.Enforce(repositoryPath, summary, policy.DefaultLimits()); err != nil {
		return fmt.Errorf("change policy rejected repository changes: %w", err)
	}
	commands, err := validation.ParseCommands(cfg.ValidationCommands)
	if err != nil {
		return fmt.Errorf("parse validation commands: %w", err)
	}
	var validationResults []validation.Result
	if len(commands) > 0 {
		fmt.Fprintln(os.Stdout, "\nValidation:")
		validator := validation.New(os.Stdout, os.Stderr, cfg.Timeout)
		validationResults, err = validator.Run(ctx, repositoryPath, commands)
		printValidationResults(os.Stdout, validationResults)
		if err != nil {
			var failure validation.FailureError
			if errors.As(err, &failure) {
				return fmt.Errorf("required validation failed")
			}
			return fmt.Errorf("run validation: %w", err)
		}
	}
	if !cfg.CreatePR {
		fmt.Fprintln(os.Stdout, "Publishing disabled; leaving changes uncommitted.")
		return nil
	}
	commitMessage := cfg.CommitMessage
	if commitMessage == "" {
		commitMessage = "Apply Anvil task " + t.ID
	}
	if err := gitClient.StageAll(ctx, repositoryPath, policy.GeneratedPatterns); err != nil {
		return fmt.Errorf("stage changes: %w", err)
	}
	sha, err := gitClient.Commit(ctx, repositoryPath, gitpkg.CommitOptions{AuthorName: cfg.AuthorName, AuthorEmail: cfg.AuthorEmail, Message: commitMessage})
	if err != nil {
		return fmt.Errorf("create commit: %w", err)
	}
	fmt.Fprintf(os.Stdout, "Created commit: %s\n", sha)
	if err := gitClient.PushBranch(ctx, repositoryPath, t.WorkingBranch); err != nil {
		*cleanupWorkspace = false
		fmt.Fprintf(os.Stderr, "Push failed after commit. Workspace preserved at %s. Branch: %s Commit: %s\n", repositoryPath, t.WorkingBranch, sha)
		return fmt.Errorf("push branch: %w", err)
	}
	fmt.Fprintf(os.Stdout, "Pushed branch: %s\n", t.WorkingBranch)
	printManualPRInstructions(os.Stdout, t, sha, validationResults, summary.ChangedFileCount())
	return nil
}

func printChangeSummary(w io.Writer, summary gitpkg.ChangeSummary) {
	fmt.Fprintln(w, "\nGit change summary:")
	if summary.ChangedFileCount() == 0 && strings.TrimSpace(summary.DiffStat) == "" {
		fmt.Fprintln(w, "No meaningful changes")
		return
	}
	if summary.OnlyUntracked() {
		fmt.Fprintln(w, "Only untracked files were created.")
	}
	fmt.Fprintf(w, "Changed files: %d\n", summary.ChangedFileCount())
	printList(w, "Modified tracked files", summary.ModifiedTracked)
	printList(w, "Added/untracked files", summary.AddedUntracked)
	printList(w, "Deleted files", summary.Deleted)
	if len(summary.Renamed) > 0 {
		fmt.Fprintln(w, "Renamed files:")
		for _, rename := range summary.Renamed {
			fmt.Fprintf(w, "  %s -> %s\n", rename.From, rename.To)
		}
	}
	fmt.Fprintln(w, "Tracked diff stat:")
	if strings.TrimSpace(summary.DiffStat) == "" {
		fmt.Fprintln(w, "  No tracked file diff")
	} else {
		fmt.Fprint(w, summary.DiffStat)
	}
}

func printList(w io.Writer, title string, values []string) {
	if len(values) == 0 {
		return
	}
	fmt.Fprintln(w, title+":")
	for _, value := range values {
		fmt.Fprintln(w, "  "+value)
	}
}

func printValidationResults(w io.Writer, results []validation.Result) {
	for _, result := range results {
		status := "failed"
		if result.Passed {
			status = "passed"
		}
		fmt.Fprintf(w, "- `%s` — %s (%s)\n", result.Command.Name, status, result.Duration.Round(time.Millisecond))
		if !result.Passed && strings.TrimSpace(result.Output) != "" {
			fmt.Fprintln(w, strings.TrimSpace(result.Output))
		}
	}
}

func printManualPRInstructions(w io.Writer, t taskpkg.Task, sha string, results []validation.Result, changedFiles int) {
	fmt.Fprintln(w, "\nManual pull request required:")
	fmt.Fprintf(w, "- Repository: %s\n", gitpkg.RedactURL(t.RepositoryURL))
	fmt.Fprintf(w, "- Branch: %s\n", t.WorkingBranch)
	fmt.Fprintf(w, "- Base branch: %s\n", t.BaseBranch)
	fmt.Fprintf(w, "- Commit: %s\n", sha)
	fmt.Fprintf(w, "- Changed files: %d\n", changedFiles)
	fmt.Fprintln(w, "Create a pull request in Forgejo from the pushed agent branch to the base branch. Anvil did not call the Forgejo API or merge anything.")
}

func prTitle(task string) string {
	task = strings.TrimSpace(task)
	if len(task) <= 80 {
		return task
	}
	return strings.TrimSpace(task[:77]) + "..."
}

func prBody(t taskpkg.Task, sha string, changedFiles int, results []validation.Result) string {
	var b strings.Builder
	b.WriteString("## Task\n\n")
	b.WriteString(t.Description)
	b.WriteString("\n\n## Summary\n\nOpenCode completed. Review the commit for details.\n\n## Validation\n\n")
	if len(results) == 0 {
		b.WriteString("No validation commands were configured.\n")
	} else {
		for _, result := range results {
			status := "failed"
			if result.Passed {
				status = "passed"
			}
			b.WriteString(fmt.Sprintf("- `%s` — %s\n", result.Command.Name, status))
		}
	}
	b.WriteString("\n## Changes\n\n")
	b.WriteString(fmt.Sprintf("- Commit: `%s`\n", sha))
	b.WriteString(fmt.Sprintf("- Branch: `%s`\n", t.WorkingBranch))
	b.WriteString(fmt.Sprintf("- Changed files: `%d`\n\n", changedFiles))
	b.WriteString("Generated by Anvil. Human review is required.\n")
	return b.String()
}

func cliError(err error) error {
	fmt.Fprintln(os.Stderr, err)
	return errors.New("command failed")
}

var _ = time.Duration(0)
