package forge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Host is what Anvil does with a git host's API: pull requests (GitLab calls
// them merge requests), their comments and checks, issues, files and
// webhooks. Forgejo/Gitea, GitLab and GitHub each implement it, so callers
// never build provider-specific URLs.
type Host interface {
	Provider() string
	// WebURL is the host's web address, such as https://gitlab.example.com.
	WebURL() string
	AuthenticatedUser(ctx context.Context) (User, error)
	DefaultBranch(ctx context.Context, repo Repository) (string, error)
	PullRequest(ctx context.Context, repo Repository, number int64) (PullRequestInfo, error)
	// OpenPullRequests lists the open pull requests, newest first, at most 50.
	OpenPullRequests(ctx context.Context, repo Repository) ([]PullRequestInfo, error)
	// OpenPullRequest opens a pull request assigned to the token's user and
	// asks req.Reviewers (other than that user) to review it.
	OpenPullRequest(ctx context.Context, req CreatePullRequestRequest, reviewers []string) (PullRequest, error)
	Checks(ctx context.Context, repo Repository, pull PullRequestInfo) (Checks, error)
	// Comments lists the discussion of a pull request (with reviews and
	// line comments) or an issue, oldest first. An error can come with the
	// comments that could be read: then some are missing.
	Comments(ctx context.Context, repo Repository, number int64, pullRequest bool) ([]Comment, error)
	AddComment(ctx context.Context, repo Repository, number int64, pullRequest bool, body string) (Comment, error)
	EditComment(ctx context.Context, repo Repository, number int64, pullRequest bool, id int64, body string) error
	// AddLineComments comments on lines of a pull request's new version, as
	// of commit. It returns the comments that were placed: a host may
	// refuse a line the pull request doesn't touch.
	AddLineComments(ctx context.Context, repo Repository, number int64, commit, summary string, comments []LineComment) ([]PlacedComment, error)
	// ResolveLineComment resolves a comment by its PlacedComment.ID. Forgejo's
	// API can't, so there the comment's text becomes body instead.
	ResolveLineComment(ctx context.Context, repo Repository, number int64, id, body string) error
	Issues(ctx context.Context, repo Repository, state string) ([]Issue, error)
	Issue(ctx context.Context, repo Repository, number int64) (Issue, error)
	Merge(ctx context.Context, repo Repository, number int64, method string) error
	// ReadFile returns a file at ref; ErrNotFound when it does not exist.
	ReadFile(ctx context.Context, repo Repository, path, ref string) ([]byte, error)
	// CreateWebhook sends pull request events to target, signed with secret.
	CreateWebhook(ctx context.Context, repo Repository, target, secret string) (int64, error)
	DeleteWebhook(ctx context.Context, repo Repository, id int64) error
}

// PullRequestRef is the ref where a host keeps a pull request's commits in the
// target repository, also when its branch is in a fork.
func PullRequestRef(provider string, number int64) string {
	if provider == "gitlab" {
		return fmt.Sprintf("refs/merge-requests/%d/head", number)
	}
	return fmt.Sprintf("refs/pull/%d/head", number)
}

// LineComment is a comment on a line of a file's new version.
type LineComment struct {
	Path string
	Line int
	Body string
}

// PlacedComment is a posted LineComment, by its index in the request. ID is
// what ResolveLineComment takes, empty when the host didn't tell.
type PlacedComment struct {
	Index int
	ID    string
}

// placeEach posts comments one by one, for hosts that refuse a whole batch
// over one line. It fails only when none was placed.
func placeEach(comments []LineComment, post func(LineComment) (string, error)) ([]PlacedComment, error) {
	placed := []PlacedComment{}
	var failed error
	for i, comment := range comments {
		id, err := post(comment)
		if err != nil {
			failed = err
			continue
		}
		placed = append(placed, PlacedComment{Index: i, ID: id})
	}
	if len(placed) > 0 {
		return placed, nil
	}
	return nil, failed
}

