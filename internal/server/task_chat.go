package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"anvil/internal/sandbox"
	taskpkg "anvil/internal/task"
)

// A task run's Claude Code conversation can be read back like a workspace's
// chat: from the run's sandbox while it works, and afterwards from the copy
// the run hands over as it ends (see internal/runner), kept in transcriptDir.

// storedTranscriptFile is the file name answered for a kept conversation, so
// the dashboard reads on from where it was.
const storedTranscriptFile = "stored"

type taskTranscriptKey struct{}

// ReportTaskTranscript hands over the Claude Code conversation of the task
// running under ctx. Outside a server task it does nothing.
func ReportTaskTranscript(ctx context.Context, data []byte) {
	if report, ok := ctx.Value(taskTranscriptKey{}).(func([]byte)); ok {
		report(data)
	}
}

// SetTranscriptDir sets where task runs' conversations are kept; without it
// they can only be read while the run works.
func (s *Server) SetTranscriptDir(dir string) {
	s.transcriptDir = dir
}

func (s *Server) transcriptPath(id string) string {
	if s.transcriptDir == "" || !taskpkg.ValidID(id) {
		return ""
	}
	return filepath.Join(s.transcriptDir, id+".jsonl")
}

func (s *Server) saveTaskTranscript(id string, data []byte) {
	path := s.transcriptPath(id)
	if path == "" {
		return
	}
	if err := os.MkdirAll(s.transcriptDir, 0o700); err != nil {
		s.logger.Warn("keep task conversation", "task_id", id, "error", err)
		return
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		s.logger.Warn("keep task conversation", "task_id", id, "error", err)
	}
}

// taskChatHandler is GET /tasks/{id}/chat?file=&offset=, answered like
// GET /sessions/{id}/agent/chat. State is working while the run works.
func (s *Server) taskChatHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	task := s.taskSnapshot(id)
	if task == nil {
		writeError(w, http.StatusNotFound, "task not found")
		return
	}
	if task.Agent != "claude" {
		writeError(w, http.StatusConflict, "only Claude Code runs keep their conversation")
		return
	}
	query := r.URL.Query()
	file := query.Get("file")
	offset, _ := strconv.ParseInt(query.Get("offset"), 10, 64)
	if offset < 0 {
		offset = 0
	}
	response, err := s.readStoredTranscript(id, file, offset)
	if errors.Is(err, os.ErrNotExist) && task.Status == "running" {
		if file == storedTranscriptFile {
			file, offset = "", 0
		} else if file != "" && !validTranscriptPath(file) {
			file = ""
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		output, execErr := s.codexRunner()(ctx, "exec", sandbox.Name(id), "--", "sh", "-lc", transcriptReadScript("", "", file, offset, 0, 0))
		// Before its sandbox is up and after it is gone, a running task has
		// nothing to read yet.
		response, err = chatResponse{Items: []chatItem{}}, nil
		if execErr == nil {
			response = transcriptReadResponse(output, file, offset, 0, "")
		}
		response.State = "working"
	}
	if errors.Is(err, os.ErrNotExist) {
		writeError(w, http.StatusNotFound, "this run kept no conversation")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "read the conversation: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, response)
}

// wholeLines is how much of a read to use: up to its last newline. A full read
// without one is inside a line too long to show, which is passed over.
func wholeLines(data []byte) int {
	if end := bytes.LastIndexByte(data, '\n') + 1; end > 0 || len(data) < chatReadLimit {
		return end
	}
	return len(data)
}

// readStoredTranscript reads a kept conversation on from offset.
func (s *Server) readStoredTranscript(id, file string, offset int64) (chatResponse, error) {
	path := s.transcriptPath(id)
	if path == "" {
		return chatResponse{}, os.ErrNotExist
	}
	f, err := os.Open(path)
	if err != nil {
		return chatResponse{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return chatResponse{}, err
	}
	response := chatResponse{File: storedTranscriptFile, Items: []chatItem{}}
	if file != storedTranscriptFile || offset > info.Size() {
		offset, response.Reset = 0, true
	}
	data, err := io.ReadAll(io.NewSectionReader(f, offset, chatReadLimit))
	if err != nil {
		return chatResponse{}, err
	}
	consumed := len(data)
	if offset+int64(consumed) < info.Size() {
		// Only whole lines; the rest comes with the next read.
		consumed = wholeLines(data)
	}
	response.Offset = offset + int64(consumed)
	response.More = response.Offset < info.Size()
	response.Items = parseClaudeTranscript(data[:consumed], transcriptCwd(data[:consumed]))
	return response, nil
}
