package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewerVersion(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"v1.2.0", "v1.1.9", true},
		{"v1.10.0", "v1.9.0", true},
		{"v1.2.0", "v1.2.0", false},
		{"v1.1.0", "v1.2.0", false},
		{"v1.2.0", "v1.2.0-rc.1", true},
		{"v1.2.0-rc.1", "v1.2.0", false},
		{"v2.0.0", "dev", false},
		{"v2.0.0", "61779ba", false},
	}
	for _, test := range tests {
		if got := newerVersion(test.a, test.b); got != test.want {
			t.Errorf("newerVersion(%q, %q) = %v, want %v", test.a, test.b, got, test.want)
		}
	}
}

func TestReleasesAPI(t *testing.T) {
	got, err := releasesAPI("https://git.example.com/owner/anvil/")
	if err != nil || got != "https://git.example.com/api/v1/repos/owner/anvil/releases" {
		t.Fatalf("got %q, %v", got, err)
	}
	if got, _ := releasesAPI("https://example.com/forgejo/owner/anvil"); got != "https://example.com/forgejo/api/v1/repos/owner/anvil/releases" {
		t.Fatalf("subpath: got %q", got)
	}
	if got, _ := releasesAPI("https://github.com/owner/anvil"); got != "https://api.github.com/repos/owner/anvil/releases" {
		t.Fatalf("github: got %q", got)
	}
	for _, bad := range []string{"", "ftp://x/a/b", "https://git.example.com/owner", "https://github.com/a/b/c"} {
		if _, err := releasesAPI(bad); err == nil {
			t.Errorf("releasesAPI(%q) should fail", bad)
		}
	}
}

func TestUpdateCheckAndRequest(t *testing.T) {
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/repos/owner/anvil/releases/latest" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"id":7,"tag_name":"v1.3.0","html_url":"https://git.example.com/owner/anvil/releases/tag/v1.3.0","body":"Fixes"}`))
	}))
	defer forge.Close()

	dir := t.TempDir()
	conf := filepath.Join(dir, "update.conf")
	os.WriteFile(conf, []byte("# comment\nANVIL_UPDATE_REPO="+forge.URL+"/owner/anvil\nANVIL_AUTO_UPDATE=false\n"), 0o644)
	requests := filepath.Join(dir, "requests")
	status := filepath.Join(dir, "status")
	os.Mkdir(requests, 0o755)
	os.Mkdir(status, 0o755)
	os.WriteFile(filepath.Join(status, "status.json"), []byte(`{"state":"succeeded","version":"v1.2.0","at":"2026-11-22T10:00:00Z"}`), 0o644)
	t.Setenv("ANVIL_UPDATE_CONF", conf)
	t.Setenv("ANVIL_UPDATE_REQUEST_DIR", requests)
	t.Setenv("ANVIL_UPDATE_STATUS_DIR", status)

	srv := New(nil, slog.Default())
	srv.SetVersion("v1.2.0")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/system/update", nil))
	var info updateInfo
	if err := json.NewDecoder(w.Body).Decode(&info); err != nil || w.Code != http.StatusOK {
		t.Fatalf("status %d: %v", w.Code, err)
	}
	if !info.Available || info.Latest == nil || info.Latest.Tag != "v1.3.0" || !info.Configured || info.AutoUpdate || info.Status == nil || info.Status.State != "succeeded" {
		t.Fatalf("unexpected info: %+v", info)
	}

	for _, body := range []string{`{"action":"update","version":"v1.3.0; rm -rf /"}`, `{"action":"reboot"}`} {
		w = httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/system/update", strings.NewReader(body)))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", body, w.Code)
		}
	}
	w = httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/system/update", strings.NewReader(`{"action":"update","version":"v1.3.0"}`)))
	if w.Code != http.StatusAccepted {
		t.Fatalf("request status %d: %s", w.Code, w.Body.String())
	}
	if data, _ := os.ReadFile(filepath.Join(requests, "request")); string(data) != "update v1.3.0\n" {
		t.Fatalf("request file = %q", data)
	}
}
