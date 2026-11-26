package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"anvil/internal/config"
	"anvil/internal/forge"
	gitpkg "anvil/internal/git"
	taskpkg "anvil/internal/task"
	"anvil/internal/validation"
)

type publishResult struct {
	Status         string
	Branch         string
	Commit         string
	PullRequestURL string
	ChangedFiles   int
}

func handleRepositoryChanges(ctx context.Context, cfg config.RunConfig, gitClient *gitpkg.Client, repositoryPath string, t taskpkg.Task, summary gitpkg.ChangeSummary, cleanupWorkspace *bool, existingPullRequestURL string) (publishResult, error) {
	result := publishResult{Status: "skipped", Branch: t.WorkingBranch, ChangedFiles: summary.ChangedFileCount()}
	if noMeaningfulChanges(summary) {
		fmt.Fprintln(os.Stdout, "No meaningful repository changes detected; skipping validation, commit, push, and pull request.")
		result.Status = "no_changes"
		return result, nil
	}
	commands, err := validation.ParseCommands(cfg.ValidationCommands)
	if err != nil {
		return result, fmt.Errorf("parse validation commands: %w", err)
	}
	var validationResults []validation.Result
	if len(commands) > 0 {
		fmt.Fprintln(os.Stdout, "\nValidation:")
		validator := validation.New(os.Stdout, os.Stderr, cfg.Timeout)
		validationResults, err = validator.Run(ctx, repositoryPath, commands)
		printValidationResults(os.Stdout, validationResults)
		if err != nil {
			var failure validation.FailureError
			if errors.As(err, &failure) {
				return result, fmt.Errorf("required validation failed")
			}
			return result, fmt.Errorf("run validation: %w", err)
		}
	}
	if !cfg.CreatePR {
		fmt.Fprintln(os.Stdout, "Publishing disabled; leaving changes uncommitted.")
		result.Status = "uncommitted"
		return result, nil
	}
	commitMessage := cfg.CommitMessage
	if commitMessage == "" {
		commitMessage = "Apply Anvil task " + t.ID
	}
	if err := gitClient.StageAll(ctx, repositoryPath); err != nil {
		return result, fmt.Errorf("stage changes: %w", err)
	}
	sha, err := gitClient.Commit(ctx, repositoryPath, gitpkg.CommitOptions{AuthorName: cfg.AuthorName, AuthorEmail: cfg.AuthorEmail, Message: commitMessage})
	if err != nil {
		return result, fmt.Errorf("create commit: %w", err)
	}
	result.Commit = sha
	fmt.Fprintf(os.Stdout, "Created commit: %s\n", sha)
	if err := gitClient.PushBranch(ctx, repositoryPath, t.WorkingBranch); err != nil {
		*cleanupWorkspace = false
		fmt.Fprintf(os.Stderr, "Push failed after commit. Workspace preserved at %s. Branch: %s Commit: %s\n", repositoryPath, t.WorkingBranch, sha)
		return result, fmt.Errorf("push branch: %w", err)
	}
	fmt.Fprintf(os.Stdout, "Pushed branch: %s\n", t.WorkingBranch)
	if existingPullRequestURL != "" {
		result.Status = "published"
		result.PullRequestURL = existingPullRequestURL
		fmt.Fprintf(os.Stdout, "Updated pull request branch: %s\n", existingPullRequestURL)
		return result, nil
	}
	pr, err := createPullRequest(ctx, cfg, t, sha, validationResults, summary)
	if err != nil {
		*cleanupWorkspace = false
		fmt.Fprintf(os.Stderr, "Pull request creation failed after push. Workspace preserved at %s. Branch: %s Commit: %s\n", repositoryPath, t.WorkingBranch, sha)
		return result, fmt.Errorf("create pull request: %w", err)
	}
	result.Status = "published"
	result.PullRequestURL = pr.URL
	fmt.Fprintf(os.Stdout, "Created pull request: %s\n", pr.URL)
	return result, nil
}

// reviewersOtherThan drops the pull request's author: Forgejo refuses to make
// the poster a reviewer, which would fail the whole publish.
func reviewersOtherThan(reviewers []string, author string) []string {
	kept := make([]string, 0, len(reviewers))
	for _, reviewer := range reviewers {
		if !strings.EqualFold(strings.TrimSpace(reviewer), author) {
			kept = append(kept, reviewer)
		}
	}
	return kept
}

func noMeaningfulChanges(summary gitpkg.ChangeSummary) bool {
	return summary.ChangedFileCount() == 0 && strings.TrimSpace(summary.DiffStat) == ""
}

func createPullRequest(ctx context.Context, cfg config.RunConfig, t taskpkg.Task, sha string, results []validation.Result, summary gitpkg.ChangeSummary) (forge.PullRequest, error) {
	repo, err := forge.ParseRepositoryURL(t.RepositoryURL)
	if err != nil {
		return forge.PullRequest{}, err
	}
	client, err := forge.NewForgejo(cfg.ForgejoURL, cfg.ForgejoToken, nil)
	if err != nil {
		return forge.PullRequest{}, err
	}
	user, err := client.AuthenticatedUser(ctx)
	if err != nil {
		return forge.PullRequest{}, fmt.Errorf("get pull request assignee: %w", err)
	}
	pr, err := client.CreatePullRequest(ctx, forge.CreatePullRequestRequest{
		Repository: repo,
		Title:      pullRequestTitle(t.Description),
		Body:       pullRequestBody(t, sha, summary, results),
		HeadBranch: t.WorkingBranch,
		BaseBranch: t.BaseBranch,
		Assignees:  []string{user.Username},
	})
	if err != nil {
		return forge.PullRequest{}, err
	}
	if err := client.RequestReviewers(ctx, forge.RequestReviewersRequest{Repository: repo, PRIndex: pr.Index, Reviewers: reviewersOtherThan(cfg.PRReviewers, user.Username)}); err != nil {
		return forge.PullRequest{}, err
	}
	return pr, nil
}
