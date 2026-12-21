package git

import (
	"context"
	"fmt"
	"os"
	"os/exec"
)

// Credentials make host-side git commands use a user's git host token instead
// of the server's SSH access. Rewrites map clone URL prefixes (such as
// "ssh://git@git.example.com/") onto BaseURL, and Header authenticates
// requests to it. Both travel as GIT_CONFIG_* environment variables, so
// nothing is written to the repository's config.
type Credentials struct {
	BaseURL  string
	Rewrites []string
	Header   string
	// DenyServerAccess makes git refuse the server's own SSH access, for
	// accounts that must use their own connection.
	DenyServerAccess bool
}

type credentialsKey struct{}

func WithCredentials(ctx context.Context, creds *Credentials) context.Context {
	if creds == nil {
		return ctx
	}
	return context.WithValue(ctx, credentialsKey{}, creds)
}

func credentialsFrom(ctx context.Context) *Credentials {
	creds, _ := ctx.Value(credentialsKey{}).(*Credentials)
	return creds
}

// DeniesServerAccess reports whether git commands run with ctx refuse the
// server's own SSH access.
func DeniesServerAccess(ctx context.Context) bool {
	creds := credentialsFrom(ctx)
	return creds != nil && creds.DenyServerAccess
}

// applyCredentials adds the context's credentials to a git command.
func applyCredentials(ctx context.Context, cmd *exec.Cmd) {
	creds := credentialsFrom(ctx)
	if creds == nil {
		return
	}
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	if creds.DenyServerAccess {
		cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", `GIT_SSH_COMMAND=sh -c 'echo "Anvil: connect your git host under Settings → Keys & connections" >&2; exit 1'`)
	}
	if creds.BaseURL == "" {
		return
	}
	var pairs [][2]string
	for _, from := range creds.Rewrites {
		pairs = append(pairs, [2]string{"url." + creds.BaseURL + ".insteadOf", from})
	}
	if creds.Header != "" {
		pairs = append(pairs, [2]string{"http." + creds.BaseURL + ".extraHeader", creds.Header})
	}
	cmd.Env = append(cmd.Env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(pairs)), "GIT_TERMINAL_PROMPT=0")
	for i, pair := range pairs {
		cmd.Env = append(cmd.Env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, pair[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, pair[1]))
	}
}
