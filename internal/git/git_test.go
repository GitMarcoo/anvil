package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestValidateRepositoryURL(t *testing.T) {
	tests := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{"https", "https://forgejo.example.com/marco/example-api.git", false},
		{"ssh", "ssh://git@git.example.com:30222/marco/example.git", false},
		{"ssh password", "ssh://git:secret@git.example.com:30222/marco/example.git", true},
		{"http", "http://forgejo.example.com/marco/example-api.git", true},
		{"credentials", "https://user:pass@forgejo.example.com/marco/example-api.git", true},
		{"missing host", "https:///repo.git", true},
		{"scp style ssh", "git@forgejo.example.com:marco/example-api.git", true},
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
	state, err := c.Branches(ctx, clone)
	if err != nil {
		t.Fatal(err)
	}
	if state.Current != "main" || state.Default != "main" {
		t.Fatalf("branch state = %+v", state)
	}
	if err := c.CreateBranch(ctx, clone, "agent/test-id"); err != nil {
		t.Fatal(err)
	}
	if err := c.SwitchBranch(ctx, clone, "main"); err != nil {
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

func TestPullDefaultBranchIntoCurrentBranch(t *testing.T) {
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
	writeFile(t, work, "README.md", "initial\n")
	runGit(t, ctx, work, "add", ".")
	runGit(t, ctx, work, "commit", "-m", "initial")
	runGit(t, ctx, work, "push", "origin", "HEAD:main")
	runGit(t, ctx, remote, "symbolic-ref", "HEAD", "refs/heads/main")
	if err := run(ctx, "", "clone", remote, clone); err != nil {
		t.Fatal(err)
	}
	c := NewClient()
	if err := c.CreateBranch(ctx, clone, "feature/ui"); err != nil {
		t.Fatal(err)
	}
	writeFile(t, work, "from-main.txt", "pulled\n")
	runGit(t, ctx, work, "add", ".")
	runGit(t, ctx, work, "commit", "-m", "update main")
	runGit(t, ctx, work, "push", "origin", "HEAD:main")
	state, outputText, err := c.PullDefaultBranch(ctx, clone)
	if err != nil {
		t.Fatal(err)
	}
	if state.Current != "feature/ui" || state.Default != "main" {
		t.Fatalf("branch state after pull = %+v", state)
	}
	if outputText == "" {
		t.Fatal("expected pull summary")
	}
	if contents, err := os.ReadFile(filepath.Join(clone, "from-main.txt")); err != nil || string(contents) != "pulled\n" {
		t.Fatalf("pulled file = %q, error = %v", contents, err)
	}
	writeFile(t, clone, "feature-change.txt", "feature\n")
	commitResult, err := c.CommitAndPush(ctx, clone, "Add feature change")
	if err != nil {
		t.Fatal(err)
	}
	if !commitResult.Changed || commitResult.Commit == "" || commitResult.Branch != "feature/ui" {
		t.Fatalf("commit and push result = %+v", commitResult)
	}

	// Nothing new: no commit and no push.
	if again, err := c.CommitAndPush(ctx, clone, "Nothing"); err != nil || again.Changed || again.Output != "No changes to commit." {
		t.Fatalf("clean commit and push = %+v, %v", again, err)
	}
	// A commit made outside Anvil with a clean tree is still pushed.
	writeFile(t, clone, "agent-commit.txt", "agent\n")
	runGit(t, ctx, clone, "add", ".")
	runGit(t, ctx, clone, "-c", "user.name=Agent", "-c", "user.email=agent@example.com", "commit", "-m", "agent commit")
	pushed, err := c.CommitAndPush(ctx, clone, "Push existing")
	if err != nil || pushed.Changed {
		t.Fatalf("push existing commits = %+v, %v", pushed, err)
	}
	if remoteLog, err := gitOutput(ctx, remote, "log", "--oneline", "-1", "feature/ui"); err != nil || !strings.Contains(remoteLog, "agent commit") {
		t.Fatalf("remote feature/ui = %q, %v", remoteLog, err)
	}
}

func TestChangeSummaryIncludesUntrackedAndTrackedStates(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	repo := t.TempDir()
	runGit(t, ctx, repo, "init")
	runGit(t, ctx, repo, "config", "user.email", "test@example.com")
	runGit(t, ctx, repo, "config", "user.name", "Test User")
	writeFile(t, repo, "modified.txt", "before\n")
	writeFile(t, repo, "deleted.txt", "delete me\n")
	writeFile(t, repo, "rename-old.txt", "rename me\n")
	runGit(t, ctx, repo, "add", ".")
	runGit(t, ctx, repo, "commit", "-m", "initial")

	writeFile(t, repo, "modified.txt", "after\n")
	if err := os.Remove(filepath.Join(repo, "deleted.txt")); err != nil {
		t.Fatal(err)
	}
	runGit(t, ctx, repo, "mv", "rename-old.txt", "rename-new.txt")
	writeFile(t, repo, "new-file.txt", "new\n")
	writeFile(t, repo, "pkg/__pycache__/generated.pyc", "cache\n")

	summary, err := NewClient().ChangeSummary(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(summary.ModifiedTracked, []string{"modified.txt"}) {
		t.Fatalf("ModifiedTracked = %#v", summary.ModifiedTracked)
	}
	if !reflect.DeepEqual(summary.AddedUntracked, []string{"new-file.txt", "pkg/__pycache__/generated.pyc"}) {
		t.Fatalf("AddedUntracked = %#v", summary.AddedUntracked)
	}
	if !reflect.DeepEqual(summary.Deleted, []string{"deleted.txt"}) {
		t.Fatalf("Deleted = %#v", summary.Deleted)
	}
	wantRenamed := []Rename{{From: "rename-old.txt", To: "rename-new.txt"}}
	if !reflect.DeepEqual(summary.Renamed, wantRenamed) {
		t.Fatalf("Renamed = %#v", summary.Renamed)
	}
	if summary.ChangedFileCount() != 5 {
		t.Fatalf("ChangedFileCount = %d, want 5", summary.ChangedFileCount())
	}
	if summary.DiffStat == "" {
		t.Fatal("expected tracked diff stat")
	}
}

func TestChangeSummaryOnlyUntracked(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	repo := t.TempDir()
	runGit(t, ctx, repo, "init")
	runGit(t, ctx, repo, "config", "user.email", "test@example.com")
	runGit(t, ctx, repo, "config", "user.name", "Test User")
	writeFile(t, repo, "README.md", "hello\n")
	runGit(t, ctx, repo, "add", ".")
	runGit(t, ctx, repo, "commit", "-m", "initial")

	writeFile(t, repo, "created.txt", "new\n")
	summary, err := NewClient().ChangeSummary(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if !summary.OnlyUntracked() {
		t.Fatalf("OnlyUntracked() = false for %+v", summary)
	}
	if summary.ChangedFileCount() != 1 {
		t.Fatalf("ChangedFileCount = %d, want 1", summary.ChangedFileCount())
	}
}

func TestCommitCreatesCommit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	repo := t.TempDir()
	runGit(t, ctx, repo, "init")
	writeFile(t, repo, "README.md", "hello\n")
	runGit(t, ctx, repo, "add", ".")
	sha, err := NewClient().Commit(ctx, repo, CommitOptions{AuthorName: "Anvil", AuthorEmail: "anvil@example.invalid", Message: "initial"})
	if err != nil {
		t.Fatal(err)
	}
	if sha == "" {
		t.Fatal("expected commit sha")
	}
}

func TestCheckoutRefusesOptionAsBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	repo := t.TempDir()
	runGit(t, ctx, repo, "init", "-b", "main")
	writeFile(t, repo, "README.md", "hello\n")
	runGit(t, ctx, repo, "add", ".")
	runGit(t, ctx, repo, "-c", "user.name=Anvil", "-c", "user.email=anvil@example.invalid", "commit", "-m", "initial")
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("do-not-print\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := NewClient().Checkout(ctx, repo, "--pathspec-from-file="+secret)
	if err == nil {
		t.Fatal("expected an option to be refused as a branch")
	}
	if strings.Contains(err.Error(), "do-not-print") {
		t.Fatalf("checkout read the file: %v", err)
	}
}

func TestPushBranchRefusesNonAgentBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	repo := t.TempDir()
	runGit(t, ctx, repo, "init", "-b", "main")
	if err := NewClient().PushBranch(ctx, repo, "main"); err == nil {
		t.Fatal("expected non-agent branch refusal")
	}
}

func TestBuildPushCommand(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	repo := t.TempDir()
	runGit(t, context.Background(), repo, "init", "-b", "main")
	cmd, cleanup, err := buildPushCommand(context.Background(), repo, "agent/test")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	want := []string{"git", "push", "origin", "agent/test"}
	if !reflect.DeepEqual(cmd.Args, want) {
		t.Fatalf("Args = %#v, want %#v", cmd.Args, want)
	}
	if cmd.Dir != repo {
		t.Fatalf("Dir = %q", cmd.Dir)
	}
	for _, env := range cmd.Env {
		if strings.HasPrefix(env, "GIT_ASKPASS=") {
			t.Fatalf("push command must not set askpass: %s", env)
		}
	}
}

func TestParsePorcelainStatusIncludesGeneratedDirectories(t *testing.T) {
	summary := parsePorcelainStatus("?? __pycache__/x.pyc\n?? src/__pycache__/x.pyc\n?? useful.txt\n")
	want := []string{"__pycache__/x.pyc", "src/__pycache__/x.pyc", "useful.txt"}
	if !reflect.DeepEqual(summary.AddedUntracked, want) {
		t.Fatalf("AddedUntracked = %#v", summary.AddedUntracked)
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

func writeFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// gitOutput runs plain git, for looking at test repositories such as a bare
// remote, which the trusted setup does not handle.
func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestCheckoutRefTakesAForksPullRequest(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	ctx := context.Background()
	remote := t.TempDir()
	runGit(t, ctx, remote, "init", "-b", "main")
	commit := func(name string) string {
		writeFile(t, remote, name, name+"\n")
		runGit(t, ctx, remote, "add", ".")
		runGit(t, ctx, remote, "-c", "user.name=T", "-c", "user.email=t@example.invalid", "commit", "-m", name)
		sha, err := gitOutput(ctx, remote, "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(sha)
	}
	base := commit("base")
	runGit(t, ctx, remote, "checkout", "--detach")
	head := commit("fork")
	commit("pushed-later")
	runGit(t, ctx, remote, "update-ref", "refs/pull/7/head", "HEAD")
	runGit(t, ctx, remote, "checkout", "main")
	other := commit("other")

	repo := filepath.Join(t.TempDir(), "repo")
	client := NewClient()
	runGit(t, ctx, "", "clone", remote, repo)
	if err := client.CheckoutRef(ctx, repo, "refs/pull/7/head", head, "anvil-fork-pr-7"); err != nil {
		t.Fatal(err)
	}
	state, err := client.Branches(ctx, repo)
	if err != nil || state.Current != "anvil-fork-pr-7" {
		t.Fatalf("branches = %+v, %v", state, err)
	}
	if got, _ := gitOutput(ctx, repo, "rev-parse", "HEAD"); strings.TrimSpace(got) != head {
		t.Fatalf("checked out %s, want the reviewed commit %s (base %s)", got, head, base)
	}
	for name, try := range map[string][2]string{
		"a commit of another branch": {"refs/pull/7/head", other},
		"no commit":                  {"refs/pull/7/head", ""},
		"an unknown pull request":    {"refs/pull/8/head", head},
		"an option as ref":           {"--upload-pack=x", head},
	} {
		if err := client.CheckoutRef(ctx, repo, try[0], try[1], "again"); err == nil {
			t.Errorf("%s was checked out", name)
		}
	}
}
