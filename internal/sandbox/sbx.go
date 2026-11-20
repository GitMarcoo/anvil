package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"anvil/internal/workspace"
)

const sbxOpenCodeAgent = "opencode"

const VSCodePort = "13337"

const publishedPortWait = 60 * time.Second
const publishedPortPollInterval = 500 * time.Millisecond
const publishedPortMaxPollInterval = 4 * time.Second

type SBX struct {
	stdout io.Writer
	stderr io.Writer
}

func NewSBX(stdout, stderr io.Writer) *SBX {
	return &SBX{stdout: stdout, stderr: stderr}
}

func (s *SBX) Run(ctx context.Context, spec Spec) error {
	if spec.Timeout <= 0 {
		return fmt.Errorf("sandbox timeout must be greater than zero")
	}
	runCtx, cancel := context.WithTimeout(ctx, spec.Timeout)
	defer cancel()

	name := Name(spec.ID)
	if !spec.KeepSandbox {
		defer s.remove(name)
	}

	err := s.runCreate(runCtx, name, spec)
	if err == nil {
		execCmd := exec.CommandContext(runCtx, "sbx", buildSBXExecArgs(name, spec)...)
		execCmd.Stdout = s.stdout
		execCmd.Stderr = s.stderr
		execCmd.Env = os.Environ()
		if spec.OpenAIAPIKey != "" {
			execCmd.Env = WithEnv(execCmd.Env, "OPENAI_API_KEY", spec.OpenAIAPIKey)
		}
		err = execCmd.Run()
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("execution timed out after %s", spec.Timeout)
	}
	if runCtx.Err() != nil {
		return fmt.Errorf("execution cancelled: %w", runCtx.Err())
	}
	if err != nil {
		return fmt.Errorf("run docker sandbox: %w", err)
	}
	return nil
}

func (s *SBX) runCreate(ctx context.Context, name string, spec Spec) error {
	release, err := acquireCLI(ctx)
	if err != nil {
		return err
	}
	defer release()
	cmd := exec.CommandContext(ctx, "sbx", buildSBXCreateArgs(name, spec)...)
	cmd.Stdout = s.stdout
	cmd.Stderr = s.stderr
	cmd.Env = os.Environ()
	return cmd.Run()
}

// sandboxResourceArgs applies optional host-wide sandbox sizing. sbx defaults to
// all host CPUs and half the host memory per sandbox, so on a small host two
// sessions can exhaust RAM; ANVIL_SANDBOX_MEMORY (e.g. 2560m) and
// ANVIL_SANDBOX_CPUS cap each one.
func sandboxResourceArgs() []string {
	var args []string
	if memory := strings.TrimSpace(os.Getenv("ANVIL_SANDBOX_MEMORY")); memory != "" {
		args = append(args, "--memory", memory)
	}
	if cpus := strings.TrimSpace(os.Getenv("ANVIL_SANDBOX_CPUS")); cpus != "" {
		args = append(args, "--cpus", cpus)
	}
	return args
}

func buildSBXCreateArgs(name string, spec Spec) []string {
	args := append([]string{"create", "--name", name}, sandboxResourceArgs()...)
	if spec.Template != "" {
		args = append(args, "--template", spec.Template)
	}
	for _, port := range spec.PublishPorts {
		if port != "" {
			args = append(args, "--publish", port)
		}
	}
	return append(args, sbxOpenCodeAgent, spec.WorkspacePath)
}

func buildSBXExecArgs(name string, spec Spec) []string {
	args := []string{"exec", "--env", openCodeConfigEnv(spec.Model, "")}
	if spec.OpenAIAPIKey != "" {
		args = append(args, "--env", "OPENAI_API_KEY")
	}
	args = append(args, name, "--")
	return append(args, spec.Command...)
}

// WithEnv returns an environment with name set to value, replacing any existing entry.
func WithEnv(env []string, name string, value string) []string {
	entry := name + "=" + value
	updated := make([]string, 0, len(env)+1)
	for _, existing := range env {
		if !strings.HasPrefix(existing, name+"=") {
			updated = append(updated, existing)
		}
	}
	return append(updated, entry)
}

