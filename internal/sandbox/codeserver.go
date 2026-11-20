package sandbox

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// code-server used to be downloaded from GitHub and unpacked inside every
// sandbox the first time its editor opened, which took minutes on a small host.
// Anvil now keeps one unpacked copy per host and copies it into a workspace in
// seconds; the sandbox's editor command finds it there and skips the download.

const maxCodeServerArchive = 600 << 20

var codeServerMu sync.Mutex

func codeServerArch() (string, error) {
	switch runtime.GOARCH {
	case "amd64":
		return "amd64", nil
	case "arm64":
		return "arm64", nil
	default:
		return "", fmt.Errorf("unsupported architecture %s for code-server", runtime.GOARCH)
	}
}

func codeServerCacheDir() (string, error) {
	arch, err := codeServerArch()
	if err != nil {
		return "", err
	}
	base := strings.TrimSpace(os.Getenv("ANVIL_CACHE_DIR"))
	if base == "" {
		userCache, err := os.UserCacheDir()
		if err != nil {
			return "", fmt.Errorf("find cache directory: %w", err)
		}
		base = filepath.Join(userCache, "anvil")
	}
	return filepath.Join(base, "code-server-"+codeServerVersion+"-linux-"+arch), nil
}

func codeServerURL() (string, error) {
	arch, err := codeServerArch()
	if err != nil {
		return "", err
	}
	return "https://github.com/coder/code-server/releases/download/v" + codeServerVersion + "/code-server-" + codeServerVersion + "-linux-" + arch + ".tar.gz", nil
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

// EnsureCodeServer downloads and unpacks code-server into the host cache once
// and returns its directory.
func EnsureCodeServer(ctx context.Context) (string, error) {
	codeServerMu.Lock()
	defer codeServerMu.Unlock()
	dir, err := codeServerCacheDir()
	if err != nil {
		return "", err
	}
	if isExecutable(filepath.Join(dir, "bin", "code-server")) {
		return dir, nil
	}
	url, err := codeServerURL()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", fmt.Errorf("create code-server cache: %w", err)
	}
	staging, err := os.MkdirTemp(filepath.Dir(dir), ".code-server-download-")
	if err != nil {
		return "", fmt.Errorf("create code-server staging directory: %w", err)
	}
	defer os.RemoveAll(staging)

	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("download code-server: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download code-server: %s", resp.Status)
	}
	if err := extractCodeServer(io.LimitReader(resp.Body, maxCodeServerArchive), staging); err != nil {
		return "", err
	}
	if !isExecutable(filepath.Join(staging, "bin", "code-server")) {
		return "", fmt.Errorf("code-server archive has no bin/code-server")
	}
	_ = os.RemoveAll(dir)
	if err := os.Rename(staging, dir); err != nil {
		return "", fmt.Errorf("install code-server cache: %w", err)
	}
	return dir, nil
}

// extractCodeServer unpacks a release archive into dest, dropping its top-level
// directory. Entries that would escape dest are rejected.
func extractCodeServer(archive io.Reader, dest string) error {
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return fmt.Errorf("read code-server archive: %w", err)
	}
	defer gz.Close()
	root := filepath.Clean(dest) + string(os.PathSeparator)
	inside := func(path string) bool { return strings.HasPrefix(filepath.Clean(path)+string(os.PathSeparator), root) }
	reader := tar.NewReader(gz)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read code-server archive: %w", err)
		}
		_, name, _ := strings.Cut(strings.TrimPrefix(header.Name, "./"), "/")
		if name == "" {
			continue
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		if !inside(target) {
			return fmt.Errorf("code-server archive entry escapes destination: %s", header.Name)
		}
		mode := fs.FileMode(header.Mode).Perm()
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, mode|0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode|0o600)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(file, reader)
			closeErr := file.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		case tar.TypeSymlink:
			if filepath.IsAbs(header.Linkname) || !inside(filepath.Join(filepath.Dir(target), header.Linkname)) {
				return fmt.Errorf("code-server archive link escapes destination: %s", header.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(header.Linkname, target); err != nil {
				return err
			}
		case tar.TypeLink:
			_, linkName, _ := strings.Cut(strings.TrimPrefix(header.Linkname, "./"), "/")
			source := filepath.Join(dest, filepath.FromSlash(linkName))
			if linkName == "" || !inside(source) {
				return fmt.Errorf("code-server archive link escapes destination: %s", header.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Link(source, target); err != nil {
				return err
			}
		}
	}
}

// InstallCodeServer copies the cached code-server into the workspace, where
// the sandbox's editor command looks for it.
func InstallCodeServer(ctx context.Context, workspacePath string) error {
	target := filepath.Join(workspacePath, ".git", "anvil-vscode", "code-server")
	if isExecutable(filepath.Join(target, "bin", "code-server")) {
		return nil
	}
	source, err := EnsureCodeServer(ctx)
	if err != nil {
		return err
	}
	staging := target + ".installing"
	_ = os.RemoveAll(staging)
	if err := copyTree(source, staging); err != nil {
		_ = os.RemoveAll(staging)
		return fmt.Errorf("copy code-server into workspace: %w", err)
	}
	_ = os.RemoveAll(target)
	if err := os.Rename(staging, target); err != nil {
		_ = os.RemoveAll(staging)
		return fmt.Errorf("install code-server into workspace: %w", err)
	}
	return nil
}

// copyTree copies files, directories and symlinks. It copies rather than hard
// links so a sandbox cannot modify the shared cache through its workspace.
func copyTree(source, dest string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dest, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case info.Mode().IsRegular():
			return copyFile(path, target, info.Mode().Perm())
		default:
			return nil
		}
	})
}

func copyFile(source, dest string, mode fs.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
