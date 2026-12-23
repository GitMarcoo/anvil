package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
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
	// Provider is the git host: forgejo, gitea, gitlab or github.
	Provider string `json:"provider,omitempty"`
	// HookID is the webhook Anvil created on the git host; WebhookError says
	// why there is none. Polling finds new pull requests either way.
	HookID       int64  `json:"hookId,omitempty"`
	WebhookError string `json:"webhookError,omitempty"`
	// Polled is set once Anvil listed the open pull requests: those numbered
	// up to PolledFrom were open before and are left to Review now.
	Polled     bool  `json:"polled,omitempty"`
	PolledFrom int64 `json:"polledFrom,omitempty"`
	// LastChecked and CheckError are the poller's last look.
	LastChecked time.Time `json:"lastChecked,omitempty"`
	CheckError  string    `json:"checkError,omitempty"`
	Secret      string    `json:"secret,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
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
	// FromFork means Anvil cannot push to the head branch.
	FromFork bool `json:"fromFork,omitempty"`
	// SharedBranch means the head branch is the default one or protected, so
	// having it checked out doesn't make an agent the pull request's.
	SharedBranch bool `json:"sharedBranch,omitempty"`
	// Closed is set once the pull request is no longer open.
	Closed bool `json:"closed,omitempty"`
	// ClosedAs is merged or closed, once Anvil has asked the git host.
	ClosedAs string `json:"closedAs,omitempty"`
	Status   string `json:"status"` // running, approved, open-findings, stopped, failed, interrupted
	Outcome  string `json:"outcome,omitempty"`
	// Note explains a difference from the usual review (a fork, unreadable
	// settings).
	Note      string        `json:"note,omitempty"`
	MaxRounds int           `json:"maxRounds"`
	Rounds    []ReviewRound `json:"rounds"`
	Questions []string      `json:"questions,omitempty"`
	// Answers are a person's decisions on an earlier review's questions, and
	// Remarks what else they said, for the agents of this one.
	Answers []ReviewAnswer `json:"answers,omitempty"`
	Remarks string         `json:"remarks,omitempty"`
	// AuthorAnswers are the answers and reasons of the agent that made the
	// pull request, for this and later reviews' reviewers.
	AuthorAnswers []ReviewAnswer `json:"authorAnswers,omitempty"`
	// Earlier is what the pull request's previous review left open, and
	// Dismissed and DismissedQuestions what a person said needs nothing.
	Earlier            []ReviewFinding `json:"earlier,omitempty"`
	Dismissed          []ReviewFinding `json:"dismissed,omitempty"`
	DismissedQuestions []string        `json:"dismissedQuestions,omitempty"`
	// FollowUp is what a person did with what the review left open.
	FollowUp *ReviewFollowUp `json:"followUp,omitempty"`
	// RunningTask is the agent run working now, a review or a fix
	// (RunningStep), so its session can be followed before the round is in.
	RunningTask string `json:"runningTask,omitempty"`
	RunningStep string `json:"runningStep,omitempty"`
	// Pushed are the commits the loop pushed, whose webhooks it ignores.
	Pushed    []string  `json:"pushed,omitempty"`
	CommentID int64     `json:"commentId,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// ReviewRound is one review and, when it found something to fix, one fix.
type ReviewRound struct {
	Number int `json:"number"`
	// Chosen means a person picked the findings from an earlier review, so
	// there is no review run.
	Chosen     bool            `json:"chosen,omitempty"`
	ReviewTask string          `json:"reviewTask,omitempty"`
	Summary    string          `json:"summary,omitempty"`
	Findings   []ReviewFinding `json:"findings"`
	FixTask    string          `json:"fixTask,omitempty"`
	FixCommit  string          `json:"fixCommit,omitempty"`
	FixSummary string          `json:"fixSummary,omitempty"`
	Fixed      []string        `json:"fixed,omitempty"`
	Skipped    []ReviewSkip    `json:"skipped,omitempty"`
	// Author is set when the findings went to the agent that made the pull
	// request. Answers are its answers to the round's questions, and Settled
	// the smaller findings it gave a reason to leave.
	Author  *ReviewAuthor  `json:"author,omitempty"`
	Answers []ReviewAnswer `json:"answers,omitempty"`
	Settled []string       `json:"settled,omitempty"`
}

