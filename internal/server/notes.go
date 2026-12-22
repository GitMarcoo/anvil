package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"anvil/internal/safefs"
	taskpkg "anvil/internal/task"
)

// Notes are things a person spots in a workspace's preview, or in Anvil
// itself, and marks with a comment, the element they point at, a screenshot
// and the page's recent errors. They wait in the person's list until they
// hand one or several to a Claude Code agent, which gets them in its chat
// with the screenshots in its workspace.

// Note is one marked spot.
type Note struct {
	ID      string `json:"id"`
	OwnerID string `json:"ownerId,omitempty"`
	// Source is preview (an app in a workspace) or anvil (Anvil's own pages).
	Source       string `json:"source"`
	Repo         string `json:"repo,omitempty"`
	SessionID    string `json:"sessionId,omitempty"`
	SessionTitle string `json:"sessionTitle,omitempty"`
	// Port is the previewed app's port.
	Port       int          `json:"port,omitempty"`
	PageURL    string       `json:"pageUrl,omitempty"`
	Viewport   string       `json:"viewport,omitempty"`
	Element    *NoteElement `json:"element,omitempty"`
	Comment    string       `json:"comment"`
	Errors     []string     `json:"errors,omitempty"`
	Screenshot bool         `json:"screenshot,omitempty"`
	// Status is open, sending, sent or done.
	Status    string    `json:"status"`
	Sent      *NoteSent `json:"sent,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// NoteElement is what the note points at.
type NoteElement struct {
	Selector string `json:"selector,omitempty"`
	Text     string `json:"text,omitempty"`
	HTML     string `json:"html,omitempty"`
}

// NoteSent is where a note went.
type NoteSent struct {
	Session string    `json:"session"`
	Thread  string    `json:"thread,omitempty"`
	Error   string    `json:"error,omitempty"`
	At      time.Time `json:"at"`
}

type NoteStore interface {
	LoadNotes(ctx context.Context) ([]*Note, error)
	SaveNote(ctx context.Context, note *Note) error
	DeleteNote(ctx context.Context, id string) error
}

const (
	noteScreenshotLimit = 6 << 20
	noteSendLimit       = 50
	notesKeptLimit      = 2000
)

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

type noteState struct {
	mu    sync.Mutex
	notes map[string]*Note
	store NoteStore
	dir   string
}

func (s *Server) notesState() *noteState {
	s.notesOnce.Do(func() { s.notes = &noteState{notes: map[string]*Note{}} })
	return s.notes
}

// SetNoteStore loads the notes; screenshots are kept in dir.
func (s *Server) SetNoteStore(ctx context.Context, store NoteStore, dir string) error {
	notes, err := store.LoadNotes(ctx)
	if err != nil {
		return err
	}
	state := s.notesState()
	state.mu.Lock()
	defer state.mu.Unlock()
	state.store, state.dir = store, dir
	for _, note := range notes {
		if note.Status == "sending" {
			note.Status = "open"
			note.Sent = &NoteSent{Error: "Anvil restarted before it was sent", At: time.Now().UTC()}
		}
		state.notes[note.ID] = note
	}
	return nil
}

func (n *noteState) screenshotPath(id string) string {
	if n.dir == "" || !taskpkg.ValidID(strings.TrimPrefix(id, "note-")) {
		return ""
	}
	return filepath.Join(n.dir, id+".png")
}

func (s *Server) saveNote(note *Note) *Note {
	state := s.notesState()
	note.UpdatedAt = time.Now().UTC()
	copy := cloneNote(note)
	state.mu.Lock()
	state.notes[note.ID] = cloneNote(note)
	store := state.store
	state.mu.Unlock()
	if store != nil {
		if err := store.SaveNote(context.Background(), copy); err != nil {
			s.logger.Warn("save note", "note_id", note.ID, "error", err)
		}
	}
	return copy
}

func cloneNote(note *Note) *Note {
	data, _ := json.Marshal(note)
	var copy Note
	_ = json.Unmarshal(data, &copy)
	copy.OwnerID = note.OwnerID
	return &copy
}

// note returns a copy of the caller's note.
func (s *Server) note(r *http.Request, id string) *Note {
	state := s.notesState()
	state.mu.Lock()
	defer state.mu.Unlock()
	note := state.notes[id]
	if note == nil || !s.canSee(r, note.OwnerID) {
		return nil
	}
	return cloneNote(note)
}

func (s *Server) listNotes(w http.ResponseWriter, r *http.Request) {
	state := s.notesState()
	state.mu.Lock()
	notes := []*Note{}
	open := 0
	for _, note := range state.notes {
		if s.canSee(r, note.OwnerID) {
			notes = append(notes, cloneNote(note))
			if note.Status == "open" {
				open++
			}
		}
	}
	state.mu.Unlock()
	sort.Slice(notes, func(i, j int) bool { return notes[i].CreatedAt.After(notes[j].CreatedAt) })
	if r.URL.Query().Get("count") != "" {
		writeJSON(w, http.StatusOK, map[string]int{"open": open})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notes": notes, "open": open})
}

type noteRequest struct {
	Source     string       `json:"source"`
	Repo       string       `json:"repo"`
	SessionID  string       `json:"sessionId"`
	Port       int          `json:"port"`
	PageURL    string       `json:"pageUrl"`
	Viewport   string       `json:"viewport"`
	Element    *NoteElement `json:"element"`
	Comment    string       `json:"comment"`
	Errors     []string     `json:"errors"`
	Screenshot string       `json:"screenshot"` // a data:image/png;base64 URL
}

func (s *Server) createNote(w http.ResponseWriter, r *http.Request) {
	var req noteRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, noteScreenshotLimit*2)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json or too large")
		return
	}
	req.Comment = strings.TrimSpace(req.Comment)
	if req.Comment == "" && req.Element == nil && req.Screenshot == "" {
		writeError(w, http.StatusBadRequest, "write what you noticed")
		return
	}
	if req.Source != "anvil" {
		req.Source = "preview"
	}
	id, err := taskpkg.NewID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create note id")
		return
	}
	note := &Note{ID: "note-" + id, OwnerID: ownerOf(r), Source: req.Source, Comment: oneLineKeepBreaks(req.Comment, 4000),
		Port: req.Port, PageURL: oneLine(req.PageURL, 1000), Viewport: oneLine(req.Viewport, 40), Status: "open", CreatedAt: time.Now().UTC()}
	if req.SessionID != "" {
		session := s.sessionSnapshot(req.SessionID)
		if session == nil || !s.canSee(r, session.OwnerID) {
			writeError(w, http.StatusNotFound, "workspace not found")
			return
		}
		note.SessionID, note.SessionTitle, note.Repo = session.ID, oneLine(sessionLabel(session), 120), session.RepositoryURL
	} else if host, _ := repoLocation(req.Repo); host != "" {
		note.Repo = oneLine(req.Repo, 500)
	}
	if req.Element != nil {
		note.Element = &NoteElement{Selector: oneLine(req.Element.Selector, 500), Text: oneLine(req.Element.Text, 500), HTML: oneLine(req.Element.HTML, 2000)}
	}
	for _, line := range req.Errors {
		if line = oneLine(line, 500); line != "" && len(note.Errors) < 30 {
			note.Errors = append(note.Errors, line)
		}
	}
	if req.Screenshot != "" {
		data, err := decodePNGDataURL(req.Screenshot)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		state := s.notesState()
		path := state.screenshotPath(note.ID)
		if path != "" {
			if err := os.MkdirAll(state.dir, 0o700); err == nil && os.WriteFile(path, data, 0o600) == nil {
				note.Screenshot = true
			} else {
				s.logger.Warn("save note screenshot", "note_id", note.ID)
			}
		}
	}
	s.trimNotes(note.OwnerID)
	writeJSON(w, http.StatusCreated, s.saveNote(note))
}

// trimNotes drops an owner's oldest done notes past notesKeptLimit.
func (s *Server) trimNotes(owner string) {
	state := s.notesState()
	state.mu.Lock()
	mine := []*Note{}
	for _, note := range state.notes {
		if note.OwnerID == owner {
			mine = append(mine, note)
		}
	}
	state.mu.Unlock()
	if len(mine) < notesKeptLimit {
		return
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].CreatedAt.Before(mine[j].CreatedAt) })
	for _, note := range mine[:len(mine)-notesKeptLimit+1] {
		if note.Status == "done" {
			s.removeNote(note.ID)
		}
	}
}

func decodePNGDataURL(raw string) ([]byte, error) {
	encoded, ok := strings.CutPrefix(raw, "data:image/png;base64,")
	if !ok {
		return nil, errors.New("the screenshot must be a PNG data URL")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || !bytes.HasPrefix(data, pngMagic) {
		return nil, errors.New("the screenshot is not a PNG")
	}
	if len(data) > noteScreenshotLimit {
		return nil, errors.New("the screenshot is larger than 6 MB")
	}
	return data, nil
}

// oneLineKeepBreaks trims text to limit runes, keeping its line breaks.
func oneLineKeepBreaks(text string, limit int) string {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if runes := []rune(text); len(runes) > limit {
		text = string(runes[:limit]) + "…"
	}
	return text
}

func sessionLabel(session *Session) string {
	if session.Title != "" {
		return session.Title
	}
	host, path := repoLocation(session.RepositoryURL)
	if host == "" {
		return session.ID
	}
	return strings.TrimSuffix(path, ".git")
}

type noteUpdate struct {
	Comment *string `json:"comment"`
	Status  *string `json:"status"`
}

func (s *Server) updateNote(w http.ResponseWriter, r *http.Request) {
	note := s.note(r, r.PathValue("id"))
	if note == nil {
		writeError(w, http.StatusNotFound, "note not found")
		return
	}
	var req noteUpdate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if req.Comment != nil {
		note.Comment = oneLineKeepBreaks(*req.Comment, 4000)
	}
	if req.Status != nil {
		if *req.Status != "open" && *req.Status != "done" {
			writeError(w, http.StatusBadRequest, "status must be open or done")
			return
		}
		if note.Status == "sending" {
			writeError(w, http.StatusConflict, "the note is being sent")
			return
		}
		note.Status = *req.Status
	}
	writeJSON(w, http.StatusOK, s.saveNote(note))
}

func (s *Server) deleteNote(w http.ResponseWriter, r *http.Request) {
	note := s.note(r, r.PathValue("id"))
	if note == nil {
		writeError(w, http.StatusNotFound, "note not found")
		return
	}
	s.removeNote(note.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) removeNote(id string) {
	state := s.notesState()
	state.mu.Lock()
	delete(state.notes, id)
	store, path := state.store, state.screenshotPath(id)
	state.mu.Unlock()
	if path != "" {
		_ = os.Remove(path)
	}
	if store != nil {
		if err := store.DeleteNote(context.Background(), id); err != nil {
			s.logger.Warn("delete note", "note_id", id, "error", err)
		}
	}
}

func (s *Server) noteScreenshot(w http.ResponseWriter, r *http.Request) {
	note := s.note(r, r.PathValue("id"))
	path := ""
	if note != nil && note.Screenshot {
		path = s.notesState().screenshotPath(note.ID)
	}
	data, err := os.ReadFile(path)
	if path == "" || err != nil {
		writeError(w, http.StatusNotFound, "no screenshot")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(data)
}

// --- sending to an agent ------------------------------------------------------------

type noteSendRequest struct {
	IDs []string `json:"ids"`
	// Session and Thread are the agent to send to. Without Session, a new
	// workspace starts on Repo.
	Session     string `json:"session"`
	Thread      string `json:"thread"`
	Repo        string `json:"repo"`
	Instruction string `json:"instruction"`
}

func (s *Server) sendNotes(w http.ResponseWriter, r *http.Request) {
	var req noteSendRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if len(req.IDs) == 0 || len(req.IDs) > noteSendLimit {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("pick between 1 and %d notes", noteSendLimit))
		return
	}
	owner := ownerOf(r)
	notes := []*Note{}
	for _, id := range req.IDs {
		note := s.note(r, id)
		if note == nil {
			writeError(w, http.StatusNotFound, "note not found")
			return
		}
		if note.Status == "sending" {
			writeError(w, http.StatusConflict, "a note is already being sent")
			return
		}
		if !slices.ContainsFunc(notes, func(other *Note) bool { return other.ID == note.ID }) {
			notes = append(notes, note)
		}
	}
	sort.Slice(notes, func(i, j int) bool { return notes[i].CreatedAt.Before(notes[j].CreatedAt) })
	var session *Session
	if req.Session != "" {
		session = s.sessionSnapshot(req.Session)
		if session == nil || session.Status == "deleted" || !s.canSee(r, session.OwnerID) {
			writeError(w, http.StatusNotFound, "workspace not found")
			return
		}
		if req.Thread != "" {
			if validThreadID(req.Thread) != nil {
				writeError(w, http.StatusBadRequest, "invalid session")
				return
			}
			if _, thread := s.findThread(session.ID, req.Thread); thread == nil {
				writeError(w, http.StatusNotFound, "session not found")
				return
			}
		}
	} else {
		if host, _ := repoLocation(req.Repo); host == "" {
			writeError(w, http.StatusBadRequest, "pick a workspace or a repository")
			return
		}
		if s.creator == nil {
			writeError(w, http.StatusNotImplemented, "workspaces are not configured")
			return
		}
		if !s.requireGitAccess(w, r, req.Repo) {
			return
		}
		autoStart := false
		created, err := s.newSession(owner, CreateSessionRequest{RepositoryURL: req.Repo, Mode: "terminal", Agent: "claude", KeepWorkspace: true, AutoStart: &autoStart}, func(created *Session) {
			created.Title = notesWorkspaceTitle(notes)
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		session = created
	}
	sent := &NoteSent{Session: session.ID, Thread: req.Thread, At: time.Now().UTC()}
	for _, note := range notes {
		note.Status, note.Sent = "sending", sent
		s.saveNote(note)
	}
	go s.deliverNotes(session.ID, req.Thread, notes, strings.TrimSpace(req.Instruction))
	writeJSON(w, http.StatusAccepted, map[string]any{"session": session.ID, "thread": req.Thread})
}

func notesWorkspaceTitle(notes []*Note) string {
	if len(notes) == 1 && notes[0].Comment != "" {
		return oneLine("Note: "+notes[0].Comment, 60)
	}
	return fmt.Sprintf("%d notes", len(notes))
}

// deliverNotes wakes the workspace, puts the screenshots in it and gives the
// notes to its agent.
func (s *Server) deliverNotes(sessionID, threadID string, notes []*Note, instruction string) {
	ctx, cancel := context.WithTimeout(context.Background(), sessionRestoreTimeout+10*time.Minute)
	defer cancel()
	err := func() error {
		session, err := s.wakeSession(ctx, sessionID)
		if err != nil {
			return err
		}
		if session.WorkspacePath == "" {
			return errors.New("the workspace has no files yet")
		}
		dir := filepath.Join(session.WorkspacePath, ".git", "anvil-notes")
		screenshots := map[string]string{}
		for _, note := range notes {
			if !note.Screenshot {
				continue
			}
			data, err := os.ReadFile(s.notesState().screenshotPath(note.ID))
			if err != nil {
				continue
			}
			path := filepath.Join(dir, note.ID+".png")
			if safefs.MkdirGitAll(dir, 0o755) == nil && safefs.WriteGitFile(path, data, 0o644) == nil {
				screenshots[note.ID] = path
			}
		}
		return s.wakeAndSend(ctx, sessionID, threadID, notesMessage(notes, screenshots, instruction))
	}()
	at := time.Now().UTC()
	for _, note := range notes {
		state := s.notesState()
		state.mu.Lock()
		current := state.notes[note.ID]
		if current != nil {
			current = cloneNote(current)
		}
		state.mu.Unlock()
		if current == nil {
			continue
		}
		current.Sent = &NoteSent{Session: sessionID, Thread: threadID, At: at}
		current.Status = "sent"
		if err != nil {
			current.Status, current.Sent.Error = "open", err.Error()
		}
		s.saveNote(current)
	}
	if err != nil {
		s.logger.Info("send notes", "session_id", sessionID, "error", err)
	}
}

// notesMessage is what the agent is told.
func notesMessage(notes []*Note, screenshots map[string]string, instruction string) string {
	var b strings.Builder
	if len(notes) == 1 {
		b.WriteString("I noted something to fix while looking at the app. Fix it on the current branch.\n")
	} else {
		fmt.Fprintf(&b, "I noted %d things to fix while looking at the app. Fix them on the current branch, one by one.\n", len(notes))
	}
	b.WriteString("Each note says what I saw; the element, page and errors are what Anvil captured where I pointed. Open the screenshots to see it. If a note is unclear or not worth changing, say so instead of guessing.\n")
	if instruction != "" {
		fmt.Fprintf(&b, "\n%s\n", instruction)
	}
	for i, note := range notes {
		comment := note.Comment
		if comment == "" {
			comment = "(no comment; see the screenshot)"
		}
		fmt.Fprintf(&b, "\n%d. %s\n", i+1, strings.ReplaceAll(comment, "\n", "\n   "))
		switch {
		case note.Source == "anvil":
			fmt.Fprintf(&b, "   Where: Anvil's own page %s", note.PageURL)
		case note.Port > 0:
			fmt.Fprintf(&b, "   Where: the app on port %d, page %s", note.Port, note.PageURL)
		default:
			fmt.Fprintf(&b, "   Where: %s", note.PageURL)
		}
		if note.Viewport != "" {
			fmt.Fprintf(&b, ", viewport %s", note.Viewport)
		}
		b.WriteString("\n")
		if element := note.Element; element != nil {
			fmt.Fprintf(&b, "   Element: `%s`", element.Selector)
			if element.Text != "" {
				fmt.Fprintf(&b, " with text %q", element.Text)
			}
			b.WriteString("\n")
			if element.HTML != "" {
				fmt.Fprintf(&b, "   HTML: %s\n", element.HTML)
			}
		}
		if path := screenshots[note.ID]; path != "" {
			fmt.Fprintf(&b, "   Screenshot: %s\n", path)
		}
		for _, line := range note.Errors {
			fmt.Fprintf(&b, "   Console: %s\n", line)
		}
	}
	return b.String()
}
