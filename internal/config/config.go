package config

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	gitpkg "anvil/internal/git"
)

const (
	DefaultModel         = "openai/gpt-5.5"
	DefaultSmallModel    = "openai/gpt-5.4-mini"
	DefaultTimeout       = 30 * time.Minute
	DefaultWorkspaceRoot = ""
	DefaultAuthorName    = "Anvil Bot"
	DefaultAuthorEmail   = "anvil@example.invalid"
	DefaultForgeProvider = "forgejo"
	DefaultServeAddress  = ":8080"
	DefaultDBPath        = "/var/lib/anvil/anvil.db"
	DefaultExecutionMode = "run"
	DefaultAgent         = "opencode"
)

// RunAgents are the agents a task can run, with the sandbox template each
// uses when none is given.
var RunAgents = map[string]string{
	"opencode": "docker/sandbox-templates:opencode",
	"claude":   "docker/sandbox-templates:claude-code",
}

type ServeFlags struct {
	Address string
	DBPath  string
	UIDir   string
	Verbose bool
}

type ServeConfig struct {
	Address string
	DBPath  string
	UIDir   string
	Verbose bool
}

type RunFlags struct {
	TaskID             string
	RepositoryURL      string
	Task               string
	BaseBranch         string
	Agent              string
	Template           string
	Model              string
	ExecutionMode      string
	Timeout            time.Duration
	WorkspaceRoot      string
	KeepWorkspace      bool
	KeepSandbox        bool
	PublishPorts       []string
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
	TaskID        string
	RepositoryURL string
	Task          string
	BaseBranch    string
	Agent         string
	Template      string
	Model         string
	// Effort is Claude Code's --effort level; empty leaves it to the model.
	Effort             string
	ExecutionMode      string
	Timeout            time.Duration
	WorkspaceRoot      string
	KeepWorkspace      bool
	KeepSandbox        bool
	PublishPorts       []string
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
	// ContinueBranch makes a task work on an existing branch instead of a new
	// one; ExistingPullRequestURL is that branch's open pull request, which
	// the push then updates (schedule follow-ups).
	ContinueBranch         string
	ExistingPullRequestURL string
	// ContinueRef and ContinueCommit are where ContinueBranch comes from when
	// the repository has no such branch: the git host's ref of a fork's pull
	// request, and the commit in it to work on.
	ContinueRef    string
	ContinueCommit string
	// AllowPushBranch lets the push go to this branch although it is not an
	// agent/ branch: a review loop fixing the pull request it reviews. Only
	// Anvil sets it, after checking the branch is that open pull request's.
	AllowPushBranch string
	// ReviewOutput makes the run return the review the agent wrote to
	// .git/ANVIL_REVIEW.json.
	ReviewOutput bool
	// ReturnOutput makes the run return what the agent wrote to
	// .git/ANVIL_OUTPUT.
	ReturnOutput bool
}

