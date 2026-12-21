package server

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"anvil/internal/sandbox"
)

// codexPairScript makes sure Codex remote control is running in the sandbox,
// then prints a short-lived pairing code for the ChatGPT app.
const codexPairScript = `if ! codex remote-control --help >/dev/null 2>&1; then echo "anvil: codex has no remote-control command" >&2; exit 3; fi; ` +
	`codex app-server daemon enable-remote-control >/dev/null 2>&1; codex remote-control start >/dev/null 2>&1; ` +
	`exec codex remote-control pair`

var codexPairCodePattern = regexp.MustCompile(`(?i)\b(?:manual[ _]?pairing[ _]?code|pairing[ _]?code|code)\b["']?\s*[:=]\s*["']?([A-Z0-9][A-Z0-9-]{3,})`)

type codexPairResponse struct {
	Code   string `json:"code,omitempty"`
	Output string `json:"output"`
}

func (s *Server) codexRunner() sandbox.CommandRunner {
	if s.codexCommand != nil {
		return s.codexCommand
	}
	return sandbox.RunCLI
}

// pairCodexRemote returns a pairing code that connects the ChatGPT app's
// Remote to Codex in this workspace's sandbox.
func (s *Server) pairCodexRemote(w http.ResponseWriter, r *http.Request) {
	session := s.sessionSnapshot(r.PathValue("id"))
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if session.Status != "running" {
		writeError(w, http.StatusConflict, "start the workspace first")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	output, err := s.codexRunner()(ctx, "exec", sandboxNameFor(session), "--", "sh", "-lc", codexPairScript)
	text := strings.TrimSpace(stripSBXTerminalNoise(string(output)))
	if err != nil {
		writeError(w, http.StatusBadGateway, codexPairError(text))
		return
	}
	writeJSON(w, http.StatusOK, codexPairResponse{Code: parseCodexPairCode(text), Output: text})
}

// parseCodexPairCode finds the pairing code in `codex remote-control pair`
// output, which is JSON in some versions and text in others.
func parseCodexPairCode(output string) string {
	var fields map[string]any
	if json.Unmarshal([]byte(output), &fields) == nil {
		for _, key := range []string{"manualPairingCode", "pairingCode", "code"} {
			if code, ok := fields[key].(string); ok && code != "" {
				return code
			}
		}
	}
	if match := codexPairCodePattern.FindStringSubmatch(output); match != nil {
		return match[1]
	}
	return ""
}

func codexPairError(output string) string {
	lower := strings.ToLower(output)
	switch {
	case strings.Contains(lower, "anvil: codex has no remote-control command"), strings.Contains(lower, "not found"):
		return "This sandbox's Codex has no remote control. Update it in the terminal with `npm install -g @openai/codex@latest`, then try again."
	case strings.Contains(lower, "login"), strings.Contains(lower, "sign in"), strings.Contains(lower, "unauthorized"), strings.Contains(lower, "api key"):
		return "Codex isn't signed in with ChatGPT. Run `codex login --device-auth` in the terminal (an API key can't use remote control), then try again."
	case output == "":
		return "Codex could not start remote control."
	}
	return "Codex could not start remote control: " + output
}

// codexLoginTimeout is how long a device-code sign-in waits for the user;
// Codex's codes expire after 15 minutes.
const codexLoginTimeout = 16 * time.Minute

var (
	ansiPattern          = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]|\x1b\][^\x07]*\x07`)
	codexLoginURLPattern = regexp.MustCompile(`https://\S+`)
	// One-time codes look like ABCD-EFGH or ABCD-12345.
	codexLoginCodePattern = regexp.MustCompile(`\b[A-Z0-9]{4,}-[A-Z0-9]{4,}\b`)
)

// codexLogin is a `codex login --device-auth` running in a sandbox while it
// waits for the user to enter the code.
type codexLogin struct {
	cancel context.CancelFunc
	ready  chan struct{}

	mu     sync.Mutex
	url    string
	code   string
	output strings.Builder
	done   bool
	err    error
}

func (l *codexLogin) snapshot() (url, code string, done bool, err error, output string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.url, l.code, l.done, l.err, strings.TrimSpace(l.output.String())
}

