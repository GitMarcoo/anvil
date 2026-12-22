package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"anvil/internal/forge"
)

// onPullRequest points a task request at the open pull request it names: the
// task works on its branch and, with createPR, pushes to it. The branch comes
// from the git host, never from the request, so a task can't be used to push
// to any branch that isn't an open pull request's.
func (s *Server) onPullRequest(ctx context.Context, req *CreateTaskRequest, ownerID string) (int, error) {
	if req.PullRequest < 0 {
		return http.StatusBadRequest, errors.New("pullRequest must be a pull request's number")
	}
	if strings.TrimSpace(req.ContinueBranch) != "" || strings.TrimSpace(req.PullRequestURL) != "" {
		return http.StatusBadRequest, errors.New("pullRequest already says which branch to continue; leave out continueBranch and pullRequestUrl")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	host, repo, err := s.gitHost(ctx, ownerID, "", req.RepositoryURL)
	if err != nil {
		return http.StatusBadRequest, err
	}
	pull, err := host.PullRequest(ctx, repo, req.PullRequest)
	if errors.Is(err, forge.ErrNotFound) {
		return http.StatusNotFound, fmt.Errorf("pull request %d not found", req.PullRequest)
	}
	if err != nil {
		return http.StatusBadGateway, fmt.Errorf("read the pull request: %w", err)
	}
	if pull.State != "open" {
		return http.StatusConflict, errors.New("the pull request is not open")
	}
	if pull.FromFork {
		return http.StatusConflict, errors.New("the pull request's branch is in a fork, which tasks can't work on")
	}
	if pull.HeadBranch == "" {
		return http.StatusBadGateway, errors.New("the git host didn't say which branch the pull request is from")
	}
	if req.CreatePR {
		if status, err := s.mayPushPullRequest(ctx, host, repo, pull, ownerID, req.RepositoryURL); err != nil {
			return status, err
		}
		req.allowPushBranch = pull.HeadBranch
	}
	req.ContinueBranch, req.PullRequestURL = pull.HeadBranch, pull.URL
	if strings.TrimSpace(req.BaseBranch) == "" {
		req.BaseBranch = pull.BaseBranch
	}
	return 0, nil
}

func (s *Server) mayPushPullRequest(ctx context.Context, host forge.Host, repo forge.Repository, pull forge.PullRequestInfo, ownerID, repoURL string) (int, error) {
	refused := fmt.Errorf("pushing to %s is blocked", pull.HeadBranch)
	defaultBranch, err := host.DefaultBranch(ctx, repo)
	if err != nil {
		return http.StatusBadGateway, fmt.Errorf("read the default branch: %w", err)
	}
	if pull.HeadBranch == defaultBranch {
		return http.StatusForbidden, refused
	}
	connection, err := s.gitConnectionFor(ctx, ownerID, "", repoURL)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	permissions := defaultGitPermissions()
	if connection != nil {
		permissions = normalizePermissions(connection.Permissions)
	}
	if !permissions.Push || branchProtected(permissions, "refs/heads/"+pull.HeadBranch) {
		return http.StatusForbidden, refused
	}
	return 0, nil
}