// CreateSession creates the sandbox and returns the published host ports
// (sandbox port -> host port) that sbx reported, so callers can usually skip
// a separate, slow `sbx ports` query. The map may be incomplete.
func (s *SBX) CreateSession(ctx context.Context, spec SessionSpec) (map[string]string, error) {
	name := Name(spec.ID)
	agent := spec.Agent
	if agent == "" {
		agent = sbxOpenCodeAgent
	}
	output, err := RunCLI(ctx, buildSBXSessionCreateArgs(name, spec, agent)...)
	if len(output) > 0 && s.stdout != nil {
		_, _ = s.stdout.Write(output)
	}
	if err != nil {
		return nil, fmt.Errorf("create docker sandbox: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return ParseHostPorts(string(output)), nil
}

func buildSBXSessionCreateArgs(name string, spec SessionSpec, agent string) []string {
	args := append([]string{"create", "--name", name}, sandboxResourceArgs()...)
	if spec.Template != "" {
		args = append(args, "--template", spec.Template)
	}
	for _, port := range spec.PublishPorts {
		if port != "" {
			args = append(args, "--publish", port)
		}
	}
	return append(args, agent, spec.WorkspacePath)
}

// PublishPort publishes a sandbox port and returns the host port sbx reported, or "" if it printed none.
func (s *SBX) PublishPort(ctx context.Context, name string, port string) (string, error) {
	if port == "" {
		return "", nil
	}
	output, err := RunCLI(ctx, "ports", name, "--publish", port)
	if len(output) > 0 && s.stdout != nil {
		_, _ = s.stdout.Write(output)
	}
	if err != nil {
		return "", fmt.Errorf("publish docker sandbox port %q: %w: %s", port, err, strings.TrimSpace(string(output)))
	}
	return ParseHostPorts(string(output))[port], nil
}

func (s *SBX) StartOpenCodeServer(ctx context.Context, id string, workspacePath string, model string, smallModel string, port string) error {
	return s.StartOpenCodeServerWithDebug(ctx, id, workspacePath, model, smallModel, port, false)
}

func (s *SBX) StartOpenCodeServerWithDebug(ctx context.Context, id string, workspacePath string, model string, smallModel string, port string, debugEnabled bool) error {
	if port == "" {
		port = "4096"
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := exec.Command("sbx", openCodeServerArgsWithDebug(id, workspacePath, model, smallModel, port, debugEnabled)...)
	cmd.Stdout = s.stdout
	cmd.Stderr = s.stderr
	cmd.Env = os.Environ()
	if apiKey := configuredOpenAIAPIKey(); apiKey != "" {
		cmd.Env = WithEnv(cmd.Env, "OPENAI_API_KEY", apiKey)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start opencode server: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// KeepAlive keeps an idle client attached to a running sandbox so sbx keeps it
// up, for sessions adopted after an Anvil restart (sbx stops a sandbox a few
// minutes after its last client leaves). If the client exits, for example under
// memory pressure, it reattaches with backoff; it stops once the sandbox is gone,
// so a stopped or deleted session is never brought back. The clients belong to
// this Anvil process and end with it.
func (s *SBX) KeepAlive(id string) error {
	if _, err := exec.LookPath("sbx"); err != nil {
		return fmt.Errorf("attach keep-alive to sandbox: %w", err)
	}
	go keepAttached(Name(id))
	return nil
}

func keepAttached(name string) {
	quickFailures := 0
	for quickFailures < 5 {
		started := time.Now()
		cmd := exec.Command("sbx", "exec", name, "--", "sh", "-c", "exec sleep infinity")
		cmd.Env = os.Environ()
		output, err := cmd.CombinedOutput()
		message := cliMessage(output)
		if sandboxGone(message) {
			return
		}
		if time.Since(started) > time.Minute {
			quickFailures = 0
		} else {
			quickFailures++
		}
		slog.Warn("sandbox keep-alive exited; reattaching", "sandbox", name, "error", err, "output", message)
		time.Sleep(time.Duration(quickFailures) * 5 * time.Second)
	}
	slog.Warn("sandbox keep-alive gave up; sbx may stop the idle sandbox", "sandbox", name)
}

func sandboxGone(message string) bool {
	message = strings.ToLower(message)
	return strings.Contains(message, "not found") || strings.Contains(message, "no such sandbox")
}

func (s *SBX) WaitForOpenCodeServer(ctx context.Context, webURL string) error {
	return waitForOpenCodeWeb(ctx, &http.Client{Timeout: 2 * time.Second}, strings.TrimRight(webURL, "/"))
}

func (s *SBX) StartVSCodeServer(ctx context.Context, id string, workspacePath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cmd := exec.Command("sbx", vscodeServerArgs(id, workspacePath)...)
	cmd.Stdout = s.stdout
	cmd.Stderr = s.stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start VS Code web editor: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func vscodeServerArgs(id string, workspacePath string) []string {
	command := vscodeServerCommand(workspacePath)
	return []string{"exec", Name(id), "--", "sh", "-lc", command}
}

func vscodeServerCommand(workspacePath string) string {
	dataPath := filepath.Join(workspacePath, ".git", "anvil-vscode")
	binaryPath := filepath.Join(dataPath, "code-server", "bin", "code-server")
	archiveName := "code-server-" + codeServerVersion + "-linux-"
	return "set -eu; " +
		"data=" + shellQuote(dataPath) + "; workspace=" + shellQuote(workspacePath) + "; version=" + shellQuote(codeServerVersion) + "; " +
		"if [ ! -x " + shellQuote(binaryPath) + " ]; then " +
		"case \"$(uname -m)\" in x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;; *) echo 'unsupported VS Code editor architecture' >&2; exit 1 ;; esac; " +
		"mkdir -p \"$data\"; archive=\"$data/code-server.tar.gz\"; " +
		"url=\"https://github.com/coder/code-server/releases/download/v$version/" + archiveName + "${arch}.tar.gz\"; " +
		"if command -v curl >/dev/null 2>&1; then curl -fsSL \"$url\" -o \"$archive\"; " +
		"elif command -v wget >/dev/null 2>&1; then wget -q \"$url\" -O \"$archive\"; " +
		"else echo 'curl or wget is required to install the VS Code web editor' >&2; exit 1; fi; " +
		"tar -xzf \"$archive\" -C \"$data\"; mv \"$data/" + archiveName + "${arch}\" \"$data/code-server\"; rm -f \"$archive\"; " +
		"fi; exec \"$data/code-server/bin/code-server\" --bind-addr 0.0.0.0:" + VSCodePort + " --auth none --disable-telemetry --disable-update-check --disable-workspace-trust --user-data-dir \"$data/user-data\" --extensions-dir \"$data/extensions\" \"$workspace\""
}

func (s *SBX) VSCodeServerAvailable(ctx context.Context, webURL string) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(webURL, "/")+"/", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	return resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusBadGateway
}

func (s *SBX) WaitForVSCodeServer(ctx context.Context, webURL string) error {
	client := &http.Client{Timeout: 3 * time.Second}
	deadline := time.Now().Add(4 * time.Minute)
	var lastErr error
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(webURL, "/")+"/", nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
			_ = resp.Body.Close()
			if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusBadGateway {
				return nil
			}
			lastErr = fmt.Errorf("status %s", resp.Status)
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if lastErr != nil {
		return fmt.Errorf("wait for VS Code web editor: %w", lastErr)
	}
	return fmt.Errorf("wait for VS Code web editor: timed out")
}

const codeServerVersion = "4.141.0"

func openCodeServerArgs(id string, workspacePath string, model string, smallModel string, port string) []string {
	return openCodeServerArgsWithDebug(id, workspacePath, model, smallModel, port, false)
}

func openCodeServerArgsWithDebug(id string, workspacePath string, model string, smallModel string, port string, debugEnabled bool) []string {
	instructionsPath := filepath.Join(workspacePath, ".git", workspace.AgentInstructionsFilename)
	dataHome := OpenCodeDataHome(workspacePath)
	args := []string{"exec", "--env", openCodeConfigEnvWithInstructions(model, smallModel, []string{instructionsPath})}
	if debugEnabled {
		args = append(args, "--env", "ANVIL_JDWP=1")
	}
	if configuredOpenAIAPIKey() != "" {
		args = append(args, "--env", "OPENAI_API_KEY")
	}
	args = append(args,
		"--env", "ANVIL_OPENCODE_DATA_HOME="+dataHome, Name(id), "--",
		"sh", "-lc", "cd "+shellQuote(workspacePath)+" && "+OpenCodeStorageSetup()+" && exec opencode serve --hostname 0.0.0.0 --port "+shellQuote(port),
	)
	return args
}

func OpenCodeDataHome(workspacePath string) string {
	return workspace.OpenCodeDataHome(workspacePath)
}

func OpenCodeStorageSetup() string {
	return `legacy_data_home="${XDG_DATA_HOME:-$HOME/.local/share}/opencode" && target_data_home="$ANVIL_OPENCODE_DATA_HOME/opencode" && if [ ! -d "$target_data_home/storage" ] && [ -d "$legacy_data_home/storage" ] && [ "$legacy_data_home" != "$target_data_home" ]; then mkdir -p "$target_data_home" && cp -a "$legacy_data_home/." "$target_data_home/"; fi && export XDG_DATA_HOME="$ANVIL_OPENCODE_DATA_HOME"`
}

func openCodeConfigEnv(model string, smallModel string) string {
	return openCodeConfigEnvWithInstructions(model, smallModel, nil)
}

func openCodeConfigEnvWithInstructions(model string, smallModel string, instructions []string) string {
	model = strings.TrimSpace(model)
	smallModel = strings.TrimSpace(smallModel)
	if model == "" && smallModel == "" && len(instructions) == 0 {
		return "OPENCODE_CONFIG_CONTENT={}"
	}
	config := openCodeConfig(model, smallModel)
	if len(instructions) > 0 {
		config["instructions"] = instructions
	}
	content, err := json.Marshal(config)
	if err != nil {
		return "OPENCODE_CONFIG_CONTENT={}"
	}
	return "OPENCODE_CONFIG_CONTENT=" + string(content)
}

func OpenCodeConfigEnv(model string, smallModel string, instructions ...string) string {
	return openCodeConfigEnvWithInstructions(model, smallModel, instructions)
}

func openCodeConfig(model string, smallModel string) map[string]any {
	config := map[string]any{
		"model":       model,
		"small_model": smallModel,
	}
	if smallModel != "" {
		config["agent"] = map[string]any{
			"title":      map[string]string{"model": smallModel},
			"summary":    map[string]string{"model": smallModel},
			"compaction": map[string]string{"model": smallModel},
		}
	}
	providers := map[string]any{}
	for _, configuredModel := range []string{model, smallModel} {
		provider, _, ok := strings.Cut(strings.TrimSpace(configuredModel), "/")
		if !ok {
			continue
		}
		if provider == "openai" {
			providers[provider] = map[string]any{"options": map[string]string{"apiKey": "{env:OPENAI_API_KEY}"}}
		}
	}
	if whitelist := openCodeZenWhitelist(model, smallModel); len(whitelist) > 0 {
		providers["opencode"] = map[string]any{
			"whitelist": whitelist,
			"blacklist": []string{"gpt-5.5-pro", "gpt-5.4-pro"},
		}
	}
	if len(providers) > 0 {
		config["provider"] = providers
	}
	return config
}

func configuredOpenAIAPIKey() string {
	if value := strings.TrimSpace(os.Getenv("ANVIL_OPENAI_API_KEY")); value != "" {
		return value
	}
	return strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
}

func ConfiguredOpenAIAPIKey() string {
	return configuredOpenAIAPIKey()
}

func openCodeZenWhitelist(models ...string) []string {
	seen := map[string]bool{}
	var whitelist []string
	for _, model := range models {
		provider, id, ok := strings.Cut(strings.TrimSpace(model), "/")
		if !ok || provider != "opencode" || id == "" || seen[id] {
			continue
		}
		seen[id] = true
		whitelist = append(whitelist, id)
	}
	return whitelist
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func (s *SBX) PublishedHostPort(ctx context.Context, id string, sandboxPort string) (string, error) {
	if sandboxPort == "" {
		sandboxPort = "4096"
	}
	out, err := RunCLI(ctx, "ports", Name(id))
	if err != nil {
		return "", fmt.Errorf("list docker sandbox ports: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return parsePublishedHostPort(string(out), sandboxPort), nil
}

func (s *SBX) WaitForPublishedHostPort(ctx context.Context, id string, sandboxPort string) (string, error) {
	// The CLI can spend several seconds waiting for its Docker authentication
	// lock even for a read-only query. Bound the whole operation, not each query:
	// repeatedly killing the CLI after three seconds prevents it making progress.
	ctx, cancel := context.WithTimeout(ctx, publishedPortWait)
	defer cancel()
	// Back off between queries: every sbx call is expensive and they contend
	// for the same lock, so tight polling slows the sandbox it is waiting for.
	delay := publishedPortPollInterval
	var lastErr error
	for {
		hostPort, err := s.PublishedHostPort(ctx, id, sandboxPort)
		if err == nil && hostPort != "" {
			return hostPort, nil
		}
		if err != nil {
			lastErr = err
		}

		select {
		case <-ctx.Done():
			if lastErr != nil {
				return "", fmt.Errorf("wait for published port %s: %w (last query: %v)", sandboxPort, ctx.Err(), lastErr)
			}
			return "", fmt.Errorf("wait for published port %s: %w", sandboxPort, ctx.Err())
		case <-time.After(delay):
		}
		delay = min(delay*2, publishedPortMaxPollInterval)
	}
}

func (s *SBX) CreateOpenCodeSession(ctx context.Context, hostPort string, title string) (string, error) {
	if hostPort == "" {
		return "", nil
	}
	baseURL := "http://127.0.0.1:" + hostPort
	client := &http.Client{Timeout: 2 * time.Second}
	if err := waitForOpenCodeWeb(ctx, client, baseURL); err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]string{"title": title})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/session", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("create opencode web session: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("create opencode web session: status %s", resp.Status)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return "", fmt.Errorf("decode opencode web session: %w", err)
	}
	return created.ID, nil
}

func waitForOpenCodeWeb(ctx context.Context, client *http.Client, baseURL string) error {
	deadline := time.Now().Add(90 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/global/health", nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}
			lastErr = fmt.Errorf("status %s", resp.Status)
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if lastErr != nil {
		return fmt.Errorf("wait for opencode web: %w", lastErr)
	}
	return fmt.Errorf("wait for opencode web: timed out")
}

func parsePublishedHostPort(output string, sandboxPort string) string {
	return ParseHostPorts(output)[sandboxPort]
}

func (s *SBX) Remove(ctx context.Context, id string) error {
	output, err := RunCLI(ctx, "rm", "--force", Name(id))
	if len(output) > 0 && s.stdout != nil {
		_, _ = s.stdout.Write(output)
	}
	if err != nil {
		return fmt.Errorf("remove docker sandbox: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func buildSBXRunArgs(name string, spec Spec) []string {
	args := []string{"run", "--name", name}
	if spec.Template != "" {
		args = append(args, "--template", spec.Template)
	}
	for _, port := range spec.PublishPorts {
		if port != "" {
			args = append(args, "--publish", port)
		}
	}
	args = append(args, sbxOpenCodeAgent, spec.WorkspacePath)
	if len(spec.Command) > 1 && spec.Command[0] == sbxOpenCodeAgent {
		args = append(args, "--")
		args = append(args, spec.Command[1:]...)
	}
	return args
}

func (s *SBX) remove(name string) {
	output, _ := RunCLI(context.Background(), "rm", "--force", name)
	if len(output) > 0 && s.stdout != nil {
		_, _ = s.stdout.Write(output)
	}
}
