package server

import (
	"path/filepath"
	"slices"
	"strings"

	"anvil/internal/safefs"
)

// An agent may switch its working copy to another branch, for example to
// open a pull request from a new one, so the branch a session was made with
// isn't always the one it works on. checkedOutBranch reads the branch from
// git's own files, without running git: dir is the workspace itself, or one
// of its sessions' worktrees. It returns "" when it can't tell.
func checkedOutBranch(workspace, dir string) string {
	if workspace == "" {
		return ""
	}
	head := filepath.Join(workspace, ".git", "HEAD")
	if dir != "" && filepath.Clean(dir) != filepath.Clean(workspace) {
		// A worktree's .git file says where its HEAD is; the sandbox can
		// write it, so it must point into the workspace's own worktrees.
		data, err := safefs.ReadFile(dir, ".git", 4096)
		if err != nil {
			return ""
		}
		gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
		if !ok {
			return ""
		}
		gitdir = strings.TrimSpace(gitdir)
		if !filepath.IsAbs(gitdir) {
			gitdir = filepath.Join(dir, gitdir)
		}
		gitdir = filepath.Clean(gitdir)
		if !strings.HasPrefix(gitdir, filepath.Join(workspace, ".git", "worktrees")+string(filepath.Separator)) {
			return ""
		}
		head = filepath.Join(gitdir, "HEAD")
	}
	data, err := safefs.ReadGitFile(head, 512)
	if err != nil {
		return ""
	}
	branch, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "ref: refs/heads/")
	if !ok || branch == "" || strings.ContainsAny(branch, " \t\n") {
		return ""
	}
	return branch
}

// onBranch reports whether branch, read or recorded, is the wanted one; an
// unknown ("") branch is never a match.
func onBranch(branch, wanted string) bool {
	return wanted != "" && branch == wanted
}

// recordPullRequest records a pull request opened from a workspace: on the
// workspace, and on its session thread (by id) when one opened it.
func recordPullRequest(session *Session, thread, url string) {
	session.addPullRequest(url)
	for i := range session.Threads {
		current := &session.Threads[i]
		if current.ID != thread || url == "" || current.PullRequestURL == url {
			continue
		}
		if current.PullRequestURL != "" && !slices.Contains(current.PullRequestURLs, current.PullRequestURL) {
			current.PullRequestURLs = append(slices.Clone(current.PullRequestURLs), current.PullRequestURL)
		}
		current.PullRequestURL = url
	}
}

// threadOnBranch is the session of a workspace that works on branch: the one
// that has it checked out, else the one made with it.
func threadOnBranch(session *Session, branch string) string {
	if session == nil || branch == "" {
		return ""
	}
	for _, thread := range session.Threads {
		if checkedOutBranch(session.WorkspacePath, thread.Path) == branch {
			return thread.ID
		}
	}
	for _, thread := range session.Threads {
		if thread.Branch == branch {
			return thread.ID
		}
	}
	return ""
}
