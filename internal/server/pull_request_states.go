package server

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// The Studio page gives agents experience for merged pull requests, so the
// dashboard asks for the state of all of them at once. States are cached: a
// merged pull request stays merged, and the rest are read again after a while.

const (
	pullRequestStateTTL     = 5 * time.Minute
	pullRequestStateTimeout = 10 * time.Second
	pullRequestStateLookups = 4
)

type cachedPullRequestState struct {
	// state is open, merged or closed; empty when it could not be read.
	state     string
	expiresAt time.Time
}

type pullRequestStateCache struct {
	mu     sync.Mutex
	states map[string]cachedPullRequestState
}

func (c *pullRequestStateCache) get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cached, ok := c.states[key]
	if !ok || (cached.state != "merged" && time.Now().After(cached.expiresAt)) {
		return "", false
	}
	return cached.state, true
}

func (c *pullRequestStateCache) put(key, state string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.states == nil {
		c.states = map[string]cachedPullRequestState{}
	}
	c.states[key] = cachedPullRequestState{state: state, expiresAt: time.Now().Add(pullRequestStateTTL)}
}

// listPullRequestStates reports whether the pull requests of the person's
// workspaces and their sessions are open, merged or closed, by URL. Ones that
// can't be read (no access, or a host other than Forgejo or Gitea) are left out.
func (s *Server) listPullRequestStates(w http.ResponseWriter, r *http.Request) {
	type lookup struct{ owner, repo, url string }
	seen := map[lookup]bool{}
	s.mu.RLock()
	for _, session := range s.sessions {
		if session.Status == "deleted" || !s.canSee(r, session.OwnerID) {
			continue
		}
		urls := []string{session.PullRequestURL}
		for _, thread := range session.Threads {
			urls = append(urls, thread.PullRequestURL)
		}
		for _, raw := range urls {
			if raw != "" {
				seen[lookup{session.OwnerID, session.RepositoryURL, raw}] = true
			}
		}
	}
	s.mu.RUnlock()

	ctx, cancel := context.WithTimeout(r.Context(), pullRequestStateTimeout)
	defer cancel()
	states := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, pullRequestStateLookups)
	for item := range seen {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Keyed by owner too: one person's access says nothing about another's.
			key := item.owner + "\n" + item.url
			state, ok := s.pullRequestStates.get(key)
			if !ok {
				slots <- struct{}{}
				defer func() { <-slots }()
				state = s.readPullRequestState(ctx, item.owner, item.repo, item.url)
				if ctx.Err() == nil {
					s.pullRequestStates.put(key, state)
				}
			}
			if state != "" {
				mu.Lock()
				states[item.url] = state
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, map[string]any{"pullRequests": states})
}

func (s *Server) readPullRequestState(ctx context.Context, ownerID, repoURL, prURL string) string {
	owner, repo, number, err := pullRequestNumber(prURL)
	if err != nil {
		return ""
	}
	client, err := s.followUpClient(ctx, ownerID, repoURL)
	if err != nil {
		return ""
	}
	var pull struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
	}
	if err := client.API(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), number), nil, &pull); err != nil {
		s.logger.Debug("read pull request state", "url", prURL, "error", err)
		return ""
	}
	switch {
	case pull.Merged:
		return "merged"
	case pull.State == "open":
		return "open"
	}
	return "closed"
}
