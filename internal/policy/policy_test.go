package policy

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	gitpkg "anvil/internal/git"
)

func TestProhibitedPathDetection(t *testing.T) {
	for _, path := range []string{".env", "cert.pem", "secret.key", "id_rsa", "id_ed25519", ".github/workflows/ci.yml", ".forgejo/workflows/ci.yml"} {
		if !IsProhibited(path) {
			t.Fatalf("expected prohibited path %s", path)
		}
	}
}

func TestChangedFileLimit(t *testing.T) {
	summary := gitpkg.ChangeSummary{AddedUntracked: []string{"a", "b"}}
	if err := Enforce(initPolicyRepo(t), summary, Limits{MaxChangedFiles: 1, MaxDiffBytes: 1024}); err == nil {
		t.Fatal("expected changed file limit error")
	}
}

func TestDiffSizeLimit(t *testing.T) {
	root := initPolicyRepo(t)
	if err := os.WriteFile(filepath.Join(root, "big.txt"), []byte("123456"), 0o644); err != nil {
		t.Fatal(err)
	}
	summary := gitpkg.ChangeSummary{AddedUntracked: []string{"big.txt"}}
	if err := Enforce(root, summary, Limits{MaxChangedFiles: 10, MaxDiffBytes: 3}); err == nil {
		t.Fatal("expected diff size limit error")
	}
}

func TestGeneratedFilesIgnoredForSize(t *testing.T) {
	root := initPolicyRepo(t)
	dir := filepath.Join(root, "__pycache__")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x.pyc"), []byte("123456"), 0o644); err != nil {
		t.Fatal(err)
	}
	summary := gitpkg.ChangeSummary{AddedUntracked: []string{"__pycache__/x.pyc"}}
	if err := Enforce(root, summary, Limits{MaxChangedFiles: 10, MaxDiffBytes: 3}); err != nil {
		t.Fatal(err)
	}
}

func initPolicyRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	cmd := exec.Command("git", "init")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return root
}
