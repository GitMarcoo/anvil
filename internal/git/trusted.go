package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"anvil/internal/safefs"
)

// The workspace's .git directory is mounted into the sandbox, so code running
// there can change anything in it: its config (core.fsmonitor, filter and diff
// drivers, core.sshCommand, remote.*.receivepack, include.path, ...), its
// hooks, and links in place of its directories. Git has no switch to ignore a
// repository's own config, so when Anvil runs git on this host it points git
// at a trusted copy instead: a private directory holding a config made only of
// the settings below and an empty hooks directory, with links to the
// repository's objects, refs and logs, which git only reads and writes as data.
// The real .git stays the git directory, so HEAD, the index and worktree paths
// are exactly as the sandbox sees them.

// allowLocalRemotes lets tests push to and fetch from a repository on disk.
// Anvil itself only uses https and ssh remotes; a remote that is a local path
// would make git run receive-pack in that repository, with its hooks.
var allowLocalRemotes = false

// dataEntries are the parts of the common git directory that hold data. They
// are linked into the trusted directory when present.
var dataEntries = []string{"objects", "refs", "logs", "packed-refs", "worktrees", "shallow", "reftable"}

// maxConfigSize bounds what Anvil reads from a repository's config.
const maxConfigSize = 1 << 20

// trustedGit describes how to run git safely in one repository or worktree.
type trustedGit struct {
	env     []string
	cleanup func()
	// shadow is the trusted directory and commonDir the real one.
	shadow, commonDir string
}

// prepareTrusted sets up the trusted git directory for dir, a repository
// root or a linked worktree inside one.
func prepareTrusted(dir string) (trustedGit, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return trustedGit{}, err
	}
	gitDir, commonDir, err := locateGitDir(dir)
	if err != nil {
		return trustedGit{}, err
	}
	shadow, err := os.MkdirTemp("", "anvil-git-")
	if err != nil {
		return trustedGit{}, fmt.Errorf("create trusted git directory: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(shadow) }
	if err := fillTrusted(shadow, commonDir); err != nil {
		cleanup()
		return trustedGit{}, err
	}
	env := []string{
		"GIT_DIR=" + gitDir,
		"GIT_WORK_TREE=" + dir,
		"GIT_COMMON_DIR=" + shadow,
		"GIT_TERMINAL_PROMPT=0",
		// Sandbox-written attributes can name a filter or diff driver; with no
		// driver defined in the trusted config they do nothing, and no
		// external diff, pager or editor is used.
		"GIT_EXTERNAL_DIFF=",
		"GIT_PAGER=cat",
		"GIT_EDITOR=true",
	}
	return trustedGit{env: env, cleanup: cleanup, shadow: shadow, commonDir: commonDir}, nil
}

// repairWorktreeLinks points worktrees back at the real repository. Git
// before 2.48 or so writes the resolved common directory into a new
// worktree's .git file, which here is the trusted directory, gone once the
// command has finished.
func repairWorktreeLinks(shadow, commonDir string) error {
	entries, err := os.ReadDir(filepath.Join(commonDir, "worktrees"))
	if err != nil {
		return nil
	}
	shadowPrefix := "gitdir: " + shadow + string(filepath.Separator)
	if real, err := filepath.EvalSymlinks(shadow); err == nil {
		shadowPrefix = "gitdir: " + real + string(filepath.Separator)
	}
	repository := filepath.Dir(commonDir)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pointer, err := readRegular(filepath.Join(commonDir, "worktrees", entry.Name(), "gitdir"), 4096)
		if err != nil {
			continue
		}
		dotGit := strings.TrimSpace(string(pointer))
		if !filepath.IsAbs(dotGit) || filepath.Base(dotGit) != ".git" || !strings.HasPrefix(dotGit, repository+string(filepath.Separator)) {
			continue
		}
		current, err := safefs.ReadFile(repository, dotGit, 4096)
		if err != nil || !strings.HasPrefix(strings.TrimSpace(string(current)), shadowPrefix) {
			continue
		}
		line := "gitdir: " + filepath.Join(commonDir, "worktrees", entry.Name()) + "\n"
		if err := safefs.WriteFile(repository, dotGit, []byte(line), 0o644); err != nil {
			return fmt.Errorf("repair worktree %s: %w", entry.Name(), err)
		}
	}
	return nil
}

