package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"anvil/internal/sandbox"
)

func TestCollectSandboxStorage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ANVIL_WORKSPACE_ROOT", root)
	workspace := filepath.Join(root, "anvil-1", "repo")
	if err := os.MkdirAll(filepath.Join(workspace, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(workspace, "a"), make([]byte, 100), 0o644)
	os.WriteFile(filepath.Join(workspace, "sub", "b"), make([]byte, 50), 0o644)
	os.Symlink("/", filepath.Join(workspace, "outside"))
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "c"), make([]byte, 10), 0o644)

	s := monitoringTestServer()
	var execs []string
	s.systemCommand = func(_ context.Context, args ...string) ([]byte, error) {
		execs = append(execs, args[1])
		if args[1] == "broken" {
			return nil, errors.New("exec failed")
		}
		return []byte("Filesystem 1024-blocks Used Available Capacity Mounted on\noverlay 2000 1000 1000 50% /\n"), nil
	}
	result := s.collectSandboxStorage(context.Background(), []sandbox.InventoryEntry{
		{Name: "running", Status: "running", Workspaces: []string{workspace}},
		{Name: "stopped", Status: "stopped", Workspaces: []string{workspace}},
		{Name: "elsewhere", Status: "running", Workspaces: []string{outside, root}},
		{Name: "broken", Status: "running"},
	})
	if len(execs) != 3 || execs[0] != "running" || execs[1] != "elsewhere" {
		t.Fatalf("exec'd into %v; stopped sandboxes must be left alone", execs)
	}
	running := result["running"]
	if running.WorkspaceBytes == nil || *running.WorkspaceBytes != 150 || *running.DiskUsedBytes != 1000*1024 || *running.DiskTotalBytes != 2000*1024 || running.CheckedAt.IsZero() {
		t.Fatalf("running: %+v", running)
	}
	if stopped := result["stopped"]; stopped.WorkspaceBytes == nil || stopped.DiskUsedBytes != nil {
		t.Fatalf("stopped: %+v", stopped)
	}
	if elsewhere := result["elsewhere"]; elsewhere.WorkspaceBytes != nil {
		t.Fatal("measured a path outside the workspace roots, or the root itself")
	}
	if broken := result["broken"]; broken.DiskUsedBytes != nil || broken.CheckedAt.IsZero() {
		t.Fatalf("broken: %+v", broken)
	}
}

func TestSystemShowsMeasuredStorage(t *testing.T) {
	s := monitoringTestServer()
	s.systemCommand = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "ls" {
			return []byte(`[{"name":"box","status":"running"},{"name":"new","status":"running"}]`), nil
		}
		return []byte("v1"), nil
	}
	collected := make(chan []sandbox.InventoryEntry, 1)
	used := uint64(42)
	s.systemStorage = func(_ context.Context, rows []sandbox.InventoryEntry) map[string]sandboxStorage {
		collected <- rows
		return map[string]sandboxStorage{"box": {DiskUsedBytes: &used, CheckedAt: time.Now()}}
	}
	if first := readSystem(t, s); first.Sandboxes[0].Storage != nil {
		t.Fatal("storage before it was measured")
	}
	if rows := <-collected; len(rows) != 2 {
		t.Fatalf("measured %v", rows)
	}
	for i := 0; i < 100 && s.storageSnapshot() == nil; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	s.systemCache = nil
	result := readSystem(t, s)
	if result.Sandboxes[0].Storage == nil || *result.Sandboxes[0].Storage.DiskUsedBytes != 42 || result.Sandboxes[1].Storage != nil {
		t.Fatalf("%+v", result.Sandboxes)
	}
	select {
	case <-collected:
		t.Fatal("measured again within the interval")
	default:
	}
}