// PullRequestInfo is a pull request as Anvil needs it. State is open, closed
// or merged on every host.
type PullRequestInfo struct {
	Number     int64  `json:"number"`
	Title      string `json:"title"`
	URL        string `json:"url"`
	State      string `json:"state"`
	Draft      bool   `json:"draft,omitempty"`
	Mergeable  bool   `json:"mergeable"`
	HeadBranch string `json:"branch"`
	HeadSHA    string `json:"sha"`
	BaseBranch string `json:"base"`
	// FromFork is set when the branch lives in another repository, which
	// Anvil cannot push to.
	FromFork bool `json:"fromFork,omitempty"`
	// pipeline is GitLab's head pipeline, read with the merge request.
	pipeline *Check
}

// Checks is the CI result of a commit: success, failure, pending, or empty
// when there are none.
type Checks struct {
	State   string  `json:"state"`
	Details []Check `json:"details"`
}

type Check struct {
	Name        string `json:"context"`
	Status      string `json:"status"`
	Description string `json:"description,omitempty"`
	URL         string `json:"target_url,omitempty"`
}

type Comment struct {
	ID        int64  `json:"id,omitempty"`
	Author    string `json:"author"`
	Body      string `json:"body"`
	CreatedAt string `json:"createdAt,omitempty"`
	// State is set on reviews (approved, changes requested, …).
	State string `json:"state,omitempty"`
	// Path is set on comments on a line of a file.
	Path string `json:"path,omitempty"`
	URL  string `json:"url,omitempty"`
}

type Issue struct {
	Number int64  `json:"number"`
	Title  string `json:"title"`
	State  string `json:"state"`
	Body   string `json:"body,omitempty"`
	URL    string `json:"url"`
}

// ErrNotFound is returned (wrapped) when the host answers 404.
var ErrNotFound = errors.New("not found")

// HTTPError is an API call the host refused.
type HTTPError struct {
	Operation string
	Status    int
	Body      string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("%s: status %d: %s", e.Operation, e.Status, e.Body)
}

func (e *HTTPError) Is(target error) bool {
	return target == ErrNotFound && e.Status == http.StatusNotFound
}

// Providers lists the git hosts NewHost supports.
var Providers = []string{"forgejo", "gitea", "gitlab", "github"}

// NewHost returns the API client for a provider. baseURL is the host's web
// address (https://gitlab.example.com, https://github.com).
func NewHost(provider, baseURL, token string, httpClient *http.Client) (Host, error) {
	switch provider {
	case "", "forgejo", "gitea":
		client, err := NewForgejo(baseURL, token, httpClient)
		if err != nil {
			return nil, err
		}
		if provider == "" {
			provider = "forgejo"
		}
		return &forgejoHost{client: client, provider: provider, web: client.baseURL}, nil
	case "gitlab", "github":
		base, err := checkBaseURL(baseURL, token)
		if err != nil {
			return nil, err
		}
		if httpClient == nil {
			httpClient = http.DefaultClient
		}
		rest := &restClient{base: APIBase(provider, base), web: base, token: token, http: httpClient}
		if provider == "github" {
			rest.headers = map[string]string{"Accept": "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28"}
			return &githubHost{rest: rest}, nil
		}
		return &gitlabHost{rest: rest}, nil
	}
	return nil, fmt.Errorf("%s is not a supported git host; Anvil supports Forgejo, Gitea, GitLab and GitHub", provider)
}

func checkBaseURL(baseURL, token string) (string, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fmt.Errorf("git host url must be an http or https address")
	}
	if strings.TrimSpace(token) == "" {
		return "", fmt.Errorf("git host token is required")
	}
	return baseURL, nil
}

// APIBase is the REST API root of a host.
func APIBase(provider, base string) string {
	base = strings.TrimRight(base, "/")
	switch provider {
	case "github":
		if u, err := url.Parse(base); err == nil && strings.EqualFold(u.Hostname(), "github.com") {
			return "https://api.github.com"
		}
		return base + "/api/v3"
	case "gitlab":
		return base + "/api/v4"
	}
	return base + "/api/v1"
}

