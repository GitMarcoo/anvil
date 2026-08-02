package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestValidateRepositoryURL(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{"https", "https://forgejo.example.com/marco/example-api.git", false},
		{"http", "http://forgejo.example.com/marco/example-api.git", true},
		{"credentials", "https://user:pass@forgejo.example.com/marco/example-api.git", true},
		{"missing host", "https:///repo.git", true},
		{"ssh", "git@forgejo.example.com:marco/example-api.git", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateRepositoryURL(tt.url)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateRepositoryURL() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestGitClientLocalRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	remote := filepath.Join(t.TempDir(), "remote.git")
	work := filepath.Join(t.TempDir(), "work")
	clone := filepath.Join(t.TempDir(), "clone")
	runGit(t, ctx, "", "init", "--bare", remote)
	runGit(t, ctx, "", "clone", remote, work)
	runGit(t, ctx, work, "config", "user.email", "test@example.com")
	runGit(t, ctx, work, "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, ctx, work, "add", "README.md")
	runGit(t, ctx, work, "commit", "-m", "initial")
	runGit(t, ctx, work, "push", "origin", "HEAD:main")
	runGit(t, ctx, remote, "symbolic-ref", "HEAD", "refs/heads/main")

	c := NewClient()
	if err := run(ctx, "", "clone", remote, clone); err != nil {
		t.Fatalf("clone local repo: %v", err)
	}
	branch, err := c.DetectDefaultBranch(ctx, clone)
	if err != nil {
		t.Fatal(err)
	}
	if branch != "main" {
		t.Fatalf("branch = %q, want main", branch)
	}
	if err := c.CreateBranch(ctx, clone, "agent/test-id"); err != nil {
		t.Fatal(err)
	}
	status, err := c.Status(ctx, clone)
	if err != nil {
		t.Fatal(err)
	}
	if status == "" {
		t.Fatal("expected status output")
	}
}

func runGit(t *testing.T, ctx context.Context, dir string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}
