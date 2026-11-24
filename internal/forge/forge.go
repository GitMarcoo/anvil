package forge

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

type Client interface {
	AuthenticatedUser(ctx context.Context) (User, error)
	CreatePullRequest(ctx context.Context, req CreatePullRequestRequest) (PullRequest, error)
	RequestReviewers(ctx context.Context, req RequestReviewersRequest) error
}

type PullRequestStatus struct {
	Merged bool
}

type User struct {
	Username string
}

type Repository struct {
	Owner string
	Name  string
}

type RepositoryInfo struct {
	FullName string
	CloneURL string
	SSHURL   string
	HTTPSURL string
	HTMLURL  string
}

type CreatePullRequestRequest struct {
	Repository Repository
	Title      string
	Body       string
	HeadBranch string
	BaseBranch string
	Assignees  []string
}

type PullRequest struct {
	Index int64
	URL   string
}

type RequestReviewersRequest struct {
	Repository Repository
	PRIndex    int64
	Reviewers  []string
}

func ParseRepositoryURL(raw string) (Repository, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return Repository{}, fmt.Errorf("parse repository url: %w", err)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 {
		return Repository{}, fmt.Errorf("repository url path must include owner and repository")
	}
	name := strings.TrimSuffix(parts[len(parts)-1], ".git")
	owner := parts[len(parts)-2]
	if owner == "" || name == "" {
		return Repository{}, fmt.Errorf("repository url path must include owner and repository")
	}
	return Repository{Owner: owner, Name: name}, nil
}
