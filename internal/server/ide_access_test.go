package server

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

func TestSystemIDEAccessManagerAddsAndRemovesSessionACLs(t *testing.T) {
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	sessionRoot := filepath.Join(root, "anvil-session-1")
	repoPath := filepath.Join(sessionRoot, "repo")
	if err := os.MkdirAll(filepath.Join(repoPath, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}

	fakeBin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(fakeBin, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "setfacl.log")
	setfaclPath := filepath.Join(fakeBin, "setfacl")
	if err := os.WriteFile(setfaclPath, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$IDE_ACL_LOG\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := fakeBin + string(os.PathListSeparator) + os.Getenv("PATH")
	t.Setenv("PATH", path)
	t.Setenv("IDE_ACL_LOG", logPath)
	if _, err := exec.LookPath("find"); err != nil {
		t.Skipf("find is not available: %v", err)
	}

	session := &Session{ID: "session-1", WorkspacePath: repoPath}
	manager := systemIDEAccessManager{}
	if err := manager.Grant(context.Background(), session, currentUser.Username); err != nil {
		t.Fatal(err)
	}
	grantLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"-m u:" + currentUser.Username + ":--x " + sessionRoot,
		"-R -m u:" + currentUser.Username + ":rwX " + repoPath,
		"-d -m u:" + currentUser.Username + ":rwX",
	} {
		if !strings.Contains(string(grantLog), want) {
			t.Errorf("grant ACL commands do not contain %q:\n%s", want, grantLog)
		}
	}

	if err := os.Remove(logPath); err != nil {
		t.Fatal(err)
	}
	if err := manager.Revoke(context.Background(), session, currentUser.Username); err != nil {
		t.Fatal(err)
	}
	revokeLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"-d -x u:" + currentUser.Username,
		"-R -x u:" + currentUser.Username + " " + repoPath,
		"-x u:" + currentUser.Username + " " + sessionRoot,
	} {
		if !strings.Contains(string(revokeLog), want) {
			t.Errorf("revoke ACL commands do not contain %q:\n%s", want, revokeLog)
		}
	}
}
