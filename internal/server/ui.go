package server

import (
	"bytes"
	"compress/gzip"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func init() {
	// The installable app's manifest (web/public/manifest.webmanifest).
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
}

// spaFileServer serves the built UI. Vite fingerprints files under assets/, so
// they are cached by browsers indefinitely, while index.html is revalidated so a
// deploy is picked up on the next load. Text assets are gzipped once and kept in
// memory, which matters for phones on slow links.
func spaFileServer(dir string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	cache := &gzipCache{entries: map[string]gzipEntry{}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := filepath.Join(dir, filepath.FromSlash(filepath.Clean("/"+r.URL.Path)))
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			path = filepath.Join(dir, "index.html")
			if info, err = os.Stat(path); err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Cache-Control", "no-cache")
			cache.serve(w, r, path, info, func() { http.ServeFile(w, r, path) })
			return
		}
		if strings.HasPrefix(strings.TrimPrefix(r.URL.Path, "/"), "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		cache.serve(w, r, path, info, func() { files.ServeHTTP(w, r) })
	})
}

type gzipEntry struct {
	modTime time.Time
	size    int64
	body    []byte
}

type gzipCache struct {
	mu      sync.Mutex
	entries map[string]gzipEntry
}

func (c *gzipCache) serve(w http.ResponseWriter, r *http.Request, path string, info os.FileInfo, fallback func()) {
	contentType := mime.TypeByExtension(filepath.Ext(path))
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") || !compressibleType(contentType) {
		fallback()
		return
	}
	body, ok := c.get(path, info)
	if !ok {
		fallback()
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Add("Vary", "Accept-Encoding")
	r.Header.Del("Range")
	http.ServeContent(w, r, "", info.ModTime(), bytes.NewReader(body))
}

func (c *gzipCache) get(path string, info os.FileInfo) ([]byte, bool) {
	c.mu.Lock()
	entry, ok := c.entries[path]
	c.mu.Unlock()
	if ok && entry.modTime.Equal(info.ModTime()) && entry.size == info.Size() {
		return entry.body, true
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var compressed bytes.Buffer
	writer, _ := gzip.NewWriterLevel(&compressed, gzip.BestCompression)
	_, _ = writer.Write(raw)
	if writer.Close() != nil {
		return nil, false
	}
	c.mu.Lock()
	c.entries[path] = gzipEntry{modTime: info.ModTime(), size: info.Size(), body: compressed.Bytes()}
	c.mu.Unlock()
	return compressed.Bytes(), true
}

func compressibleType(contentType string) bool {
	for _, prefix := range []string{"text/", "application/javascript", "application/json", "application/manifest+json", "image/svg+xml"} {
		if strings.HasPrefix(contentType, prefix) {
			return true
		}
	}
	return false
}
