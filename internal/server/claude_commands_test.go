package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseSlashCommands(t *testing.T) {
	got := parseSlashCommands("project\tcommand\treview-pr\tReview the diff \n" +
		"user\tcommand\treview-pr\tshadowed by the project's\n" +
		"user\tskill\tpdf\tPDF   things\x07\n" +
		"user\tcommand\tbad name\tspaces are not allowed\n" +
		"other\tcommand\tx\tunknown source\n" +
		"project\tcommand\tdeploy\n")
	want := []slashCommand{
		{Name: "deploy", Source: "project", Kind: "command"},
		{Name: "pdf", Description: "PDF things", Source: "user", Kind: "skill"},
		{Name: "review-pr", Description: "Review the diff", Source: "project", Kind: "command"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("command %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestAgentCommandsListsTheSandboxsCommands(t *testing.T) {
	s, _ := chatTestServer(t)
	var script string
	s.codexCommand = func(_ context.Context, args ...string) ([]byte, error) {
		script = args[len(args)-1]
		return []byte("project\tskill\tship-it\tDeploy it\n"), nil
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sessions/work/agent/commands", nil))
	var got struct{ Commands []slashCommand }
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != http.StatusOK || len(got.Commands) != 1 || got.Commands[0].Name != "ship-it" {
		t.Fatalf("status %d, body %s", w.Code, w.Body.String())
	}
	if !strings.Contains(script, "/.claude/commands") && !strings.Contains(script, "list project '") {
		t.Fatalf("script = %s", script)
	}
}
