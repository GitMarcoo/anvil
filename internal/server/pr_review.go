package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"anvil/internal/forge"
	taskpkg "anvil/internal/task"
)

// Review loops: when a pull request is opened in a repository set up for it,
// a reviewer agent reviews it. If it finds something to fix, an implementer
// agent fixes it on the pull request's branch and the reviewer looks again,
// for at most the configured number of rounds. Anvil keeps one comment on the
// pull request with each round, what is left and what needs a person. It
// never merges. Settings come from .anvil/review.yml on the base branch.

// ReviewRepo is a repository whose pull requests get review loops.
type ReviewRepo struct {
	ID      string `json:"id"`
	OwnerID string `json:"ownerId,omitempty"`
	Repo    string `json:"repo"`
	// HookID is the webhook Anvil created on the git host.
	HookID    int64     `json:"hookId,omitempty"`
	Secret    string    `json:"secret,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// ReviewLoop is one review of one pull request, round by round.
type ReviewLoop struct {
	ID             string `json:"id"`
	RepoID         string `json:"repoId"`
	OwnerID        string `json:"ownerId,omitempty"`
	Repo           string `json:"repo"`
	PullRequest    int64  `json:"pullRequest"`
	PullRequestURL string `json:"pullRequestUrl"`
	Title          string `json:"title,omitempty"`
	HeadBranch     string `json:"headBranch"`
	BaseBranch     string `json:"baseBranch"`
	HeadSHA        string `json:"headSha,omitempty"`
	Status         string `json:"status"` // running, approved, open-findings, stopped, failed, interrupted
	Outcome        string `json:"outcome,omitempty"`
	// Note explains a difference from the usual review (a fork, unreadable
	// settings).
	Note      string        `json:"note,omitempty"`
	MaxRounds int           `json:"maxRounds"`
	Rounds    []ReviewRound `json:"rounds"`
	Questions []string      `json:"questions,omitempty"`
	// Pushed are the commits the loop pushed, whose webhooks it ignores.
	Pushed    []string  `json:"pushed,omitempty"`
	CommentID int64     `json:"commentId,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ReviewRound is one review and, when it found something to fix, one fix.
type ReviewRound struct {
	Number     int             `json:"number"`
	ReviewTask string          `json:"reviewTask,omitempty"`
	Summary    string          `json:"summary,omitempty"`
	Findings   []ReviewFinding `json:"findings"`
	FixTask    string          `json:"fixTask,omitempty"`
	FixCommit  string          `json:"fixCommit,omitempty"`
	FixSummary string          `json:"fixSummary,omitempty"`
	Fixed      []string        `json:"fixed,omitempty"`
	Skipped    []ReviewSkip    `json:"skipped,omitempty"`
}

type ReviewFinding struct {
	ID         string `json:"id"`
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	Severity   string `json:"severity"`
	Issue      string `json:"issue"`
	Suggestion string `json:"suggestion,omitempty"`
}

type ReviewSkip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// ReviewStore keeps review repositories and loops.
type ReviewStore interface {
	LoadReviewRepos(ctx context.Context) ([]*ReviewRepo, error)
	SaveReviewRepo(ctx context.Context, repo *ReviewRepo) error
	DeleteReviewRepo(ctx context.Context, id string) error
	LoadReviewLoops(ctx context.Context) ([]*ReviewLoop, error)
	SaveReviewLoop(ctx context.Context, loop *ReviewLoop) error
}

// reviewConfig is .anvil/review.yml.
type reviewConfig struct {
	Enabled     *bool           `yaml:"enabled"`
	MaxRounds   int             `yaml:"max_rounds"`
	OnPush      bool            `yaml:"on_push"`
	Drafts      bool            `yaml:"drafts"`
	Reviewer    reviewAgentSpec `yaml:"reviewer"`
	Implementer reviewAgentSpec `yaml:"implementer"`
	Focus       string          `yaml:"focus"`
	Ignore      []string        `yaml:"ignore"`
	Fix         []string        `yaml:"fix"`
	Validation  []string        `yaml:"validation"`
	Timeout     string          `yaml:"timeout"`
}

type reviewAgentSpec struct {
	Agent string `yaml:"agent"`
	Model string `yaml:"model"`
}

const (
	reviewConfigPath     = ".anvil/review.yml"
	reviewMaxRoundsLimit = 10
	reviewCommentMarker  = "<!-- anvil:pr-review -->"
)

var reviewSeverities = []string{"blocking", "major", "minor", "nit"}

func defaultReviewConfig() reviewConfig {
	return reviewConfig{MaxRounds: 3, Reviewer: reviewAgentSpec{Agent: "claude"}, Implementer: reviewAgentSpec{Agent: "claude"}, Fix: []string{"blocking", "major"}, Timeout: "30m"}
}

// parseReviewConfig reads .anvil/review.yml over the defaults.
func parseReviewConfig(data []byte) (reviewConfig, error) {
	cfg := defaultReviewConfig()
	if len(strings.TrimSpace(string(data))) > 0 {
		if err := yaml.Unmarshal(data, &cfg); err != nil {
			return defaultReviewConfig(), fmt.Errorf("%s: %w", reviewConfigPath, err)
		}
	}
	if cfg.MaxRounds <= 0 {
		cfg.MaxRounds = 3
	}
	cfg.MaxRounds = min(cfg.MaxRounds, reviewMaxRoundsLimit)
	for _, spec := range []*reviewAgentSpec{&cfg.Reviewer, &cfg.Implementer} {
		switch spec.Agent {
		case "claude", "codex", "opencode", "gemini":
		default:
			spec.Agent = "claude"
		}
	}
	var fix []string
	for _, severity := range cfg.Fix {
		severity = strings.ToLower(strings.TrimSpace(severity))
		for _, known := range reviewSeverities {
			if severity == known {
				fix = append(fix, severity)
			}
		}
	}
	if len(fix) == 0 {
		fix = []string{"blocking", "major"}
	}
	cfg.Fix = fix
	if _, err := time.ParseDuration(cfg.Timeout); err != nil || cfg.Timeout == "" {
		cfg.Timeout = "30m"
	}
	return cfg, nil
}

func (c reviewConfig) enabled() bool { return c.Enabled == nil || *c.Enabled }

func (c reviewConfig) fixes(f ReviewFinding) bool {
	for _, severity := range c.Fix {
		if f.Severity == severity {
			return true
		}
	}
	return false
}

// reviewManager holds the review repositories and loops.
type reviewManager struct {
	mu      sync.Mutex
	repos   map[string]*ReviewRepo
	loops   map[string]*ReviewLoop
	running map[string]string // "repoID#number" → loop id
	store   ReviewStore
}

func (s *Server) reviews() *reviewManager {
	s.reviewsOnce.Do(func() {
		s.reviewState = &reviewManager{repos: map[string]*ReviewRepo{}, loops: map[string]*ReviewLoop{}, running: map[string]string{}}
	})
	return s.reviewState
}

// SetReviewStore loads review repositories and loops. Loops that were running
// when Anvil stopped are marked interrupted.
func (s *Server) SetReviewStore(ctx context.Context, store ReviewStore) error {
	m := s.reviews()
	repos, err := store.LoadReviewRepos(ctx)
	if err != nil {
		return err
	}
	loops, err := store.LoadReviewLoops(ctx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.store = store
	for _, repo := range repos {
		m.repos[repo.ID] = repo
	}
	var interrupted []*ReviewLoop
	for _, loop := range loops {
		m.loops[loop.ID] = loop
		if loop.Status == "running" {
			loop.Status, loop.Outcome = "interrupted", "Anvil restarted while this review was running. Push again or press Review again to start over."
			interrupted = append(interrupted, cloneReviewLoop(loop))
		}
	}
	m.mu.Unlock()
	for _, loop := range interrupted {
		s.saveReviewLoop(loop)
		go s.postReviewComment(context.Background(), loop)
	}
	return nil
}

func cloneReviewLoop(loop *ReviewLoop) *ReviewLoop {
	data, _ := json.Marshal(loop)
	var copy ReviewLoop
	_ = json.Unmarshal(data, &copy)
	return &copy
}

func (s *Server) saveReviewLoop(loop *ReviewLoop) {
	m := s.reviews()
	loop.UpdatedAt = time.Now().UTC()
	m.mu.Lock()
	m.loops[loop.ID] = cloneReviewLoop(loop)
	store := m.store
	m.mu.Unlock()
	if store != nil {
		if err := store.SaveReviewLoop(context.Background(), loop); err != nil {
			s.logger.Warn("save review loop", "loop_id", loop.ID, "error", err)
		}
	}
}

// reviewForge returns a Forgejo client for the repository, acting as owner.
func (s *Server) reviewForge(ctx context.Context, ownerID, repoURL string) (*forge.ForgejoClient, forge.Repository, error) {
	repo, err := forge.ParseRepositoryURL(repoURL)
	if err != nil {
		return nil, repo, err
	}
	baseURL, token, ok := s.ownForgejo(ctx, ownerID, "", repoURL)
	if !ok && ownerID == "" {
		baseURL, token = os.Getenv("ANVIL_FORGEJO_URL"), os.Getenv("ANVIL_FORGEJO_TOKEN")
		ok = baseURL != "" && token != ""
	}
	if !ok {
		return nil, repo, errors.New("review loops need a Forgejo connection for this repository; add it under Settings → Keys & connections")
	}
	client, err := forge.NewForgejo(baseURL, token, nil)
	return client, repo, err
}

func repoAPIPath(repo forge.Repository, rest string) string {
	return "/repos/" + repo.Owner + "/" + repo.Name + rest
}

// --- setting up a repository -------------------------------------------------

type reviewRepoRequest struct {
	Repo string `json:"repo"`
}

func (s *Server) listReviewRepos(w http.ResponseWriter, r *http.Request) {
	m := s.reviews()
	m.mu.Lock()
	repos := []ReviewRepo{}
	for _, repo := range m.repos {
		if s.canSee(r, repo.OwnerID) {
			copy := *repo
			copy.Secret = ""
			repos = append(repos, copy)
		}
	}
	m.mu.Unlock()
	sort.Slice(repos, func(i, j int) bool { return repos[i].CreatedAt.Before(repos[j].CreatedAt) })
	writeJSON(w, http.StatusOK, map[string]any{"repos": repos, "webhookReady": strings.TrimSpace(os.Getenv("ANVIL_PUBLIC_URL")) != ""})
}

// addReviewRepo creates the webhook on the git host, with a new secret, and
// starts reviewing the repository's pull requests.
func (s *Server) addReviewRepo(w http.ResponseWriter, r *http.Request) {
	var req reviewRepoRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	repoURL := strings.TrimSpace(req.Repo)
	if repoURL == "" || !s.requireGitAccess(w, r, repoURL) {
		if repoURL == "" {
			writeError(w, http.StatusBadRequest, "repo is required")
		}
		return
	}
	publicURL := strings.TrimRight(strings.TrimSpace(os.Getenv("ANVIL_PUBLIC_URL")), "/")
	if publicURL == "" {
		writeError(w, http.StatusConflict, "set ANVIL_PUBLIC_URL to the address your git host can reach Anvil at, so it can send pull request events")
		return
	}
	owner := ownerOf(r)
	m := s.reviews()
	m.mu.Lock()
	for _, existing := range m.repos {
		if existing.Repo == repoURL && existing.OwnerID == owner {
			m.mu.Unlock()
			writeError(w, http.StatusConflict, "this repository already gets reviews")
			return
		}
	}
	m.mu.Unlock()
	client, repo, err := s.reviewForge(r.Context(), owner, repoURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	id, err := taskpkg.NewID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create id")
		return
	}
	secret, err := randomToken(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create secret")
		return
	}
	hook := map[string]any{
		"type":   "forgejo",
		"active": true,
		"events": []string{"pull_request"},
		"config": map[string]string{"url": publicURL + "/webhooks/forgejo/" + id, "content_type": "json", "secret": secret},
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := client.API(r.Context(), http.MethodPost, repoAPIPath(repo, "/hooks"), hook, &created); err != nil {
		hook["type"] = "gitea" // Forgejo before 1.21 and Gitea
		if err2 := client.API(r.Context(), http.MethodPost, repoAPIPath(repo, "/hooks"), hook, &created); err2 != nil {
			writeError(w, http.StatusBadGateway, "create the webhook (the connection needs admin rights on the repository): "+err.Error())
			return
		}
	}
	reviewRepo := &ReviewRepo{ID: id, OwnerID: owner, Repo: repoURL, HookID: created.ID, Secret: secret, CreatedAt: time.Now().UTC()}
	m.mu.Lock()
	m.repos[id] = reviewRepo
	store := m.store
	m.mu.Unlock()
	if store != nil {
		if err := store.SaveReviewRepo(r.Context(), reviewRepo); err != nil {
			writeError(w, http.StatusInternalServerError, "save: "+err.Error())
			return
		}
	}
	copy := *reviewRepo
	copy.Secret = ""
	writeJSON(w, http.StatusCreated, copy)
}

func (s *Server) deleteReviewRepo(w http.ResponseWriter, r *http.Request) {
	m := s.reviews()
	m.mu.Lock()
	repo := m.repos[r.PathValue("id")]
	m.mu.Unlock()
	if repo == nil || !s.canSee(r, repo.OwnerID) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if client, forgeRepo, err := s.reviewForge(r.Context(), repo.OwnerID, repo.Repo); err == nil && repo.HookID != 0 {
		if err := client.API(r.Context(), http.MethodDelete, repoAPIPath(forgeRepo, "/hooks/"+strconv.FormatInt(repo.HookID, 10)), nil, nil); err != nil {
			s.logger.Warn("delete review webhook", "repo", repo.Repo, "error", err)
		}
	}
	m.mu.Lock()
	delete(m.repos, repo.ID)
	store := m.store
	m.mu.Unlock()
	if store != nil {
		if err := store.DeleteReviewRepo(r.Context(), repo.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "delete: "+err.Error())
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listReviewLoops(w http.ResponseWriter, r *http.Request) {
	m := s.reviews()
	m.mu.Lock()
	loops := []*ReviewLoop{}
	for _, loop := range m.loops {
		if s.canSee(r, loop.OwnerID) {
			loops = append(loops, cloneReviewLoop(loop))
		}
	}
	m.mu.Unlock()
	sort.Slice(loops, func(i, j int) bool { return loops[i].CreatedAt.After(loops[j].CreatedAt) })
	if len(loops) > 100 {
		loops = loops[:100]
	}
	writeJSON(w, http.StatusOK, map[string]any{"reviews": loops})
}

type startReviewRequest struct {
	RepoID      string `json:"repoId"`
	PullRequest int64  `json:"pullRequest"`
}

// startReviewHandler starts a review loop by hand.
func (s *Server) startReviewHandler(w http.ResponseWriter, r *http.Request) {
	var req startReviewRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.PullRequest <= 0 {
		writeError(w, http.StatusBadRequest, "repoId and pullRequest are required")
		return
	}
	m := s.reviews()
	m.mu.Lock()
	repo := m.repos[req.RepoID]
	m.mu.Unlock()
	if repo == nil || !s.canSee(r, repo.OwnerID) {
		writeError(w, http.StatusNotFound, "repository not set up for reviews")
		return
	}
	loop, status, err := s.startReviewLoop(r.Context(), repo, req.PullRequest, "")
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, loop)
}

// --- webhook ------------------------------------------------------------------

type forgejoPullRequestEvent struct {
	Action      string `json:"action"`
	Number      int64  `json:"number"`
	PullRequest struct {
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	} `json:"pull_request"`
}

// reviewWebhook receives pull request events for a review repository. It is
// public: the signature, made with the repository's secret, is the check.
func (s *Server) reviewWebhook(w http.ResponseWriter, r *http.Request) {
	m := s.reviews()
	m.mu.Lock()
	repo := m.repos[r.PathValue("id")]
	m.mu.Unlock()
	body, err := io.ReadAll(io.LimitReader(r.Body, 5<<20))
	if err != nil || repo == nil || !validWebhookSignature(repo.Secret, body, r.Header) {
		writeError(w, http.StatusUnauthorized, "invalid signature")
		return
	}
	event := firstNonEmptyString(r.Header.Get("X-Forgejo-Event"), r.Header.Get("X-Gitea-Event"))
	if event != "pull_request" {
		writeJSON(w, http.StatusOK, map[string]string{"ignored": "not a pull request event"})
		return
	}
	var payload forgejoPullRequestEvent
	if err := json.Unmarshal(body, &payload); err != nil || payload.Number <= 0 {
		writeError(w, http.StatusBadRequest, "invalid payload")
		return
	}
	switch payload.Action {
	case "opened", "reopened", "synchronized":
	default:
		writeJSON(w, http.StatusOK, map[string]string{"ignored": payload.Action})
		return
	}
	if payload.Action == "synchronized" && s.reviewPushedBy(repo.ID, payload.Number, payload.PullRequest.Head.SHA) {
		writeJSON(w, http.StatusOK, map[string]string{"ignored": "a push of the review loop"})
		return
	}
	// The rest needs the git host; answer the webhook now.
	go func() {
		ctx := context.Background()
		if _, _, err := s.startReviewLoop(ctx, repo, payload.Number, payload.Action); err != nil {
			s.logger.Info("review not started", "repo", repo.Repo, "pull_request", payload.Number, "reason", err)
		}
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "accepted"})
}

func validWebhookSignature(secret string, body []byte, header http.Header) bool {
	if secret == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	want := mac.Sum(nil)
	for _, name := range []string{"X-Forgejo-Signature", "X-Gitea-Signature", "X-Hub-Signature-256"} {
		got, err := hex.DecodeString(strings.TrimPrefix(strings.TrimSpace(header.Get(name)), "sha256="))
		if err == nil && len(got) > 0 && hmac.Equal(got, want) {
			return true
		}
	}
	return false
}

// reviewPushedBy reports whether sha was pushed by a review loop of the pull
// request, or one is running for it (its own push is on the way).
func (s *Server) reviewPushedBy(repoID string, number int64, sha string) bool {
	m := s.reviews()
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, running := m.running[reviewKey(repoID, number)]; running {
		return true
	}
	for _, loop := range m.loops {
		if loop.RepoID == repoID && loop.PullRequest == number {
			for _, pushed := range loop.Pushed {
				if sha != "" && pushed == sha {
					return true
				}
			}
		}
	}
	return false
}

func reviewKey(repoID string, number int64) string {
	return repoID + "#" + strconv.FormatInt(number, 10)
}

// --- the loop -----------------------------------------------------------------

type forgejoPull struct {
	Number  int64  `json:"number"`
	URL     string `json:"html_url"`
	Title   string `json:"title"`
	State   string `json:"state"`
	Draft   bool   `json:"draft"`
	Merged  bool   `json:"merged"`
	HeadRef struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	BaseRef struct {
		Ref  string `json:"ref"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"base"`
}

// startReviewLoop checks the pull request and its settings and starts a
// loop. action is the webhook's (opened, reopened, synchronized), or "" for
// a review started by hand, which ignores enabled, on_push and drafts.
func (s *Server) startReviewLoop(ctx context.Context, repo *ReviewRepo, number int64, action string) (*ReviewLoop, int, error) {
	manual := action == ""
	client, forgeRepo, err := s.reviewForge(ctx, repo.OwnerID, repo.Repo)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	var pull forgejoPull
	if err := client.API(ctx, http.MethodGet, repoAPIPath(forgeRepo, "/pulls/"+strconv.FormatInt(number, 10)), nil, &pull); err != nil {
		return nil, http.StatusBadGateway, fmt.Errorf("read the pull request: %w", err)
	}
	if pull.State != "open" || pull.Merged {
		return nil, http.StatusConflict, errors.New("the pull request is not open")
	}
	cfg, cfgErr := s.reviewConfigFor(ctx, client, forgeRepo, pull.BaseRef.Ref)
	if !manual && !cfg.enabled() {
		return nil, http.StatusConflict, errors.New("reviews are turned off in " + reviewConfigPath)
	}
	if action == "synchronized" && !cfg.OnPush {
		return nil, http.StatusConflict, errors.New("new pushes are not reviewed (on_push is off)")
	}
	if !manual && pull.Draft && !cfg.Drafts {
		return nil, http.StatusConflict, errors.New("the pull request is a draft")
	}
	id, err := taskpkg.NewID()
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	loop := &ReviewLoop{ID: "review-" + id, RepoID: repo.ID, OwnerID: repo.OwnerID, Repo: repo.Repo, PullRequest: number, PullRequestURL: pull.URL, Title: pull.Title,
		HeadBranch: pull.HeadRef.Ref, BaseBranch: pull.BaseRef.Ref, HeadSHA: pull.HeadRef.SHA, Status: "running", MaxRounds: cfg.MaxRounds, Rounds: []ReviewRound{}, CreatedAt: time.Now().UTC()}
	m := s.reviews()
	key := reviewKey(repo.ID, number)
	m.mu.Lock()
	if _, running := m.running[key]; running {
		m.mu.Unlock()
		return nil, http.StatusConflict, errors.New("a review of this pull request is already running")
	}
	// The latest loop of the pull request keeps editing the same comment.
	for _, previous := range m.loops {
		if previous.RepoID == repo.ID && previous.PullRequest == number && previous.CommentID != 0 && previous.CreatedAt.Before(loop.CreatedAt) {
			loop.CommentID = previous.CommentID
		}
	}
	m.running[key] = loop.ID
	m.mu.Unlock()
	if cfgErr != nil {
		loop.Note = "Could not read " + reviewConfigPath + " (" + cfgErr.Error() + "); using the defaults."
	}
	if pull.HeadRef.Repo.FullName != "" && pull.HeadRef.Repo.FullName != pull.BaseRef.Repo.FullName {
		// A fork's branch cannot be pushed to: review once, fix nothing.
		loop.MaxRounds = 1
		cfg.MaxRounds = 1
		cfg.Fix = nil
		loop.Note = strings.TrimSpace(loop.Note + " The branch is in a fork, so Anvil reviews it once and fixes nothing.")
	}
	s.saveReviewLoop(loop)
	s.postReviewComment(ctx, loop)
	started := cloneReviewLoop(loop)
	// From here on only the loop's goroutine touches loop.
	go s.runReviewLoop(loop, cfg)
	return started, http.StatusAccepted, nil
}

// reviewConfigFor reads .anvil/review.yml from the base branch, never from the
// pull request, so a pull request cannot change how it is reviewed.
func (s *Server) reviewConfigFor(ctx context.Context, client *forge.ForgejoClient, repo forge.Repository, ref string) (reviewConfig, error) {
	var file struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	err := client.API(ctx, http.MethodGet, repoAPIPath(repo, "/contents/"+reviewConfigPath+"?ref="+ref), nil, &file)
	if err != nil {
		if strings.Contains(err.Error(), "404") {
			return defaultReviewConfig(), nil
		}
		return defaultReviewConfig(), err
	}
	data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
	if err != nil {
		return defaultReviewConfig(), err
	}
	return parseReviewConfig(data)
}

// reviewFile is what the agents write to .git/ANVIL_REVIEW.json.
type reviewFile struct {
	Verdict   string          `json:"verdict"`
	Summary   string          `json:"summary"`
	Findings  []ReviewFinding `json:"findings"`
	Questions []string        `json:"questions"`
	Fixed     []string        `json:"fixed"`
	Skipped   []ReviewSkip    `json:"skipped"`
}

func parseReviewFile(raw string) (reviewFile, error) {
	var file reviewFile
	if strings.TrimSpace(raw) == "" {
		return file, errors.New("the agent wrote no .git/ANVIL_REVIEW.json")
	}
	if err := json.Unmarshal([]byte(raw), &file); err != nil {
		return file, fmt.Errorf(".git/ANVIL_REVIEW.json is not valid JSON: %w", err)
	}
	for i := range file.Findings {
		f := &file.Findings[i]
		f.Severity = strings.ToLower(strings.TrimSpace(f.Severity))
		known := false
		for _, severity := range reviewSeverities {
			known = known || f.Severity == severity
		}
		if !known {
			f.Severity = "major"
		}
		if f.ID == "" {
			f.ID = fmt.Sprintf("finding-%d", i+1)
		}
		f.Issue = oneLine(f.Issue, 600)
		f.Suggestion = oneLine(f.Suggestion, 600)
	}
	return file, nil
}

func oneLine(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if len([]rune(text)) > limit {
		text = string([]rune(text)[:limit]) + "…"
	}
	return text
}

func (s *Server) runReviewLoop(loop *ReviewLoop, cfg reviewConfig) {
	m := s.reviews()
	defer func() {
		m.mu.Lock()
		delete(m.running, reviewKey(loop.RepoID, loop.PullRequest))
		m.mu.Unlock()
	}()
	finish := func(status, outcome string) {
		loop.Status = status
		loop.Outcome = outcome
		s.saveReviewLoop(loop)
		s.postReviewComment(context.Background(), loop)
	}
	for round := 1; round <= cfg.MaxRounds; round++ {
		current := ReviewRound{Number: round, Findings: []ReviewFinding{}}
		review, taskID, err := s.runReviewTask(loop, cfg, s.reviewerPrompt(loop, cfg), cfg.Reviewer, false, nil)
		current.ReviewTask = taskID
		if err != nil {
			loop.Rounds = append(loop.Rounds, current)
			finish("failed", fmt.Sprintf("The review in round %d did not finish: %s", round, err))
			return
		}
		current.Summary, current.Findings = oneLine(review.Summary, 1000), review.Findings
		loop.Questions = mergeQuestions(loop.Questions, review.Questions)
		loop.Rounds = append(loop.Rounds, current)
		s.saveReviewLoop(loop)
		s.postReviewComment(context.Background(), loop)

		toFix := []ReviewFinding{}
		for _, finding := range review.Findings {
			if cfg.fixes(finding) {
				toFix = append(toFix, finding)
			}
		}
		if len(toFix) == 0 {
			if len(review.Findings) == 0 {
				finish("approved", fmt.Sprintf("Approved in round %d: nothing to fix.", round))
			} else {
				finish("approved", fmt.Sprintf("Nothing left to fix after round %d; the remaining notes are below.", round))
			}
			return
		}
		if round == cfg.MaxRounds {
			finish("open-findings", fmt.Sprintf("Stopped after %d rounds, the most this repository allows, with %d finding(s) still to fix.", round, len(toFix)))
			return
		}
		fix, fixTask, err := s.runReviewTask(loop, cfg, s.implementerPrompt(loop, toFix), cfg.Implementer, true, toFix)
		last := &loop.Rounds[len(loop.Rounds)-1]
		last.FixTask = fixTask
		if err != nil {
			finish("failed", fmt.Sprintf("Fixing round %d's findings did not finish: %s", round, err))
			return
		}
		last.FixSummary, last.Fixed, last.Skipped = oneLine(fix.Summary, 1000), fix.Fixed, fix.Skipped
		task := s.taskSnapshot(fixTask)
		if task == nil || task.Result != "published" || task.Commit == "" {
			s.saveReviewLoop(loop)
			finish("stopped", fmt.Sprintf("Stopped in round %d: the implementer pushed no changes, so another review would find the same.", round))
			return
		}
		last.FixCommit = task.Commit
		loop.Pushed = append(loop.Pushed, task.Commit)
		s.saveReviewLoop(loop)
		s.postReviewComment(context.Background(), loop)
	}
}

func mergeQuestions(existing, added []string) []string {
	seen := map[string]bool{}
	for _, q := range existing {
		seen[q] = true
	}
	for _, q := range added {
		q = oneLine(q, 600)
		if q != "" && !seen[q] {
			existing = append(existing, q)
			seen[q] = true
		}
	}
	return existing
}

// runReviewTask runs one agent on the pull request's branch and waits for it.
func (s *Server) runReviewTask(loop *ReviewLoop, cfg reviewConfig, prompt string, agent reviewAgentSpec, fix bool, toFix []ReviewFinding) (reviewFile, string, error) {
	req := CreateTaskRequest{
		ExternalID:     loop.ID,
		RepositoryURL:  loop.Repo,
		Task:           prompt,
		BaseBranch:     loop.BaseBranch,
		Agent:          agent.Agent,
		Model:          agent.Model,
		Timeout:        cfg.Timeout,
		ContinueBranch: loop.HeadBranch,
		reviewOutput:   true,
	}
	if fix {
		req.CreatePR = true
		req.PullRequestURL = loop.PullRequestURL
		req.ValidationCommands = cfg.Validation
		req.allowPushBranch = loop.HeadBranch
	}
	task, _, err := s.submitTaskFor(req, "", loop.OwnerID)
	if err != nil {
		return reviewFile{}, "", err
	}
	for {
		time.Sleep(s.reviewPollInterval())
		current := s.taskSnapshot(task.ID)
		if current == nil {
			return reviewFile{}, task.ID, errors.New("the task disappeared")
		}
		switch current.Status {
		case "completed":
			file, err := parseReviewFile(current.Review)
			if err != nil && fix && current.Result == "published" {
				// The fix was pushed even if the agent forgot to report on it.
				return reviewFile{Summary: "The implementer did not report which findings it fixed."}, task.ID, nil
			}
			return file, task.ID, err
		case "failed", "cancelled":
			reason := current.Error
			if reason == "" {
				reason = current.Status
			}
			return reviewFile{}, task.ID, errors.New(reason)
		}
	}
}

func (s *Server) reviewPollInterval() time.Duration {
	if s.reviewPoll > 0 {
		return s.reviewPoll
	}
	return 5 * time.Second
}

const reviewFileFormat = `{
  "verdict": "approve" or "changes",
  "summary": "two or three sentences on the change and its quality",
  "findings": [
    {"id": "short-stable-id", "file": "path/to/file", "line": 42,
     "severity": "blocking" | "major" | "minor" | "nit",
     "issue": "what is wrong and why it matters",
     "suggestion": "how to fix it"}
  ],
  "questions": ["things a person must decide: design choices, unclear requirements"]
}`

func (s *Server) reviewerPrompt(loop *ReviewLoop, cfg reviewConfig) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Review pull request #%d %q. The checked-out branch `%s` is the pull request; it targets `%s`.\n\n", loop.PullRequest, loop.Title, loop.HeadBranch, loop.BaseBranch)
	fmt.Fprintf(&b, "See the change with `git diff origin/%s...HEAD` and `git log origin/%s..HEAD`, and read the surrounding code as needed. You may run the project's tests. Do not change any files: this run only reviews, and changes are thrown away.\n\n", loop.BaseBranch, loop.BaseBranch)
	b.WriteString("Report real problems only: bugs, security issues, missing error handling, broken or missing tests, and changes that contradict the rest of the code. Severity: blocking (must not merge), major (should be fixed before merging), minor (worth fixing), nit (style or taste). Give each problem a short id that stays the same if you see it again. Put decisions that need a person (product or design choices, unclear requirements) under questions instead of findings.\n")
	if strings.TrimSpace(cfg.Focus) != "" {
		fmt.Fprintf(&b, "\nThis repository asks reviews to focus on: %s\n", strings.TrimSpace(cfg.Focus))
	}
	if len(cfg.Ignore) > 0 {
		fmt.Fprintf(&b, "\nDo not review these paths: %s\n", strings.Join(cfg.Ignore, ", "))
	}
	if len(loop.Rounds) > 0 {
		b.WriteString("\nEarlier rounds of this review, and what the implementer did:\n")
		for _, round := range loop.Rounds {
			fmt.Fprintf(&b, "- Round %d found: ", round.Number)
			ids := []string{}
			for _, f := range round.Findings {
				ids = append(ids, fmt.Sprintf("%s (%s: %s)", f.ID, f.Severity, f.Issue))
			}
			b.WriteString(strings.Join(ids, "; ") + "\n")
			if len(round.Fixed) > 0 {
				fmt.Fprintf(&b, "  Fixed: %s\n", strings.Join(round.Fixed, ", "))
			}
			for _, skip := range round.Skipped {
				fmt.Fprintf(&b, "  Not fixed: %s, because %s\n", skip.ID, skip.Reason)
			}
		}
		b.WriteString("Check that the fixes are right. Report a finding again (same id) only if it is still there; if the implementer gave a good reason not to fix it, move it to questions.\n")
	}
	fmt.Fprintf(&b, "\nWrite your review to .git/ANVIL_REVIEW.json, exactly in this JSON format:\n%s\nUse an empty findings list when there is nothing to report.\n", reviewFileFormat)
	return b.String()
}

func (s *Server) implementerPrompt(loop *ReviewLoop, toFix []ReviewFinding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "A review of pull request #%d %q found problems to fix. The checked-out branch `%s` is the pull request; it targets `%s`. Fix them on this branch; Anvil commits and pushes your changes to the pull request.\n\nFindings:\n", loop.PullRequest, loop.Title, loop.HeadBranch, loop.BaseBranch)
	for _, f := range toFix {
		where := f.File
		if f.Line > 0 {
			where += ":" + strconv.Itoa(f.Line)
		}
		fmt.Fprintf(&b, "- [%s] %s %s: %s", f.ID, f.Severity, where, f.Issue)
		if f.Suggestion != "" {
			fmt.Fprintf(&b, " Suggestion: %s", f.Suggestion)
		}
		b.WriteString("\n")
	}
	b.WriteString("\nMake only the changes these findings need. If a finding is wrong, or fixing it needs a decision a person should make, do not fix it and say why. Run the relevant tests.\n\n")
	b.WriteString("Then write .git/ANVIL_REVIEW.json in this JSON format:\n{\n  \"summary\": \"what you changed\",\n  \"fixed\": [\"ids of the findings you fixed\"],\n  \"skipped\": [{\"id\": \"finding id\", \"reason\": \"why you did not fix it\"}],\n  \"questions\": [\"decisions a person must make\"]\n}\n")
	b.WriteString("Also write .git/ANVIL_MERGE_REQUEST.md with a first line \"# Fix review findings: <short summary>\", which becomes the commit message.\n")
	return b.String()
}

// --- the pull request comment -------------------------------------------------

var reviewStatusTitles = map[string]string{
	"running":       "Review in progress",
	"approved":      "Approved",
	"open-findings": "Findings left to fix",
	"stopped":       "Stopped with findings left",
	"failed":        "Review failed",
	"interrupted":   "Review interrupted",
}

func (s *Server) reviewTaskLink(id string) string {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("ANVIL_PUBLIC_URL")), "/")
	if id == "" {
		return ""
	}
	if base == "" {
		return "task `" + id + "`"
	}
	return "[task](" + base + "/tasks/" + id + ")"
}