type codexLoginResponse struct {
	// State is chatgpt, api-key, signed-out, pending (waiting for the code to
	// be entered) or unknown.
	State  string `json:"state"`
	URL    string `json:"url,omitempty"`
	Code   string `json:"code,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func (s *Server) codexLoginCommand(ctx context.Context, sandboxName string) *exec.Cmd {
	if s.codexLoginExec != nil {
		return s.codexLoginExec(ctx, sandboxName)
	}
	command := exec.CommandContext(ctx, "sbx", "exec", sandboxName, "--", "sh", "-lc", "exec codex login --device-auth")
	command.Env = os.Environ()
	command.WaitDelay = time.Second
	return command
}

// startCodexLogin signs Codex in the workspace's sandbox in with ChatGPT using
// a device code, so no browser callback has to reach the sandbox. It returns
// the link and one-time code; the login finishes in the background once the
// user enters the code, and getCodexLogin reports it.
func (s *Server) startCodexLogin(w http.ResponseWriter, r *http.Request) {
	session := s.sessionSnapshot(r.PathValue("id"))
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if session.Status != "running" {
		writeError(w, http.StatusConflict, "start the workspace first")
		return
	}
	login := &codexLogin{ready: make(chan struct{})}
	if existing, loaded := s.codexLogins.LoadOrStore(session.ID, login); loaded {
		login = existing.(*codexLogin)
		if _, _, done, _, _ := login.snapshot(); done {
			s.codexLogins.CompareAndDelete(session.ID, login)
			login = &codexLogin{ready: make(chan struct{})}
			if existing, loaded := s.codexLogins.LoadOrStore(session.ID, login); loaded {
				login = existing.(*codexLogin)
			} else {
				s.runCodexLogin(session, login)
			}
		}
	} else {
		s.runCodexLogin(session, login)
	}
	select {
	case <-login.ready:
	case <-time.After(45 * time.Second):
	case <-r.Context().Done():
		return
	}
	url, code, done, err, output := login.snapshot()
	switch {
	case url != "" && code != "" && !done:
		writeJSON(w, http.StatusOK, codexLoginResponse{State: "pending", URL: url, Code: code})
	case done && err == nil:
		writeJSON(w, http.StatusOK, codexLoginResponse{State: "chatgpt"})
	default:
		writeError(w, http.StatusBadGateway, codexLoginError(output))
	}
}

func (s *Server) runCodexLogin(session *Session, login *codexLogin) {
	ctx, cancel := context.WithTimeout(context.Background(), codexLoginTimeout)
	login.mu.Lock()
	login.cancel = cancel
	login.mu.Unlock()
	command := s.codexLoginCommand(ctx, sandboxNameFor(session))
	reader, writer := io.Pipe()
	command.Stdout, command.Stderr = writer, writer
	var readyOnce sync.Once
	markReady := func() { readyOnce.Do(func() { close(login.ready) }) }
	finish := func(err error) {
		login.mu.Lock()
		login.done, login.err = true, err
		login.mu.Unlock()
		markReady()
		cancel()
	}
	if err := command.Start(); err != nil {
		finish(err)
		return
	}
	// finish waits for every line to be read, so a codex that exits at once
	// still reports why.
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		scanner := bufio.NewScanner(reader)
		for scanner.Scan() {
			line := strings.TrimSpace(ansiPattern.ReplaceAllString(stripSBXTerminalNoise(scanner.Text()), ""))
			login.mu.Lock()
			if login.output.Len() < 16*1024 {
				login.output.WriteString(line + "\n")
			}
			if login.url == "" {
				login.url = strings.TrimRight(codexLoginURLPattern.FindString(line), ".,)")
			}
			if login.code == "" && !strings.Contains(line, "http") {
				login.code = codexLoginCodePattern.FindString(line)
			}
			ready := login.url != "" && login.code != ""
			login.mu.Unlock()
			if ready {
				markReady()
			}
		}
		_, _ = io.Copy(io.Discard, reader)
	}()
	go func() {
		err := command.Wait()
		_ = writer.Close()
		<-scanned
		finish(err)
	}()
}

// getCodexLogin reports how Codex in the workspace's sandbox is signed in, or
// the pending device-code sign-in.
func (s *Server) getCodexLogin(w http.ResponseWriter, r *http.Request) {
	session := s.sessionSnapshot(r.PathValue("id"))
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if value, ok := s.codexLogins.Load(session.ID); ok {
		url, code, done, err, output := value.(*codexLogin).snapshot()
		if !done {
			writeJSON(w, http.StatusOK, codexLoginResponse{State: "pending", URL: url, Code: code})
			return
		}
		s.codexLogins.CompareAndDelete(session.ID, value)
		if err != nil {
			writeJSON(w, http.StatusOK, codexLoginResponse{State: "signed-out", Detail: codexLoginError(output)})
			return
		}
	}
	if session.Status != "running" {
		writeJSON(w, http.StatusOK, codexLoginResponse{State: "unknown", Detail: "start the workspace first"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	output, _ := s.codexRunner()(ctx, "exec", sandboxNameFor(session), "--", "sh", "-lc", "codex login status 2>&1")
	writeJSON(w, http.StatusOK, codexLoginResponse{State: parseCodexLoginStatus(string(output))})
}

// parseCodexLoginStatus reads `codex login status`, which prints "Logged in
// using ChatGPT", "Logged in using an API key - sk-…" or "Not logged in". The
// key is never passed on.
func parseCodexLoginStatus(output string) string {
	lower := strings.ToLower(output)
	switch {
	case strings.Contains(lower, "not logged in"):
		return "signed-out"
	case strings.Contains(lower, "logged in") && strings.Contains(lower, "chatgpt"):
		return "chatgpt"
	case strings.Contains(lower, "logged in") && strings.Contains(lower, "api key"):
		return "api-key"
	}
	return "unknown"
}

func codexLoginError(output string) string {
	lower := strings.ToLower(output)
	switch {
	case strings.Contains(lower, "device") && (strings.Contains(lower, "not enabled") || strings.Contains(lower, "disabled") || strings.Contains(lower, "not allowed")):
		return "Device code sign-in is turned off for your ChatGPT account. Turn it on in ChatGPT → Settings → Security (or ask your workspace admin), then try again."
	case strings.Contains(lower, "unexpected argument") || strings.Contains(lower, "unrecognized"):
		return "This sandbox's Codex is too old for device code sign-in. Update it in the terminal with `npm install -g @openai/codex@latest`, then try again."
	case output == "":
		return "Codex did not start the sign-in."
	}
	return "Codex sign-in failed: " + output
}

// restartCodex ends the Codex terminal so the next connection starts it again,
// for example to use a sign-in made after it started. The tmux session in the
// sandbox is ended too, or the next connection would reattach to it.
func (s *Server) restartCodex(w http.ResponseWriter, r *http.Request) {
	session := s.sessionSnapshot(r.PathValue("id"))
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if session.Status != "running" {
		writeError(w, http.StatusConflict, "start the workspace first")
		return
	}
	key, kind := terminalKey(session.ID, false), "agent"
	if threadID := r.URL.Query().Get("thread"); threadID != "" {
		if validThreadID(threadID) != nil {
			writeError(w, http.StatusBadRequest, "invalid session")
			return
		}
		key, kind = threadTerminalKey(session.ID, false, threadID), "agent-"+threadID
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	_, _ = s.codexRunner()(ctx, "exec", sandboxNameFor(session), "--", "sh", "-c", "tmux -L anvil kill-session -t "+terminalShellQuote(kind)+" 2>/dev/null; true")
	s.terminalsMu.Lock()
	process := s.terminals[key]
	delete(s.terminals, key)
	s.terminalsMu.Unlock()
	if process != nil {
		process.kill()
	}
	w.WriteHeader(http.StatusNoContent)
}

// cancelCodexLogin stops a pending sign-in, for example when the sandbox stops.
func (s *Server) cancelCodexLogin(id string) {
	if value, ok := s.codexLogins.LoadAndDelete(id); ok {
		login := value.(*codexLogin)
		login.mu.Lock()
		cancel := login.cancel
		login.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}
}
