package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"anvil/internal/workspace"
)

func TestEnvironmentRecipeBuildAndGuide(t *testing.T) {
	srv := NewWithSessions(nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var builtDockerfile string
	srv.SetEnvironmentBuilder(func(ctx context.Context, tag string, dockerfile string, log io.Writer) (string, error) {
		builtDockerfile = dockerfile
		fmt.Fprintln(log, "step 1/3 done")
		return "registry.example/" + tag, nil
	}, func(ctx context.Context, image string, script string) (string, error) {
		return "python=Python 3.12.7\nmarp=@marp-team/marp-cli v4.0.3\nnode=v22.11.0\n", nil
	})
	handler := srv.Handler()
	call := func(method, path, body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		var decoded map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &decoded)
		return rec.Code, decoded
	}

	recipe := `{"tools":["python","marp","libreoffice"],"apt":["fonts-inter"],"npm":[],"pip":["python-pptx"],"setup":"fc-cache -f && echo 'it''s ready'"}`
	code, preview := call(http.MethodPost, "/environments/preview", `{"agent":"claude","name":"Presentations","recipe":`+recipe+`}`)
	if code != http.StatusOK {
		t.Fatalf("preview: %d %v", code, preview)
	}
	dockerfile := preview["dockerfile"].(string)
	for _, want := range []string{"FROM docker/sandbox-templates:claude-code", "USER root", "fonts-inter", "libreoffice-impress", "python3-pip", "npm install -g @marp-team/marp-cli", "pip install --no-cache-dir --break-system-packages python-pptx", "USER agent"} {
		if !strings.Contains(dockerfile, want) {
			t.Fatalf("Dockerfile is missing %q:\n%s", want, dockerfile)
		}
	}
	encoded := strings.Fields(dockerfile[strings.Index(dockerfile, "RUN echo ")+len("RUN echo "):])[0]
	if script, _ := base64.StdEncoding.DecodeString(encoded); !strings.Contains(string(script), "fc-cache -f && echo 'it''s ready'") {
		t.Fatalf("setup script not embedded intact: %q", script)
	}
	if code, _ := call(http.MethodPost, "/environments/preview", `{"agent":"claude","recipe":{"apt":["bad;rm -rf /"]}}`); code != http.StatusBadRequest {
		t.Fatal("unsafe package name accepted")
	}

	code, created := call(http.MethodPost, "/workspace-templates", `{"name":"Presentations","mode":"terminal","agent":"claude","recipe":`+recipe+`}`)
	if code != http.StatusCreated || created["kind"] != "recipe" || created["image"] != "" {
		t.Fatalf("create: %d %v", code, created)
	}
	id := created["id"].(string)
	if code, _ := call(http.MethodPost, "/workspace-templates/"+id+"/build", ""); code != http.StatusAccepted {
		t.Fatalf("build start: %d", code)
	}
	var env WorkspaceTemplate
	for i := 0; i < 100; i++ {
		srv.mu.RLock()
		env = *srv.workspaceTemplates[id]
		srv.mu.RUnlock()
		if env.BuildStatus != "building" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if env.BuildStatus != "ready" || env.Image != "registry.example/anvil-env/presentations:v1" || env.Version != 1 {
		t.Fatalf("after build: %s %q v%d %s", env.BuildStatus, env.Image, env.Version, env.BuildError)
	}
	if builtDockerfile != dockerfile || !strings.Contains(env.BuildLog, "step 1/3 done") {
		t.Fatal("build did not use the generated Dockerfile or lost its log")
	}
	if env.Installed["marp"] != "@marp-team/marp-cli v4.0.3" || !strings.Contains(env.Guide, "Marp is installed") || !strings.Contains(env.Guide, "Installed: Python 3.12.7") {
		t.Fatalf("guide/installed: %v\n%s", env.Installed, env.Guide)
	}
	// Regenerating keeps the person's own lines.
	edited := env.Guide + "\n- Keep slides to six bullets.\n"
	if regenerated := DraftGuide("Presentations", env.Recipe, env.Installed, edited); !strings.Contains(regenerated, "six bullets") || strings.Count(regenerated, "<!-- generated -->") != 1 {
		t.Fatalf("regenerate lost custom lines:\n%s", regenerated)
	}

	// A workspace started from the environment gets its guide in the agent instructions.
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv.setSession(&Session{ID: "w1", Status: "running", Template: env.Image, WorkspacePath: repo, Sandbox: &Sandbox{Name: "anvil-w1"}})
	srv.sandboxReadyHook("w1")(context.Background(), "")
	instructions, _ := os.ReadFile(filepath.Join(repo, ".git", workspace.AgentInstructionsFilename))
	if !strings.Contains(string(instructions), "## Environment: Presentations") || !strings.Contains(string(instructions), "Marp is installed") {
		t.Fatalf("instructions:\n%s", instructions)
	}
}
