package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadRunConfigPrecedence(t *testing.T) {
	t.Setenv("ANVIL_MODEL", "env-model")
	t.Setenv("ANVIL_TEMPLATE", "env-template")
	t.Setenv("ANVIL_TIMEOUT", "5m")
	t.Setenv("ANVIL_WORKSPACE_ROOT", "/env/workspaces")
	cfg, err := LoadRunConfig(RunFlags{
		RepositoryURL: "https://forgejo.example.com/marco/example-api.git",
		Task:          "do work",
		Template:      "flag-template",
		Model:         "flag-model",
		Timeout:       10 * time.Minute,
		WorkspaceRoot: "/flag/workspaces",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Template != "flag-template" || cfg.Model != "flag-model" || cfg.Timeout != 10*time.Minute || cfg.WorkspaceRoot != "/flag/workspaces" {
		t.Fatalf("flags did not take precedence: %+v", cfg)
	}
}

func TestLoadRunConfigEnvironment(t *testing.T) {
	t.Setenv("ANVIL_MODEL", "env-model")
	t.Setenv("ANVIL_TEMPLATE", "env-template")
	t.Setenv("ANVIL_FORGEJO_URL", "https://forgejo.example.com")
	t.Setenv("ANVIL_FORGEJO_TOKEN", "env-token")
	t.Setenv("ANVIL_PR_REVIEWERS", "marco, reviewer2")
	t.Setenv("ANVIL_TIMEOUT", "5m")
	t.Setenv("ANVIL_WORKSPACE_ROOT", "/env/workspaces")
	cfg, err := LoadRunConfig(RunFlags{
		RepositoryURL: "https://forgejo.example.com/marco/example-api.git",
		Task:          "do work",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Template != "env-template" || cfg.Model != "env-model" || cfg.ForgejoURL != "https://forgejo.example.com" || cfg.ForgejoToken != "env-token" || len(cfg.PRReviewers) != 2 || cfg.PRReviewers[0] != "marco" || cfg.PRReviewers[1] != "reviewer2" || cfg.Timeout != 5*time.Minute || cfg.WorkspaceRoot != "/env/workspaces" {
		t.Fatalf("env did not take precedence over defaults: %+v", cfg)
	}
}

func TestLoadRunConfigModelDefault(t *testing.T) {
	cfg, err := LoadRunConfig(RunFlags{
		RepositoryURL: "https://forgejo.example.com/marco/example-api.git",
		Task:          "do work",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "openai/gpt-5.5" {
		t.Fatalf("Model = %q, want openai/gpt-5.5", cfg.Model)
	}
}

func TestLoadRunConfigCreatePRRequiresForgejoConfig(t *testing.T) {
	_, err := LoadRunConfig(RunFlags{
		RepositoryURL: "https://forgejo.example.com/marco/example-api.git",
		Task:          "do work",
		CreatePR:      true,
	})
	if err == nil {
		t.Fatal("expected forgejo config error")
	}
}

func TestLoadRunConfigCreatePRWithForgejoConfig(t *testing.T) {
	cfg, err := LoadRunConfig(RunFlags{
		RepositoryURL: "https://forgejo.example.com/marco/example-api.git",
		Task:          "do work",
		CreatePR:      true,
		ForgejoURL:    "https://forgejo.example.com",
		ForgejoToken:  "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ForgeProvider != DefaultForgeProvider {
		t.Fatalf("ForgeProvider = %q", cfg.ForgeProvider)
	}
}

func TestLoadServeConfigDBPath(t *testing.T) {
	t.Setenv("ANVIL_DB_PATH", "/tmp/anvil-test.db")
	cfg := LoadServeConfig(ServeFlags{})
	if cfg.DBPath != "/tmp/anvil-test.db" {
		t.Fatalf("DBPath = %q", cfg.DBPath)
	}
	cfg = LoadServeConfig(ServeFlags{DBPath: "/flag/anvil.db"})
	if cfg.DBPath != "/flag/anvil.db" {
		t.Fatalf("DBPath = %q", cfg.DBPath)
	}
}

func TestLoadRunConfigAgent(t *testing.T) {
	t.Setenv("ANVIL_TEMPLATE", "registry.example.com/opencode-tools:1")
	t.Setenv("ANVIL_MODEL", "openai/gpt-5.5")
	base := RunFlags{RepositoryURL: "https://forgejo.example.com/marco/example-api.git", Task: "do work"}

	cfg, err := LoadRunConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent != "opencode" || cfg.Template != "registry.example.com/opencode-tools:1" || cfg.Model != "openai/gpt-5.5" {
		t.Fatalf("default agent config = %q %q %q", cfg.Agent, cfg.Template, cfg.Model)
	}

	// OpenCode's template and provider/model never reach Claude Code.
	claude := base
	claude.Agent, claude.Model = "Claude", "openai/gpt-5.5"
	if cfg, err = LoadRunConfig(claude); err != nil {
		t.Fatal(err)
	}
	if cfg.Agent != "claude" || cfg.Template != "docker/sandbox-templates:claude-code" || cfg.Model != "" {
		t.Fatalf("claude config = %q %q %q", cfg.Agent, cfg.Template, cfg.Model)
	}
	claude.Model, claude.Template = "sonnet", "registry.example.com/claude-tools:2"
	if cfg, err = LoadRunConfig(claude); err != nil {
		t.Fatal(err)
	}
	if cfg.Model != "sonnet" || cfg.Template != "registry.example.com/claude-tools:2" {
		t.Fatalf("claude model and template = %q %q", cfg.Model, cfg.Template)
	}

	unknown := base
	unknown.Agent = "gemini"
	if _, err := LoadRunConfig(unknown); err == nil || !strings.Contains(err.Error(), "unsupported agent") {
		t.Fatalf("unknown agent error = %v", err)
	}
}

// The server's token only goes to the server's own git host.
func TestLoadRunConfigKeepsTheTokenAtItsHost(t *testing.T) {
	t.Setenv("ANVIL_FORGEJO_URL", "https://forgejo.example.com/git/")
	t.Setenv("ANVIL_FORGEJO_TOKEN", "env-token")
	load := func(address, token string) (RunConfig, error) {
		return LoadRunConfig(RunFlags{RepositoryURL: "https://forgejo.example.com/o/r.git", Task: "x", CreatePR: true, ForgejoURL: address, ForgejoToken: token})
	}
	for _, address := range []string{"", "https://forgejo.example.com/git", "HTTPS://Forgejo.Example.com/git/"} {
		if cfg, err := load(address, ""); err != nil || cfg.ForgejoToken != "env-token" {
			t.Errorf("%q: %q, %v", address, cfg.ForgejoToken, err)
		}
	}
	for _, address := range []string{"https://evil.example.com", "http://forgejo.example.com/git", "https://forgejo.example.com:8443/git", "https://forgejo.example.com/git@evil.example.com", "https://forgejo.example.com/other"} {
		if cfg, err := load(address, ""); err == nil {
			t.Errorf("%q was given token %q", address, cfg.ForgejoToken)
		}
	}
	if cfg, err := load("https://other.example.com", "own"); err != nil || cfg.ForgejoToken != "own" {
		t.Errorf("own token: %q, %v", cfg.ForgejoToken, err)
	}
}
