package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"anvil/internal/safefs"
)

// Brain2 keeps a person's Claude Code sessions as notes in their Obsidian
// vault. Anvil sends each session of a workspace when its agent has been idle
// for a while and before the sandbox stops, and each task when it ends.
//
// The token never enters a sandbox. brain2-collect.py turns a transcript into a
// scrubbed envelope inside the sandbox and writes it to the workspace's .git,
// which the server shares; the server checks it and sends it.

// Brain2Settings are one person's: where to send, and what not to.
type Brain2Settings struct {
	OwnerID string `json:"ownerId"`
	URL     string `json:"url,omitempty"`
	// Token is sealed with the connections' secretbox.
	Token string `json:"token,omitempty"`
	// LeaveOut are repositories whose sessions are not sent.
	LeaveOut []string `json:"leaveOut,omitempty"`
	// Forgotten are sessions Brain2 answered 409 for: removed there on
	// purpose, so never sent again.
	Forgotten []string        `json:"forgotten,omitempty"`
	Last      *Brain2Delivery `json:"last,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

// Brain2Delivery is how the last send went.
type Brain2Delivery struct {
	At     time.Time `json:"at"`
	Title  string    `json:"title,omitempty"`
	Status string    `json:"status,omitempty"` // archived, unchanged or forgotten
	Note   string    `json:"note,omitempty"`
	Error  string    `json:"error,omitempty"`
}

type Brain2Store interface {
	LoadBrain2Settings(ctx context.Context) ([]*Brain2Settings, error)
	SaveBrain2Settings(ctx context.Context, settings *Brain2Settings) error
}

const (
	brain2EnvelopeLimit  = 25 << 20
	brain2ForgottenLimit = 5000
	brain2Collector      = "brain2-collect.py"
)

var (
	// brain2IdleDelay is how long an agent stays idle before its session is
	// sent, so a quick follow-up doesn't send it twice.
	brain2IdleDelay = 3 * time.Minute
	// brain2TickEvery is how often agents are looked at.
	brain2TickEvery = 30 * time.Second
	// brain2CollectTimeout bounds converting a transcript in the sandbox,
	// which is all a stopping workspace waits for.
	brain2CollectTimeout = 45 * time.Second
	brain2ExitPattern    = regexp.MustCompile(`ANVIL-BRAIN2 ([0-9]+)`)
)

type brain2State struct {
	mu       sync.Mutex
	settings map[string]*Brain2Settings
	store    Brain2Store
	// handled is the idle report already sent for, by agent.
	handled map[string]time.Time
	// agents serializes work on one agent's transcript.
	agents map[string]*sync.Mutex
	// sent is the hash of what was last accepted, by owner, Brain2 (address
	// and token) and session.
	sent   map[string]string
	client *http.Client
}

func (s *Server) brain2() *brain2State {
	s.brain2Once.Do(func() {
		s.brain2State = &brain2State{settings: map[string]*Brain2Settings{}, handled: map[string]time.Time{}, agents: map[string]*sync.Mutex{}, sent: map[string]string{}, client: &http.Client{Timeout: 2 * time.Minute}}
	})
	return s.brain2State
}

// SetBrain2Store loads everyone's Brain2 settings.
func (s *Server) SetBrain2Store(ctx context.Context, store Brain2Store) error {
	settings, err := store.LoadBrain2Settings(ctx)
	if err != nil {
		return err
	}
	b := s.brain2()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.store = store
	for _, item := range settings {
		b.settings[item.OwnerID] = item
	}
	return nil
}

// StartBrain2 sends idle agents' sessions until ctx ends.
func (s *Server) StartBrain2(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(brain2TickEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				s.brain2Tick(ctx, now)
			}
		}
	}()
}

// brain2Target is where an owner's sessions go, or nil when they don't.
type brain2Target struct {
	url, token string
}

func (s *Server) brain2Target(owner, repo string) *brain2Target {
	b := s.brain2()
	b.mu.Lock()
	settings := b.settings[owner]
	var url, sealed string
	leftOut := false
	if settings != nil {
		url, sealed, leftOut = settings.URL, settings.Token, brain2LeftOut(settings.LeaveOut, repo)
	}
	b.mu.Unlock()
	if url == "" || sealed == "" || leftOut || s.connections == nil || s.connections.box == nil {
		return nil
	}
	token, err := s.connections.box.Open(sealed, "brain2:"+owner)
	if err != nil || token == "" {
		s.logger.Warn("brain2 token unavailable", "owner", owner, "error", err)
		return nil
	}
	return &brain2Target{url: url, token: token}
}

func brain2LeftOut(leaveOut []string, repo string) bool {
	host, path := repoLocation(repo)
	path = strings.ToLower(strings.TrimSuffix(path, ".git"))
	for _, other := range leaveOut {
		otherHost, otherPath := repoLocation(other)
		if host != "" && otherHost == host && strings.ToLower(strings.TrimSuffix(otherPath, ".git")) == path {
			return true
		}
	}
	return false
}

// --- in the sandbox --------------------------------------------------------------

// writeBrain2Collector puts the collector next to the agents' hook scripts.
// It holds no secret.
func writeBrain2Collector(workspacePath string) error {
	dir := filepath.Join(workspacePath, ".git", "anvil-terminal")
	if err := safefs.MkdirGitAll(dir, 0o755); err != nil {
		return err
	}
	for _, name := range []string{brain2Collector, "scrub.py"} {
		data, err := agentStateFiles.ReadFile("agentstate/" + name)
		if err != nil {
			return err
		}
		if err := safefs.WriteGitFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// brain2Agent is a Claude Code agent of a workspace, by its terminal kind.
type brain2Agent struct{ kind string }

func brain2Agents(session *Session) []brain2Agent {
	agents := []brain2Agent{}
	if session.Mode == "terminal" && session.Agent == "claude" {
		agents = append(agents, brain2Agent{kind: "agent"})
	}
	for _, thread := range session.Threads {
		agent := thread.Agent
		if agent == "" {
			agent = session.Agent
		}
		if agent == "" || agent == "claude" {
			agents = append(agents, brain2Agent{kind: threadAgentKind(thread.ID)})
		}
	}
	return agents
}

// brain2Collect converts the agent's transcript in the sandbox. It returns
// nil without an error when there is nothing to send.
func (s *Server) brain2Collect(ctx context.Context, session *Session, kind string) ([]byte, error) {
	transcript := readTranscriptRecord(transcriptRecordPath(session.WorkspacePath, kind))
	if transcript == "" {
		return nil, nil // no conversation yet
	}
	if err := writeBrain2Collector(session.WorkspacePath); err != nil {
		return nil, fmt.Errorf("write the collector: %w", err)
	}
	dir := filepath.Join(session.WorkspacePath, ".git", "anvil-terminal")
	out := filepath.Join(dir, "brain2-"+kind+".json")
	quoted, tmp := terminalShellQuote(out), terminalShellQuote(out+".tmp")
	script := `python3 ` + terminalShellQuote(filepath.Join(dir, brain2Collector)) + ` --source anvil --print ` + terminalShellQuote(transcript) + ` >` + tmp + ` 2>/dev/null; s=$?; ` +
		`if [ "$s" -eq 0 ]; then mv -f ` + tmp + ` ` + quoted + `; else rm -f ` + tmp + `; fi; printf 'ANVIL-BRAIN2 %s\n' "$s"`
	output, err := s.codexRunner()(ctx, "exec", sandboxNameFor(session), "--", "sh", "-c", script)
	match := brain2ExitPattern.FindSubmatch(output)
	if match == nil {
		if err == nil {
			err = errors.New("no answer")
		}
		return nil, fmt.Errorf("run the collector: %w", err)
	}
	switch code, _ := strconv.Atoi(string(match[1])); code {
	case 0:
	case 3:
		return nil, nil // empty, or marked #no-brain2
	case 127:
		return nil, errors.New("the sandbox has no python3")
	default:
		return nil, fmt.Errorf("the collector exited with %d", code)
	}
	data, err := safefs.ReadGitFile(out, brain2EnvelopeLimit+1)
	_ = safefs.RemoveAll(session.WorkspacePath, out)
	if err != nil {
		return nil, fmt.Errorf("read the envelope: %w", err)
	}
	return data, nil
}

// --- sending -----------------------------------------------------------------------

// brain2Deliver checks an envelope from a sandbox and sends it. It returns
// Brain2's status, or "" when nothing was sent.
func (s *Server) brain2Deliver(ctx context.Context, owner, repo string, data []byte) (string, error) {
	target := s.brain2Target(owner, repo)
	if target == nil {
		return "", nil
	}
	if len(data) > brain2EnvelopeLimit {
		return "", s.brain2Failed(owner, "", errors.New("the session is larger than 25 MB"))
	}
	var envelope struct {
		Schema     string `json:"schema"`
		ExternalID string `json:"external_id"`
		Metadata   struct {
			Title string `json:"title"`
		} `json:"metadata"`
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil || json.Unmarshal(data, &envelope) != nil || envelope.Schema != "brain2.ingest/v1" || envelope.ExternalID == "" || len(envelope.ExternalID) > 200 {
		return "", s.brain2Failed(owner, "", errors.New("the collector's output is not a Brain2 envelope"))
	}
	title := oneLine(envelope.Metadata.Title, 120)
	digest := sha256.Sum256(data)
	hash := hex.EncodeToString(digest[:])
	// Per Brain2: a send still on its way to an old address or token
	// doesn't count for a new one.
	tokenDigest := sha256.Sum256([]byte(target.token))
	sentKey := owner + "\x00" + target.url + "\x00" + hex.EncodeToString(tokenDigest[:8]) + "\x00" + envelope.ExternalID
	b := s.brain2()
	b.mu.Lock()
	settings := b.settings[owner]
	forgotten := settings != nil && slices.Contains(settings.Forgotten, envelope.ExternalID)
	same := b.sent[sentKey] == hash
	b.mu.Unlock()
	if forgotten {
		return "", nil
	}
	if same {
		return "unchanged", nil
	}

	var body bytes.Buffer
	zipper := gzip.NewWriter(&body)
	_, _ = zipper.Write(data)
	_ = zipper.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(target.url, "/")+"/v1/items", &body)
	if err != nil {
		return "", s.brain2Failed(owner, title, err)
	}
	req.Header.Set("Authorization", "Bearer "+target.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	resp, err := b.client.Do(req)
	if err != nil {
		// Not the error itself: it can hold the request.
		return "", s.brain2Failed(owner, title, errors.New("could not reach Brain2"))
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var reply struct {
		Status string `json:"status"`
		Note   string `json:"note"`
		Error  string `json:"error"`
	}
	_ = json.Unmarshal(answer, &reply)
	switch {
	case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusAccepted:
		status := reply.Status
		if status == "" {
			status = "archived"
		}
		s.brain2Record(owner, func(settings *Brain2Settings) {
			b.sent[sentKey] = hash
			last := &Brain2Delivery{At: time.Now().UTC(), Title: title, Status: status, Note: oneLine(reply.Note, 300)}
			if last.Note == "" && settings.Last != nil && settings.Last.Title == title {
				last.Note = settings.Last.Note
			}
			settings.Last = last
		})
		return status, nil
	case resp.StatusCode == http.StatusConflict:
		s.brain2Record(owner, func(settings *Brain2Settings) {
			if !slices.Contains(settings.Forgotten, envelope.ExternalID) {
				settings.Forgotten = append(settings.Forgotten, envelope.ExternalID)
				settings.Forgotten = settings.Forgotten[max(0, len(settings.Forgotten)-brain2ForgottenLimit):]
			}
			settings.Last = &Brain2Delivery{At: time.Now().UTC(), Title: title, Status: "forgotten"}
		})
		return "forgotten", nil
	}
	reason := oneLine(reply.Error, 200)
	if reason == "" {
		reason = http.StatusText(resp.StatusCode)
	}
	return "", s.brain2Failed(owner, title, fmt.Errorf("Brain2 answered %d: %s", resp.StatusCode, reason))
}

func (s *Server) brain2Failed(owner, title string, err error) error {
	s.brain2Record(owner, func(settings *Brain2Settings) {
		settings.Last = &Brain2Delivery{At: time.Now().UTC(), Title: title, Error: err.Error()}
	})
	return err
}

// brain2Record changes and saves an owner's settings.
func (s *Server) brain2Record(owner string, change func(*Brain2Settings)) *Brain2Settings {
	b := s.brain2()
	b.mu.Lock()
	settings := b.settings[owner]
	if settings == nil {
		settings = &Brain2Settings{OwnerID: owner, CreatedAt: time.Now().UTC()}
		b.settings[owner] = settings
	}
	change(settings)
	settings.UpdatedAt = time.Now().UTC()
	copy := *settings
	copy.LeaveOut, copy.Forgotten = slices.Clone(settings.LeaveOut), slices.Clone(settings.Forgotten)
	// Saved under the lock, so the stored order is the order of the changes.
	if b.store != nil {
		if err := b.store.SaveBrain2Settings(context.Background(), &copy); err != nil {
			s.logger.Warn("save brain2 settings", "error", err)
		}
	}
	b.mu.Unlock()
	return &copy
}

// --- when ----------------------------------------------------------------------------

func (b *brain2State) agentLock(key string) *sync.Mutex {
	b.mu.Lock()
	defer b.mu.Unlock()
	lock := b.agents[key]
	if lock == nil {
		lock = &sync.Mutex{}
		b.agents[key] = lock
	}
	return lock
}

// brain2Tick sends the sessions of agents that have been idle long enough,
// once per idle stretch.
func (s *Server) brain2Tick(ctx context.Context, now time.Time) {
	b := s.brain2()
	s.brain2Forget()
	for _, session := range s.SessionsSnapshot() {
		if session.Status != "running" || session.Sandbox == nil || session.WorkspacePath == "" || s.brain2Target(session.OwnerID, session.RepositoryURL) == nil {
			continue
		}
		for _, agent := range brain2Agents(session) {
			report, ok := readAgentReport(agentStatePath(session.WorkspacePath, agent.kind))
			if !ok || report.state != "idle" || now.Sub(report.at) < brain2IdleDelay {
				continue
			}
			key := session.ID + "/" + agent.kind
			b.mu.Lock()
			done := b.handled[key].Equal(report.at)
			b.handled[key] = report.at
			b.mu.Unlock()
			if done {
				continue
			}
			go s.brain2Send(ctx, session, agent.kind)
		}
	}
}

// brain2Forget drops what is kept per agent for workspaces that are gone or
// no longer running.
func (s *Server) brain2Forget() {
	running := map[string]bool{}
	for _, session := range s.SessionsSnapshot() {
		if session.Status == "running" {
			running[session.ID] = true
		}
	}
	b := s.brain2()
	b.mu.Lock()
	defer b.mu.Unlock()
	for key := range b.handled {
		if !running[strings.SplitN(key, "/", 2)[0]] {
			delete(b.handled, key)
		}
	}
	for key, lock := range b.agents {
		// One being used stays; it goes at a later tick.
		if !running[strings.SplitN(key, "/", 2)[0]] && lock.TryLock() {
			delete(b.agents, key)
			lock.Unlock()
		}
	}
}

// brain2Send converts an agent's transcript and sends it. A failure waits
// for the next trigger.
func (s *Server) brain2Send(ctx context.Context, session *Session, kind string) {
	lock := s.brain2().agentLock(session.ID + "/" + kind)
	lock.Lock()
	collectCtx, cancel := context.WithTimeout(ctx, brain2CollectTimeout)
	data, err := s.brain2Collect(collectCtx, session, kind)
	cancel()
	lock.Unlock()
	if err != nil {
		s.brain2Failed(session.OwnerID, session.Title, err)
		s.logger.Info("brain2 collect", "session_id", session.ID, "agent", kind, "error", err)
		return
	}
	if data == nil {
		return
	}
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	if _, err := s.brain2Deliver(sendCtx, session.OwnerID, session.RepositoryURL, data); err != nil {
		s.logger.Info("brain2 send", "session_id", session.ID, "agent", kind, "error", err)
	}
}

// brain2BeforeStop converts a running workspace's sessions while its sandbox
// is still there, and sends them in the background. It waits at most
// brain2CollectTimeout and never fails the stop.
func (s *Server) brain2BeforeStop(ctx context.Context, session *Session) {
	if session == nil || session.Sandbox == nil || session.WorkspacePath == "" || s.brain2Target(session.OwnerID, session.RepositoryURL) == nil {
		return
	}
	collectCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), brain2CollectTimeout)
	defer cancel()
	for _, agent := range brain2Agents(session) {
		lock := s.brain2().agentLock(session.ID + "/" + agent.kind)
		lock.Lock()
		data, err := s.brain2Collect(collectCtx, session, agent.kind)
		lock.Unlock()
		if err != nil {
			s.brain2Failed(session.OwnerID, session.Title, err)
			s.logger.Info("brain2 collect before stop", "session_id", session.ID, "agent", agent.kind, "error", err)
			continue
		}
		if data != nil {
			go func() {
				sendCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				defer cancel()
				if _, err := s.brain2Deliver(sendCtx, session.OwnerID, session.RepositoryURL, data); err != nil {
					s.logger.Info("brain2 send", "session_id", session.ID, "agent", agent.kind, "error", err)
				}
			}()
		}
	}
}

// --- tasks -------------------------------------------------------------------------

type taskBrain2Key struct{}

type taskBrain2 struct {
	wanted  bool
	deliver func([]byte)
}

func (s *Server) taskBrain2Context(ctx context.Context, id string) context.Context {
	task := s.taskSnapshot(id)
	if task == nil {
		return ctx
	}
	owner, repo := task.OwnerID, task.Repo
	return context.WithValue(ctx, taskBrain2Key{}, &taskBrain2{
		wanted: s.brain2Target(owner, repo) != nil,
		deliver: func(data []byte) {
			go func() {
				sendCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				defer cancel()
				if _, err := s.brain2Deliver(sendCtx, owner, repo, data); err != nil {
					s.logger.Info("brain2 send", "task_id", id, "error", err)
				}
			}()
		},
	})
}

// PrepareTaskBrain2 puts the collector in a task's repository before the run
// when its owner sends sessions to Brain2. The run converts the transcript
// itself (see internal/runner).
func PrepareTaskBrain2(ctx context.Context, repositoryPath string) {
	if brain2, ok := ctx.Value(taskBrain2Key{}).(*taskBrain2); ok && brain2.wanted {
		_ = writeBrain2Collector(repositoryPath)
	}
}

// ReportTaskBrain2 hands over the envelope the run left in .git.
func ReportTaskBrain2(ctx context.Context, repositoryPath string) {
	path := filepath.Join(repositoryPath, ".git", "anvil-brain2.json")
	brain2, wanted := ctx.Value(taskBrain2Key{}).(*taskBrain2)
	var data []byte
	var err error
	if wanted && brain2.wanted {
		data, err = safefs.ReadGitFile(path, brain2EnvelopeLimit+1)
	}
	// Not left behind, also when it isn't wanted.
	_ = safefs.RemoveAll(repositoryPath, path)
	if wanted && brain2.wanted && err == nil && len(data) > 0 {
		brain2.deliver(data)
	}
}

// --- settings ------------------------------------------------------------------------

type brain2Response struct {
	URL          string          `json:"url"`
	TokenSet     bool            `json:"tokenSet"`
	Enabled      bool            `json:"enabled"`
	LeaveOut     []string        `json:"leaveOut"`
	Last         *Brain2Delivery `json:"last,omitempty"`
	StorageReady bool            `json:"storageReady"`
	StorageError string          `json:"storageError,omitempty"`
}

func (s *Server) brain2Response(owner string) brain2Response {
	b := s.brain2()
	b.mu.Lock()
	defer b.mu.Unlock()
	response := brain2Response{LeaveOut: []string{}, StorageReady: s.connectionsReady()}
	if !response.StorageReady {
		response.StorageError = "Anvil can't store secrets: no master key"
		if s.connections != nil && s.connections.boxError != "" {
			response.StorageError = s.connections.boxError
		}
	}
	if settings := b.settings[owner]; settings != nil {
		response.URL, response.TokenSet, response.Last = settings.URL, settings.Token != "", settings.Last
		response.LeaveOut = append(response.LeaveOut, settings.LeaveOut...)
	}
	response.Enabled = response.URL != "" && response.TokenSet && response.StorageReady
	return response
}

func (s *Server) getBrain2(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.brain2Response(ownerOf(r)))
}

type brain2Request struct {
	URL *string `json:"url"`
	// Token: absent keeps it, "" removes it.
	Token    *string   `json:"token"`
	LeaveOut *[]string `json:"leaveOut"`
}

func (s *Server) updateBrain2(w http.ResponseWriter, r *http.Request) {
	var req brain2Request
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	owner := ownerOf(r)
	url := ""
	if req.URL != nil && strings.TrimSpace(*req.URL) != "" {
		normalized, err := normalizeBaseURL(*req.URL)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		url = normalized
	}
	sealed := ""
	if req.Token != nil {
		token := strings.TrimSpace(*req.Token)
		if token != "" {
			if !s.connectionsReady() {
				writeError(w, http.StatusServiceUnavailable, s.brain2Response(owner).StorageError)
				return
			}
			if len(token) < 16 || strings.ContainsAny(token, " \t\r\n") {
				writeError(w, http.StatusBadRequest, "that doesn't look like a Brain2 token")
				return
			}
			var err error
			if sealed, err = s.connections.box.Seal(token, "brain2:"+owner); err != nil {
				writeError(w, http.StatusInternalServerError, "could not store the token")
				return
			}
		}
	}
	leaveOut := []string{}
	if req.LeaveOut != nil {
		for _, repo := range *req.LeaveOut {
			repo = strings.TrimSpace(repo)
			if host, _ := repoLocation(repo); host == "" || len(repo) > 500 {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("%q is not a repository address", oneLine(repo, 80)))
				return
			}
			if !brain2LeftOut(leaveOut, repo) {
				leaveOut = append(leaveOut, repo)
			}
		}
		if len(leaveOut) > 500 {
			writeError(w, http.StatusBadRequest, "too many repositories")
			return
		}
	}
	s.brain2Record(owner, func(settings *Brain2Settings) {
		if (req.URL != nil && url != settings.URL) || req.Token != nil {
			// Another Brain2 has none of the sessions yet.
			b := s.brain2()
			for key := range b.sent {
				if strings.HasPrefix(key, owner+"\x00") {
					delete(b.sent, key)
				}
			}
		}
		if req.URL != nil {
			settings.URL = url
		}
		if req.Token != nil {
			settings.Token = sealed
		}
		if req.LeaveOut != nil {
			settings.LeaveOut = leaveOut
		}
	})
	s.audit(r.Context(), AuditEvent{UserID: owner, Action: "brain2.settings", Detail: url})
	writeJSON(w, http.StatusOK, s.brain2Response(owner))
}