type ReviewFinding struct {
	ID         string `json:"id"`
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	Severity   string `json:"severity"`
	Issue      string `json:"issue"`
	Suggestion string `json:"suggestion,omitempty"`
	// Commented means it was posted on its line.
	Commented bool `json:"commented,omitempty"`
	// CommentID is that comment on the git host, and Resolved means it was
	// marked as done.
	CommentID string `json:"commentId,omitempty"`
	Resolved  bool   `json:"resolved,omitempty"`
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
	Enabled   *bool `yaml:"enabled"`
	MaxRounds int   `yaml:"max_rounds"`
	OnPush    bool  `yaml:"on_push"`
	// FixBy is author (the agent that made the pull request, with the
	// implementer as its stand-in) or implementer.
	FixBy string `yaml:"fix_by"`
	// note tells about a setting Anvil doesn't know, for the review's page.
	note string
	// forkRef is where the git host keeps a fork's pull request.
	forkRef     string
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
	return reviewConfig{MaxRounds: 3, OnPush: true, FixBy: "author", Reviewer: reviewAgentSpec{Agent: "claude"}, Implementer: reviewAgentSpec{Agent: "claude"}, Fix: []string{"blocking", "major"}, Timeout: "30m"}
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
	switch fixBy := strings.ToLower(strings.TrimSpace(cfg.FixBy)); fixBy {
	case "author", "implementer":
		cfg.FixBy = fixBy
	default:
		if fixBy != "" {
			cfg.note = fmt.Sprintf("%s: fix_by is %q, but must be author or implementer; using author.", reviewConfigPath, oneLine(cfg.FixBy, 40))
		}
		cfg.FixBy = "author"
	}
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
	mu    sync.Mutex
	repos map[string]*ReviewRepo
	loops map[string]*ReviewLoop
	// running is the loop working on a pull request, by pullKey: a repository
	// can be registered more than once.
	running map[string]string
	// adding are the registrations being made, by owner and repoKey.
	adding map[string]bool
	// polled is the head commit and draft state the poller last acted on.
	polled map[string]string
	// lookupFailed is when asking whether a closed pull request was merged
	// last failed, by loop id.
	lookupFailed map[string]time.Time
	store        ReviewStore
}

