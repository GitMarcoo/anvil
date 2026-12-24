package server

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// worktreeOn makes a session worktree under workspace with branch checked out.
func worktreeOn(t *testing.T, workspace, name, branch, gitdir string) string {
	t.Helper()
	dir := filepath.Join(workspace, ".git", "anvil-sessions", name)
	if gitdir == "" {
		gitdir = filepath.Join(workspace, ".git", "worktrees", name)
	}
	for _, path := range []string{dir, gitdir} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitdir, "HEAD"), []byte("ref: refs/heads/"+branch+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestCheckedOutBranch(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(workspace, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	if got := checkedOutBranch(workspace, ""); got != "main" {
		t.Fatalf("workspace = %q", got)
	}
	if got := checkedOutBranch(workspace, worktreeOn(t, workspace, "rebuild", "anvil/automation-api", "")); got != "anvil/automation-api" {
		t.Fatalf("worktree = %q", got)
	}
	// A .git file pointing out of the workspace isn't followed.
	outside := worktreeOn(t, workspace, "sneaky", "secret", filepath.Join(t.TempDir(), "elsewhere"))
	if got := checkedOutBranch(workspace, outside); got != "" {
		t.Fatalf("followed a gitdir outside the workspace: %q", got)
	}
	_ = os.WriteFile(filepath.Join(workspace, ".git", "HEAD"), []byte("4f5344a0\n"), 0o644)
	if got := checkedOutBranch(workspace, ""); got != "" {
		t.Fatalf("a detached HEAD = %q", got)
	}
}

// A session that switched to a new branch and opened its pull request from
// there gets the review, not the workspace's Main agent, though the pull
// request is recorded on the workspace too.
func TestReviewGoesToTheSessionOnTheBranch(t *testing.T) {
	s := New(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	workspace := t.TempDir()
	_ = os.MkdirAll(filepath.Join(workspace, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(workspace, ".git", "HEAD"), []byte("ref: refs/heads/anvil/notes\n"), 0o644)
	pr := "https://git.example.test/o/r/pulls/71"
	session := &Session{ID: "w", Status: "running", Mode: "terminal", Agent: "claude", RepositoryURL: "https://git.example.test/o/r.git", WorkspacePath: workspace, CreatedAt: time.Now(),
		Threads: []Thread{{ID: "rebuild", Name: "anvil-rebuild", Branch: "anvil/anvil-rebuild", Path: worktreeOn(t, workspace, "rebuild", "anvil/automation-api", "")}}}
	session.addPullRequest(pr)
	s.sessions["w"] = session
	loop := &ReviewLoop{Repo: "https://git.example.test/o/r.git", PullRequestURL: pr, HeadBranch: "anvil/automation-api"}
	if got := s.reviewAgentFor(loop); got == nil || got.Thread != "rebuild" {
		t.Fatalf("got %+v", got)
	}
	if got := threadOnBranch(session, "anvil/automation-api"); got != "rebuild" {
		t.Fatalf("thread on the branch = %q", got)
	}
	// The Main agent's own branch still finds it.
	if got := s.reviewAgentFor(&ReviewLoop{Repo: loop.Repo, PullRequestURL: "https://git.example.test/o/r/pulls/72", HeadBranch: "anvil/notes"}); got == nil || got.Session != "w" || got.Thread != "" {
		t.Fatalf("Main's branch = %+v", got)
	}
}

// A branch that can't be read, or a review without one, matches nothing.
func TestUnknownBranchesNeverMatch(t *testing.T) {
	s := New(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	workspace := t.TempDir()
	_ = os.MkdirAll(filepath.Join(workspace, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(workspace, ".git", "HEAD"), []byte("4f5344a0\n"), 0o644)
	detached := worktreeOn(t, workspace, "detached", "x", "")
	_ = os.WriteFile(filepath.Join(workspace, ".git", "worktrees", "detached", "HEAD"), []byte("4f5344a0\n"), 0o644)
	s.sessions["w"] = &Session{ID: "w", Status: "running", Mode: "terminal", Agent: "claude", RepositoryURL: "https://git.example.test/o/r.git", WorkspacePath: workspace, CreatedAt: time.Now(),
		Threads: []Thread{{ID: "detached", Path: detached}}}
	if got := s.reviewAgentFor(&ReviewLoop{Repo: "https://git.example.test/o/r.git"}); got != nil {
		t.Fatalf("a review without a branch went to %+v", got)
	}
	if got := threadOnBranch(s.sessions["w"], ""); got != "" {
		t.Fatalf("thread on no branch = %q", got)
	}
}

// When Main and a session have the branch, the session gets the review.
func TestTheSessionGoesBeforeMain(t *testing.T) {
	s := New(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	workspace := t.TempDir()
	_ = os.MkdirAll(filepath.Join(workspace, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(workspace, ".git", "HEAD"), []byte("ref: refs/heads/feature\n"), 0o644)
	s.sessions["w"] = &Session{ID: "w", Status: "running", Mode: "terminal", Agent: "claude", RepositoryURL: "https://git.example.test/o/r.git", WorkspacePath: workspace, PublishBranch: "feature", CreatedAt: time.Now(),
		Threads: []Thread{{ID: "t1", Branch: "other", Path: worktreeOn(t, workspace, "t1", "feature", "")}}}
	if got := s.reviewAgentFor(&ReviewLoop{Repo: "https://git.example.test/o/r.git", HeadBranch: "feature"}); got == nil || got.Thread != "t1" {
		t.Fatalf("got %+v", got)
	}
}

// A session keeps the pull requests it opened before, so a review of an
// older one still finds it.
func TestRecordPullRequest(t *testing.T) {
	s := New(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	session := &Session{ID: "w", Status: "running", Mode: "terminal", Agent: "claude", RepositoryURL: "https://git.example.test/o/r.git", CreatedAt: time.Now(), Threads: []Thread{{ID: "t1", Branch: "gone"}, {ID: "t2"}}}
	recordPullRequest(session, "t1", "https://git.example.test/o/r/pulls/1")
	recordPullRequest(session, "t1", "https://git.example.test/o/r/pulls/2")
	recordPullRequest(session, "", "https://git.example.test/o/r/pulls/3")
	if t1 := session.Threads[0]; t1.PullRequestURL != "https://git.example.test/o/r/pulls/2" || len(t1.PullRequestURLs) != 1 || session.Threads[1].PullRequestURL != "" || session.PullRequestURL != "https://git.example.test/o/r/pulls/3" {
		t.Fatalf("session = %+v", session)
	}
	s.sessions["w"] = session
	if got := s.reviewAgentFor(&ReviewLoop{Repo: session.RepositoryURL, PullRequestURL: "https://git.example.test/o/r/pulls/1", HeadBranch: "elsewhere"}); got == nil || got.Thread != "t1" {
		t.Fatalf("a review of the older pull request went to %+v", got)
	}
}

func TestThreadKeepsItsEarlierPullRequests(t *testing.T) {
	thread := Thread{ID: "t1"}
	for _, url := range []string{"a", "a", "", "b", "c"} {
		thread.addPullRequest(url)
	}
	if thread.PullRequestURL != "c" || len(thread.PullRequestURLs) != 2 || thread.PullRequestURLs[0] != "a" || thread.PullRequestURLs[1] != "b" {
		t.Fatalf("thread = %+v", thread)
	}
}
