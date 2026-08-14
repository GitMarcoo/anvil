package config

import (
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
	if cfg.Model != "opencode/deepseek-v4-flash-free" {
		t.Fatalf("Model = %q, want opencode/deepseek-v4-flash-free", cfg.Model)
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
