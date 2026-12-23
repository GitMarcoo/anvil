package git

import (
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"regexp"
	"sort"
	"strings"
)

type Client struct{}

type ChangeSummary struct {
	ModifiedTracked []string `json:"modifiedTracked"`
	AddedUntracked  []string `json:"addedUntracked"`
	Deleted         []string `json:"deleted"`
	Renamed         []Rename `json:"renamed"`
	DiffStat        string   `json:"diffStat"`
}

type Rename struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type CommitOptions struct {
	AuthorName  string
	AuthorEmail string
	Message     string
}

type Branch struct {
	Name    string `json:"name"`
	Remote  bool   `json:"remote,omitempty"`
	Current bool   `json:"current,omitempty"`
}

type BranchState struct {
	Current  string   `json:"current"`
	Default  string   `json:"default"`
	Branches []Branch `json:"branches"`
}

type CommitPushResult struct {
	Branch  string `json:"branch"`
	Commit  string `json:"commit,omitempty"`
	Changed bool   `json:"changed"`
	Output  string `json:"output,omitempty"`
}

func (s ChangeSummary) ChangedFileCount() int {
	return len(s.ModifiedTracked) + len(s.AddedUntracked) + len(s.Deleted) + len(s.Renamed)
}

func (s ChangeSummary) OnlyUntracked() bool {
	return len(s.AddedUntracked) > 0 && len(s.ModifiedTracked) == 0 && len(s.Deleted) == 0 && len(s.Renamed) == 0 && strings.TrimSpace(s.DiffStat) == ""
}

func (s ChangeSummary) Paths() []string {
	paths := make([]string, 0, s.ChangedFileCount())
	paths = append(paths, s.ModifiedTracked...)
	paths = append(paths, s.AddedUntracked...)
	paths = append(paths, s.Deleted...)
	for _, rename := range s.Renamed {
		paths = append(paths, rename.To)
	}
	sort.Strings(paths)
	return paths
}

func NewClient() *Client { return &Client{} }

func ValidateRepositoryURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse url: %w", err)
	}
	if u.Scheme != "https" && u.Scheme != "ssh" {
		return fmt.Errorf("only https and ssh repository URLs are supported")
	}
	if u.Host == "" || u.Path == "" || u.Path == "/" {
		return fmt.Errorf("repository URL must include host and path")
	}
	if u.Scheme == "https" && u.User != nil {
		return fmt.Errorf("credentials in repository URL are not supported")
	}
	if u.Scheme == "ssh" && u.User != nil {
		if _, hasPassword := u.User.Password(); hasPassword {
			return fmt.Errorf("passwords in repository URL are not supported")
		}
	}
	return nil
}

func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = url.User("redacted")
	return u.String()
}

func (c *Client) Clone(ctx context.Context, repositoryURL, destination string) error {
	if err := ValidateRepositoryURL(repositoryURL); err != nil {
		return err
	}
	return run(ctx, "", "clone", repositoryURL, destination)
}

func (c *Client) DetectDefaultBranch(ctx context.Context, repositoryPath string) (string, error) {
	out, err := output(ctx, repositoryPath, "symbolic-ref", "refs/remotes/origin/HEAD", "--short")
	if err != nil {
		return "", err
	}
	branch := strings.TrimSpace(out)
	branch = strings.TrimPrefix(branch, "origin/")
	if branch == "" {
		return "", fmt.Errorf("empty default branch")
	}
	return branch, nil
}

func (c *Client) Checkout(ctx context.Context, repositoryPath, branch string) error {
	// A branch that starts with "-" would be read as an option, such as
	// --pathspec-from-file, which prints the lines of any file in its errors.
	if strings.HasPrefix(branch, "-") {
		return fmt.Errorf("invalid branch name %q", branch)
	}
	return run(ctx, repositoryPath, "checkout", branch)
}

// CheckoutRef makes branch from commit, which must be part of the remote's ref,
// and checks it out. It is for commits no branch of the remote has, such as
// those of a fork's pull request.
func (c *Client) CheckoutRef(ctx context.Context, repositoryPath, ref, commit, branch string) error {
	if !strings.HasPrefix(ref, "refs/") {
		return fmt.Errorf("invalid ref %q", ref)
	}
	if !fullCommit.MatchString(commit) {
		return fmt.Errorf("invalid commit %q", commit)
	}
	if err := validateBranchName(ctx, repositoryPath, branch); err != nil {
		return err
	}
	const fetched = "refs/anvil/fetched"
	if err := run(ctx, repositoryPath, "fetch", "--no-tags", "origin", "+"+ref+":"+fetched); err != nil {
		return err
	}
	if err := run(ctx, repositoryPath, "merge-base", "--is-ancestor", commit, fetched); err != nil {
		return fmt.Errorf("commit %s is no longer in %s: %w", commit, ref, err)
	}
	return run(ctx, repositoryPath, "checkout", "--no-track", "-b", branch, commit)
}

