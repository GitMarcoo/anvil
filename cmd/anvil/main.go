package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"anvil/internal/config"
	gitpkg "anvil/internal/git"
	"anvil/internal/integrations/linear"
	"anvil/internal/server"
	"anvil/internal/store"

	"github.com/spf13/cobra"
)

// version is set at build time: go build -ldflags "-X main.version=v1.2.3".
var version = "dev"

func main() {
	if err := newRootCommand().Execute(); err != nil {
		os.Exit(1)
	}
}

func newRootCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "anvil",
		Short:   "Run coding agents against Git repositories in isolated sandboxes",
		Version: version,
	}
	cmd.AddCommand(newRunCommand(), newServeCommand(), newUserCommand())
	return cmd
}

func newServeCommand() *cobra.Command {
	flags := config.ServeFlags{}

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the Anvil HTTP API server",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := config.LoadServeConfig(flags)
			level := slog.LevelInfo
			if cfg.Verbose {
				level = slog.LevelDebug
			}
			logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
			sessionStore, err := store.OpenSQLite(cfg.DBPath)
			if err != nil {
				return fmt.Errorf("open store: %w", err)
			}
			defer sessionStore.Close()
			srv := server.NewWithSessionPublisher(executeRun, createSession, removeSession, publishSession, logger)
			srv.SetGitClient(gitpkg.NewClient())
			srv.SetTranscriptDir(filepath.Join(filepath.Dir(cfg.DBPath), "transcripts"))
			srv.SetVersion(version)
			srv.SetSessionRestarter(func(ctx context.Context, session *server.Session, logger *slog.Logger) {
				if session.Mode == "terminal" {
					restoreTerminalSession(ctx, srv, session, logger)
				} else {
					restoreOpenCodeWebSession(ctx, srv, session, logger)
				}
			})
			srv.SetSessionStopper(stopSessionSandbox)
			srv.SetSessionEditorStarter(startSessionEditor)
			if err := srv.LoadTasks(cmd.Context(), sessionStore); err != nil {
				return fmt.Errorf("load tasks: %w", err)
			}
			if err := srv.LoadSessions(cmd.Context(), sessionStore); err != nil {
				return fmt.Errorf("load sessions: %w", err)
			}
			if err := srv.LoadSchedules(cmd.Context(), sessionStore); err != nil {
				return fmt.Errorf("load schedules: %w", err)
			}
			if err := srv.LoadWorkspaceTemplates(cmd.Context(), sessionStore); err != nil {
				return fmt.Errorf("load workspace templates: %w", err)
			}
			srv.SetSessionStore(sessionStore)
			srv.SetTaskStore(sessionStore)
			srv.SetScheduleStore(sessionStore)
			srv.SetWorkspaceTemplateStore(sessionStore)
			if err := enableAccounts(cmd.Context(), srv, sessionStore, logger); err != nil {
				return err
			}
			// Needs the accounts: it updates interrupted reviews' comments, with
			// their owner's connection.
			if err := srv.SetReviewStore(cmd.Context(), sessionStore); err != nil {
				return fmt.Errorf("load pull request reviews: %w", err)
			}
			if err := srv.SetBrain2Store(cmd.Context(), sessionStore); err != nil {
				return fmt.Errorf("load brain2 settings: %w", err)
			}
			srv.StartBrain2(cmd.Context())
			if err := srv.SetPreferenceStore(cmd.Context(), sessionStore); err != nil {
				return fmt.Errorf("load preferences: %w", err)
			}
			if err := srv.SetNoteStore(cmd.Context(), sessionStore, filepath.Join(filepath.Dir(cfg.DBPath), "notes")); err != nil {
				return fmt.Errorf("load notes: %w", err)
			}
			srv.SetIntegrationRecords(sessionStore)
			srv.AddIntegration(linear.New(srv.IntegrationHost(), logger))
			srv.WarmSettings()
			srv.SetTaskWebhook(os.Getenv("ANVIL_HERMES_WEBHOOK_URL"), os.Getenv("ANVIL_HERMES_WEBHOOK_SECRET"))
			srv.SetUIDir(cfg.UIDir)
			autoStart := markOpenCodeWebSessionsStoppedOnStartup(srv)
			go autoStartSessions(cmd.Context(), srv, autoStart, logger)
			deletedSessions, err := sessionStore.DeletedSessionWorkspaces(cmd.Context())
			if err != nil {
				logger.Warn("list deleted session workspaces", "error", err)
			}
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
				defer cancel()
				warmUpAndCleanUp(ctx, deletedSessions, logger)
			}()
			srv.StartReviewPolling(cmd.Context())
			go srv.RunScheduler(cmd.Context())
			go srv.RunSleeper(cmd.Context())
			go srv.StartIntegrations(cmd.Context())
			logger.Info("starting api server", "address", cfg.Address)
			return server.ListenAndServe(cmd.Context(), cfg.Address, srv.Handler())
		},
	}

	cmd.Flags().StringVar(&flags.Address, "address", "", "HTTP listen address")
	cmd.Flags().StringVar(&flags.DBPath, "db-path", "", "SQLite database path for persistent Anvil state")
	cmd.Flags().StringVar(&flags.UIDir, "ui-dir", "", "Directory containing built Anvil web UI assets")
	cmd.Flags().BoolVar(&flags.Verbose, "verbose", false, "Enable debug logging")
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
	cmd.Flags().StringVar(&flags.Agent, "agent", "", "Coding agent: opencode (default) or claude")
	cmd.Flags().StringVar(&flags.Template, "template", "", "Docker Sandboxes template image")
	cmd.Flags().StringVar(&flags.Model, "model", "", "Model used for execution (OpenCode provider/model, or a Claude Code model such as sonnet)")
	cmd.Flags().StringVar(&flags.ExecutionMode, "execution-mode", "", "Execution mode: run or session")
	cmd.Flags().DurationVar(&flags.Timeout, "timeout", 0, "Maximum task duration")
	cmd.Flags().StringVar(&flags.WorkspaceRoot, "workspace-root", "", "Parent directory for task workspaces")
	cmd.Flags().BoolVar(&flags.KeepWorkspace, "keep-workspace", false, "Do not delete the workspace after execution")
	cmd.Flags().BoolVar(&flags.KeepSandbox, "keep-sandbox", false, "Do not remove the Docker Sandbox after execution")
	cmd.Flags().StringArrayVar(&flags.PublishPorts, "publish-port", nil, "Docker Sandboxes port publish spec; may be supplied multiple times")
	cmd.Flags().BoolVar(&flags.Verbose, "verbose", false, "Enable debug logging")
	cmd.Flags().StringArrayVar(&flags.ValidationCommands, "validation-command", nil, "Validation command to run inside the repository; may be supplied multiple times")
	cmd.Flags().StringVar(&flags.CommitMessage, "commit-message", "", "Git commit message")
	cmd.Flags().BoolVar(&flags.CreatePR, "create-pr", false, "Commit, push, and create a pull request")
	cmd.Flags().StringVar(&flags.ForgeProvider, "forge-provider", "", "Forge provider used for pull requests")
	cmd.Flags().StringVar(&flags.ForgejoURL, "forgejo-url", "", "Forgejo base URL used for pull requests")
	cmd.Flags().StringVar(&flags.ForgejoToken, "forgejo-token", "", "Forgejo API token used for pull requests")
	cmd.Flags().StringArrayVar(&flags.PRReviewers, "pr-reviewer", nil, "Pull request reviewer username; may be supplied multiple times")
	cmd.Flags().StringVar(&flags.AuthorName, "author-name", "", "Anvil bot commit author name")
	cmd.Flags().StringVar(&flags.AuthorEmail, "author-email", "", "Anvil bot commit author email")

	return cmd
}

func cliError(err error) error {
	fmt.Fprintln(os.Stderr, err)
	return errors.New("command failed")
}