// locateGitDir returns the git directory of dir and the common directory it
// shares. A worktree's .git file is written by the sandbox too, so it must
// point at a worktree of a repository that contains dir.
func locateGitDir(dir string) (string, string, error) {
	dotGit := filepath.Join(dir, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil {
		return "", "", fmt.Errorf("not a git repository: %s", dir)
	}
	if info.IsDir() {
		return dotGit, dotGit, nil
	}
	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("%s is a link; Anvil does not follow links in .git", dotGit)
	}
	data, err := readRegular(dotGit, 4096)
	if err != nil {
		return "", "", err
	}
	target, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir: ")
	if !ok || !filepath.IsAbs(target) || filepath.Clean(target) != target {
		return "", "", fmt.Errorf("%s does not name a worktree", dotGit)
	}
	common := filepath.Dir(filepath.Dir(target))
	if filepath.Base(filepath.Dir(target)) != "worktrees" || filepath.Base(common) != ".git" ||
		!strings.HasPrefix(dir, filepath.Dir(common)+string(filepath.Separator)) {
		return "", "", fmt.Errorf("%s points outside its repository", dotGit)
	}
	for _, path := range []string{common, filepath.Dir(target), target} {
		if info, err := os.Lstat(path); err != nil || !info.IsDir() {
			return "", "", fmt.Errorf("%s is not a directory", path)
		}
	}
	return target, common, nil
}

// fillTrusted writes the trusted config and links the repository's data.
func fillTrusted(shadow, commonDir string) error {
	for _, name := range dataEntries {
		path := filepath.Join(commonDir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			if name == "logs" || name == "worktrees" {
				if err := os.Mkdir(path, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
					return err
				}
			} else {
				continue
			}
		} else if err != nil {
			return err
		} else if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a link; Anvil does not follow links in .git", path)
		}
		if err := os.Symlink(path, filepath.Join(shadow, name)); err != nil {
			return err
		}
	}
	for _, name := range []string{"hooks", "info"} {
		if err := os.Mkdir(filepath.Join(shadow, name), 0o700); err != nil {
			return err
		}
	}
	// Ignore patterns are only data, and leaving them out would make ignored
	// files look new.
	if exclude, err := readRegular(filepath.Join(commonDir, "info", "exclude"), maxConfigSize); err == nil {
		if err := os.WriteFile(filepath.Join(shadow, "info", "exclude"), exclude, 0o600); err != nil {
			return err
		}
	}
	config, err := trustedConfig(shadow, filepath.Join(commonDir, "config"))
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(shadow, "config"), []byte(config), 0o600)
}

// trustedConfig keeps the settings of the repository's config that describe
// its format, remotes and branches, and adds Anvil's own.
func trustedConfig(shadow, path string) (string, error) {
	data, err := readRegular(path, maxConfigSize)
	if err != nil {
		return "", fmt.Errorf("read repository config: %w", err)
	}
	copyPath := filepath.Join(shadow, "repository-config")
	if err := os.WriteFile(copyPath, data, 0o600); err != nil {
		return "", err
	}
	defer os.Remove(copyPath)
	// git config --file reads only that file (and not its includes).
	cmd := exec.Command("git", "config", "--file", copyPath, "--null", "--list")
	cmd.Dir = shadow
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CEILING_DIRECTORIES="+filepath.Dir(shadow))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("read repository config: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return renderConfig(parseConfigList(out)), nil
}

type configEntry struct{ section, subsection, name, value string }

