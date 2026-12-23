package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"anvil/internal/forge"
)

// The poller looks at the open pull requests of every repository set up for
// reviews, so reviews start even when the git host cannot reach Anvil's
// webhook (a private address, a firewall, no admin rights for the hook). The
// webhook stays the fast path; both start reviews the same way, and a review
// that is running or done for a commit is not started again.

const reviewPollInterval = time.Minute

// StartReviewPolling checks the repositories every minute until ctx ends.
func (s *Server) StartReviewPolling(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(reviewPollInterval)
		defer ticker.Stop()
		for {
			s.pollReviews(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *Server) pollReviews(ctx context.Context) {
	m := s.reviews()
	m.mu.Lock()
	repos := make([]*ReviewRepo, 0, len(m.repos))
	for _, repo := range m.repos {
		copy := *repo
		repos = append(repos, &copy)
	}
	m.mu.Unlock()
	for _, repo := range repos {
		if ctx.Err() != nil {
			return
		}
		s.pollReviewRepo(ctx, repo)
	}
}

func (s *Server) pollReviewRepo(ctx context.Context, repo *ReviewRepo) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	pulls, err := s.openPullRequests(ctx, repo)
	m := s.reviews()
	m.mu.Lock()
	current := m.repos[repo.ID]
	if current == nil { // removed meanwhile
		m.mu.Unlock()
		return
	}
	current.LastChecked, current.CheckError = time.Now().UTC(), ""
	var changed []*ReviewLoop
	if err == nil {
		changed = m.markClosedLocked(repo.ID, pulls)
	}
	storeChanged := func() {
		for _, loop := range changed {
			s.storeReviewLoop(loop)
		}
	}
	if err != nil {
		current.CheckError = err.Error()
		m.mu.Unlock()
		s.logger.Debug("check pull requests for reviews", "repo", repo.Repo, "error", err)
		return
	}
	if !current.Polled {
		// The first look, for a repository set up before polling: what is
		// open now was there before and is left alone.
		current.Polled, current.PolledFrom = true, newestPullRequest(pulls)
		saved, store := *current, m.store
		m.mu.Unlock()
		storeChanged()
		if store != nil {
			if err := store.SaveReviewRepo(ctx, &saved); err != nil {
				s.logger.Warn("save review repository", "repo", repo.Repo, "error", err)
			}
		}
		return
	}
	polledFrom := current.PolledFrom
	m.mu.Unlock()
	// Before anything else changes these reviews: the copies would overwrite it.
	storeChanged()
	defer s.learnClosedAs(ctx, repo)
	for _, pull := range pulls {
		action := s.pollAction(repo.ID, pull, polledFrom)
		if action == "" {
			continue
		}
		if _, status, err := s.startReviewLoop(ctx, repo, pull.Number, action, nil); err != nil {
			s.logger.Debug("review not started", "repo", repo.Repo, "pull_request", pull.Number, "reason", err)
			if status != http.StatusConflict {
				// Not a decision (a draft, on_push off) but a failure: try again.
				m.mu.Lock()
				delete(m.polled, reviewKey(repo.ID, pull.Number))
				m.mu.Unlock()
			}
		}
	}
}

// closedLookups is how many closed pull requests are looked up per check, so
// a long list from before Anvil kept this doesn't hold it up.
const closedLookups = 10

// learnClosedAs finds out whether closed pull requests were merged, which the
// list of open ones doesn't tell.
func (s *Server) learnClosedAs(ctx context.Context, repo *ReviewRepo) {
	m := s.reviews()
	m.mu.Lock()
	unknown, failed := []*ReviewLoop{}, map[string]time.Time{}
	for _, loop := range m.latestLoopsLocked() {
		if loop.RepoID == repo.ID && loop.Closed && loop.ClosedAs == "" {
			unknown = append(unknown, cloneReviewLoop(loop))
			failed[loop.ID] = m.lookupFailed[loop.ID]
		}
	}
	m.mu.Unlock()
	if len(unknown) == 0 {
		return
	}
	sort.Slice(unknown, func(i, j int) bool {
		// Those that failed before go last, so they don't hold up the others.
		if a, b := failed[unknown[i].ID], failed[unknown[j].ID]; !a.Equal(b) {
			return a.Before(b)
		}
		return unknown[i].CreatedAt.After(unknown[j].CreatedAt)
	})
	host, forgeRepo, err := s.gitHost(ctx, repo.OwnerID, "", repo.Repo)
	if err != nil {
		return
	}
	for _, loop := range unknown[:min(len(unknown), closedLookups)] {
		pull, err := host.PullRequest(ctx, forgeRepo, loop.PullRequest)
		if errors.Is(err, forge.ErrNotFound) {
			// Deleted; asking again won't change that.
			pull, err = forge.PullRequestInfo{State: "closed"}, nil
		}
		if err != nil {
			m.mu.Lock()
			m.lookupFailed[loop.ID] = time.Now()
			m.mu.Unlock()
			s.logger.Debug("look up closed pull request", "repo", repo.Repo, "pull_request", loop.PullRequest, "error", err)
			continue
		}
		if pull.State == "open" {
			continue // reopened; the next check sees it
		}
		as := "closed"
		if pull.State == "merged" {
			as = "merged"
		}
		m.mu.Lock()
		stored := m.loops[loop.ID]
		if stored == nil || !stored.Closed {
			m.mu.Unlock()
			continue
		}
		stored.ClosedAs = as
		saved := cloneReviewLoop(stored)
		m.mu.Unlock()
		s.storeReviewLoop(saved)
	}
}

func (s *Server) openPullRequests(ctx context.Context, repo *ReviewRepo) ([]forge.PullRequestInfo, error) {
	host, forgeRepo, err := s.gitHost(ctx, repo.OwnerID, "", repo.Repo)
	if err != nil {
		return nil, err
	}
	pulls, err := host.OpenPullRequests(ctx, forgeRepo)
	if err != nil {
		return nil, fmt.Errorf("list open pull requests: %w", err)
	}
	return pulls, nil
}

// pollAction is how the webhook would have announced pull: opened for one
// Anvil has not reviewed, synchronized for a new push, or "" for nothing to
// do. A pull request it skipped (a draft, on_push off) is tried again only
// once it changes.
func (s *Server) pollAction(repoID string, pull forge.PullRequestInfo, polledFrom int64) string {
	m := s.reviews()
	m.mu.Lock()
	defer m.mu.Unlock()
	key := reviewKey(repoID, pull.Number)
	if _, running := m.running[key]; running {
		return ""
	}
	seen := fmt.Sprintf("%s draft=%t", pull.HeadSHA, pull.Draft)
	if m.polled[key] == seen {
		return ""
	}
	m.polled[key] = seen
	var latest *ReviewLoop
	for _, loop := range m.loops {
		if loop.RepoID == repoID && loop.PullRequest == pull.Number && (latest == nil || loop.CreatedAt.After(latest.CreatedAt)) {
			latest = loop
		}
	}
	if latest == nil {
		if pull.Number <= polledFrom {
			return ""
		}
		return "opened"
	}
	if pull.HeadSHA == "" || pull.HeadSHA == latest.HeadSHA {
		return ""
	}
	for _, loop := range m.loops {
		if loop.RepoID == repoID && loop.PullRequest == pull.Number {
			for _, pushed := range loop.Pushed {
				if pushed == pull.HeadSHA {
					return "" // the loop's own fix
				}
			}
		}
	}
	return "synchronized"
}

// newestPullRequest is the highest pull request number, 0 for none.
func newestPullRequest(pulls []forge.PullRequestInfo) int64 {
	var newest int64
	for _, pull := range pulls {
		newest = max(newest, pull.Number)
	}
	return newest
}
