package task

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"time"
)

type Task struct {
	ID            string
	RepositoryURL string
	Description   string
	BaseBranch    string
	WorkingBranch string
	WorkspacePath string
	// Agent is the coding agent that runs the task: opencode or claude.
	Agent    string
	Template string
	Model    string
	// Effort is Claude Code\'s --effort level.
	Effort        string
	ExecutionMode string
	KeepSandbox   bool
	PublishPorts  []string
	Timeout       time.Duration
}

var safeIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func NewID() (string, error) {
	now := time.Now().UTC().Format("20060102-150405")
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	id := fmt.Sprintf("%s-%s", now, hex.EncodeToString(b))
	if !safeIDPattern.MatchString(id) {
		return "", fmt.Errorf("generated unsafe task id %q", id)
	}
	return id, nil
}

func WorkingBranch(taskID string) string {
	return "agent/" + taskID
}

func ValidID(id string) bool {
	return safeIDPattern.MatchString(id)
}
