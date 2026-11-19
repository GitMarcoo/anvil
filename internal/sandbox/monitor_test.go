package sandbox

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseInventory(t *testing.T) {
	for _, input := range []string{
		`{"sandboxes":[{"name":"demo","agent":"opencode","status":"running","workspaces":["/repo"],"ports":["4096:4096"],"secret":"never-copy"}]}`,
		`[{"name":"demo","agent":"opencode","status":"running","workspace":"/repo","publishedPorts":["4096:4096"]}]`,
	} {
		rows, err := ParseInventory([]byte(input))
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Name != "demo" || len(rows[0].Workspaces) != 1 || len(rows[0].Ports) != 1 {
			t.Fatalf("unexpected inventory: %+v", rows)
		}
		data, _ := json.Marshal(rows)
		if strings.Contains(string(data), "never-copy") {
			t.Fatal("copied a non-public field")
		}
	}
	for _, input := range []string{`{}`, `not json`, `{"sandboxes":[{}]}`, `{"sandboxes":"bad"}`} {
		if _, err := ParseInventory([]byte(input)); err == nil {
			t.Fatalf("accepted %s", input)
		}
	}
	rows, err := ParseInventory([]byte(`{"sandboxes":[]}`))
	if err != nil || rows == nil || len(rows) != 0 {
		t.Fatalf("empty inventory: %+v, %v", rows, err)
	}
}

func TestMonitorVersion(t *testing.T) {
	version := MonitorVersion(context.Background(), func(_ context.Context, args ...string) ([]byte, error) {
		if strings.Join(args, " ") != "version" {
			t.Fatal(args)
		}
		return []byte("sbx version v0.40.1\nprivate build path"), nil
	})
	if version != "v0.40.1" {
		t.Fatal(version)
	}
}

func TestDiagnosticSummaryDoesNotExposeDetails(t *testing.T) {
	result, err := SummarizeDiagnostics([]byte(`{"checks":[{"name":"private-path","status":"passed","logs":"api-key"},{"status":"warning"}],"env":{"TOKEN":"private"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !result.Completed || result.Statuses["passed"] != 1 || result.Statuses["warning"] != 1 {
		t.Fatalf("%+v", result)
	}
	data, _ := json.Marshal(result)
	for _, secret := range []string{"private", "api-key", "TOKEN"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("exposed %s", secret)
		}
	}
	if _, err := SummarizeDiagnostics([]byte("bad")); err == nil {
		t.Fatal("accepted invalid JSON")
	}
}

func TestBoundedMonitorOutput(t *testing.T) {
	var out boundedOutput
	payload := strings.Repeat("x", 2<<20)
	n, err := out.Write([]byte(payload))
	if n != len(payload) || err != nil || !out.overflow || out.Len() != 1<<20 {
		t.Fatal("output was not bounded")
	}
	_, _ = out.Write([]byte("more"))
	if out.Len() != 1<<20 {
		t.Fatal("output grew past limit")
	}
}

func TestMonitorCommandFailuresAndSeparateStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test CLI uses a POSIX shell")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if _, err := RunMonitorCommand(context.Background(), "ls"); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("missing CLI: %v", err)
	}
	cli := filepath.Join(dir, "sbx")
	for _, tc := range []struct{ script, want, wantError string }{
		{"printf 'warning on stderr' >&2\nprintf '{\"sandboxes\":[]}'", `{"sandboxes":[]}`, ""},
		{"printf 'Not authenticated to Docker' >&2\nexit 1", "", "not authenticated"},
		{"printf 'private-api-key' >&2\nexit 1", "", "command failed"},
	} {
		if err := os.WriteFile(cli, []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		data, err := RunMonitorCommand(context.Background(), "ls", "--json")
		if tc.wantError == "" {
			if err != nil || string(data) != tc.want {
				t.Fatalf("%s, %v", data, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), tc.wantError) || strings.Contains(err.Error(), "private-api-key") {
			t.Fatalf("unsafe/unexpected failure: %v", err)
		}
	}
	if err := os.WriteFile(cli, []byte("#!/bin/sh\nexec /bin/sleep 2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := RunMonitorCommand(ctx, "ls"); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout: %v", err)
	}
}