func parseConfigList(out []byte) []configEntry {
	var entries []configEntry
	for _, item := range bytes.Split(out, []byte{0}) {
		key, value, _ := strings.Cut(string(item), "\n")
		first, last := strings.Index(key, "."), strings.LastIndex(key, ".")
		if first <= 0 || last == len(key)-1 {
			continue
		}
		entry := configEntry{section: key[:first], name: key[last+1:], value: value}
		if last > first {
			entry.subsection = key[first+1 : last]
		}
		if allowedConfig(entry) && plainConfigText(entry.value) && !strings.ContainsAny(entry.subsection, "\n\x00") {
			entries = append(entries, entry)
		}
	}
	return entries
}

// allowedConfig lists the repository settings Anvil keeps. None of them runs
// a program.
func allowedConfig(e configEntry) bool {
	switch e.section {
	case "core":
		switch e.name {
		case "repositoryformatversion", "filemode", "logallrefupdates", "ignorecase", "precomposeunicode", "symlinks", "autocrlf", "eol", "safecrlf":
			return e.subsection == ""
		}
	case "extensions":
		return e.subsection == "" && (e.name == "objectformat" || e.name == "refstorage")
	case "remote":
		return e.subsection != "" && (e.name == "url" || e.name == "pushurl" || e.name == "fetch")
	case "branch":
		return e.subsection != "" && (e.name == "remote" || e.name == "merge")
	case "user":
		return e.subsection == "" && (e.name == "name" || e.name == "email")
	}
	return false
}

func renderConfig(entries []configEntry) string {
	var b strings.Builder
	header := ""
	for _, e := range entries {
		h := "[" + e.section + "]"
		if e.subsection != "" {
			h = "[" + e.section + " " + quoteConfig(e.subsection) + "]"
		}
		if h != header {
			b.WriteString(h + "\n")
			header = h
		}
		b.WriteString("\t" + e.name + " = " + quoteConfig(e.value) + "\n")
	}
	b.WriteString("[core]\n\tfsmonitor = false\n\thooksPath = /dev/null\n")
	b.WriteString("[gc]\n\tauto = 0\n[maintenance]\n\tauto = false\n")
	if allowLocalRemotes {
		b.WriteString("[protocol \"file\"]\n\tallow = always\n")
	} else {
		b.WriteString("[protocol]\n\tallow = never\n[protocol \"https\"]\n\tallow = always\n[protocol \"http\"]\n\tallow = always\n[protocol \"ssh\"]\n\tallow = always\n")
	}
	return b.String()
}

// quoteConfig writes value as a quoted git config string.
func quoteConfig(value string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`).Replace(value) + `"`
}

// plainConfigText reports whether value has no control characters other
// than tab and newline, which quoteConfig writes as escapes.
func plainConfigText(value string) bool {
	for _, r := range value {
		if r < 0x20 && r != '\t' && r != '\n' || r == 0x7f {
			return false
		}
	}
	return true
}

// readRegular reads a regular file without following a link at its end or
// blocking on a pipe.
func readRegular(path string, limit int64) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return io.ReadAll(io.LimitReader(file, limit))
}

// command builds git with args to run in dir, a repository or worktree, with
// the trusted directory. The returned function removes it.
func command(ctx context.Context, dir string, args ...string) (*exec.Cmd, func(), error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = os.Environ()
	if dir == "" {
		return cmd, func() {}, nil
	}
	trusted, err := prepareTrusted(dir)
	if err != nil {
		return nil, nil, err
	}
	cmd.Dir = dir
	cmd.Env = append(cmd.Env, trusted.env...)
	cleanup := trusted.cleanup
	if len(args) > 0 && args[0] == "worktree" {
		cleanup = func() {
			_ = repairWorktreeLinks(trusted.shadow, trusted.commonDir)
			trusted.cleanup()
		}
	}
	return cmd, cleanup, nil
}

// Output runs git with args in dir, a repository or worktree the sandbox can
// write to, without trusting anything in its .git directory. It returns the
// combined output.
func Output(ctx context.Context, dir string, args ...string) (string, error) {
	cmd, cleanup, err := command(ctx, dir, args...)
	if err != nil {
		return "", err
	}
	defer cleanup()
	applyCredentials(ctx, cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