var fullCommit = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

func (c *Client) CreateBranch(ctx context.Context, repositoryPath, branch string) error {
	if err := validateBranchName(ctx, repositoryPath, branch); err != nil {
		return err
	}
	return run(ctx, repositoryPath, "switch", "-c", branch)
}

func (c *Client) Branches(ctx context.Context, repositoryPath string) (BranchState, error) {
	current, err := output(ctx, repositoryPath, "branch", "--show-current")
	if err != nil {
		return BranchState{}, err
	}
	refs, err := output(ctx, repositoryPath, "for-each-ref", "--format=%(refname:short)%09%(HEAD)", "refs/heads", "refs/remotes/origin")
	if err != nil {
		return BranchState{}, err
	}
	state := BranchState{Current: strings.TrimSpace(current)}
	if branch, err := c.DetectDefaultBranch(ctx, repositoryPath); err == nil {
		state.Default = branch
	}
	for _, line := range strings.Split(strings.TrimSpace(refs), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		name := parts[0]
		remote := strings.HasPrefix(name, "origin/")
		if name == "origin/HEAD" {
			continue
		}
		isCurrent := len(parts) == 2 && parts[1] == "*"
		state.Branches = append(state.Branches, Branch{Name: name, Remote: remote, Current: isCurrent})
	}
	sort.Slice(state.Branches, func(i, j int) bool {
		if state.Branches[i].Remote != state.Branches[j].Remote {
			return !state.Branches[i].Remote
		}
		return state.Branches[i].Name < state.Branches[j].Name
	})
	return state, nil
}

func (c *Client) SwitchBranch(ctx context.Context, repositoryPath, branch string) error {
	if strings.HasPrefix(branch, "origin/") {
		localBranch := strings.TrimPrefix(branch, "origin/")
		if localBranch == "" || localBranch == "HEAD" {
			return fmt.Errorf("invalid remote branch %q", branch)
		}
		if err := validateBranchName(ctx, repositoryPath, localBranch); err != nil {
			return err
		}
		if _, err := output(ctx, repositoryPath, "show-ref", "--verify", "--quiet", "refs/heads/"+localBranch); err == nil {
			return run(ctx, repositoryPath, "switch", localBranch)
		}
		if _, err := output(ctx, repositoryPath, "show-ref", "--verify", "--quiet", "refs/remotes/"+branch); err != nil {
			return fmt.Errorf("remote branch %q does not exist", branch)
		}
		return run(ctx, repositoryPath, "switch", "--track", "-c", localBranch, branch)
	}
	if err := validateBranchName(ctx, repositoryPath, branch); err != nil {
		return err
	}
	return run(ctx, repositoryPath, "switch", branch)
}

func (c *Client) PullDefaultBranch(ctx context.Context, repositoryPath string) (BranchState, string, error) {
	state, err := c.Branches(ctx, repositoryPath)
	if err != nil {
		return BranchState{}, "", err
	}
	if state.Current == "" {
		return BranchState{}, "", fmt.Errorf("cannot pull into a detached HEAD")
	}
	if state.Default == "" {
		return BranchState{}, "", fmt.Errorf("could not determine the remote default branch")
	}
	outputText, err := output(ctx, repositoryPath, "pull", "--no-rebase", "--no-edit", "origin", state.Default)
	if err != nil {
		return BranchState{}, "", err
	}
	state, err = c.Branches(ctx, repositoryPath)
	if err != nil {
		return BranchState{}, outputText, err
	}
	return state, strings.TrimSpace(outputText), nil
}

