package server

import (
	"context"
	"testing"
	"time"
)

func TestRememberedEditorPortDoesNotHidePreviewPorts(t *testing.T) {
	s := &Server{previewPortCache: map[string]previewPortCacheEntry{}}
	s.rememberHostPort("abc", "13337", "32791")
	session := &Session{ID: "abc", Sandbox: &Sandbox{Name: "anvil-abc"}}

	// A wanted port that was remembered is served from the cache.
	ports, err := s.publishedHostPorts(context.Background(), session, "13337")
	if err != nil || ports["13337"] != "32791" {
		t.Fatalf("remembered port = %v, %v", ports, err)
	}

	s.mu.RLock()
	entry := s.previewPortCache["abc"]
	s.mu.RUnlock()
	if entry.complete {
		t.Fatal("remembered-only entry marked complete")
	}

	s.previewPortCache["abc"] = previewPortCacheEntry{hostPorts: map[string]string{"5173": "32786"}, expiresAt: time.Now().Add(time.Minute), complete: true}
	ports, err = s.publishedHostPorts(context.Background(), session, "")
	if err != nil || ports["5173"] != "32786" {
		t.Fatalf("complete cache not used: %v, %v", ports, err)
	}
}
