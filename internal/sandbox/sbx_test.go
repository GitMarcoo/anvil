package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBuildSBXRunArgsPassesOpenCodeArgs(t *testing.T) {
	spec := Spec{
		ID:            "task-1",
		WorkspacePath: "/repo",
		Command:       []string{"opencode", "run", "--auto", "--model", "model", "prompt"},
		Timeout:       time.Minute,
	}
	want := []string{"run", "--name", "anvil-task-1", "opencode", "/repo", "--", "run", "--auto", "--model", "model", "prompt"}
	got := buildSBXRunArgs(Name(spec.ID), spec)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args = %#v, want %#v", got, want)
	}
}

func TestBuildSBXRunArgsWithTemplate(t *testing.T) {
	spec := Spec{
		ID:            "task-1",
		Template:      "docker.io/acme/anvil-opencode:v1",
		WorkspacePath: "/repo",
		Command:       []string{"opencode", "run", "--model", "model", "prompt"},
		Timeout:       time.Minute,
	}
	want := []string{"run", "--name", "anvil-task-1", "--template", "docker.io/acme/anvil-opencode:v1", "opencode", "/repo", "--", "run", "--model", "model", "prompt"}
	got := buildSBXRunArgs(Name(spec.ID), spec)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args = %#v, want %#v", got, want)
	}
}

func TestBuildSBXRunArgsWithPublishPorts(t *testing.T) {
	spec := Spec{
		ID:            "task-1",
		WorkspacePath: "/repo",
		Command:       []string{"opencode", "run", "--model", "model", "prompt"},
		PublishPorts:  []string{"4096", "8080:3000"},
		Timeout:       time.Minute,
	}
	want := []string{"run", "--name", "anvil-task-1", "--publish", "4096", "--publish", "8080:3000", "opencode", "/repo", "--", "run", "--model", "model", "prompt"}
	got := buildSBXRunArgs(Name(spec.ID), spec)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args = %#v, want %#v", got, want)
	}
}

func TestBuildSBXCreateArgsBatchesPublishedPorts(t *testing.T) {
	spec := Spec{
		Template:      "docker/sandbox-templates:opencode",
		WorkspacePath: "/repo",
		PublishPorts:  []string{"5173", "", "4096"},
	}
	want := []string{"create", "--name", "anvil-task-1", "--template", "docker/sandbox-templates:opencode", "--publish", "5173", "--publish", "4096", "opencode", "/repo"}
	if got := buildSBXCreateArgs("anvil-task-1", spec); !reflect.DeepEqual(got, want) {
		t.Fatalf("create args = %#v, want %#v", got, want)
	}
}

func TestBuildSBXSessionCreateArgsBatchesPublishedPorts(t *testing.T) {
	spec := SessionSpec{
		ID:            "session-1",
		Agent:         "opencode",
		Template:      "docker/sandbox-templates:opencode",
		WorkspacePath: "/repo",
		PublishPorts:  []string{"5173", "4096"},
	}
	want := []string{"create", "--name", "anvil-session-1", "--template", "docker/sandbox-templates:opencode", "--publish", "5173", "--publish", "4096", "opencode", "/repo"}
	if got := buildSBXSessionCreateArgs("anvil-session-1", spec, spec.Agent); !reflect.DeepEqual(got, want) {
		t.Fatalf("session create args = %#v, want %#v", got, want)
	}
}

func TestParsePublishedHostPortLegacyFormat(t *testing.T) {
	got := parsePublishedHostPort("127.0.0.1:32768->4096/tcp", "4096")
	if got != "32768" {
		t.Fatalf("port = %q, want 32768", got)
	}
}

func TestParsePublishedHostPortDockerSandboxFormat(t *testing.T) {
	got := parsePublishedHostPort("Published 127.0.0.1:32780 -> 4096/tcp4", "4096")
	if got != "32780" {
		t.Fatalf("port = %q, want 32780", got)
	}
}

func TestParsePublishedHostPortTableFormat(t *testing.T) {
	output := `HOST IP     HOST PORT   SANDBOX PORT   PROTOCOL
127.0.0.1   32768       4096           tcp
::1         32768       4096           tcp
`
	got := parsePublishedHostPort(output, "4096")
	if got != "32768" {
		t.Fatalf("port = %q, want 32768", got)
	}
}

func TestParsePublishedHostPortIPv4TableFormat(t *testing.T) {
	output := "HOST IP     HOST PORT   SANDBOX PORT   PROTOCOL\n127.0.0.1   32780       4096           tcp4\n"
	if got := parsePublishedHostPort(output, "4096"); got != "32780" {
		t.Fatalf("port = %q, want 32780", got)
	}
}

