// Package safefs reads and writes files inside a workspace that a sandbox
// shares. Code in the sandbox can replace any file or directory there with a
// link, so a plain os.WriteFile could overwrite a file of this host, or
// os.ReadFile copy one into the sandbox. These functions resolve every path
// with os.Root, which refuses to leave the workspace, links included.
package safefs

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// rel turns name, absolute or relative to base, into a path inside base.
func rel(base, name string) (string, error) {
	if filepath.IsAbs(name) {
		r, err := filepath.Rel(base, name)
		if err != nil {
			return "", err
		}
		name = r
	}
	name = filepath.Clean(name)
	if name == "." || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) || filepath.IsAbs(name) {
		return "", fmt.Errorf("%s is not inside %s", name, base)
	}
	return name, nil
}

func open(base, name string) (*os.Root, string, error) {
	path, err := rel(base, name)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, "", err
	}
	return root, path, nil
}

// ReadDir lists at most limit entries of name, a directory inside base, in no
// particular order, without following links out.
func ReadDir(base, name string, limit int) ([]fs.DirEntry, error) {
	root, path, err := open(base, name)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(limit)
	if errors.Is(err, io.EOF) {
		return nil, nil
	}
	return entries, err
}

// ReadFile reads name, a regular file inside base of at most limit bytes.
func ReadFile(base, name string, limit int64) ([]byte, error) {
	data, _, err := ReadFileInfo(base, name, limit)
	return data, err
}

// ReadFileInfo is ReadFile that also returns the file's information.
func ReadFileInfo(base, name string, limit int64) ([]byte, fs.FileInfo, error) {
	root, path, err := open(base, name)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	// O_NONBLOCK: a pipe in its place must not hang the server.
	file, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", name)
	}
	if info.Size() > limit {
		return nil, nil, fmt.Errorf("%s is larger than %d bytes", name, limit)
	}
	data, err := io.ReadAll(io.LimitReader(file, limit))
	return data, info, err
}

// MkdirAll creates the directory name inside base and any parents.
func MkdirAll(base, name string, perm fs.FileMode) error {
	root, path, err := open(base, name)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.MkdirAll(path, perm)
}

// WriteFile writes data to name inside base, creating its directory. It
// writes a new file and renames it into place, so a link at name is
// replaced, never followed.
func WriteFile(base, name string, data []byte, perm fs.FileMode) error {
	root, path, err := open(base, name)
	if err != nil {
		return err
	}
	defer root.Close()
	if dir := filepath.Dir(path); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return err
	}
	temp := path + ".anvil-" + hex.EncodeToString(suffix)
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = root.Remove(temp)
		return err
	}
	if err := root.Chmod(temp, perm); err != nil {
		_ = root.Remove(temp)
		return err
	}
	if err := root.Rename(temp, path); err != nil {
		_ = root.Remove(temp)
		return err
	}
	return nil
}

// Copy copies the tree at source, on this host, to dest inside base. Links
// in source are copied as links; nothing at dest is followed out of base.
func Copy(base, dest, source string) error {
	root, target, err := open(base, dest)
	if err != nil {
		return err
	}
	defer root.Close()
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		inner, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		to := filepath.Join(target, inner)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return root.MkdirAll(to, info.Mode().Perm()|0o700)
		case info.Mode()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return root.Symlink(link, to)
		case info.Mode().IsRegular():
			from, err := os.Open(path)
			if err != nil {
				return err
			}
			defer from.Close()
			file, err := root.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(file, from)
			return errors.Join(copyErr, file.Close())
		default:
			return nil
		}
	})
}

// RemoveAll removes name inside base and everything in it.
func RemoveAll(base, name string) error {
	root, path, err := open(base, name)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.RemoveAll(path)
}

// Rename moves from to to, both inside base.
func Rename(base, from, to string) error {
	root, fromPath, err := open(base, from)
	if err != nil {
		return err
	}
	defer root.Close()
	toPath, err := rel(base, to)
	if err != nil {
		return err
	}
	return root.Rename(fromPath, toPath)
}

// Workspace returns the workspace of path, a path inside its .git directory:
// everything before the first "/.git/". A path with no .git in it stays
// within its own directory.
func Workspace(path string) (string, error) {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s is not an absolute path", path)
	}
	marker := string(filepath.Separator) + ".git" + string(filepath.Separator)
	if i := strings.Index(path, marker); i > 0 {
		return path[:i], nil
	}
	return filepath.Dir(path), nil
}

// ReadGitFile is ReadFile for a path inside a workspace's .git directory.
func ReadGitFile(path string, limit int64) ([]byte, error) {
	data, _, err := ReadGitFileInfo(path, limit)
	return data, err
}

// ReadGitFileInfo is ReadFileInfo for a path inside a workspace's .git
// directory.
func ReadGitFileInfo(path string, limit int64) ([]byte, fs.FileInfo, error) {
	base, err := Workspace(path)
	if err != nil {
		return nil, nil, err
	}
	return ReadFileInfo(base, path, limit)
}

// WriteGitFile is WriteFile for a path inside a workspace's .git directory.
func WriteGitFile(path string, data []byte, perm fs.FileMode) error {
	base, err := Workspace(path)
	if err != nil {
		return err
	}
	return WriteFile(base, path, data, perm)
}

// MkdirGitAll is MkdirAll for a path inside a workspace's .git directory.
func MkdirGitAll(path string, perm fs.FileMode) error {
	base, err := Workspace(path)
	if err != nil {
		return err
	}
	return MkdirAll(base, path, perm)
}

// Stat returns information about name inside base, following links only
// while they stay inside it.
func Stat(base, name string) (fs.FileInfo, error) {
	root, path, err := open(base, name)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Stat(path)
}
