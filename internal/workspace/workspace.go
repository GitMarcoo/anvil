package workspace

import (
	"fmt"
	"os"
	"path/filepath"

	"anvil/internal/task"
)

type Manager struct {
	root string
}

func NewManager(root string) *Manager {
	return &Manager{root: root}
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