func LoadRunConfig(flags RunFlags) (RunConfig, error) {
	cfg := RunConfig{
		TaskID:             strings.TrimSpace(flags.TaskID),
		RepositoryURL:      flags.RepositoryURL,
		Task:               strings.TrimSpace(flags.Task),
		BaseBranch:         strings.TrimSpace(flags.BaseBranch),
		Agent:              strings.ToLower(firstNonEmpty(flags.Agent, DefaultAgent)),
		Template:           firstNonEmpty(flags.Template, os.Getenv("ANVIL_TEMPLATE")),
		Model:              firstNonEmpty(flags.Model, os.Getenv("ANVIL_MODEL"), DefaultModel),
		ExecutionMode:      firstNonEmpty(flags.ExecutionMode, os.Getenv("ANVIL_EXECUTION_MODE"), DefaultExecutionMode),
		Timeout:            flags.Timeout,
		WorkspaceRoot:      firstNonEmpty(flags.WorkspaceRoot, os.Getenv("ANVIL_WORKSPACE_ROOT"), DefaultWorkspaceRoot),
		KeepWorkspace:      flags.KeepWorkspace,
		KeepSandbox:        flags.KeepSandbox,
		PublishPorts:       firstNonEmptySlice(flags.PublishPorts, splitList(os.Getenv("ANVIL_PUBLISH_PORTS"))),
		Verbose:            flags.Verbose,
		ValidationCommands: flags.ValidationCommands,
		CommitMessage:      strings.TrimSpace(flags.CommitMessage),
		CreatePR:           flags.CreatePR,
		ForgeProvider:      firstNonEmpty(flags.ForgeProvider, os.Getenv("ANVIL_FORGE_PROVIDER"), DefaultForgeProvider),
		ForgejoURL:         firstNonEmpty(flags.ForgejoURL, os.Getenv("ANVIL_FORGEJO_URL")),
		ForgejoToken:       firstNonEmpty(flags.ForgejoToken, environmentForgejoToken(flags.ForgejoURL)),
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
	if cfg.TaskID != "" && !gitSafeTaskID(cfg.TaskID) {
		return RunConfig{}, fmt.Errorf("task id is unsafe")
	}
	if _, ok := RunAgents[cfg.Agent]; !ok {
		return RunConfig{}, fmt.Errorf("unsupported agent %q: use opencode or claude", cfg.Agent)
	}
	if cfg.Agent == "claude" {
		// ANVIL_TEMPLATE and ANVIL_MODEL are for OpenCode. Claude Code takes
		// its own model names (sonnet, opus, claude-…), never provider/model.
		cfg.Template = firstNonEmpty(flags.Template, RunAgents["claude"])
		if strings.Contains(flags.Model, "/") {
			cfg.Model = ""
		} else {
			cfg.Model = strings.TrimSpace(flags.Model)
		}
	}
	if cfg.ExecutionMode != "run" && cfg.ExecutionMode != "session" {
		return RunConfig{}, fmt.Errorf("unsupported execution mode %q", cfg.ExecutionMode)
	}
	if cfg.ExecutionMode == "session" {
		cfg.KeepSandbox = true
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
		switch cfg.ForgeProvider {
		case "forgejo", "gitea", "gitlab", "github":
		default:
			return RunConfig{}, fmt.Errorf("unsupported forge provider %q", cfg.ForgeProvider)
		}
		if cfg.ForgejoURL == "" {
			return RunConfig{}, fmt.Errorf("git host url is required when --create-pr is set")
		}
		if cfg.ForgejoToken == "" {
			return RunConfig{}, fmt.Errorf("git host token is required when --create-pr is set")
		}
	}
	return cfg, nil
}

// environmentForgejoToken is ANVIL_FORGEJO_TOKEN for requests to
// ANVIL_FORGEJO_URL, which is also the default. Any other address needs a token
// of its own: a request must not be able to send the server's token elsewhere.
func environmentForgejoToken(address string) string {
	if strings.TrimSpace(address) != "" && !sameAddress(address, os.Getenv("ANVIL_FORGEJO_URL")) {
		return ""
	}
	return os.Getenv("ANVIL_FORGEJO_TOKEN")
}

func sameAddress(a, b string) bool {
	first, err := url.Parse(strings.TrimSpace(a))
	if err != nil {
		return false
	}
	second, err := url.Parse(strings.TrimSpace(b))
	if err != nil {
		return false
	}
	return first.Host != "" && strings.EqualFold(first.Scheme, second.Scheme) && strings.EqualFold(first.Host, second.Host) &&
		strings.TrimRight(first.Path, "/") == strings.TrimRight(second.Path, "/") && first.User == nil && first.RawQuery == "" && first.Fragment == ""
}

func gitSafeTaskID(id string) bool {
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			continue
		}
		return false
	}
	return id != ""
}

func LoadServeConfig(flags ServeFlags) ServeConfig {
	return ServeConfig{
		Address: firstNonEmpty(flags.Address, os.Getenv("ANVIL_SERVE_ADDRESS"), DefaultServeAddress),
		DBPath:  firstNonEmpty(flags.DBPath, os.Getenv("ANVIL_DB_PATH"), DefaultDBPath),
		UIDir:   firstNonEmpty(flags.UIDir, bundledUIDir(), os.Getenv("ANVIL_UI_DIR")),
		Verbose: flags.Verbose,
	}
}

// bundledUIDir returns the ui directory shipped next to the running binary in a
// release bundle. It wins over ANVIL_UI_DIR so the UI always matches the API
// version; an environment file pointing at an older copy kept serving a stale UI.
func bundledUIDir() string {
	executable, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	dir := filepath.Join(filepath.Dir(executable), "ui")
	if info, err := os.Stat(filepath.Join(dir, "index.html")); err != nil || info.IsDir() {
		return ""
	}
	return dir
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
