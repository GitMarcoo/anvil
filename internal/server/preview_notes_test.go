package server

import (
	"strings"
	"testing"
)

func TestPreviewErrorRecorder(t *testing.T) {
	page := withPreviewErrorRecorder([]byte(`<!doctype html><html><HEAD lang="en"><title>x</title></head><body></body></html>`))
	if !strings.Contains(string(page), `<HEAD lang="en"><script data-anvil-notes>`) || !strings.Contains(string(page), `src="/ui/preview-notes.js"`) {
		t.Fatalf("page = %s", page)
	}
	if again := withPreviewErrorRecorder(page); string(again) != string(page) {
		t.Fatal("the recorder was added twice")
	}
	for _, fragment := range []string{`<div>partial</div>`, `<header>top</header>`} {
		if got := withPreviewErrorRecorder([]byte(fragment)); string(got) != fragment {
			t.Fatalf("a fragment changed: %s", got)
		}
	}
	// Anvil rewrites "/... paths in preview pages; the recorder has none.
	if strings.Contains(previewErrorRecorder, `"/`) || strings.Contains(previewErrorRecorder, `'/`) {
		t.Fatal("the recorder would be rewritten")
	}
}
