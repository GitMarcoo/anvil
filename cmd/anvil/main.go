package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"

	"anvil/internal/config"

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
		Short: "Run coding agents against Git repositories in isolated sandboxes",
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
	cmd.Flags().StringVar(&flags.Template, "template", "", "Docker Sandboxes template image")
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

func cliError(err error) error {
	fmt.Fprintln(os.Stderr, err)
	return errors.New("command failed")
}
