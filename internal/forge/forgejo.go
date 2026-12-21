package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type ForgejoClient struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

func (c *ForgejoClient) AuthenticatedUser(ctx context.Context) (User, error) {
	endpoint := c.baseURL + "/api/v1/user"
	req, err := c.newRequest(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return User{}, err
	}
	respBody, err := c.do(req, "get forgejo authenticated user")
	if err != nil {
		return User{}, err
	}
	var decoded forgejoUserResponse
	if err := json.Unmarshal(respBody, &decoded); err != nil {
		return User{}, fmt.Errorf("decode forgejo authenticated user: %w", err)
	}
	if decoded.Login == "" {
		return User{}, fmt.Errorf("forgejo authenticated user response missing login")
	}
	return User{Username: decoded.Login}, nil
}

func (c *ForgejoClient) ListRepositories(ctx context.Context) ([]RepositoryInfo, error) {
	endpoint := c.baseURL + "/api/v1/user/repos?limit=100"
	req, err := c.newRequest(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	respBody, err := c.do(req, "list forgejo repositories")
	if err != nil {
		return nil, err
	}
	var decoded []forgejoRepositoryResponse
	if err := json.Unmarshal(respBody, &decoded); err != nil {
		return nil, fmt.Errorf("decode forgejo repositories: %w", err)
	}
	repos := make([]RepositoryInfo, 0, len(decoded))
	for _, repo := range decoded {
		cloneURL := repo.SSHURL
		if cloneURL == "" {
			cloneURL = repo.CloneURL
		}
		if repo.FullName == "" || cloneURL == "" {
			continue
		}
		repos = append(repos, RepositoryInfo{FullName: repo.FullName, CloneURL: cloneURL, SSHURL: repo.SSHURL, HTTPSURL: repo.CloneURL, HTMLURL: repo.HTMLURL})
	}
	return repos, nil
}

func NewForgejo(baseURL, token string, httpClient *http.Client) (*ForgejoClient, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil, fmt.Errorf("forgejo url is required")
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("forgejo token is required")
	}
	u, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("parse forgejo url: %w", err)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, fmt.Errorf("forgejo url must use https or http")
	}
	if u.Host == "" {
		return nil, fmt.Errorf("forgejo url must include host")
	}
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &ForgejoClient{baseURL: baseURL, token: strings.TrimSpace(token), httpClient: httpClient}, nil
}

func (c *ForgejoClient) CreatePullRequest(ctx context.Context, req CreatePullRequestRequest) (PullRequest, error) {
	body := forgejoCreatePullRequestRequest{
		Title:     req.Title,
		Body:      req.Body,
		Head:      req.HeadBranch,
		Base:      req.BaseBranch,
		Assignees: req.Assignees,
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return PullRequest{}, fmt.Errorf("marshal pull request: %w", err)
	}
	endpoint := fmt.Sprintf("%s/api/v1/repos/%s/%s/pulls", c.baseURL, url.PathEscape(req.Repository.Owner), url.PathEscape(req.Repository.Name))
	httpReq, err := c.newRequest(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return PullRequest{}, err
	}
	respBody, err := c.do(httpReq, "create forgejo pull request")
	if err != nil {
		return PullRequest{}, err
	}

	var decoded forgejoPullRequestResponse
	if err := json.Unmarshal(respBody, &decoded); err != nil {
		return PullRequest{}, fmt.Errorf("decode forgejo pull request: %w", err)
	}
	return PullRequest{Index: decoded.Index, URL: decoded.HTMLURL}, nil
}

func (c *ForgejoClient) PullRequestStatus(ctx context.Context, repo Repository, pullRequestURL string) (PullRequestStatus, error) {
	u, err := url.Parse(pullRequestURL)
	if err != nil {
		return PullRequestStatus{}, fmt.Errorf("parse pull request url: %w", err)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 2 || parts[len(parts)-2] != "pulls" {
		return PullRequestStatus{}, fmt.Errorf("pull request url must end in /pulls/<number>")
	}
	index, err := strconv.ParseInt(parts[len(parts)-1], 10, 64)
	if err != nil || index <= 0 {
		return PullRequestStatus{}, fmt.Errorf("invalid pull request number in url")
	}
	endpoint := fmt.Sprintf("%s/api/v1/repos/%s/%s/pulls/%d", c.baseURL, url.PathEscape(repo.Owner), url.PathEscape(repo.Name), index)
	req, err := c.newRequest(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return PullRequestStatus{}, err
	}
	respBody, err := c.do(req, "get forgejo pull request")
	if err != nil {
		return PullRequestStatus{}, err
	}
	var decoded forgejoPullRequestResponse
	if err := json.Unmarshal(respBody, &decoded); err != nil {
		return PullRequestStatus{}, fmt.Errorf("decode forgejo pull request: %w", err)
	}
	return PullRequestStatus{Merged: decoded.Merged}, nil
}

func (c *ForgejoClient) RequestReviewers(ctx context.Context, req RequestReviewersRequest) error {
	if len(req.Reviewers) == 0 {
		return nil
	}
	body := forgejoRequestReviewersRequest{Reviewers: req.Reviewers}
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal pull request reviewers: %w", err)
	}
	endpoint := fmt.Sprintf("%s/api/v1/repos/%s/%s/pulls/%d/requested_reviewers", c.baseURL, url.PathEscape(req.Repository.Owner), url.PathEscape(req.Repository.Name), req.PRIndex)
	httpReq, err := c.newRequest(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	_, err = c.do(httpReq, "request forgejo pull request reviewers")
	return err
}

func (c *ForgejoClient) newRequest(ctx context.Context, method, endpoint string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Authorization", "token "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func (c *ForgejoClient) do(req *http.Request, operation string) ([]byte, error) {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", operation, err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &HTTPError{Operation: operation, Status: resp.StatusCode, Body: strings.TrimSpace(string(respBody))}
	}
	return respBody, nil
}

type forgejoCreatePullRequestRequest struct {
	Title     string   `json:"title"`
	Body      string   `json:"body"`
	Head      string   `json:"head"`
	Base      string   `json:"base"`
	Assignees []string `json:"assignees,omitempty"`
}

type forgejoPullRequestResponse struct {
	Index   int64  `json:"number"`
	HTMLURL string `json:"html_url"`
	Merged  bool   `json:"merged"`
}

type forgejoRequestReviewersRequest struct {
	Reviewers []string `json:"reviewers"`
}

type forgejoUserResponse struct {
	Login string `json:"login"`
}

type forgejoRepositoryResponse struct {
	FullName string `json:"full_name"`
	CloneURL string `json:"clone_url"`
	SSHURL   string `json:"ssh_url"`
	HTMLURL  string `json:"html_url"`
}

// API calls any Forgejo/Gitea API endpoint below /api/v1, for the agent tools
// that don't need a dedicated method. body and out are JSON; either may be nil.
func (c *ForgejoClient) API(ctx context.Context, method, endpointPath string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(payload)
	}
	req, err := c.newRequest(ctx, method, c.baseURL+"/api/v1"+endpointPath, reader)
	if err != nil {
		return err
	}
	respBody, err := c.do(req, strings.ToLower(method)+" "+endpointPath)
	if err != nil {
		return err
	}
	if out == nil || len(respBody) == 0 {
		return nil
	}
	return json.Unmarshal(respBody, out)
}
