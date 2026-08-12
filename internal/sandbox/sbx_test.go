package sandbox

import (
	"encoding/json"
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

func TestParsePublishedHostPortLegacyFormat(t *testing.T) {
	got := parsePublishedHostPort("127.0.0.1:32768->4096/tcp", "4096")
	if got != "32768" {
		t.Fatalf("port = %q, want 32768", got)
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

func TestOpenCodeConfigEnvUsesSeparateSmallModel(t *testing.T) {
	env := openCodeConfigEnv("openai/gpt-5.5", "opencode/deepseek-v4-flash-free")
	const prefix = "OPENCODE_CONFIG_CONTENT="
	if !strings.HasPrefix(env, prefix) {
		t.Fatalf("env = %q", env)
	}
	var config map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(env, prefix)), &config); err != nil {
		t.Fatal(err)
	}
	if config["model"] != "openai/gpt-5.5" || config["small_model"] != "opencode/deepseek-v4-flash-free" {
		t.Fatalf("config = %#v", config)
	}
}

func TestOpenCodeConfigEnvEmpty(t *testing.T) {
	if got := openCodeConfigEnv("", ""); got != "OPENCODE_CONFIG_CONTENT={}" {
		t.Fatalf("env = %q", got)
	}
}
