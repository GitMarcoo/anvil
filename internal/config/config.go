package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	gitpkg "anvil/internal/git"
)

const (
	DefaultModel         = "opencode/deepseek-v4-flash-free"
	DefaultTimeout       = 30 * time.Minute
	DefaultWorkspaceRoot = ""
	DefaultAuthorName    = "Anvil Bot"
	DefaultAuthorEmail   = "anvil@example.invalid"
	DefaultForgeProvider = "forgejo"
	DefaultServeAddress  = ":8080"
)

type ServeFlags struct {
	Address string
	Token   string
	Verbose bool
}

type ServeConfig struct {
	Address string
	Token   string
	Verbose bool
}

type RunFlags struct {
	RepositoryURL      string
	Task               string
	BaseBranch         string
	Template           string
	Model              string
	Timeout            time.Duration
	WorkspaceRoot      string
	KeepWorkspace      bool
	Verbose            bool
	ValidationCommands []string
	CommitMessage      string
	CreatePR           bool
	ForgeProvider      string
	ForgejoURL         string
	ForgejoToken       string
	PRReviewers        []string
	AuthorName         string
	AuthorEmail        string
}

type RunConfig struct {
	RepositoryURL      string
	Task               string
	BaseBranch         string
	Template           string
	Model              string
	Timeout            time.Duration
	WorkspaceRoot      string
	KeepWorkspace      bool
	Verbose            bool
	ValidationCommands []string
	CommitMessage      string
	CreatePR           bool
	ForgeProvider      string
	ForgejoURL         string
	ForgejoToken       string
	PRReviewers        []string
	AuthorName         string
	AuthorEmail        string
}

func LoadRunConfig(flags RunFlags) (RunConfig, error) {
	cfg := RunConfig{
		RepositoryURL:      flags.RepositoryURL,
		Task:               strings.TrimSpace(flags.Task),
		BaseBranch:         strings.TrimSpace(flags.BaseBranch),
		Template:           firstNonEmpty(flags.Template, os.Getenv("ANVIL_TEMPLATE")),
		Model:              firstNonEmpty(flags.Model, os.Getenv("ANVIL_MODEL"), DefaultModel),
		Timeout:            flags.Timeout,
		WorkspaceRoot:      firstNonEmpty(flags.WorkspaceRoot, os.Getenv("ANVIL_WORKSPACE_ROOT"), DefaultWorkspaceRoot),
		KeepWorkspace:      flags.KeepWorkspace,
		Verbose:            flags.Verbose,
		ValidationCommands: flags.ValidationCommands,
		CommitMessage:      strings.TrimSpace(flags.CommitMessage),
		CreatePR:           flags.CreatePR,
		ForgeProvider:      firstNonEmpty(flags.ForgeProvider, os.Getenv("ANVIL_FORGE_PROVIDER"), DefaultForgeProvider),
		ForgejoURL:         firstNonEmpty(flags.ForgejoURL, os.Getenv("ANVIL_FORGEJO_URL")),
		ForgejoToken:       firstNonEmpty(flags.ForgejoToken, os.Getenv("ANVIL_FORGEJO_TOKEN")),
		PRReviewers:        firstNonEmptySlice(flags.PRReviewers, splitList(os.Getenv("ANVIL_PR_REVIEWERS"))),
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
	if cfg.CreatePR {
		if cfg.ForgeProvider != "forgejo" {
			return RunConfig{}, fmt.Errorf("unsupported forge provider %q", cfg.ForgeProvider)
		}
		if cfg.ForgejoURL == "" {
			return RunConfig{}, fmt.Errorf("forgejo url is required when --create-pr is set")
		}
		if cfg.ForgejoToken == "" {
			return RunConfig{}, fmt.Errorf("forgejo token is required when --create-pr is set")
		}
	}
	return cfg, nil
}

func LoadServeConfig(flags ServeFlags) ServeConfig {
	return ServeConfig{
		Address: firstNonEmpty(flags.Address, os.Getenv("ANVIL_SERVE_ADDRESS"), DefaultServeAddress),
		Token:   firstNonEmpty(flags.Token, os.Getenv("ANVIL_API_TOKEN")),
		Verbose: flags.Verbose,
	}
}

func firstNonEmptySlice(values ...[]string) []string {
	for _, value := range values {
		if len(value) > 0 {
			return value
		}
	}
	return nil
}

func splitList(value string) []string {
	var values []string
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if item != "" {
			values = append(values, item)
		}
	}
	return values
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