func (c *Client) CommitAndPush(ctx context.Context, repositoryPath, message string) (CommitPushResult, error) {
	message = strings.TrimSpace(message)
	if message == "" {
		return CommitPushResult{}, fmt.Errorf("commit message is required")
	}
	state, err := c.Branches(ctx, repositoryPath)
	if err != nil {
		return CommitPushResult{}, err
	}
	if state.Current == "" {
		return CommitPushResult{}, fmt.Errorf("cannot commit and push from a detached HEAD")
	}
	status, err := output(ctx, repositoryPath, "status", "--porcelain")
	if err != nil {
		return CommitPushResult{}, err
	}
	result := CommitPushResult{Branch: state.Current}
	if strings.TrimSpace(status) == "" {
		// Commits made earlier (for example by the agent) still need pushing.
		if !c.hasUnpushedCommits(ctx, repositoryPath, state.Current) {
			result.Output = "No changes to commit."
			return result, nil
		}
		pushOutput, err := output(ctx, repositoryPath, "push", "--set-upstream", "origin", state.Current)
		if err != nil {
			return result, fmt.Errorf("push existing commits: %w", err)
		}
		result.Output = strings.TrimSpace(pushOutput)
		return result, nil
	}
	if err := run(ctx, repositoryPath, "add", "--all"); err != nil {
		return result, fmt.Errorf("stage workspace changes: %w", err)
	}
	if err := run(ctx, repositoryPath, "-c", "user.name=Anvil Agent", "-c", "user.email=anvil@example.invalid", "commit", "-m", message); err != nil {
		return result, fmt.Errorf("commit workspace changes: %w", err)
	}
	result.Changed = true
	commit, err := output(ctx, repositoryPath, "rev-parse", "--short", "HEAD")
	if err != nil {
		return result, fmt.Errorf("read created commit: %w", err)
	}
	result.Commit = strings.TrimSpace(commit)
	pushOutput, err := output(ctx, repositoryPath, "push", "--set-upstream", "origin", state.Current)
	if err != nil {
		return result, fmt.Errorf("commit %s created locally, but push failed: %w", result.Commit, err)
	}
	result.Output = strings.TrimSpace(pushOutput)
	return result, nil
}

// hasUnpushedCommits reports whether HEAD has commits its remote branch lacks.
// A branch that was never pushed counts as unpushed.
func (c *Client) hasUnpushedCommits(ctx context.Context, repositoryPath, branch string) bool {
	for _, base := range []string{"@{upstream}", "refs/remotes/origin/" + branch} {
		count, err := output(ctx, repositoryPath, "rev-list", "--count", base+"..HEAD")
		if err == nil {
			return strings.TrimSpace(count) != "0"
		}
	}
	return true
}

func validateBranchName(ctx context.Context, repositoryPath, branch string) error {
	if strings.TrimSpace(branch) == "" {
		return fmt.Errorf("branch name is required")
	}
	if branch != strings.TrimSpace(branch) {
		return fmt.Errorf("branch name cannot start or end with whitespace")
	}
	if err := run(ctx, repositoryPath, "check-ref-format", "--branch", branch); err != nil {
		return fmt.Errorf("invalid branch name %q: %w", branch, err)
	}
	return nil
}

func (c *Client) Status(ctx context.Context, repositoryPath string) (string, error) {
	return output(ctx, repositoryPath, "status", "--short", "--branch")
}

func (c *Client) DiffStat(ctx context.Context, repositoryPath string) (string, error) {
	return output(ctx, repositoryPath, "diff", "--stat")
}

func (c *Client) ReviewDiff(ctx context.Context, repositoryPath string) (string, error) {
	return output(ctx, repositoryPath, "diff", "HEAD", "--no-ext-diff", "--unified=3")
}

func (c *Client) ChangeSummary(ctx context.Context, repositoryPath string) (ChangeSummary, error) {
	porcelain, err := output(ctx, repositoryPath, "status", "--porcelain=v1", "--untracked-files=all")
	if err != nil {
		return ChangeSummary{}, err
	}
	diffStat, err := c.DiffStat(ctx, repositoryPath)
	if err != nil {
		return ChangeSummary{}, err
	}
	summary := parsePorcelainStatus(porcelain)
	summary.DiffStat = diffStat
	return summary, nil
}

func (c *Client) StageAll(ctx context.Context, repositoryPath string) error {
	summary, err := c.ChangeSummary(ctx, repositoryPath)
	if err != nil {
		return err
	}
	paths := make([]string, 0, summary.ChangedFileCount())
	paths = append(paths, summary.ModifiedTracked...)
	paths = append(paths, summary.AddedUntracked...)
	paths = append(paths, summary.Deleted...)
	for _, rename := range summary.Renamed {
		paths = append(paths, rename.From, rename.To)
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		if err := run(ctx, repositoryPath, "add", "--", path); err != nil {
			return fmt.Errorf("stage %s: %w", path, err)
		}
	}
	return nil
}

