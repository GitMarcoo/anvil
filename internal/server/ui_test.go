package server

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSPAFileServerGzipsAndCachesAssets(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := strings.Repeat("console.log('anvil');\n", 200)
	if err := os.WriteFile(filepath.Join(dir, "assets", "app-abc.js"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>ui</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	handler := spaFileServer(dir)

	req := httptest.NewRequest(http.MethodGet, "/assets/app-abc.js", nil)
	req.URL.Path = "assets/app-abc.js"
	req.Header.Set("Accept-Encoding", "gzip, br")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("headers = %v", rec.Header())
	}
	reader, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(reader)
	if string(body) != script {
		t.Fatalf("decompressed body mismatch")
	}

	req = httptest.NewRequest(http.MethodGet, "/sessions/x", nil)
	req.URL.Path = "sessions/x"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Body.String() != "<html>ui</html>" || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("fallback = %q, headers %v", rec.Body.String(), rec.Header())
	}
}

func TestSPAFileServerStaysInsideDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "ui")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("index"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.URL.Path = "../secret.txt"
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	spaFileServer(dir).ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "secret") {
		t.Fatal("served a file outside the UI directory")
	}
}