func TestWaitForPublishedHostPortAllowsSlowCLI(t *testing.T) {
	binDir := t.TempDir()
	script := "#!/bin/sh\nsleep 4\necho '127.0.0.1 32780 4096 tcp4'\n"
	if err := os.WriteFile(filepath.Join(binDir, "sbx"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	port, err := NewSBX(io.Discard, io.Discard).WaitForPublishedHostPort(ctx, "session-1", "4096")
	if err != nil || port != "32780" {
		t.Fatalf("port = %q, error = %v; want 32780", port, err)
	}
}

func TestWaitForPublishedHostPortHonorsCallerDeadline(t *testing.T) {
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "sbx"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := NewSBX(io.Discard, io.Discard).WaitForPublishedHostPort(ctx, "session-1", "4096")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want deadline exceeded", err)
	}
}

func TestWaitForPublishedHostPortRetriesUntilMappingAppears(t *testing.T) {
	binDir := t.TempDir()
	stateFile := filepath.Join(t.TempDir(), "calls")
	script := "#!/bin/sh\n" +
		"count=$(cat \"$SBX_TEST_CALLS\" 2>/dev/null || echo 0)\n" +
		"count=$((count + 1))\n" +
		"echo \"$count\" > \"$SBX_TEST_CALLS\"\n" +
		"if [ \"$count\" -ge 3 ]; then echo '127.0.0.1:32768->4096/tcp'; fi\n"
	if err := os.WriteFile(filepath.Join(binDir, "sbx"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SBX_TEST_CALLS", stateFile)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	hostPort, err := NewSBX(io.Discard, io.Discard).WaitForPublishedHostPort(context.Background(), "session-1", "4096")
	if err != nil {
		t.Fatal(err)
	}
	if hostPort != "32768" {
		t.Fatalf("host port = %q, want 32768", hostPort)
	}
}

func TestOpenCodeConfigEnvUsesSeparateSmallModel(t *testing.T) {
	env := openCodeConfigEnv("opencode/gpt-5.6-luna", "opencode/deepseek-v4-flash-free")
	const prefix = "OPENCODE_CONFIG_CONTENT="
	if !strings.HasPrefix(env, prefix) {
		t.Fatalf("env = %q", env)
	}
	var config struct {
		Model      string `json:"model"`
		SmallModel string `json:"small_model"`
		Provider   map[string]struct {
			Whitelist []string `json:"whitelist"`
			Blacklist []string `json:"blacklist"`
		} `json:"provider"`
		Agent map[string]struct {
			Model string `json:"model"`
		} `json:"agent"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(env, prefix)), &config); err != nil {
		t.Fatal(err)
	}
	if config.Model != "opencode/gpt-5.6-luna" || config.SmallModel != "opencode/deepseek-v4-flash-free" {
		t.Fatalf("config = %#v", config)
	}
	for _, agent := range []string{"title", "summary", "compaction"} {
		if config.Agent[agent].Model != "opencode/deepseek-v4-flash-free" {
			t.Fatalf("agent %s model = %q", agent, config.Agent[agent].Model)
		}
	}
	if !reflect.DeepEqual(config.Provider["opencode"].Whitelist, []string{"gpt-5.6-luna", "deepseek-v4-flash-free"}) {
		t.Fatalf("whitelist = %#v", config.Provider["opencode"].Whitelist)
	}
	if !reflect.DeepEqual(config.Provider["opencode"].Blacklist, []string{"gpt-5.5-pro", "gpt-5.4-pro"}) {
		t.Fatalf("blacklist = %#v", config.Provider["opencode"].Blacklist)
	}
}

func TestOpenCodeConfigEnvIncludesAnvilInstructions(t *testing.T) {
	env := OpenCodeConfigEnv("openai/gpt-5.5", "", "/workspace/ANVIL_AGENT_INSTRUCTIONS.md")
	var config struct {
		Instructions []string `json:"instructions"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(env, "OPENCODE_CONFIG_CONTENT=")), &config); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(config.Instructions, []string{"/workspace/ANVIL_AGENT_INSTRUCTIONS.md"}) {
		t.Fatalf("instructions = %#v", config.Instructions)
	}
}

func TestOpenCodeConfigEnvEmpty(t *testing.T) {
	if got := openCodeConfigEnv("", ""); got != "OPENCODE_CONFIG_CONTENT={}" {
		t.Fatalf("env = %q", got)
	}
}

func TestOpenCodeConfigEnvUsesOpenAIAPIKey(t *testing.T) {
	env := openCodeConfigEnv("openai/gpt-5.5", "openai/gpt-5.4-mini")
	var config struct {
		Provider map[string]struct {
			Options map[string]string `json:"options"`
		} `json:"provider"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(env, "OPENCODE_CONFIG_CONTENT=")), &config); err != nil {
		t.Fatal(err)
	}
	if config.Provider["openai"].Options["apiKey"] != "{env:OPENAI_API_KEY}" {
		t.Fatalf("provider config = %#v", config.Provider)
	}
}

func TestOpenCodeServerArgsPassConfigToSandbox(t *testing.T) {
	t.Setenv("ANVIL_OPENAI_API_KEY", "test-secret-not-in-args")
	t.Setenv("OPENAI_API_KEY", "")
	args := openCodeServerArgs("task-1", "/repo", "opencode/gpt-5.6-luna", "opencode/deepseek-v4-flash-free", "4096")
	if args[0] != "exec" || args[1] != "--env" || !strings.HasPrefix(args[2], "OPENCODE_CONFIG_CONTENT=") {
		t.Fatalf("args = %#v", args)
	}
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "test-secret-not-in-args") || !strings.Contains(joined, "--env OPENAI_API_KEY") {
		t.Fatalf("API key should be passed by variable name, not in process arguments: %#v", args)
	}
	if !strings.Contains(joined, "ANVIL_OPENCODE_DATA_HOME=/repo/.git/anvil-opencode-data") || !strings.Contains(joined, "cp -a") {
		t.Fatalf("OpenCode storage was not redirected into the persistent workspace: %#v", args)
	}
	nameIndex := 0
	for i, arg := range args {
		if arg == "anvil-task-1" {
			nameIndex = i
			break
		}
	}
	if nameIndex == 0 || args[nameIndex+1] != "--" {
		t.Fatalf("args = %#v", args)
	}
	if len(args) <= nameIndex+4 || !strings.Contains(args[nameIndex+4], "opencode serve --hostname 0.0.0.0 --port '4096'") {
		t.Fatalf("OpenCode server command = %#v", args)
	}
}

func TestBuildSBXExecArgsDoesNotExposeAPIKey(t *testing.T) {
	const secret = "test-secret-not-in-args"
	args := buildSBXExecArgs("task-1", Spec{Model: "openai/gpt-5.5", OpenAIAPIKey: secret, Command: []string{"opencode", "run"}})
	joined := strings.Join(args, " ")
	if strings.Contains(joined, secret) || !strings.Contains(joined, "--env OPENAI_API_KEY") {
		t.Fatalf("API key should be passed by variable name, not in process arguments: %#v", args)
	}
}

func TestWithEnvReplacesExistingValue(t *testing.T) {
	got := WithEnv([]string{"PATH=/bin", "OPENAI_API_KEY=old", "OTHER=value"}, "OPENAI_API_KEY", "new")
	if want := []string{"PATH=/bin", "OTHER=value", "OPENAI_API_KEY=new"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("environment = %#v, want %#v", got, want)
	}
}

func TestOpenCodeServerArgsOnlyEnablesJVMDebugWhenRequested(t *testing.T) {
	args := openCodeServerArgsWithDebug("task-1", "/repo", "openai/gpt-5.5", "", "4096", true)
	if !strings.Contains(strings.Join(args, " "), "--env ANVIL_JDWP=1") {
		t.Fatalf("debug-enabled server args = %#v", args)
	}
	args = openCodeServerArgs("task-1", "/repo", "openai/gpt-5.5", "", "4096")
	if strings.Contains(strings.Join(args, " "), "ANVIL_JDWP") {
		t.Fatalf("default server args unexpectedly enable JVM debug: %#v", args)
	}
}

func TestWaitForOpenCodeServer(t *testing.T) {
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/global/health" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer web.Close()

	client := NewSBX(io.Discard, io.Discard)
	if err := client.WaitForOpenCodeServer(context.Background(), web.URL); err != nil {
		t.Fatalf("wait for OpenCode server: %v", err)
	}
}

func TestVSCodeServerArgsInstallAndServeEditor(t *testing.T) {
	args := strings.Join(vscodeServerArgs("session-1", "/workspace/repo"), " ")
	for _, want := range []string{
		"code-server-" + codeServerVersion + "-linux-",
		"--bind-addr 0.0.0.0:" + VSCodePort,
		"--auth none",
		"--user-data-dir",
		"--extensions-dir",
		"/workspace/repo",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("VS Code server args %q do not contain %q", args, want)
		}
	}
}

func TestVSCodeServerAvailable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	if !NewSBX(io.Discard, io.Discard).VSCodeServerAvailable(context.Background(), server.URL) {
		t.Fatal("VS Code server was not detected")
	}
}