// reviewCommentBody is the comment Anvil keeps on the pull request.
func (s *Server) reviewCommentBody(loop *ReviewLoop) string {
	var b strings.Builder
	b.WriteString(reviewCommentMarker + "\n")
	fmt.Fprintf(&b, "## Anvil review: %s\n\n", reviewStatusTitles[loop.Status])
	if loop.Outcome != "" {
		b.WriteString(loop.Outcome + "\n\n")
	} else if loop.Status == "running" {
		fmt.Fprintf(&b, "Reviewing, at most %d round(s). This comment is updated as the review goes.\n\n", loop.MaxRounds)
	}
	if loop.Note != "" {
		b.WriteString("_" + loop.Note + "_\n\n")
	}
	for _, round := range loop.Rounds {
		fmt.Fprintf(&b, "### Round %d\n\n", round.Number)
		if round.Summary != "" {
			b.WriteString(round.Summary + "\n\n")
		}
		if len(round.Findings) == 0 && round.ReviewTask != "" {
			b.WriteString("No findings. ")
		}
		for _, f := range round.Findings {
			b.WriteString("- " + formatFinding(f) + "\n")
		}
		if links := s.reviewTaskLink(round.ReviewTask); links != "" {
			fmt.Fprintf(&b, "\nReview: %s", links)
		}
		if round.FixTask != "" {
			fmt.Fprintf(&b, " · Fix: %s", s.reviewTaskLink(round.FixTask))
			if round.FixCommit != "" {
				fmt.Fprintf(&b, ", pushed %s", shortSHA(round.FixCommit))
			}
		}
		b.WriteString("\n")
		if round.FixSummary != "" {
			b.WriteString("\n" + round.FixSummary + "\n")
		}
		if len(round.Fixed) > 0 {
			fmt.Fprintf(&b, "\nFixed: %s\n", strings.Join(round.Fixed, ", "))
		}
		for _, skip := range round.Skipped {
			fmt.Fprintf(&b, "\nNot fixed: `%s`: %s\n", skip.ID, skip.Reason)
		}
		b.WriteString("\n")
	}
	if loop.Status != "running" && len(loop.Rounds) > 0 {
		last := loop.Rounds[len(loop.Rounds)-1]
		if len(last.Findings) > 0 {
			b.WriteString("### Still open\n\n")
			for _, f := range last.Findings {
				b.WriteString("- " + formatFinding(f) + "\n")
			}
			b.WriteString("\n")
		}
	}
	if len(loop.Questions) > 0 {
		b.WriteString("### Needs a person\n\n")
		for _, q := range loop.Questions {
			b.WriteString("- " + q + "\n")
		}
		b.WriteString("\n")
	}
	b.WriteString("---\nAnvil reviews and fixes; it never merges.")
	return b.String()
}

