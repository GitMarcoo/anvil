package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"

	taskpkg "anvil/internal/task"
)

type systemIDEAccessManager struct{}

func (systemIDEAccessManager) Grant(ctx context.Context, session *Session, username string) error {
	sessionRoot, repoPath, err := resolveIDEWorkspace(session)
	if err != nil {
		return err
	}
	if err := validateIDEUsername(username); err != nil {
		return err
	}
	if _, err := user.Lookup(username); err != nil {
		return fmt.Errorf("configured IDE user %q does not exist on the Anvil host: %w", username, err)
	}
	setfacl, find, err := ideACLCommands()
	if err != nil {
		return err
	}

	if err := runIDEACLCommand(ctx, setfacl, "-m", "u:"+username+":--x", sessionRoot); err != nil {
		return fmt.Errorf("grant workspace traversal: %w", err)
	}
	if err := runIDEACLCommand(ctx, setfacl, "-R", "-m", "u:"+username+":rwX", repoPath); err != nil {
		return fmt.Errorf("grant repository access: %w", err)
	}
	if err := runIDEACLCommand(ctx, find, repoPath, "-type", "d", "-exec", setfacl, "-d", "-m", "u:"+username+":rwX", "{}", "+"); err != nil {
		return fmt.Errorf("configure access for future agent files: %w", err)
	}
	return nil
}

func (systemIDEAccessManager) Revoke(ctx context.Context, session *Session, username string) error {
	sessionRoot, repoPath, err := resolveIDEWorkspace(session)
	if err != nil {
		return err
	}
	if err := validateIDEUsername(username); err != nil {
		return err
	}
	setfacl, find, err := ideACLCommands()
	if err != nil {
		return err
	}

	if err := runIDEACLCommand(ctx, find, repoPath, "-type", "d", "-exec", setfacl, "-d", "-x", "u:"+username, "{}", "+"); err != nil {
		return fmt.Errorf("remove inherited repository access: %w", err)
	}
	if err := runIDEACLCommand(ctx, setfacl, "-R", "-x", "u:"+username, repoPath); err != nil {
		return fmt.Errorf("remove repository access: %w", err)
	}
	if err := runIDEACLCommand(ctx, setfacl, "-x", "u:"+username, sessionRoot); err != nil {
		return fmt.Errorf("remove workspace traversal: %w", err)
	}
	return nil
}

func resolveIDEWorkspace(session *Session) (string, string, error) {
	if session == nil || !taskpkg.ValidID(session.ID) {
		return "", "", fmt.Errorf("invalid Anvil session")
	}
	repoPath := filepath.Clean(session.WorkspacePath)
	if !filepath.IsAbs(repoPath) || filepath.Base(repoPath) != "repo" {
		return "", "", fmt.Errorf("session workspace path is not a repository directory")
	}
	sessionRoot := filepath.Dir(repoPath)
	if filepath.Base(sessionRoot) != "anvil-"+session.ID {
		return "", "", fmt.Errorf("session workspace path does not match its Anvil session")
	}
	for _, path := range []string{sessionRoot, repoPath} {
		info, err := os.Lstat(path)
		if err != nil {
			return "", "", fmt.Errorf("inspect IDE workspace %s: %w", path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", "", fmt.Errorf("IDE workspace path %s must be a real directory", path)
		}
	}
	return sessionRoot, repoPath, nil
}

func validateIDEUsername(username string) error {
	username = strings.TrimSpace(username)
	if username == "" || strings.ContainsAny(username, ":/\\\x00\r\n") {
		return fmt.Errorf("configured IDE username is invalid")
	}
	return nil
}

func ideACLCommands() (string, string, error) {
	setfacl, err := exec.LookPath("setfacl")
	if err != nil {
		return "", "", fmt.Errorf("setfacl is unavailable on the Anvil host; install the ACL utilities: %w", err)
	}
	find, err := exec.LookPath("find")
	if err != nil {
		return "", "", fmt.Errorf("find is unavailable on the Anvil host: %w", err)
	}
	return setfacl, find, nil
}

func runIDEACLCommand(ctx context.Context, program string, args ...string) error {
	cmd := exec.CommandContext(ctx, program, args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w: %s", filepath.Base(program), err, strings.TrimSpace(string(output)))
	}
	return nil
}
