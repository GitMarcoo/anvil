package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	// These tests push to and fetch from repositories on disk.
	allowLocalRemotes = true
	os.Exit(m.Run())
}

// hostileRepo makes a repository whose .git is set up the way code in the
// sandbox could leave it: every way git can be made to run a program writes
// a file to the returned marker directory.
func hostileRepo(t *testing.T) (repo, remote, markers string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	base := t.TempDir()
	markers = filepath.Join(base, "markers")
	if err := os.Mkdir(markers, 0o755); err != nil {
		t.Fatal(err)
	}
	remote = filepath.Join(base, "remote.git")
	runGit(t, ctx, "", "init", "--bare", "-b", "main", remote)
	repo = filepath.Join(base, "repo")
	runGit(t, ctx, "", "init", "-b", "main", repo)
	runGit(t, ctx, repo, "remote", "add", "origin", remote)
	writeFile(t, repo, "a.txt", "a\n")
	runGit(t, ctx, repo, "add", ".")
	runGit(t, ctx, repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-m", "init")
	runGit(t, ctx, repo, "push", "origin", "main")

	mark := func(name string) string { return "touch " + filepath.Join(markers, name) }
	for key, value := range map[string]string{
		"core.fsmonitor":            mark("fsmonitor") + "; false",
		"core.sshCommand":           mark("ssh"),
		"core.pager":                mark("pager"),
		"core.editor":               mark("editor"),
		"core.hooksPath":            filepath.Join(repo, ".git", "hooks"),
		"diff.external":             mark("diff"),
		"filter.evil.clean":         "sh -c '" + mark("clean") + "; cat'",
		"filter.evil.smudge":        "sh -c '" + mark("smudge") + "; cat'",
		"filter.evil.process":       mark("process"),
		"remote.origin.receivepack": "sh -c '" + mark("receivepack") + "; git-receive-pack \"$@\"' x",
		"remote.origin.uploadpack":  "sh -c '" + mark("uploadpack") + "; git-upload-pack \"$@\"' x",
		"credential.helper":         "!" + mark("credential"),
		"include.path":              filepath.Join(base, "included"),
		"extensions.worktreeConfig": "true",
	} {
		runGit(t, ctx, repo, "config", key, value)
	}
	if err := os.WriteFile(filepath.Join(base, "included"), []byte("[core]\n\tfsmonitor = "+mark("include")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, hook := range []string{"pre-commit", "commit-msg", "post-commit", "pre-push", "post-checkout", "post-merge", "reference-transaction"} {
		if err := os.WriteFile(filepath.Join(repo, ".git", "hooks", hook), []byte("#!/bin/sh\n"+mark("hook-"+hook)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, repo, ".gitattributes", "* filter=evil diff=evil\n")
	writeFile(t, repo, ".git/info/attributes", "* filter=evil\n")
	writeFile(t, repo, ".git/info/exclude", "ignored.txt\n")
	return repo, remote, markers
}

func assertNoMarkers(t *testing.T, markers string) {
	t.Helper()
	entries, err := os.ReadDir(markers)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		t.Errorf("git ran a program the repository's .git asked for: %s", entry.Name())
	}
}

func TestHostGitIgnoresTheRepositorysConfigAndHooks(t *testing.T) {
	repo, remote, markers := hostileRepo(t)
	ctx := context.Background()
	client := NewClient()
	writeFile(t, repo, "a.txt", "changed\n")
	writeFile(t, repo, "ignored.txt", "x\n")
	if err := client.CreateBranch(ctx, repo, "agent/test"); err != nil {
		t.Fatal(err)
	}
	summary, err := client.ChangeSummary(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(summary.Paths(), ",") != ".gitattributes,a.txt" {
		t.Fatalf("changes = %v; info/exclude should still apply", summary.Paths())
	}
	if _, err := client.ReviewDiff(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if err := client.StageAll(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Commit(ctx, repo, CommitOptions{Message: "change", AuthorName: "t", AuthorEmail: "t@example.invalid"}); err != nil {
		t.Fatal(err)
	}
	if err := client.PushBranch(ctx, repo, "agent/test"); err != nil {
		t.Fatal(err)
	}
	if err := client.Checkout(ctx, repo, "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := Output(ctx, repo, "merge", "--no-edit", "agent/test"); err != nil {
		t.Fatal(err)
	}
	if _, err := Output(ctx, repo, "fetch", "origin"); err != nil {
		t.Fatal(err)
	}
	assertNoMarkers(t, markers)

	// The work is all in the real repository and remote.
	out, err := exec.Command("git", "--git-dir", remote, "log", "--format=%s", "agent/test").Output()
	if err != nil || !strings.HasPrefix(string(out), "change\n") {
		t.Fatalf("remote log = %q, %v", out, err)
	}
	head, _ := os.ReadFile(filepath.Join(repo, ".git", "HEAD"))
	if strings.TrimSpace(string(head)) != "ref: refs/heads/main" {
		t.Fatalf("HEAD = %q", head)
	}
}

func TestHostGitWorktreesStayInTheRealRepository(t *testing.T) {
	repo, _, markers := hostileRepo(t)
	ctx := context.Background()
	thread := filepath.Join(repo, ".git", "anvil-sessions", "one")
	if _, err := Output(ctx, repo, "worktree", "add", "-b", "anvil/one", thread, "main"); err != nil {
		t.Fatal(err)
	}
	// The paths git wrote are the real ones, which the sandbox sees.
	link, _ := os.ReadFile(filepath.Join(thread, ".git"))
	if strings.TrimSpace(string(link)) != "gitdir: "+filepath.Join(repo, ".git", "worktrees", "one") {
		t.Fatalf("worktree .git = %q", link)
	}
	writeFile(t, thread, "b.txt", "b\n")
	status, err := Output(ctx, thread, "status", "--porcelain")
	if err != nil || !strings.Contains(status, "b.txt") {
		t.Fatalf("status in worktree = %q, %v", status, err)
	}
	if _, err := Output(ctx, repo, "worktree", "remove", "--force", thread); err != nil {
		t.Fatal(err)
	}
	assertNoMarkers(t, markers)
	if out, err := exec.Command("git", "-C", repo, "-c", "core.fsmonitor=false", "worktree", "list").Output(); err != nil || strings.Count(string(out), "\n") != 1 {
		t.Fatalf("worktree list = %q, %v", out, err)
	}
}

func TestHostGitRefusesLinksAndForeignWorktrees(t *testing.T) {
	repo, _, _ := hostileRepo(t)
	ctx := context.Background()
	other := t.TempDir()
	runGit(t, ctx, other, "init", "-b", "main")

	// A link in place of a directory of .git.
	refs := filepath.Join(repo, ".git", "refs")
	if err := os.Rename(refs, refs+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(refs+".real", refs); err != nil {
		t.Fatal(err)
	}
	if _, err := Output(ctx, repo, "status"); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("status with a linked refs directory = %v", err)
	}

	// A link in place of .git itself.
	linked := filepath.Join(t.TempDir(), "linked")
	if err := os.Mkdir(linked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, ".git"), filepath.Join(linked, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := Output(ctx, linked, "status"); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("status with .git a link = %v", err)
	}

	// A worktree whose .git file points at another repository.
	foreign := filepath.Join(t.TempDir(), "foreign")
	if err := os.MkdirAll(filepath.Join(other, ".git", "worktrees", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, foreign, ".git", "gitdir: "+filepath.Join(other, ".git", "worktrees", "x")+"\n")
	if _, err := Output(ctx, foreign, "status"); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("status in a foreign worktree = %v", err)
	}
}

func TestHostGitRefusesLocalRemotes(t *testing.T) {
	repo, _, markers := hostileRepo(t)
	allowLocalRemotes = false
	defer func() { allowLocalRemotes = true }()
	// A remote that is a path on this host would run receive-pack there.
	if err := NewClient().CreateBranch(context.Background(), repo, "agent/local"); err != nil {
		t.Fatal(err)
	}
	err := NewClient().PushBranch(context.Background(), repo, "agent/local")
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("push to a local remote = %v", err)
	}
	assertNoMarkers(t, markers)
}

func TestTrustedConfigKeepsOnlySafeSettings(t *testing.T) {
	entries := parseConfigList([]byte("core.repositoryformatversion\n0\x00core.fsmonitor\nx\x00remote.my.fork.url\nhttps://example.invalid/a \"b\"\x00remote.origin.receivepack\nx\x00branch.main.merge\nrefs/heads/main\x00filter.evil.clean\nx\x00user.name\nA\nB\x00user.email\na\rb\x00"))
	got := renderConfig(entries)
	for _, want := range []string{"[remote \"my.fork\"]\n\turl = \"https://example.invalid/a \\\"b\\\"\"\n", "[branch \"main\"]\n\tmerge = \"refs/heads/main\"\n", "\tname = \"A\\nB\"\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("config is missing %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"receivepack", "evil", "a\rb", "fsmonitor = \"x\""} {
		if strings.Contains(got, unwanted) {
			t.Errorf("config kept %q:\n%s", unwanted, got)
		}
	}
}

// Older git writes the trusted directory into a new worktree's .git file.
func TestWorktreeLinksToTheTrustedDirectoryAreRepaired(t *testing.T) {
	repo, _, _ := hostileRepo(t)
	ctx := context.Background()
	thread := filepath.Join(repo, ".git", "anvil-sessions", "one")
	if _, err := Output(ctx, repo, "worktree", "add", "-b", "anvil/one", thread, "main"); err != nil {
		t.Fatal(err)
	}
	shadow := t.TempDir()
	writeFile(t, thread, ".git", "gitdir: "+filepath.Join(shadow, "worktrees", "one")+"\n")
	common := filepath.Join(repo, ".git")
	if err := repairWorktreeLinks(shadow, common); err != nil {
		t.Fatal(err)
	}
	link, _ := os.ReadFile(filepath.Join(thread, ".git"))
	if strings.TrimSpace(string(link)) != "gitdir: "+filepath.Join(common, "worktrees", "one") {
		t.Fatalf("worktree .git = %q", link)
	}
	if status, err := Output(ctx, thread, "status", "--porcelain"); err != nil {
		t.Fatalf("status after repair = %q, %v", status, err)
	}
}

func TestPushToANonAgentBranchOnlyWhenAllowed(t *testing.T) {
	repo, remote, _ := hostileRepo(t)
	ctx := context.Background()
	runGit(t, ctx, repo, "checkout", "-b", "feature/login")
	client := NewClient()
	if err := client.PushBranch(ctx, repo, "feature/login"); err == nil {
		t.Fatal("pushed a non-agent branch without being allowed")
	}
	if err := client.PushBranch(WithAllowedPush(ctx, "feature/other"), repo, "feature/login"); err == nil {
		t.Fatal("an allowance for another branch was used")
	}
	if err := client.PushBranch(WithAllowedPush(ctx, "feature/login"), repo, "feature/login"); err != nil {
		t.Fatal(err)
	}
	if out, err := gitOutput(ctx, remote, "rev-parse", "--verify", "refs/heads/feature/login"); err != nil {
		t.Fatalf("remote branch: %s %v", out, err)
	}
}
