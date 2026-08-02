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
)

type RunFlags struct {
	RepositoryURL string
	Task          string
	BaseBranch    string
	Image         string
	Model         string
	Timeout       time.Duration
	WorkspaceRoot string
	KeepWorkspace bool
	Verbose       bool
}

type RunConfig struct {
	RepositoryURL string
	Task          string
	BaseBranch    string
	Image         string
	Model         string
	Timeout       time.Duration
	WorkspaceRoot string
	KeepWorkspace bool
	Verbose       bool
}

func LoadRunConfig(flags RunFlags) (RunConfig, error) {
	cfg := RunConfig{
		RepositoryURL: flags.RepositoryURL,
		Task:          strings.TrimSpace(flags.Task),
		BaseBranch:    strings.TrimSpace(flags.BaseBranch),
		Image:         firstNonEmpty(flags.Image, os.Getenv("ANVIL_IMAGE"), DefaultImage),
		Model:         firstNonEmpty(flags.Model, os.Getenv("ANVIL_MODEL"), DefaultModel),
		Timeout:       flags.Timeout,
		WorkspaceRoot: firstNonEmpty(flags.WorkspaceRoot, os.Getenv("ANVIL_WORKSPACE_ROOT"), DefaultWorkspaceRoot),
		KeepWorkspace: flags.KeepWorkspace,
		Verbose:       flags.Verbose,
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