func (c *Client) Commit(ctx context.Context, repositoryPath string, options CommitOptions) (string, error) {
	if options.AuthorName == "" {
		options.AuthorName = "Anvil Agent"
	}
	if options.AuthorEmail == "" {
		options.AuthorEmail = "anvil@example.invalid"
	}
	if strings.TrimSpace(options.Message) == "" {
		return "", fmt.Errorf("commit message is required")
	}
	author := fmt.Sprintf("%s <%s>", options.AuthorName, options.AuthorEmail)
	if err := run(ctx, repositoryPath, "-c", "user.name="+options.AuthorName, "-c", "user.email="+options.AuthorEmail, "commit", "--author", author, "-m", options.Message); err != nil {
		return "", err
	}
	sha, err := output(ctx, repositoryPath, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(sha), nil
}

type allowedPushKey struct{}

// WithAllowedPush lets PushBranch under ctx push branch although it is not
// an agent/ branch (a review loop fixing its pull request). It never forces.
func WithAllowedPush(ctx context.Context, branch string) context.Context {
	return context.WithValue(ctx, allowedPushKey{}, branch)
}

func (c *Client) PushBranch(ctx context.Context, repositoryPath string, branch string) error {
	allowed, _ := ctx.Value(allowedPushKey{}).(string)
	if !strings.HasPrefix(branch, "agent/") && (allowed == "" || allowed != branch) {
		return fmt.Errorf("refusing to push non-agent branch %q", branch)
	}
	current, err := output(ctx, repositoryPath, "branch", "--show-current")
	if err != nil {
		return err
	}
	if strings.TrimSpace(current) != branch {
		return fmt.Errorf("current branch %q does not match push branch %q", strings.TrimSpace(current), branch)
	}
	cmd, cleanup, err := buildPushCommand(ctx, repositoryPath, branch)
	if err != nil {
		return err
	}
	defer cleanup()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("git push: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func buildPushCommand(ctx context.Context, repositoryPath string, branch string) (*exec.Cmd, func(), error) {
	cmd, cleanup, err := command(ctx, repositoryPath, "push", "origin", branch)
	if err != nil {
		return nil, nil, err
	}
	applyCredentials(ctx, cmd)
	return cmd, cleanup, nil
}

func parsePorcelainStatus(status string) ChangeSummary {
	// Empty slices, not nil, so a clean workspace encodes as [] rather than null for API clients.
	summary := ChangeSummary{ModifiedTracked: []string{}, AddedUntracked: []string{}, Deleted: []string{}, Renamed: []Rename{}}
	seenModified := map[string]bool{}
	seenUntracked := map[string]bool{}
	seenDeleted := map[string]bool{}
	seenRenamed := map[string]bool{}

	for _, line := range strings.Split(status, "\n") {
		if len(line) < 3 {
			continue
		}
		code := line[:2]
		pathSpec := line[3:]
		if pathSpec == "" {
			continue
		}

		if code == "??" {
			if !seenUntracked[pathSpec] {
				summary.AddedUntracked = append(summary.AddedUntracked, pathSpec)
				seenUntracked[pathSpec] = true
			}
			continue
		}

		indexStatus := code[0]
		worktreeStatus := code[1]
		if indexStatus == 'R' || worktreeStatus == 'R' {
			rename := parseRename(pathSpec)
			if rename.From == "" || rename.To == "" {
				continue
			}
			key := rename.From + "\x00" + rename.To
			if !seenRenamed[key] {
				summary.Renamed = append(summary.Renamed, rename)
				seenRenamed[key] = true
			}
			continue
		}

		if indexStatus == 'D' || worktreeStatus == 'D' {
			if !seenDeleted[pathSpec] {
				summary.Deleted = append(summary.Deleted, pathSpec)
				seenDeleted[pathSpec] = true
			}
			continue
		}

		if indexStatus != ' ' || worktreeStatus != ' ' {
			if !seenModified[pathSpec] {
				summary.ModifiedTracked = append(summary.ModifiedTracked, pathSpec)
				seenModified[pathSpec] = true
			}
		}
	}

	sort.Strings(summary.ModifiedTracked)
	sort.Strings(summary.AddedUntracked)
	sort.Strings(summary.Deleted)
	sort.Slice(summary.Renamed, func(i, j int) bool {
		if summary.Renamed[i].From == summary.Renamed[j].From {
			return summary.Renamed[i].To < summary.Renamed[j].To
		}
		return summary.Renamed[i].From < summary.Renamed[j].From
	})
	return summary
}

func parseRename(pathSpec string) Rename {
	parts := strings.Split(pathSpec, " -> ")
	if len(parts) != 2 {
		return Rename{To: pathSpec}
	}
	return Rename{From: parts[0], To: parts[1]}
}

func run(ctx context.Context, dir string, args ...string) error {
	_, err := output(ctx, dir, args...)
	return err
}

func output(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := Output(ctx, dir, args...)
	if err != nil {
		return "", err
	}
	return out, nil
}
