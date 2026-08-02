package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	gitpkg "anvil/internal/git"
)

const (
	DefaultImage         = "anvil-base:latest"
	DefaultModel         = "opencode/deepseek-v4-flash-free"
	DefaultTimeout       = 30 * time.Minute
	DefaultWorkspaceRoot = ""
	DefaultAuthorName    = "Anvil Bot"
	DefaultAuthorEmail   = "anvil@example.invalid"
)

type RunFlags struct {
	RepositoryURL      string
	Task               string
	BaseBranch         string
	Image              string
	Model              string
	Timeout            time.Duration
	WorkspaceRoot      string
	KeepWorkspace      bool
	Verbose            bool
	ValidationCommands []string
	CommitMessage      string
	CreatePR           bool
	AuthorName         string
	AuthorEmail        string
}

type RunConfig struct {
	RepositoryURL      string
	Task               string
	BaseBranch         string
	Image              string
	Model              string
	Timeout            time.Duration
	WorkspaceRoot      string
	KeepWorkspace      bool
	Verbose            bool
	ValidationCommands []string
	CommitMessage      string
	CreatePR           bool
	AuthorName         string
	AuthorEmail        string
}

func LoadRunConfig(flags RunFlags) (RunConfig, error) {
	cfg := RunConfig{
		RepositoryURL:      flags.RepositoryURL,
		Task:               strings.TrimSpace(flags.Task),
		BaseBranch:         strings.TrimSpace(flags.BaseBranch),
		Image:              firstNonEmpty(flags.Image, os.Getenv("ANVIL_IMAGE"), DefaultImage),
		Model:              firstNonEmpty(flags.Model, os.Getenv("ANVIL_MODEL"), DefaultModel),
		Timeout:            flags.Timeout,
		WorkspaceRoot:      firstNonEmpty(flags.WorkspaceRoot, os.Getenv("ANVIL_WORKSPACE_ROOT"), DefaultWorkspaceRoot),
		KeepWorkspace:      flags.KeepWorkspace,
		Verbose:            flags.Verbose,
		ValidationCommands: flags.ValidationCommands,
		CommitMessage:      strings.TrimSpace(flags.CommitMessage),
		CreatePR:           flags.CreatePR,
		AuthorName:         firstNonEmpty(flags.AuthorName, os.Getenv("ANVIL_AUTHOR_NAME"), DefaultAuthorName),
		AuthorEmail:        firstNonEmpty(flags.AuthorEmail, os.Getenv("ANVIL_AUTHOR_EMAIL"), DefaultAuthorEmail),
	}

	if cfg.Timeout == 0 {
		if value := os.Getenv("ANVIL_TIMEOUT"); value != "" {
			d, err := time.ParseDuration(value)
			if err != nil {
				return RunConfig{}, fmt.Errorf("parse ANVIL_TIMEOUT: %w", err)
			}
			cfg.Timeout = d
		} else {
			cfg.Timeout = DefaultTimeout
		}
	}

	if cfg.RepositoryURL == "" {
		return RunConfig{}, fmt.Errorf("--repo is required")
	}
	if err := gitpkg.ValidateRepositoryURL(cfg.RepositoryURL); err != nil {
		return RunConfig{}, fmt.Errorf("invalid --repo: %w", err)
	}
	if cfg.Task == "" {
		return RunConfig{}, fmt.Errorf("--task is required")
	}
	if cfg.Timeout <= 0 {
		return RunConfig{}, fmt.Errorf("--timeout must be greater than zero")
	}
	if cfg.AuthorName == "" {
		return RunConfig{}, fmt.Errorf("author name must not be empty")
	}
	if cfg.AuthorEmail == "" {
		return RunConfig{}, fmt.Errorf("author email must not be empty")
	}
	return cfg, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
