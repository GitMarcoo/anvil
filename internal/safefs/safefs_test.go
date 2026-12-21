package safefs

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// workspace makes a workspace whose .git/anvil-terminal is a link to a
// directory of this host, and returns it with that directory.
func workspace(t *testing.T) (string, string) {
	t.Helper()
	base := filepath.Join(t.TempDir(), "repo")
	host := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(host, filepath.Join(base, ".git", "anvil-terminal")); err != nil {
		t.Fatal(err)
	}
	return base, host
}

func TestNothingLeavesTheWorkspaceThroughALink(t *testing.T) {
	base, host := workspace(t)
	secret := filepath.Join(host, "secret")
	if err := os.WriteFile(secret, []byte("host secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(base, filepath.Join(base, ".git", "anvil-terminal", "secret"), []byte("x"), 0o644); err == nil {
		t.Fatal("wrote through a link out of the workspace")
	}
	if data, _ := os.ReadFile(secret); string(data) != "host secret" {
		t.Fatalf("host file = %q", data)
	}
	if _, err := ReadFile(base, ".git/anvil-terminal/secret", 1<<20); err == nil {
		t.Fatal("read a host file through a link")
	}
	if err := MkdirAll(base, ".git/anvil-terminal/new", 0o755); err == nil {
		t.Fatal("made a directory through a link")
	}
	if err := Copy(base, ".git/anvil-terminal/copy", t.TempDir()); err == nil {
		t.Fatal("copied through a link")
	}
	if _, err := os.Stat(filepath.Join(host, "new")); err == nil {
		t.Fatal("a directory appeared on the host")
	}
	if _, err := ReadFile(base, "../outside", 10); err == nil {
		t.Fatal("read a path outside the workspace")
	}
}

func TestWriteFileReplacesALinkInsteadOfFollowingIt(t *testing.T) {
	base := t.TempDir()
	host := filepath.Join(t.TempDir(), "authorized_keys")
	if err := os.WriteFile(host, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A link to a host file fails to resolve inside the root...
	link := filepath.Join(base, "state")
	if err := os.Symlink(host, link); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(base, "state", []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(host); string(data) != "keep" {
		t.Fatalf("host file = %q", data)
	}
	if info, err := os.Lstat(link); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("state = %v, %v; want a regular file", info, err)
	}
	// ...and a link inside the workspace is fine.
	if err := os.MkdirAll(filepath.Join(base, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(base, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(base, "alias/x", []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, _ := ReadFile(base, "real/x", 10); string(data) != "ok" {
		t.Fatalf("real/x = %q", data)
	}
}

func TestReadFileRefusesPipesAndLargeFiles(t *testing.T) {
	base := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(base, "pipe"), 0o644); err != nil {
		t.Skip(err)
	}
	if _, err := ReadFile(base, "pipe", 10); err == nil {
		t.Fatal("read a pipe")
	}
	if err := os.WriteFile(filepath.Join(base, "big"), make([]byte, 11), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(base, "big", 10); err == nil {
		t.Fatal("read past the limit")
	}
}
