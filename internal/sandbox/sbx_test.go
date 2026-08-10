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
		Command:       []string{"opencode", "run", "--model", "model", "prompt"},
		Timeout:       time.Minute,
	}
	want := []string{"run", "--name", "anvil-task-1", "opencode", "/repo", "--", "run", "--model", "model", "prompt"}
	got := buildSBXRunArgs(sandboxName(spec.ID), spec)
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
	got := buildSBXRunArgs(sandboxName(spec.ID), spec)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args = %#v, want %#v", got, want)
	}
}
