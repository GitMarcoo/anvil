package sandbox

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

func TestParseSecretServicesShapes(t *testing.T) {
	cases := map[string][]string{
		"WARN: lock\n[{\"service\":\"anthropic\",\"scope\":\"global\"},{\"service\":\"openai\"}]": {"anthropic", "openai"},
		`{"secrets":[{"name":"github"}]}`: {"github"},
		`["xai","not-a-service"]`:         {"xai"},
		"No secrets stored.":              {},
	}
	for output, want := range cases {
		got, err := parseSecretServices([]byte(output))
		if err != nil {
			t.Fatalf("%q: %v", output, err)
		}
		if len(got) != len(want) {
			t.Fatalf("%q: got %v, want %v", output, got, want)
		}
		for _, service := range want {
			if !got[service] {
				t.Fatalf("%q: missing %s in %v", output, service, got)
			}
		}
	}
}

func TestSetSecretPassesValueOnStdin(t *testing.T) {
	record := filepath.Join(t.TempDir(), "record")
	fakeSBX(t, "echo \"$@\" > "+record+".args\ncat > "+record+".stdin\n")
	if err := SetSecret(context.Background(), "anthropic", "  sk-test  "); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(record + ".args")
	stdin, _ := os.ReadFile(record + ".stdin")
	if strings.TrimSpace(string(args)) != "secret set anthropic" || string(stdin) != "sk-test\n" {
		t.Fatalf("args = %q, stdin = %q", args, stdin)
	}
	if err := SetSecret(context.Background(), "unknown", "x"); err == nil {
		t.Fatal("expected unsupported service error")
	}
}

func writeTarGz(t *testing.T, entries []tar.Header, bodies map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, header := range entries {
		header := header
		body := bodies[header.Name]
		header.Size = int64(len(body))
		if err := tw.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if body != "" {
			_, _ = tw.Write([]byte(body))
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestExtractCodeServerStripsTopDirAndRejectsEscapes(t *testing.T) {
	good := writeTarGz(t, []tar.Header{
		{Name: "code-server-1-linux-amd64/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "code-server-1-linux-amd64/bin/code-server", Typeflag: tar.TypeReg, Mode: 0o755},
		{Name: "code-server-1-linux-amd64/lib/node", Typeflag: tar.TypeSymlink, Linkname: "../bin/code-server"},
	}, map[string]string{"code-server-1-linux-amd64/bin/code-server": "#!/bin/sh\n"})
	dest := t.TempDir()
	if err := extractCodeServer(bytes.NewReader(good), dest); err != nil {
		t.Fatal(err)
	}
	if !isExecutable(filepath.Join(dest, "bin", "code-server")) {
		t.Fatal("bin/code-server missing or not executable")
	}
	for name, header := range map[string]tar.Header{
		"traversal":     {Name: "top/../../evil", Typeflag: tar.TypeReg, Mode: 0o644},
		"absolute link": {Name: "top/link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		"escaping link": {Name: "top/link", Typeflag: tar.TypeSymlink, Linkname: "../../../etc"},
	} {
		archive := writeTarGz(t, []tar.Header{header}, nil)
		if err := extractCodeServer(bytes.NewReader(archive), t.TempDir()); err == nil {
			t.Fatalf("%s: expected rejection", name)
		}
	}
}

func TestInstallCodeServerCopiesFromCache(t *testing.T) {
	cacheRoot := t.TempDir()
	t.Setenv("ANVIL_CACHE_DIR", cacheRoot)
	cached, err := codeServerCacheDir()
	if err != nil {
		t.Skip(err)
	}
	if err := os.MkdirAll(filepath.Join(cached, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cached, "bin", "code-server"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("bin/code-server", filepath.Join(cached, "entry")); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	if err := InstallCodeServer(context.Background(), workspace); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(workspace, ".git", "anvil-vscode", "code-server")
	if !isExecutable(filepath.Join(installed, "bin", "code-server")) {
		t.Fatal("code-server not installed into workspace")
	}
	if link, err := os.Readlink(filepath.Join(installed, "entry")); err != nil || link != "bin/code-server" {
		t.Fatalf("symlink = %q, %v", link, err)
	}
	info, _ := os.Stat(filepath.Join(installed, "bin", "code-server"))
	cachedInfo, _ := os.Stat(filepath.Join(cached, "bin", "code-server"))
	if os.SameFile(info, cachedInfo) {
		t.Fatal("workspace copy must not share the cache file")
	}
}

func TestKeepAttachedStopsWhenSandboxIsGone(t *testing.T) {
	calls := filepath.Join(t.TempDir(), "calls")
	fakeSBX(t, "echo x >> "+calls+"\necho 'error: sandbox not found' >&2\nexit 1\n")
	done := make(chan struct{})
	go func() { keepAttached("anvil-gone"); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("keep-alive kept retrying a removed sandbox")
	}
	data, _ := os.ReadFile(calls)
	if strings.Count(string(data), "x") != 1 {
		t.Fatalf("exec calls = %q, want exactly one", data)
	}
}
