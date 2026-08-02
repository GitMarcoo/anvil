package config

import (
	"testing"
	"time"
)

func TestLoadRunConfigPrecedence(t *testing.T) {
	t.Setenv("ANVIL_IMAGE", "env-image")
	t.Setenv("ANVIL_TIMEOUT", "5m")
	t.Setenv("ANVIL_WORKSPACE_ROOT", "/env/workspaces")
	cfg, err := LoadRunConfig(RunFlags{
		RepositoryURL: "https://forgejo.example.com/marco/example-api.git",
		Task:          "do work",
		Image:         "flag-image",
		Timeout:       10 * time.Minute,
		WorkspaceRoot: "/flag/workspaces",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Image != "flag-image" || cfg.Timeout != 10*time.Minute || cfg.WorkspaceRoot != "/flag/workspaces" {
		t.Fatalf("flags did not take precedence: %+v", cfg)
	}
}

func TestLoadRunConfigEnvironment(t *testing.T) {
	t.Setenv("ANVIL_IMAGE", "env-image")
	t.Setenv("ANVIL_TIMEOUT", "5m")
	t.Setenv("ANVIL_WORKSPACE_ROOT", "/env/workspaces")
	cfg, err := LoadRunConfig(RunFlags{
		RepositoryURL: "https://forgejo.example.com/marco/example-api.git",
		Task:          "do work",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Image != "env-image" || cfg.Timeout != 5*time.Minute || cfg.WorkspaceRoot != "/env/workspaces" {
		t.Fatalf("env did not take precedence over defaults: %+v", cfg)
	}
}