func formatFinding(f ReviewFinding) string {
	where := f.File
	if f.Line > 0 {
		where += ":" + strconv.Itoa(f.Line)
	}
	text := "**" + f.Severity + "**"
	if where != "" {
		text += " `" + strings.ReplaceAll(where, "`", "'") + "`"
	}
	text += ": " + f.Issue
	if f.Suggestion != "" {
		text += " _Suggestion: " + f.Suggestion + "_"
	}
	return text
}

func shortSHA(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}

// postReviewComment adds or edits the loop's comment on the pull request.
func (s *Server) postReviewComment(ctx context.Context, loop *ReviewLoop) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client, repo, err := s.reviewForge(ctx, loop.OwnerID, loop.Repo)
	if err != nil {
		s.logger.Warn("review comment", "loop_id", loop.ID, "error", err)
		return
	}
	body := map[string]string{"body": s.reviewCommentBody(loop)}
	if loop.CommentID != 0 {
		if err := client.API(ctx, http.MethodPatch, repoAPIPath(repo, "/issues/comments/"+strconv.FormatInt(loop.CommentID, 10)), body, nil); err == nil {
			return
		}
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := client.API(ctx, http.MethodPost, repoAPIPath(repo, "/issues/"+strconv.FormatInt(loop.PullRequest, 10)+"/comments"), body, &created); err != nil {
		s.logger.Warn("review comment", "loop_id", loop.ID, "error", err)
		return
	}
	loop.CommentID = created.ID
	s.saveReviewLoop(loop)
}
