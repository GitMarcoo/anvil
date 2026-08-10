package sandbox

import (
	"reflect"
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

func TestBuildSBXCreateSessionArgsPassesAgentArgs(t *testing.T) {
	spec := SessionSpec{
		ID:            "session-1",
		WorkspacePath: "/repo",
		AgentArgs:     []string{"--auto"},
	}
	want := []string{"create", "--name", "anvil-session-1", "opencode", "/repo", "--", "--auto"}
	got := buildSBXCreateSessionArgs(Name(spec.ID), spec, "opencode")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args = %#v, want %#v", got, want)
	}
}
