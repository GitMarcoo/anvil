package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"anvil/internal/task"
)

type Manager struct {
	root string
}

const AgentInstructionsFilename = "ANVIL_AGENT_INSTRUCTIONS.md"

const agentAPIRequestsInstructions = `When you add or change HTTP APIs, create or update .anvil/api-requests.json with useful requests the user can run from Anvil's API tab. Use a JSON object with version set to 1 and a requests array. Each request has a descriptive name, an HTTP method, a relative path starting with /, optional string headers, and an optional JSON body. Use example data and no real credentials. Keep names and request bodies aligned with the implemented API.`

const agentMergeRequestInstructions = `When preparing code changes that may be published, keep .git/ANVIL_MERGE_REQUEST.md updated with concise ## Why, ## What Was Implemented, and ## Validation sections. Describe only changes present on the current branch and validation actually run.`

const agentInstructions = `# Anvil sandbox preview

When this repository contains a runnable web app, start or refresh its development server after making changes so the Anvil Preview panel can show it. Inspect the repository's scripts and use its existing package manager and start command.

The Anvil preview proxy only detects these sandbox ports: 5173, 3000, 4173, 8080, and 8000. The server must bind to 0.0.0.0, not localhost or 127.0.0.1. Prefer 5173 for Vite and 3000 for Next.js when available.

Examples:
- Vite: npm run dev -- --host 0.0.0.0 --port 5173
- Next.js: npm run dev -- --hostname 0.0.0.0 --port 3000
- Static files: python3 -m http.server 8000 --bind 0.0.0.0

Keep the server running in the sandbox after starting it. If the command shell exits, launch it detached and log output to /tmp/anvil-preview.log. Verify it responds from inside the sandbox with curl against 127.0.0.1 on the chosen port, then tell the user which port is being previewed. Do not start a server if the repository has no runnable app or the task does not call for one.
` + "\n\n" + agentAPIRequestsInstructions + "\n\n" + agentMergeRequestInstructions + "\n"

func NewManager(root string) *Manager {
	return &Manager{root: root}
}

func EnsureAgentInstructions(workspacePath string) error {
	path := filepath.Join(workspacePath, ".git", AgentInstructionsFilename)
	content, err := os.ReadFile(path)
	if err == nil {
		updated := string(content)
		for _, item := range []struct{ marker, instruction string }{
			{marker: ".anvil/api-requests.json", instruction: agentAPIRequestsInstructions},
			{marker: ".git/ANVIL_MERGE_REQUEST.md", instruction: agentMergeRequestInstructions},
		} {
			if !strings.Contains(updated, item.marker) {
				updated = strings.TrimRight(updated, "\n") + "\n\n" + item.instruction + "\n"
			}
		}
		if updated == string(content) {
			return nil
		}
		if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
			return fmt.Errorf("update agent instructions: %w", err)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("check agent instructions: %w", err)
	}
	if err := os.WriteFile(path, []byte(agentInstructions), 0o644); err != nil {
		return fmt.Errorf("write agent instructions: %w", err)
	}
	return nil
}

func (m *Manager) Create(taskID string) (string, error) {
	if !task.ValidID(taskID) {
		return "", fmt.Errorf("unsafe task id %q", taskID)
	}
	root := m.root
	if root == "" {
		root = os.TempDir()
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return "", fmt.Errorf("create workspace root: %w", err)
	}
	path := filepath.Join(root, "anvil-"+taskID)
	if err := os.Mkdir(path, 0o700); err != nil {
		return "", fmt.Errorf("create task workspace: %w", err)
	}
	return path, nil
}

func (m *Manager) Remove(path string) error {
	return os.RemoveAll(path)
}

func RepositoryPath(workspacePath string) string {
	return filepath.Join(workspacePath, "repo")
}

func OpenCodeDataHome(workspacePath string) string {
	return filepath.Join(workspacePath, ".git", "anvil-opencode-data")
}
