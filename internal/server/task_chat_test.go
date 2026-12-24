package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func readTaskChat(t *testing.T, s *Server, query string) (int, chatResponse) {
	t.Helper()
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tasks/20261221-120000-abcd0123/chat"+query, nil))
	var response chatResponse
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
	}
	return w.Code, response
}

func TestTaskChatReadsTheRunsSandboxThenTheKeptCopy(t *testing.T) {
	const id = "20261221-120000-abcd0123"
	s := monitoringTestServer()
	s.SetTranscriptDir(t.TempDir())
	s.tasks[id] = &Task{ID: id, Status: "running", TaskDetails: TaskDetails{Agent: "claude"}}
	var script string
	s.codexCommand = func(_ context.Context, args ...string) ([]byte, error) {
		if strings.Join(args[:3], " ") != "exec anvil-"+id+" --" {
			t.Fatalf("args = %q", args)
		}
		script = args[len(args)-1]
		return []byte("ANVIL-TRANSCRIPT 999 0 999 /sandbox/.claude/projects/-work/a.jsonl\n" + testTranscript), nil
	}

	code, live := readTaskChat(t, s, "")
	if code != http.StatusOK || live.State != "working" || len(live.Items) == 0 || live.File == "" {
		t.Fatalf("%d %+v", code, live)
	}
	if !strings.Contains(script, `/projects/*/*.jsonl`) {
		t.Fatalf("a task run's transcript is in any project directory: %s", script)
	}

	// The run ended and handed over its conversation; the sandbox is gone.
	s.codexCommand = func(context.Context, ...string) ([]byte, error) { return nil, errors.New("no sandbox") }
	s.saveTaskTranscript(id, []byte(testTranscript))
	s.tasks[id].Status = "completed"
	code, kept := readTaskChat(t, s, "?file="+live.File+"&offset=10")
	if code != http.StatusOK || !kept.Reset || kept.File != storedTranscriptFile || kept.State != "" || kept.More || len(kept.Items) != len(live.Items) {
		t.Fatalf("%d %+v", code, kept)
	}
	code, again := readTaskChat(t, s, "?file=stored&offset="+strconv.FormatInt(kept.Offset, 10))
	if code != http.StatusOK || again.Reset || len(again.Items) != 0 {
		t.Fatalf("reading on from the end: %d %+v", code, again)
	}
}

func TestTaskChatWithoutConversation(t *testing.T) {
	const id = "20261221-120000-abcd0123"
	s := monitoringTestServer()
	s.SetTranscriptDir(t.TempDir())
	s.tasks[id] = &Task{ID: id, Status: "completed", TaskDetails: TaskDetails{Agent: "claude"}}
	if code, _ := readTaskChat(t, s, ""); code != http.StatusNotFound {
		t.Fatalf("a run that kept nothing: %d", code)
	}
	s.tasks[id].Agent = "opencode"
	if code, _ := readTaskChat(t, s, ""); code != http.StatusConflict {
		t.Fatalf("an OpenCode run: %d", code)
	}
}