// RepositoryAt returns the repository a clone URL (https, ssh or
// git@host:path) points at on a host whose web address is baseURL. On GitLab
// Owner is the whole group path, such as "group/subgroup".
func RepositoryAt(baseURL, repoURL string) (Repository, error) {
	path := repositoryPath(repoURL)
	if base, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/")); err == nil {
		if prefix := strings.Trim(base.Path, "/"); prefix != "" {
			path = strings.TrimPrefix(path, prefix+"/")
		}
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	cut := strings.LastIndex(path, "/")
	if cut <= 0 || cut == len(path)-1 {
		return Repository{}, fmt.Errorf("repository url %q must include owner and repository", repoURL)
	}
	return Repository{Owner: path[:cut], Name: path[cut+1:]}, nil
}

func repositoryPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if parsed, err := url.Parse(raw); err == nil && parsed.Host != "" {
		return strings.Trim(parsed.Path, "/")
	}
	if at := strings.Index(raw, "@"); at >= 0 { // git@host:owner/repo.git
		if rest := raw[at+1:]; strings.Contains(rest, ":") {
			return strings.Trim(rest[strings.Index(rest, ":")+1:], "/")
		}
	}
	return ""
}

// OnHost reports whether a web address (of a pull request, say) is on the
// host or on the repository's own host, so one host is never asked about
// another's pull requests. The repository's host counts for servers that
// reach their git host at an internal address.
func OnHost(host Host, address, repoURL string) bool {
	target, err := url.Parse(strings.TrimSpace(address))
	if err != nil || target.Hostname() == "" {
		return false
	}
	name := strings.ToLower(target.Hostname())
	if web, err := url.Parse(host.WebURL()); err == nil && strings.ToLower(web.Hostname()) == name {
		return true
	}
	return repositoryHost(repoURL) == name
}

func repositoryHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if parsed, err := url.Parse(raw); err == nil && parsed.Host != "" {
		return strings.ToLower(parsed.Hostname())
	}
	if at := strings.Index(raw, "@"); at >= 0 { // git@host:owner/repo.git
		if rest := raw[at+1:]; strings.Contains(rest, ":") {
			return strings.ToLower(rest[:strings.Index(rest, ":")])
		}
	}
	return ""
}

// FullPath is owner/name.
func (r Repository) FullPath() string { return r.Owner + "/" + r.Name }

// PullRequestNumber reads the number from a pull or merge request's web
// address: …/pulls/7 (Forgejo), …/pull/7 (GitHub), …/-/merge_requests/7
// (GitLab).
func PullRequestNumber(raw string) (int64, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return 0, err
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) >= 2 {
		switch parts[len(parts)-2] {
		case "pulls", "pull", "merge_requests":
			if number, err := strconv.ParseInt(parts[len(parts)-1], 10, 64); err == nil && number > 0 {
				return number, nil
			}
		}
	}
	return 0, fmt.Errorf("not a pull request address: %s", raw)
}

// WebhookEvent is a pull request event, the same for every host. Action is
// opened, reopened, synchronized (new commits) or something to ignore.
type WebhookEvent struct {
	PullRequest bool
	Action      string
	Number      int64
	HeadSHA     string
}

