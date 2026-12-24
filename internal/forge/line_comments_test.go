package forge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAddLineComments(t *testing.T) {
	for provider, want := range map[string]struct{ path, body string }{
		"forgejo": {"/pulls/7/reviews", `"new_position":12`},
		"github":  {"/pulls/7/comments", `"line":12`},
		"gitlab":  {"/merge_requests/7/discussions", `"new_line":12`},
	} {
		posts := []string{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(map[string]any{"diff_refs": map[string]string{"base_sha": "b", "start_sha": "s", "head_sha": "c1"}})
				return
			}
			body, _ := io.ReadAll(r.Body)
			posts = append(posts, r.URL.Path+" "+string(body))
			if provider != "forgejo" && strings.Contains(string(body), "untouched.go") {
				http.Error(w, `{"message":"line is not in the diff"}`, http.StatusUnprocessableEntity)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		}))
		host, err := NewHost(provider, server.URL, "tok", nil)
		if err != nil {
			t.Fatal(err)
		}
		placed, err := host.AddLineComments(context.Background(), Repository{Owner: "o", Name: "r"}, 7, "c1", "Round 1", []LineComment{{"untouched.go", 1, "x"}, {"a.go", 12, "nil"}})
		server.Close()
		if err != nil || len(placed) == 0 || placed[len(placed)-1].Index != 1 || (provider != "forgejo" && len(placed) != 1) {
			t.Errorf("%s: placed %v, %v", provider, placed, err)
		}
		if last := posts[len(posts)-1]; !strings.Contains(last, want.path) || !strings.Contains(last, want.body) || !strings.Contains(last, "c1") {
			t.Errorf("%s posted %s", provider, last)
		}
	}
}

func TestResolveLineComment(t *testing.T) {
	for provider, want := range map[string]string{
		"forgejo": `PATCH /api/v1/repos/o/r/issues/comments/12 {"body":"done"}`,
		"github":  `resolveReviewThread`,
		"gitlab":  `PUT /api/v4/projects/o/r/merge_requests/7/discussions/12 {"resolved":true}`,
	} {
		last := ""
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			last = r.Method + " " + r.URL.Path + " " + string(body)
			_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[{"id":"other","comments":{"nodes":[{"databaseId":5}]}},{"id":"T12","comments":{"nodes":[{"databaseId":12}]}}]}}}}}`))
		}))
		host, err := NewHost(provider, server.URL, "tok", nil)
		if err != nil {
			t.Fatal(err)
		}
		err = host.ResolveLineComment(context.Background(), Repository{Owner: "o", Name: "r"}, 7, "12", "done")
		server.Close()
		if err != nil || !strings.Contains(last, want) || (provider == "github" && (!strings.Contains(last, "T12") || !strings.Contains(last, "/api/graphql"))) {
			t.Errorf("%s: %s, %v", provider, last, err)
		}
	}
}