func (s *Server) reviews() *reviewManager {
	s.reviewsOnce.Do(func() {
		s.reviewState = &reviewManager{repos: map[string]*ReviewRepo{}, loops: map[string]*ReviewLoop{}, running: map[string]string{}, adding: map[string]bool{}, polled: map[string]string{}, lookupFailed: map[string]time.Time{}}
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
		if loop.FollowUp != nil && loop.FollowUp.Status == "sending" {
			loop.FollowUp.Status, loop.FollowUp.Error = "failed", "Anvil restarted before this was sent. Send it again."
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

// addReviewRepo starts reviewing the repository's new pull requests: the
// poller finds them, and a webhook (with a new secret) announces them sooner
// when the git host can reach Anvil.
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
	owner := ownerOf(r)
	m := s.reviews()
	m.mu.Lock()
	adding := owner + "\x00" + repoKey(repoURL)
	exists := m.adding[adding]
	for _, existing := range m.repos {
		exists = exists || (existing.OwnerID == owner && repoKey(existing.Repo) == repoKey(repoURL))
	}
	if exists {
		m.mu.Unlock()
		writeError(w, http.StatusConflict, "this repository already gets reviews")
		return
	}
	m.adding[adding] = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.adding, adding)
		m.mu.Unlock()
	}()
	host, repo, err := s.gitHost(r.Context(), owner, "", repoURL)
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
	reviewRepo := &ReviewRepo{ID: id, OwnerID: owner, Repo: repoURL, Provider: host.Provider(), Secret: secret, CreatedAt: time.Now().UTC()}
	// The webhook is the fast path; without it the poller still finds new
	// pull requests within a minute.
	if publicURL == "" {
		reviewRepo.WebhookError = "ANVIL_PUBLIC_URL is not set"
	} else if hookID, err := host.CreateWebhook(r.Context(), repo, publicURL+"/webhooks/git/"+id, secret); err != nil {
		reviewRepo.WebhookError = "could not add the webhook (it needs admin or maintainer rights on the repository): " + err.Error()
	} else {
		reviewRepo.HookID = hookID
	}
	// Pull requests open now are left alone; Review now reviews them.
	if pulls, err := host.OpenPullRequests(r.Context(), repo); err == nil {
		reviewRepo.Polled, reviewRepo.PolledFrom = true, newestPullRequest(pulls)
	}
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
	if host, forgeRepo, err := s.gitHost(r.Context(), repo.OwnerID, "", repo.Repo); err == nil && repo.HookID != 0 {
		if err := host.DeleteWebhook(r.Context(), forgeRepo, repo.HookID); err != nil {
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
	latest := m.latestLoopsLocked()
	loops := []reviewListItem{}
	for _, loop := range m.loops {
		if s.canSee(r, loop.OwnerID) {
			item := reviewListItem{ReviewLoop: cloneReviewLoop(loop), Latest: latest[reviewKey(loop.RepoID, loop.PullRequest)] == loop}
			item.NeedsYou = item.Latest && m.repos[loop.RepoID] != nil && loop.needsYou()
			loops = append(loops, item)
		}
	}
	m.mu.Unlock()
	sort.Slice(loops, func(i, j int) bool { return loops[i].CreatedAt.After(loops[j].CreatedAt) })
	if len(loops) > 100 {
		loops = loops[:100]
	}
	for i := range loops {
		if loops[i].Latest {
			loops[i].Agent = s.reviewAgentFor(loops[i].ReviewLoop)
		}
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
	loop, status, err := s.startReviewLoop(r.Context(), repo, req.PullRequest, "", nil)
	if err != nil {
		writeError(w, status, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, loop)
}

// --- webhook ------------------------------------------------------------------

// reviewWebhook receives pull request events for a review repository. It is
// public: the signature, made with the repository's secret, is the check.
func (s *Server) reviewWebhook(w http.ResponseWriter, r *http.Request) {
	m := s.reviews()
	m.mu.Lock()
	repo := m.repos[r.PathValue("id")]
	m.mu.Unlock()
	body, err := io.ReadAll(io.LimitReader(r.Body, 5<<20))
	if err != nil || repo == nil {
		writeError(w, http.StatusUnauthorized, "invalid signature")
		return
	}
	event, err := forge.ParseWebhook(repo.Provider, r.Header, body, repo.Secret)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid signature")
		return
	}
	if !event.PullRequest {
		writeJSON(w, http.StatusOK, map[string]string{"ignored": "not a pull request event"})
		return
	}
	if event.Number <= 0 {
		writeError(w, http.StatusBadRequest, "invalid payload")
		return
	}
	switch event.Action {
	case "opened", "reopened", "synchronized":
	default:
		writeJSON(w, http.StatusOK, map[string]string{"ignored": event.Action})
		return
	}
	if event.Action == "synchronized" && s.reviewPushedBy(repo.Repo, event.Number, event.HeadSHA) {
		writeJSON(w, http.StatusOK, map[string]string{"ignored": "a push of the review loop"})
		return
	}
	// The rest needs the git host; answer the webhook now.
	go func() {
		ctx := context.Background()
		if _, _, err := s.startReviewLoop(ctx, repo, event.Number, event.Action, nil); err != nil {
			s.logger.Info("review not started", "repo", repo.Repo, "pull_request", event.Number, "reason", err)
		}
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "accepted"})
}

// reviewPushedBy reports whether sha was pushed by a review loop of the pull
// request, or one is running for it (its own push is on the way).
func (s *Server) reviewPushedBy(repoURL string, number int64, sha string) bool {
	m := s.reviews()
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, running := m.running[pullKey(repoURL, number)]; running {
		return true
	}
	return m.pushedLocked(repoURL, number, sha)
}

// pushedLocked reports whether a review loop pushed sha to the pull request,
// also one of another registration of the repository.
func (m *reviewManager) pushedLocked(repoURL string, number int64, sha string) bool {
	if sha == "" {
		return false
	}
	key := pullKey(repoURL, number)
	for _, loop := range m.loops {
		if loop.PullRequest == number && slices.Contains(loop.Pushed, sha) && pullKey(loop.Repo, number) == key {
			return true
		}
	}
	return false
}

// repoKey is the same for every address of a repository (https, ssh, with or
// without .git).
func repoKey(repoURL string) string {
	host, path := repoLocation(repoURL)
	if host == "" {
		return repoURL
	}
	return host + "/" + strings.ToLower(strings.TrimSuffix(path, ".git"))
}

// pullKey is a pull request, whichever registration it is seen through.
func pullKey(repoURL string, number int64) string {
	return repoKey(repoURL) + "#" + strconv.FormatInt(number, 10)
}

func reviewKey(repoID string, number int64) string {
	return repoID + "#" + strconv.FormatInt(number, 10)
}

// --- the loop -----------------------------------------------------------------

// startReviewLoop checks the pull request and its settings and starts a
// loop. action is the webhook's (opened, reopened, synchronized), or "" for
// a review started by hand, which ignores enabled, on_push and drafts. With
// chosen it starts by fixing those findings instead of with a review.
func (s *Server) startReviewLoop(ctx context.Context, repo *ReviewRepo, number int64, action string, chosen *reviewChoice) (*ReviewLoop, int, error) {
	manual := action == ""
	host, forgeRepo, err := s.gitHost(ctx, repo.OwnerID, "", repo.Repo)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	pull, err := host.PullRequest(ctx, forgeRepo, number)
	if err != nil {
		return nil, http.StatusBadGateway, fmt.Errorf("read the pull request: %w", err)
	}
	if pull.State != "open" {
		return nil, http.StatusConflict, errors.New("the pull request is not open")
	}
	cfg, cfgErr := s.reviewConfigFor(ctx, host, forgeRepo, pull.BaseBranch)
	if !manual && errors.Is(cfgErr, errReviewConfigRead) {
		// It may turn reviews off, so don't guess. The poller tries again.
		return nil, http.StatusBadGateway, cfgErr
	}
	if !manual && !cfg.enabled() {
		return nil, http.StatusConflict, errors.New("reviews are turned off in " + reviewConfigPath)
	}
	if action == "synchronized" && !cfg.OnPush {
		return nil, http.StatusConflict, errors.New("new pushes are not reviewed (on_push is off)")
	}
	if !manual && pull.Draft && !cfg.Drafts {
		return nil, http.StatusConflict, errors.New("the pull request is a draft")
	}
	if chosen != nil && pull.FromFork {
		return nil, http.StatusConflict, errors.New("the branch is in a fork, which Anvil cannot push fixes to")
	}
	id, err := taskpkg.NewID()
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	loop := &ReviewLoop{ID: "review-" + id, RepoID: repo.ID, OwnerID: repo.OwnerID, Repo: repo.Repo, PullRequest: number, PullRequestURL: pull.URL, Title: pull.Title,
		HeadBranch: pull.HeadBranch, BaseBranch: pull.BaseBranch, HeadSHA: pull.HeadSHA, FromFork: pull.FromFork, Status: "running", MaxRounds: cfg.MaxRounds, Rounds: []ReviewRound{}, CreatedAt: time.Now().UTC()}
	if chosen != nil {
		// The chosen fixes come on top of the usual rounds.
		cfg.MaxRounds++
		loop.MaxRounds = cfg.MaxRounds
		cfg.FixBy = "implementer" // which is what the person asked for
		loop.Answers, loop.Remarks = chosen.Answers, chosen.Remarks
		loop.Rounds = []ReviewRound{{Number: 1, Chosen: true, Summary: "Picked by a person from the previous review.", Findings: chosen.Findings}}
	}
	if !pull.FromFork {
		loop.SharedBranch = s.sharedBranch(ctx, host, forgeRepo, repo, pull.HeadBranch)
	}
	m := s.reviews()
	key := pullKey(repo.Repo, number)
	m.mu.Lock()
	if _, running := m.running[key]; running {
		m.mu.Unlock()
		return nil, http.StatusConflict, errors.New("a review of this pull request is already running")
	}
	// The latest loop of the pull request keeps editing the same comment.
	var commented time.Time
	for _, previous := range m.loops {
		if previous.RepoID == repo.ID && previous.PullRequest == number && previous.CommentID != 0 && previous.CreatedAt.Before(loop.CreatedAt) && previous.CreatedAt.After(commented) {
			loop.CommentID, commented = previous.CommentID, previous.CreatedAt
		}
	}
	if previous := m.latestLoopsLocked()[reviewKey(repo.ID, number)]; previous != nil {
		loop.carryOver(previous)
	}
	m.running[key] = loop.ID
	m.mu.Unlock()
	loop.Note = cfg.note
	if cfgErr != nil {
		loop.Note = "Could not read " + reviewConfigPath + " (" + cfgErr.Error() + "); using the defaults."
	}
	if pull.FromFork {
		// A fork's branch cannot be pushed to: review once, fix nothing.
		loop.MaxRounds = 1
		cfg.MaxRounds = 1
		cfg.forkRef = forge.PullRequestRef(host.Provider(), number)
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
func (s *Server) reviewConfigFor(ctx context.Context, host forge.Host, repo forge.Repository, ref string) (reviewConfig, error) {
	data, err := host.ReadFile(ctx, repo, reviewConfigPath, ref)
	if errors.Is(err, forge.ErrNotFound) {
		return defaultReviewConfig(), nil
	}
	if err != nil {
		return defaultReviewConfig(), fmt.Errorf("%w: %w", errReviewConfigRead, err)
	}
	return parseReviewConfig(data)
}

// errReviewConfigRead means the settings could not be read, for example
// because the git host didn't answer. A missing file is not an error.
var errReviewConfigRead = errors.New("the git host did not return " + reviewConfigPath)

// sharedBranch reports whether branch is the default one or protected: an
// agent that has it checked out needn't have anything to do with a pull
// request from it. When the host can't say, it counts as shared.
func (s *Server) sharedBranch(ctx context.Context, host forge.Host, forgeRepo forge.Repository, repo *ReviewRepo, branch string) bool {
	defaultBranch, err := host.DefaultBranch(ctx, forgeRepo)
	if err != nil || branch == defaultBranch {
		return true
	}
	permissions := defaultGitPermissions()
	if connection, err := s.gitConnectionFor(ctx, repo.OwnerID, "", repo.Repo); err != nil {
		return true
	} else if connection != nil {
		permissions = normalizePermissions(connection.Permissions)
	}
	return branchProtected(permissions, "refs/heads/"+branch)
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
		f.Commented, f.CommentID, f.Resolved = false, "", false // ours to say, not the agent's
		// Kept in full for whoever fixes it; the comment shortens them.
		f.Issue = oneLine(f.Issue, 4000)
		f.Suggestion = oneLine(f.Suggestion, 4000)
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
		delete(m.running, pullKey(loop.Repo, loop.PullRequest))
		m.mu.Unlock()
	}()
	finish := func(status, outcome string) {
		loop.Status = status
		loop.Outcome = outcome
		s.saveReviewLoop(loop)
		s.postReviewComment(context.Background(), loop)
	}
	for round := 1; round <= cfg.MaxRounds; round++ {
		if round == 1 && len(loop.Rounds) == 1 && loop.Rounds[0].Chosen {
			if !s.fixReviewRound(loop, cfg, loop.Rounds[0].Findings, finish) {
				return
			}
			continue
		}
		if round > 1 && s.reviewEnded(loop, finish) {
			return
		}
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
		// Before a fix moves the lines.
		s.postLineComments(context.Background(), loop)
		s.resolveLineComments(context.Background(), loop)

		toFix := []ReviewFinding{}
		for _, finding := range review.Findings {
			if cfg.fixes(finding) {
				toFix = append(toFix, finding)
			}
		}
		if cfg.FixBy == "author" && !loop.FromFork && round < cfg.MaxRounds && len(review.Findings)+len(review.Questions) > 0 {
			switch s.askReviewAuthor(loop, cfg, mergeQuestions(nil, review.Questions), finish) {
			case authorReview:
				continue
			case authorDone:
				return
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
		if loop.FromFork {
			finish("open-findings", fmt.Sprintf("Found %d finding(s) to fix. The branch is in a fork, so Anvil can't fix them.", len(toFix)))
			return
		}
		if round == cfg.MaxRounds {
			finish("open-findings", fmt.Sprintf("Stopped after %d rounds, the most this repository allows, with %d finding(s) still to fix.", round, len(toFix)))
			return
		}
		if !s.fixReviewRound(loop, cfg, toFix, finish) {
			return
		}
	}
}

// fixReviewRound has the implementer fix findings of the loop's last round. It
// reports whether there is something new to review, and otherwise finishes the
// loop.
func (s *Server) fixReviewRound(loop *ReviewLoop, cfg reviewConfig, toFix []ReviewFinding, finish func(status, outcome string)) bool {
	last := &loop.Rounds[len(loop.Rounds)-1]
	round := last.Number
	if s.reviewEnded(loop, finish) {
		return false
	}
	if refused, err := s.reviewPushRefused(loop); err != nil {
		finish("failed", fmt.Sprintf("Round %d's findings were not fixed: could not check whether Anvil may push to the branch: %s", round, err))
		return false
	} else if refused != "" {
		finish("open-findings", fmt.Sprintf("Round %d's findings were not fixed: %s.", round, refused))
		return false
	}
	fix, fixTask, err := s.runReviewTask(loop, cfg, s.implementerPrompt(loop, toFix), cfg.Implementer, true, toFix)
	last.FixTask = fixTask
	if err != nil {
		finish("failed", fmt.Sprintf("Fixing round %d's findings did not finish: %s", round, err))
		return false
	}
	last.FixSummary, last.Fixed, last.Skipped = oneLine(fix.Summary, 1000), fix.Fixed, fix.Skipped
	loop.Questions = mergeQuestions(loop.Questions, fix.Questions)
	task := s.taskSnapshot(fixTask)
	if task == nil || task.Result != "published" || task.Commit == "" {
		s.saveReviewLoop(loop)
		finish("stopped", fmt.Sprintf("Stopped in round %d: the implementer pushed no changes, so another review would find the same.", round))
		return false
	}
	last.FixCommit = task.Commit
	loop.Pushed = append(loop.Pushed, task.Commit)
	s.saveReviewLoop(loop)
	s.postReviewComment(context.Background(), loop)
	return true
}

// reviewEnded finishes the loop when the pull request was closed or merged
// meanwhile. When the host doesn't answer, the loop goes on.
func (s *Server) reviewEnded(loop *ReviewLoop, finish func(status, outcome string)) bool {
	pull, err := s.reviewPullRequest(loop)
	if err != nil {
		s.logger.Info("read the reviewed pull request", "loop_id", loop.ID, "error", err)
		return false
	}
	if pull.State == "open" {
		return false
	}
	finish("stopped", "The pull request was closed or merged during the review.")
	return true
}

// reviewPushRefused says why the implementer may not push to the pull request's
// branch, or "" when it may. Its push doesn't go through the broker, which
// checks this for workspaces.
func (s *Server) reviewPushRefused(loop *ReviewLoop) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	host, repo, err := s.gitHost(ctx, loop.OwnerID, "", loop.Repo)
	if err != nil {
		return "", err
	}
	status, err := s.mayPushPullRequest(ctx, host, repo, forge.PullRequestInfo{HeadBranch: loop.HeadBranch}, loop.OwnerID, loop.Repo)
	if status == http.StatusForbidden {
		return err.Error(), nil
	}
	return "", err
}

func mergeQuestions(existing, added []string) []string {
	seen := map[string]bool{}
	for _, q := range existing {
		seen[q] = true
	}
	for _, q := range added {
		q = oneLine(q, 2000)
		if q != "" && !seen[q] {
			existing = append(existing, q)
			seen[q] = true
		}
	}
	return existing
}

// checkoutBranch is the branch the agents have checked out. A fork's gets a
// name of its own: the repository can have another branch with the same name.
func (loop *ReviewLoop) checkoutBranch() string {
	if loop.FromFork {
		return fmt.Sprintf("anvil-fork-pr-%d", loop.PullRequest)
	}
	return loop.HeadBranch
}

// runReviewTask runs one agent on the pull request's branch and waits for it.
func (s *Server) runReviewTask(loop *ReviewLoop, cfg reviewConfig, prompt string, agent reviewAgentSpec, fix bool, toFix []ReviewFinding) (reviewFile, string, error) {
	req := CreateTaskRequest{
		ExternalID:        loop.ID,
		RepositoryURL:     loop.Repo,
		Task:              prompt,
		BaseBranch:        loop.BaseBranch,
		Agent:             agent.Agent,
		Model:             agent.Model,
		Timeout:           cfg.Timeout,
		ContinueBranch:    loop.checkoutBranch(),
		reviewOutput:      true,
		reviewStep:        "review",
		reviewPullRequest: loop.PullRequest,
	}
	if loop.FromFork {
		req.continueRef, req.continueCommit = cfg.forkRef, loop.HeadSHA
	}
	if fix {
		req.reviewStep = "fix"
		req.CreatePR = true
		req.PullRequestURL = loop.PullRequestURL
		req.ValidationCommands = cfg.Validation
		req.allowPushBranch = loop.HeadBranch
	}
	task, _, err := s.submitTaskFor(req, "", loop.OwnerID)
	if err != nil {
		return reviewFile{}, "", err
	}
	loop.RunningTask, loop.RunningStep = task.ID, "review"
	if fix {
		loop.RunningStep = "fix"
	}
	s.saveReviewLoop(loop)
	defer func() { loop.RunningTask, loop.RunningStep = "", "" }()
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
	fmt.Fprintf(&b, "Review pull request #%d %q. The checked-out branch `%s` is the pull request; it targets `%s`.\n\n", loop.PullRequest, loop.Title, loop.checkoutBranch(), loop.BaseBranch)
	fmt.Fprintf(&b, "See the change with `git diff origin/%s...HEAD` and `git log origin/%s..HEAD`, and read the surrounding code as needed. You may run the project's tests. Do not change any files: this run only reviews, and changes are thrown away.\n\n", loop.BaseBranch, loop.BaseBranch)
	b.WriteString("Report real problems only: bugs, security issues, missing error handling, broken or missing tests, and changes that contradict the rest of the code. Severity: blocking (must not merge), major (should be fixed before merging), minor (worth fixing), nit (style or taste). Give each problem a short id that stays the same if you see it again, and the file and line it is on in the checked-out version, preferably a line the pull request changes: it is shown there. Put decisions that need a person (product or design choices, unclear requirements) under questions instead of findings.\n")
	if strings.TrimSpace(cfg.Focus) != "" {
		fmt.Fprintf(&b, "\nThis repository asks reviews to focus on: %s\n", strings.TrimSpace(cfg.Focus))
	}
	if len(cfg.Ignore) > 0 {
		fmt.Fprintf(&b, "\nDo not review these paths: %s\n", strings.Join(cfg.Ignore, ", "))
	}
	writeDecisions(&b, loop.Answers, loop.Remarks)
	writeEarlierReview(&b, loop)
	if len(loop.AuthorAnswers) > 0 {
		b.WriteString("\nThe agent that made the pull request answered these before; don't ask or report them again unless the answer is wrong:\n")
		for _, answer := range loop.AuthorAnswers {
			fmt.Fprintf(&b, "- %s\n  Answer: %s\n", answer.Question, answer.Answer)
		}
	}
	if len(loop.Rounds) > 0 {
		b.WriteString("\nEarlier rounds of this review, by other reviewers, and what was done about them:\n")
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
		b.WriteString("Check that the fixes are right. Report a finding again (same id) only if it is still there; if there is a good reason not to fix it, drop it. If the reason is wrong, report the finding again and say in the issue why the reason does not hold. Judge both sides yourself: the earlier reviewer can be wrong too. Look for new problems mainly in what changed since.\n")
	}
	fmt.Fprintf(&b, "\nWrite your review to .git/ANVIL_REVIEW.json, exactly in this JSON format:\n%s\nUse an empty findings list when there is nothing to report.\n", reviewFileFormat)
	return b.String()
}

func (s *Server) implementerPrompt(loop *ReviewLoop, toFix []ReviewFinding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "A review of pull request #%d %q found problems to fix. The checked-out branch `%s` is the pull request; it targets `%s`. Fix them on this branch; Anvil commits and pushes your changes to the pull request.\n\nFindings:\n", loop.PullRequest, loop.Title, loop.HeadBranch, loop.BaseBranch)
	for _, f := range toFix {
		b.WriteString(findingForAgent(f))
	}
	if len(toFix) == 0 {
		b.WriteString("- none; carry out the decisions below\n")
	}
	writeDecisions(&b, loop.Answers, loop.Remarks)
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

// reviewPageURL is the loop's page in the dashboard, opened on one of its
// runs' conversations when run is set; "" without ANVIL_PUBLIC_URL.
func reviewPageURL(loopID, run string) string {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("ANVIL_PUBLIC_URL")), "/")
	if base == "" {
		return ""
	}
	query := url.Values{"view": {"reviews"}, "review": {loopID}}
	if run != "" {
		query.Set("run", run)
	}
	return base + "/?" + query.Encode()
}

// reviewTaskLink links a run's agent session on the loop's page.
func (s *Server) reviewTaskLink(loopID, id string) string {
	if id == "" {
		return ""
	}
	page := reviewPageURL(loopID, id)
	if page == "" {
		return "task `" + id + "`"
	}
	return "[agent session](" + page + ")"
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
		separator := "\n"
		if links := s.reviewTaskLink(loop.ID, round.ReviewTask); links != "" {
			fmt.Fprintf(&b, "\nReview: %s", links)
			separator = " · "
		}
		if round.FixTask != "" {
			fmt.Fprintf(&b, "%sFix: %s", separator, s.reviewTaskLink(loop.ID, round.FixTask))
			if round.FixCommit != "" {
				fmt.Fprintf(&b, ", pushed %s", shortSHA(round.FixCommit))
			}
		}
		if round.Author != nil && round.Author.Error == "" {
			b.WriteString(separator + "Answered by the agent that made the pull request")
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
			fmt.Fprintf(&b, "\nNot fixed: `%s`: %s\n", skip.ID, oneLine(skip.Reason, 600))
		}
		for _, answer := range round.Answers {
			fmt.Fprintf(&b, "\n%s\n> %s\n", oneLine(answer.Question, 600), oneLine(answer.Answer, 600))
		}
		b.WriteString("\n")
	}
	if loop.Status != "running" && len(loop.Rounds) > 0 {
		if open := loop.openFindings(); len(open) > 0 {
			b.WriteString("### Still open\n\n")
			for _, f := range open {
				b.WriteString("- " + formatFinding(f) + "\n")
			}
			b.WriteString("\n")
		}
	}
	if len(loop.Questions) > 0 {
		b.WriteString("### Needs a person\n\n")
		for _, q := range loop.Questions {
			b.WriteString("- " + oneLine(q, 600) + "\n")
		}
		b.WriteString("\n")
	}
	b.WriteString("---\nAnvil reviews and fixes; it never merges.")
	if page := reviewPageURL(loop.ID, ""); page != "" {
		b.WriteString(" [Open in Anvil](" + page + ")")
	}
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
	text += ": " + oneLine(f.Issue, 600)
	if f.Suggestion != "" {
		text += " _Suggestion: " + oneLine(f.Suggestion, 600) + "_"
	}
	return text
}

func shortSHA(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}

// commentLost reports whether an edit failed for good: the comment is gone, or
// belongs to an account Anvil no longer uses. Only then is a new one added.
func commentLost(err error) bool {
	var refused *forge.HTTPError
	return errors.Is(err, forge.ErrNotFound) || (errors.As(err, &refused) && (refused.Status == http.StatusForbidden || refused.Status == http.StatusGone))
}

// postReviewComment adds or edits the loop's comment on the pull request.
func (s *Server) postReviewComment(ctx context.Context, loop *ReviewLoop) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	host, repo, err := s.gitHost(ctx, loop.OwnerID, "", loop.Repo)
	if err != nil {
		s.logger.Warn("review comment", "loop_id", loop.ID, "error", err)
		return
	}
	body := s.reviewCommentBody(loop)
	if loop.CommentID != 0 {
		if err := host.EditComment(ctx, repo, loop.PullRequest, true, loop.CommentID, body); err == nil {
			return
		} else if !commentLost(err) {
			// Probably passing; the next update tries again.
			s.logger.Warn("update review comment", "loop_id", loop.ID, "error", err)
			return
		}
	}
	created, err := host.AddComment(ctx, repo, loop.PullRequest, true, body)
	if err != nil {
		s.logger.Warn("review comment", "loop_id", loop.ID, "error", err)
		return
	}
	loop.CommentID = created.ID
	s.saveReviewLoop(loop)
}