// ParseWebhook checks a webhook's signature with secret and reads it.
func ParseWebhook(provider string, header http.Header, body []byte, secret string) (WebhookEvent, error) {
	if secret == "" {
		return WebhookEvent{}, errors.New("no webhook secret")
	}
	switch provider {
	case "gitlab":
		if subtle.ConstantTimeCompare([]byte(header.Get("X-Gitlab-Token")), []byte(secret)) != 1 {
			return WebhookEvent{}, errors.New("invalid webhook token")
		}
		if header.Get("X-Gitlab-Event") != "Merge Request Hook" {
			return WebhookEvent{}, nil
		}
		var payload struct {
			Attributes struct {
				IID        int64  `json:"iid"`
				Action     string `json:"action"`
				OldRev     string `json:"oldrev"`
				LastCommit struct {
					ID string `json:"id"`
				} `json:"last_commit"`
			} `json:"object_attributes"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return WebhookEvent{}, fmt.Errorf("invalid payload: %w", err)
		}
		action := map[string]string{"open": "opened", "reopen": "reopened"}[payload.Attributes.Action]
		if payload.Attributes.Action == "update" && payload.Attributes.OldRev != "" {
			action = "synchronized" // an update with oldrev is a push
		}
		if action == "" {
			action = payload.Attributes.Action
		}
		return WebhookEvent{PullRequest: true, Action: action, Number: payload.Attributes.IID, HeadSHA: payload.Attributes.LastCommit.ID}, nil
	case "github", "forgejo", "gitea", "":
		if !validHMAC(secret, body, header) {
			return WebhookEvent{}, errors.New("invalid signature")
		}
		event := header.Get("X-GitHub-Event")
		if provider != "github" {
			event = firstNonEmpty(header.Get("X-Forgejo-Event"), header.Get("X-Gitea-Event"))
		}
		if event != "pull_request" {
			return WebhookEvent{}, nil
		}
		var payload struct {
			Action      string `json:"action"`
			Number      int64  `json:"number"`
			PullRequest struct {
				Head struct {
					SHA string `json:"sha"`
				} `json:"head"`
			} `json:"pull_request"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return WebhookEvent{}, fmt.Errorf("invalid payload: %w", err)
		}
		action := payload.Action
		if action == "synchronize" { // GitHub's name
			action = "synchronized"
		}
		return WebhookEvent{PullRequest: true, Action: action, Number: payload.Number, HeadSHA: payload.PullRequest.Head.SHA}, nil
	}
	return WebhookEvent{}, fmt.Errorf("unsupported git host %q", provider)
}

func validHMAC(secret string, body []byte, header http.Header) bool {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	want := mac.Sum(nil)
	for _, name := range []string{"X-Hub-Signature-256", "X-Forgejo-Signature", "X-Gitea-Signature"} {
		got, err := hex.DecodeString(strings.TrimPrefix(strings.TrimSpace(header.Get(name)), "sha256="))
		if err == nil && len(got) > 0 && hmac.Equal(got, want) {
			return true
		}
	}
	return false
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// checksState sums up check states: failure wins, then pending.
func checksState(details []Check) string {
	state := ""
	for _, check := range details {
		switch check.Status {
		case "failure", "error":
			return "failure"
		case "pending":
			state = "pending"
		case "success":
			if state == "" {
				state = "success"
			}
		}
	}
	return state
}

// --- REST plumbing for GitLab and GitHub ---------------------------------------

type restClient struct {
	base    string
	web     string
	token   string
	headers map[string]string
	http    *http.Client
}

func (c *restClient) call(ctx context.Context, method, path string, body any, out any) error {
	data, err := c.raw(ctx, method, path, body)
	if err != nil || out == nil || len(data) == 0 {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s %s: decode: %w", strings.ToLower(method), path, err)
	}
	return nil
}

func (c *restClient) raw(ctx context.Context, method, path string, body any) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	for name, value := range c.headers {
		req.Header.Set(name, value)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", strings.ToLower(method), path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &HTTPError{Operation: strings.ToLower(method) + " " + strings.SplitN(path, "?", 2)[0], Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	return data, nil
}

// maxCommentPages keeps a huge discussion from taking endless requests.
const maxCommentPages = 10

// commentPages reads a list page by page, until one has fewer than size
// items. With an error it returns what it read before.
func commentPages[T any](size int, read func(page int, out *[]T) error) ([]T, error) {
	var all []T
	for page := 1; page <= maxCommentPages; page++ {
		var items []T
		if err := read(page, &items); err != nil {
			return all, err
		}
		all = append(all, items...)
		if len(items) < size {
			return all, nil
		}
	}
	return all, fmt.Errorf("only %d were read, there may be more", len(all))
}

// escapeSegments escapes each segment of a file path.
func escapeSegments(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

// reviewersOtherThan drops the pull request's author, whom hosts refuse as a
// reviewer.
func reviewersOtherThan(reviewers []string, author string) []string {
	kept := []string{}
	for _, reviewer := range reviewers {
		if reviewer = strings.TrimSpace(reviewer); reviewer != "" && !strings.EqualFold(reviewer, author) {
			kept = append(kept, reviewer)
		}
	}
	return kept
}
