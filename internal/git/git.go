package git

import (
	"context"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
)

type Client struct{}

func NewClient() *Client { return &Client{} }

func ValidateRepositoryURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse url: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("only https repository URLs are supported")
	}
	if u.Host == "" || u.Path == "" || u.Path == "/" {
		return fmt.Errorf("repository URL must include host and path")
	}
	if u.User != nil {
		return fmt.Errorf("credentials in repository URL are not supported")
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
	return run(ctx, repositoryPath, "checkout", branch)
}

func (c *Client) CreateBranch(ctx context.Context, repositoryPath, branch string) error {
	return run(ctx, repositoryPath, "checkout", "-b", branch)
}

func (c *Client) Status(ctx context.Context, repositoryPath string) (string, error) {
	return output(ctx, repositoryPath, "status", "--short", "--branch")
}

func (c *Client) DiffStat(ctx context.Context, repositoryPath string) (string, error) {
	return output(ctx, repositoryPath, "diff", "--stat")
}

func run(ctx context.Context, dir string, args ...string) error {
	_, err := output(ctx, dir, args...)
	return err
}

func output(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
