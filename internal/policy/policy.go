package policy

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	gitpkg "anvil/internal/git"
)

const (
	DefaultMaxChangedFiles = 50
	DefaultMaxDiffBytes    = 500 * 1024
)

var ProhibitedPatterns = []string{
	".env",
	"*.pem",
	"*.key",
	"id_rsa",
	"id_ed25519",
	".forgejo/workflows/**",
	".github/workflows/**",
}

var GeneratedPatterns = []string{
	"__pycache__/**",
	"*.pyc",
	"*.pyo",
	".pytest_cache/**",
	".mypy_cache/**",
	".ruff_cache/**",
}

type Limits struct {
	MaxChangedFiles int
	MaxDiffBytes    int64
}

func DefaultLimits() Limits {
	return Limits{MaxChangedFiles: DefaultMaxChangedFiles, MaxDiffBytes: DefaultMaxDiffBytes}
}

func Enforce(repositoryPath string, summary gitpkg.ChangeSummary, limits Limits) error {
	paths := summary.Paths()
	if limits.MaxChangedFiles <= 0 {
		limits.MaxChangedFiles = DefaultMaxChangedFiles
	}
	if limits.MaxDiffBytes <= 0 {
		limits.MaxDiffBytes = DefaultMaxDiffBytes
	}
	if len(paths) > limits.MaxChangedFiles {
		return fmt.Errorf("changed file count %d exceeds limit %d", len(paths), limits.MaxChangedFiles)
	}
	for _, path := range paths {
		if IsProhibited(path) {
			return fmt.Errorf("prohibited path modified: %s", path)
		}
	}
	size, err := TotalDiffSize(repositoryPath, summary)
	if err != nil {
		return err
	}
	if size > limits.MaxDiffBytes {
		return fmt.Errorf("changed file size %d bytes exceeds limit %d bytes", size, limits.MaxDiffBytes)
	}
	return nil
}

func IsProhibited(path string) bool {
	path = filepath.ToSlash(path)
	base := filepath.Base(path)
	for _, pattern := range ProhibitedPatterns {
		if strings.HasSuffix(pattern, "/**") {
			prefix := strings.TrimSuffix(pattern, "**")
			if strings.HasPrefix(path, prefix) {
				return true
			}
			continue
		}
		if matched, _ := filepath.Match(pattern, path); matched {
			return true
		}
		if matched, _ := filepath.Match(pattern, base); matched {
			return true
		}
	}
	return false
}

func IsGenerated(path string) bool {
	path = filepath.ToSlash(path)
	for _, part := range strings.Split(path, "/") {
		switch part {
		case "__pycache__", ".pytest_cache", ".mypy_cache", ".ruff_cache", "node_modules", "dist", "build", "target":
			return true
		}
	}
	base := filepath.Base(path)
	return strings.HasSuffix(base, ".pyc") || strings.HasSuffix(base, ".pyo")
}

func TotalDiffSize(repositoryPath string, summary gitpkg.ChangeSummary) (int64, error) {
	cmd := exec.Command("git", "diff", "--binary")
	cmd.Dir = repositoryPath
	out, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("calculate tracked diff size: %w", err)
	}
	total := int64(len(out))
	for _, path := range summary.AddedUntracked {
		if IsGenerated(path) {
			continue
		}
		info, err := os.Stat(filepath.Join(repositoryPath, filepath.FromSlash(path)))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return 0, fmt.Errorf("stat changed file %s: %w", path, err)
		}
		if !info.IsDir() {
			total += info.Size()
		}
	}
	return total, nil
}
