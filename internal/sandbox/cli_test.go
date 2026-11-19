package sandbox

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestParseHostPortsFormats(t *testing.T) {
	output := `127.0.0.1:32768->4096/tcp
  ✓ sandbox anvil-1 — started
Published 127.0.0.1:32775 -> 3000/tcp4
HOST IP     HOST PORT   SANDBOX PORT   PROTOCOL
127.0.0.1   32769       5173           tcp
127.0.0.1   32770       8080           tcp4
::1         32771       9000           tcp
`
	want := map[string]string{"4096": "32768", "3000": "32775", "5173": "32769", "8080": "32770"}
	if got := ParseHostPorts(output); !reflect.DeepEqual(got, want) {
		t.Fatalf("ports = %#v, want %#v", got, want)
	}
}

func TestParseHostPortsIgnoresUDPAndInvalidPorts(t *testing.T) {
	output := "Published 127.0.0.1:32775 -> 53/udp4\n127.0.0.1   99999   4096   tcp\n"
	if got := ParseHostPorts(output); len(got) != 0 {
		t.Fatalf("ports = %#v, want none", got)
	}
}

func fakeSBX(t *testing.T, script string) {
	t.Helper()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "sbx"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestRunCLIBoundsConcurrentProcesses(t *testing.T) {
	fakeSBX(t, "sleep 0.3\n")
	started := time.Now()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := RunCLI(context.Background(), "ls"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if elapsed := time.Since(started); elapsed < 550*time.Millisecond {
		t.Fatalf("4 calls with limit %d finished in %s; expected at least two rounds", maxConcurrentCLI, elapsed)
	}
}

func TestCreateSessionReturnsPublishedPorts(t *testing.T) {
	fakeSBX(t, "echo '  ✓ sandbox anvil-s1 — started'\necho 'Published 127.0.0.1:32775 -> 4096/tcp4'\n")
	ports, err := NewSBX(io.Discard, io.Discard).CreateSession(context.Background(), SessionSpec{ID: "s1", WorkspacePath: "/repo", PublishPorts: []string{"4096"}})
	if err != nil || ports["4096"] != "32775" {
		t.Fatalf("ports = %#v, err = %v", ports, err)
	}
}

func TestListSandboxNamesSkipsWarnings(t *testing.T) {
	fakeSBX(t, "echo 'WARN: docker hub refresh lock held by another process: context deadline exceeded'\necho anvil-a\necho anvil-b\n")
	names, err := ListSandboxNames(context.Background())
	if err != nil || !reflect.DeepEqual(names, []string{"anvil-a", "anvil-b"}) {
		t.Fatalf("names = %#v, err = %v", names, err)
	}
}

func TestSessionCreateArgsApplyResourceLimits(t *testing.T) {
	t.Setenv("ANVIL_SANDBOX_MEMORY", "2560m")
	t.Setenv("ANVIL_SANDBOX_CPUS", "3")
	got := buildSBXSessionCreateArgs("anvil-s1", SessionSpec{WorkspacePath: "/repo"}, "opencode")
	want := []string{"create", "--name", "anvil-s1", "--memory", "2560m", "--cpus", "3", "opencode", "/repo"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args = %#v, want %#v", got, want)
	}
}
