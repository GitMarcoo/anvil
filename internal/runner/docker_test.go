package runner

import (
	"reflect"
	"testing"

	"anvil/internal/task"
)

func TestFormatUser(t *testing.T) {
	got := formatUser(userSpec{uid: 501, gid: 20})
	if got != "501:20" {
		t.Fatalf("formatUser() = %q, want 501:20", got)
	}
}

func TestBuildHostConfigTmpfsAndWorkspaceMount(t *testing.T) {
	hostConfig := buildHostConfig("/host/workspace", userSpec{uid: 501, gid: 20})
	if hostConfig.Privileged {
		t.Fatal("container must not be privileged")
	}
	if got := hostConfig.Tmpfs[anvilHomePath]; got != "uid=501,gid=20,mode=0700" {
		t.Fatalf("tmpfs = %q", got)
	}
	if len(hostConfig.Mounts) != 1 {
		t.Fatalf("mount count = %d, want 1", len(hostConfig.Mounts))
	}
	mount := hostConfig.Mounts[0]
	if mount.Source != "/host/workspace" || mount.Target != containerWorkspacePath || mount.ReadOnly {
		t.Fatalf("unexpected workspace mount: %+v", mount)
	}
}

func TestBuildHostConfigDoesNotMountSSHPaths(t *testing.T) {
	hostConfig := buildHostConfig("/host/workspace", userSpec{uid: 501, gid: 20})
	for _, mount := range hostConfig.Mounts {
		if contains(mount.Source, "/.ssh") || contains(mount.Source, "ssh-agent") || contains(mount.Source, "SSH_AUTH_SOCK") {
			t.Fatalf("unexpected SSH mount: %+v", mount)
		}
		if mount.Target != containerWorkspacePath {
			t.Fatalf("unexpected non-workspace mount target: %+v", mount)
		}
	}
}

func TestBuildEnvironment(t *testing.T) {
	want := []string{
		"HOME=/tmp/anvil-home",
		"XDG_CONFIG_HOME=/tmp/anvil-home/.config",
		"XDG_DATA_HOME=/tmp/anvil-home/.local/share",
		"XDG_CACHE_HOME=/tmp/anvil-home/.cache",
	}
	if got := buildEnvironment(); !reflect.DeepEqual(got, want) {
		t.Fatalf("environment = %#v, want %#v", got, want)
	}
}

func TestBuildOpenCodeCommand(t *testing.T) {
	task := task.Task{
		Description:   "Add a health endpoint",
		BaseBranch:    "main",
		WorkingBranch: "agent/test",
		Model:         "opencode/test-model",
	}
	cmd := buildOpenCodeCommand(task)
	if len(cmd) != 5 {
		t.Fatalf("command length = %d, want 5: %#v", len(cmd), cmd)
	}
	if cmd[0] != "opencode" || cmd[1] != "run" || cmd[2] != "--model" || cmd[3] != "opencode/test-model" {
		t.Fatalf("unexpected command prefix: %#v", cmd)
	}
	if cmd[4] == "" || !contains(cmd[4], "Add a health endpoint") || !contains(cmd[4], containerWorkspacePath) {
		t.Fatalf("unexpected prompt argument: %q", cmd[4])
	}
}

func TestBuildContainerConfig(t *testing.T) {
	cfg := buildContainerConfig(task.Task{ContainerImage: "image", Model: "model"}, userSpec{uid: 501, gid: 20})
	if cfg.User != "501:20" {
		t.Fatalf("User = %q", cfg.User)
	}
	if cfg.WorkingDir != containerWorkspacePath {
		t.Fatalf("WorkingDir = %q", cfg.WorkingDir)
	}
	if !reflect.DeepEqual(cfg.Env, buildEnvironment()) {
		t.Fatalf("Env = %#v", cfg.Env)
	}
}

func contains(s, substr string) bool {
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
