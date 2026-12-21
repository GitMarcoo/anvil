package linear

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"anvil/internal/integrations"
)

// --- fake Anvil ---------------------------------------------------------------

type fakeBox struct{}

func (fakeBox) Seal(plaintext, additional string) (string, error) {
	return "sealed(" + additional + "):" + plaintext, nil
}

func (fakeBox) Open(ciphertext, additional string) (string, error) {
	prefix := "sealed(" + additional + "):"
	if !strings.HasPrefix(ciphertext, prefix) {
		return "", fmt.Errorf("wrong additional data")
	}
	return strings.TrimPrefix(ciphertext, prefix), nil
}

type memoryRecords struct {
	mu      sync.Mutex
	records map[string]integrations.Record
}

func (m *memoryRecords) Get(_ context.Context, kind, key string) (*integrations.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	record, ok := m.records[kind+"/"+key]
	if !ok {
		return nil, integrations.ErrNotFound
	}
	return &record, nil
}

func (m *memoryRecords) Put(_ context.Context, record integrations.Record) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records[record.Kind+"/"+record.Key] = record
	return nil
}

func (m *memoryRecords) Delete(_ context.Context, kind, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.records, kind+"/"+key)
	return nil
}

func (m *memoryRecords) List(_ context.Context, kind string) ([]integrations.Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []integrations.Record
	for _, record := range m.records {
		if record.Kind == kind {
			out = append(out, record)
		}
	}
	return out, nil
}

type fakeHost struct {
	mu       sync.Mutex
	records  *memoryRecords
	user     *integrations.User
	sessions map[string]integrations.SessionInfo
	branches map[string]string
	messages []string
	stopped  []integrations.ConversationRef
	events   map[string]chan integrations.AgentEvent
	reply    string
	startErr error
	started  int
	nextConv int
	audits   []integrations.AuditEvent
	// sendErrs fail the next SendMessage calls, one each.
	sendErrs []error
}

func newFakeHost() *fakeHost {
	return &fakeHost{
		records:  &memoryRecords{records: map[string]integrations.Record{}},
		user:     &integrations.User{ID: "usr_marco", Name: "Marco", Admin: true},
		sessions: map[string]integrations.SessionInfo{},
		branches: map[string]string{},
		events:   map[string]chan integrations.AgentEvent{},
		reply:    "Fixed the redirect and opened a merge request.",
	}
}

func (h *fakeHost) CurrentUser(*http.Request) *integrations.User { return h.user }
func (h *fakeHost) User(_ context.Context, id string) (*integrations.User, error) {
	return &integrations.User{ID: id}, nil
}
func (h *fakeHost) PublicURL(*http.Request) string          { return "https://anvil.example.com" }
func (h *fakeHost) SessionPath(id string) string            { return "/ui/?session=" + id }
func (h *fakeHost) Records(string) integrations.RecordStore { return h.records }
func (h *fakeHost) Secrets() integrations.SecretBox         { return fakeBox{} }
func (h *fakeHost) Audit(_ context.Context, event integrations.AuditEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.audits = append(h.audits, event)
}

func (h *fakeHost) StartSession(_ context.Context, ownerID string, req integrations.SessionRequest) (integrations.SessionInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.startErr != nil {
		return integrations.SessionInfo{}, h.startErr
	}
	h.started++
	info := integrations.SessionInfo{ID: fmt.Sprintf("ses_%d", h.started), OwnerID: ownerID, Status: "creating", RepositoryURL: req.RepositoryURL}
	h.sessions[info.ID] = info
	return info, nil
}

func (h *fakeHost) Session(_ context.Context, id string) (integrations.SessionInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	info, ok := h.sessions[id]
	if !ok {
		return integrations.SessionInfo{}, integrations.ErrNotFound
	}
	info.Branch = h.branches[id]
	return info, nil
}

func (h *fakeHost) WakeSession(_ context.Context, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	info := h.sessions[id]
	info.Status = "running"
	h.sessions[id] = info
	return nil
}

func (h *fakeHost) UseBranch(_ context.Context, id, branch string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.branches[id] = branch
	return nil
}

func (h *fakeHost) NewConversation(_ context.Context, sessionID, _ string) (integrations.ConversationRef, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextConv++
	return integrations.ConversationRef{SessionID: sessionID, ConversationID: fmt.Sprintf("conv_%d", h.nextConv)}, nil
}

func (h *fakeHost) SendMessage(_ context.Context, _ integrations.ConversationRef, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.sendErrs) > 0 {
		err := h.sendErrs[0]
		h.sendErrs = h.sendErrs[1:]
		return err
	}
	h.messages = append(h.messages, text)
	return nil
}

func (h *fakeHost) StopAgent(_ context.Context, ref integrations.ConversationRef) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopped = append(h.stopped, ref)
	return nil
}

func (h *fakeHost) LastReply(context.Context, integrations.ConversationRef) (string, error) {
	return h.reply, nil
}

func (h *fakeHost) Events(_ context.Context, ref integrations.ConversationRef) (<-chan integrations.AgentEvent, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	events := make(chan integrations.AgentEvent, 4)
	h.events[ref.ConversationID] = events
	return events, nil
}

func (h *fakeHost) sentMessages() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.messages...)
}

func (h *fakeHost) emit(t *testing.T, conversationID string, event integrations.AgentEvent) {
	t.Helper()
	h.mu.Lock()
	events := h.events[conversationID]
	h.mu.Unlock()
	if events == nil {
		t.Fatalf("nobody follows %s", conversationID)
	}
	events <- event
}

// --- fake Linear ---------------------------------------------------------------

type graphQLCall struct {
	Query     string
	Variables map[string]any
}

type fakeLinear struct {
	mu    sync.Mutex
	calls []graphQLCall
	issue map[string]any
}

func newFakeLinear() *fakeLinear {
	return &fakeLinear{issue: map[string]any{
		"id": "iss_1", "identifier": "ENG-142", "title": "Fix login redirect", "url": "https://linear.app/acme/issue/ENG-142",
		"branchName": "marco/eng-142-fix-login-redirect", "description": "Users land on a blank page after login.",
		"state":    map[string]any{"id": "st_todo", "name": "Todo", "type": "unstarted", "position": 1},
		"delegate": nil,
		"team": map[string]any{"id": "team_eng", "key": "ENG", "name": "Engineering", "states": map[string]any{"nodes": []any{
			map[string]any{"id": "st_review", "name": "In Review", "type": "started", "position": 3},
			map[string]any{"id": "st_progress", "name": "In Progress", "type": "started", "position": 2},
		}}},
	}}
}

func (f *fakeLinear) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/oauth/token" {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok_" + r.Form.Get("grant_type"), "token_type": "Bearer", "expires_in": 86400, "refresh_token": "refresh_1"})
		return
	}
	var call graphQLCall
	_ = json.NewDecoder(r.Body).Decode(&call)
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	data := map[string]any{}
	switch {
	case strings.Contains(call.Query, "viewer"):
		data["viewer"] = map[string]any{"id": "lin_marco", "name": "Marco", "email": "marco@example.com"}
		data["organization"] = map[string]any{"id": "org_1", "name": "Acme", "urlKey": "acme"}
	case strings.Contains(call.Query, "issue(id"):
		data["issue"] = f.issue
	case strings.Contains(call.Query, "teams"):
		data["teams"] = map[string]any{"nodes": []any{map[string]any{"id": "team_eng", "key": "ENG", "name": "Engineering"}}}
	default:
		data["ok"] = map[string]any{"success": true}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

// activities returns the agent activities posted, as "type: body".
func (f *fakeLinear) activities() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, call := range f.calls {
		if !strings.Contains(call.Query, "agentActivityCreate") {
			continue
		}
		input := call.Variables["input"].(map[string]any)
		content := input["content"].(map[string]any)
		entry := fmt.Sprintf("%s: %s", content["type"], content["body"])
		if signal, ok := input["signal"]; ok {
			entry = fmt.Sprintf("%s [%s]", entry, signal)
		}
		out = append(out, entry)
	}
	return out
}

func (f *fakeLinear) mutations(name string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, call := range f.calls {
		if strings.Contains(call.Query, name) {
			out = append(out, call.Variables)
		}
	}
	return out
}

// --- setup ---------------------------------------------------------------------

const webhookSecret = "whsec_test"

func newTestLinear(t *testing.T) (*Linear, *fakeHost, *fakeLinear) {
	t.Helper()
	host := newFakeHost()
	api := newFakeLinear()
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	l := New(host, slog.New(slog.NewTextHandler(io.Discard, nil)))
	l.apiURL = server.URL + "/graphql"
	l.authURL = server.URL + "/oauth/authorize"
	l.tokenURL = server.URL + "/oauth/token"
	l.http = server.Client()
	put := func(kind, key, owner string, data any) {
		record, err := integrations.NewRecord(kind, key, owner, data)
		if err != nil {
			t.Fatal(err)
		}
		_ = host.records.Put(context.Background(), record)
	}
	put(kindConfig, configKey, "", appConfig{ClientID: "client_1", ClientSecretSealed: "sealed(linear:client-secret):secret_1", WebhookSecretSealed: "sealed(linear:webhook-secret):" + webhookSecret, PublicURL: "https://anvil.example.com"})
	put(kindInstall, "org_1", "", install{OrganizationID: "org_1", Name: "Acme", AppUserID: "app_anvil", TokenSealed: "sealed(linear:install:org_1):tok_app"})
	put(kindTeam, "team_eng", "", teamDefaults{TeamID: "team_eng", Repository: "https://git.example.com/acme/app.git", BaseBranch: "main"})
	return l, host, api
}

func linkMarco(t *testing.T, host *fakeHost) {
	t.Helper()
	record, _ := integrations.NewRecord(kindLink, "lin_marco", "usr_marco", link{LinearUserID: "lin_marco"})
	_ = host.records.Put(context.Background(), record)
}

func deliver(t *testing.T, l *Linear, payload map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if _, ok := payload["webhookTimestamp"]; !ok {
		payload["webhookTimestamp"] = float64(time.Now().UnixNano()) / 1e6
	}
	payload["webhookId"] = fmt.Sprint(time.Now().UnixNano())
	body, _ := json.Marshal(payload)
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write(body)
	req := httptest.NewRequest(http.MethodPost, "/integrations/linear/webhook", strings.NewReader(string(body)))
	req.Header.Set("Linear-Signature", hex.EncodeToString(mac.Sum(nil)))
	recorder := httptest.NewRecorder()
	l.webhook(recorder, req)
	return recorder
}

func createdEvent() map[string]any {
	return map[string]any{
		"type": "AgentSessionEvent", "action": "created", "organizationId": "org_1",
		"promptContext": "<issue identifier=\"ENG-142\"><title>Fix login redirect</title></issue>",
		"agentSession":  map[string]any{"id": "as_1", "creatorId": "lin_marco", "issue": map[string]any{"id": "iss_1", "identifier": "ENG-142"}},
	}
}

func promptedEvent(body, signal string) map[string]any {
	// Linear puts the text in content.body and says who wrote it.
	activity := map[string]any{"content": map[string]any{"type": "prompt", "body": body}, "userId": "lin_marco"}
	if signal != "" {
		activity["signal"] = signal
	}
	return map[string]any{
		"type": "AgentSessionEvent", "action": "prompted", "organizationId": "org_1",
		"agentSession": map[string]any{"id": "as_1", "creatorId": "lin_marco", "issueId": "iss_1"}, "agentActivity": activity,
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func contains(items []string, want string) bool {
	for _, item := range items {
		if strings.Contains(item, want) {
			return true
		}
	}
	return false
}

// finishSignIn follows a sign-in's redirect back, with the browser's state cookie.
func finishSignIn(l *Linear, start *httptest.ResponseRecorder, code string) *httptest.ResponseRecorder {
	location, _ := url.Parse(start.Header().Get("Location"))
	req := httptest.NewRequest(http.MethodGet, "/integrations/linear/callback?code="+code+"&state="+url.QueryEscape(location.Query().Get("state")), nil)
	for _, cookie := range start.Result().Cookies() {
		req.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	l.callback(recorder, req)
	return recorder
}

// --- tests ---------------------------------------------------------------------

func TestWebhookRefusesBadSignatureAndOldDeliveries(t *testing.T) {
	l, _, _ := newTestLinear(t)
	req := httptest.NewRequest(http.MethodPost, "/integrations/linear/webhook", strings.NewReader(`{"type":"AgentSessionEvent"}`))
	req.Header.Set("Linear-Signature", "00ff")
	recorder := httptest.NewRecorder()
	l.webhook(recorder, req)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature: got %d", recorder.Code)
	}
	old := createdEvent()
	old["webhookTimestamp"] = time.Now().Add(-5 * time.Minute).UnixMilli()
	if code := deliver(t, l, old).Code; code != http.StatusUnauthorized {
		t.Fatalf("old delivery: got %d", code)
	}
}

func TestDelegatedIssueRunsInWorkspaceAndRepliesInLinear(t *testing.T) {
	l, host, api := newTestLinear(t)
	linkMarco(t, host)
	if code := deliver(t, l, createdEvent()).Code; code != http.StatusOK {
		t.Fatalf("webhook: got %d", code)
	}
	waitFor(t, "the agent's first message", func() bool { return len(host.sentMessages()) == 1 })

	prompt := host.sentMessages()[0]
	for _, want := range []string{"ENG-142", "<title>Fix login redirect</title>", "marco/eng-142-fix-login-redirect"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt is missing %q:\n%s", want, prompt)
		}
	}
	if info, _ := host.Session(context.Background(), "ses_1"); info.RepositoryURL != "https://git.example.com/acme/app.git" || info.Branch != "marco/eng-142-fix-login-redirect" || info.OwnerID != "usr_marco" {
		t.Fatalf("workspace = %+v", info)
	}

	host.emit(t, "conv_1", integrations.AgentEvent{Type: integrations.EventBusy})
	host.emit(t, "conv_1", integrations.AgentEvent{Type: integrations.EventIdle})
	l.work.Wait()

	activities := api.activities()
	for _, want := range []string{"thought: Looking at ENG-142", "thought: Starting a workspace for https://git.example.com/acme/app.git", "response: Fixed the redirect"} {
		if !contains(activities, want) {
			t.Errorf("activities are missing %q: %q", want, activities)
		}
	}
	urls := api.mutations("agentSessionUpdate")
	if len(urls) != 1 || !strings.Contains(fmt.Sprint(urls[0]), "https://anvil.example.com/ui/?session=ses_1") {
		t.Errorf("Open in Anvil link = %v", urls)
	}
	updates := fmt.Sprint(api.mutations("issueUpdate"))
	if !strings.Contains(updates, "st_progress") || !strings.Contains(updates, "app_anvil") {
		t.Errorf("issue should move to the first started status and be delegated to Anvil: %s", updates)
	}
	session, err := l.loadSession(context.Background(), "as_1")
	if err != nil || session.State != stateIdle || session.OwnerID != "usr_marco" {
		t.Fatalf("session = %+v, %v", session, err)
	}
}

func TestUnlinkedPersonIsAskedToLinkAndWorkStartsAfterwards(t *testing.T) {
	l, host, api := newTestLinear(t)
	deliver(t, l, createdEvent())
	l.work.Wait()
	if !contains(api.activities(), "elicitation: I work as your Anvil account") || !contains(api.activities(), "[auth]") {
		t.Fatalf("expected an auth elicitation: %q", api.activities())
	}
	if len(host.sentMessages()) != 0 {
		t.Fatal("no work may start before the person links their account")
	}

	linkMarco(t, host)
	l.resumeWaiting("lin_marco")
	waitFor(t, "the agent's first message", func() bool { return len(host.sentMessages()) == 1 })
	host.emit(t, "conv_1", integrations.AgentEvent{Type: integrations.EventIdle})
	l.work.Wait()
	if !contains(api.activities(), "thought: Thanks, your account is linked.") {
		t.Errorf("activities = %q", api.activities())
	}
}

func TestMissingRepositoryExplainsHowToSetOne(t *testing.T) {
	l, host, api := newTestLinear(t)
	linkMarco(t, host)
	_ = host.records.Delete(context.Background(), kindTeam, "team_eng")
	deliver(t, l, createdEvent())
	l.work.Wait()
	if !contains(api.activities(), "error: I don't know which repository ENG-142 belongs to") {
		t.Fatalf("activities = %q", api.activities())
	}

	// A reply naming the repository starts the work.
	deliver(t, l, promptedEvent("Repository: https://git.example.com/acme/web.git", ""))
	waitFor(t, "the agent's first message", func() bool { return len(host.sentMessages()) == 1 })
	host.emit(t, "conv_1", integrations.AgentEvent{Type: integrations.EventIdle})
	l.work.Wait()
	if info, _ := host.Session(context.Background(), "ses_1"); info.RepositoryURL != "https://git.example.com/acme/web.git" {
		t.Fatalf("workspace = %+v", info)
	}
}

func TestReplyGoesToTheConversationAndStopAbortsTheAgent(t *testing.T) {
	l, host, api := newTestLinear(t)
	linkMarco(t, host)
	deliver(t, l, createdEvent())
	waitFor(t, "the agent's first message", func() bool { return len(host.sentMessages()) == 1 })
	host.emit(t, "conv_1", integrations.AgentEvent{Type: integrations.EventIdle})
	l.work.Wait()

	deliver(t, l, promptedEvent("Also handle the logout redirect.", ""))
	waitFor(t, "the reply", func() bool { return len(host.sentMessages()) == 2 })
	if got := host.sentMessages()[1]; got != "Also handle the logout redirect." {
		t.Fatalf("reply sent as %q", got)
	}

	deliver(t, l, promptedEvent("", signalStop))
	l.work.Wait()
	if len(host.stopped) != 1 || host.stopped[0].ConversationID != "conv_1" {
		t.Fatalf("stopped = %+v", host.stopped)
	}
	if !contains(api.activities(), "response: Stopped. Work so far is in the workspace on the branch `marco/eng-142-fix-login-redirect`") {
		t.Fatalf("activities = %q", api.activities())
	}
	if session, _ := l.loadSession(context.Background(), "as_1"); session.State != stateStopped {
		t.Fatalf("state = %s", session.State)
	}
}

func TestSecondSessionOnTheIssueReusesItsWorkspace(t *testing.T) {
	l, host, _ := newTestLinear(t)
	linkMarco(t, host)
	deliver(t, l, createdEvent())
	waitFor(t, "the agent's first message", func() bool { return len(host.sentMessages()) == 1 })
	host.emit(t, "conv_1", integrations.AgentEvent{Type: integrations.EventIdle})
	l.work.Wait()

	second := createdEvent()
	second["agentSession"].(map[string]any)["id"] = "as_2"
	deliver(t, l, second)
	waitFor(t, "the second session's message", func() bool { return len(host.sentMessages()) == 2 })
	host.emit(t, "conv_2", integrations.AgentEvent{Type: integrations.EventIdle})
	l.work.Wait()
	if host.started != 1 {
		t.Fatalf("started %d workspaces, want 1", host.started)
	}
}

func TestRepositoryLine(t *testing.T) {
	cases := map[string]string{
		"Repository: https://git.example.com/acme/app.git":                  "https://git.example.com/acme/app.git",
		"some text\n**Repo:** <https://git.example.com/acme/app.git>\nmore": "https://git.example.com/acme/app.git",
		"- repository: [app](https://git.example.com/acme/app.git)":         "https://git.example.com/acme/app.git",
		"repo: git@git.example.com:acme/app.git":                            "git@git.example.com:acme/app.git",
		"Repository: the frontend one":                                      "",
		"We should repository: refactor":                                    "",
	}
	for text, want := range cases {
		if got := repositoryIn(text); got != want {
			t.Errorf("repositoryIn(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestInstallAndLinkThroughOAuth(t *testing.T) {
	l, host, _ := newTestLinear(t)
	_ = host.records.Delete(context.Background(), kindInstall, "org_1")

	start := httptest.NewRecorder()
	l.startInstall(start, httptest.NewRequest(http.MethodGet, "/integrations/linear/install", nil))
	location, _ := url.Parse(start.Header().Get("Location"))
	if location.Query().Get("actor") != "app" || location.Query().Get("scope") != installScopes || location.Query().Get("redirect_uri") != "https://anvil.example.com/integrations/linear/callback" {
		t.Fatalf("install redirect = %s", location)
	}
	callback := finishSignIn(l, start, "c1")
	if got := callback.Header().Get("Location"); got != "/ui/?view=settings&linear=installed" {
		t.Fatalf("callback redirect = %s", got)
	}
	if _, inst, err := l.clientFor(context.Background(), "org_1"); err != nil || inst.AppUserID != "lin_marco" || inst.Name != "Acme" {
		t.Fatalf("install = %+v, %v", inst, err)
	}

	// Members link their own account; the link is what delegated work runs as.
	host.user = &integrations.User{ID: "usr_member"}
	start = httptest.NewRecorder()
	l.startLink(start, httptest.NewRequest(http.MethodGet, "/integrations/linear/link", nil))
	location, _ = url.Parse(start.Header().Get("Location"))
	if location.Query().Get("actor") != "" || location.Query().Get("scope") != linkScopes {
		t.Fatalf("link redirect = %s", location)
	}
	callback = finishSignIn(l, start, "c2")
	if got := callback.Header().Get("Location"); got != "/ui/?view=settings&linear=linked" {
		t.Fatalf("callback redirect = %s", got)
	}
	if owner, _ := l.ownerFor(context.Background(), "lin_marco"); owner != "usr_member" {
		t.Fatalf("lin_marco is linked to %q", owner)
	}

	// The same state can't be used twice.
	if got := finishSignIn(l, start, "c2").Header().Get("Location"); !strings.Contains(got, "linearError") {
		t.Fatalf("replayed callback = %s", got)
	}

	// A sign-in link finished in another browser (without the cookie) is refused.
	start = httptest.NewRecorder()
	l.startLink(start, httptest.NewRequest(http.MethodGet, "/integrations/linear/link", nil))
	location, _ = url.Parse(start.Header().Get("Location"))
	callback = httptest.NewRecorder()
	l.callback(callback, httptest.NewRequest(http.MethodGet, "/integrations/linear/callback?code=c3&state="+url.QueryEscape(location.Query().Get("state")), nil))
	if got := callback.Header().Get("Location"); !strings.Contains(got, "another+browser") {
		t.Fatalf("callback without the cookie = %s", got)
	}
}

func TestOnlyAdminsChangeTheApp(t *testing.T) {
	l, host, _ := newTestLinear(t)
	host.user = &integrations.User{ID: "usr_member"}
	for _, call := range []struct {
		handler http.HandlerFunc
		req     *http.Request
	}{
		{l.saveConfig, httptest.NewRequest(http.MethodPut, "/integrations/linear/config", strings.NewReader(`{"clientId":"x"}`))},
		{l.startInstall, httptest.NewRequest(http.MethodGet, "/integrations/linear/install", nil)},
		{l.saveTeam, httptest.NewRequest(http.MethodPut, "/integrations/linear/teams/team_eng", strings.NewReader(`{"repository":"https://git.example.com/x.git"}`))},
	} {
		recorder := httptest.NewRecorder()
		call.handler(recorder, call.req)
		if recorder.Code != http.StatusForbidden {
			t.Errorf("%s %s: got %d, want 403", call.req.Method, call.req.URL.Path, recorder.Code)
		}
	}
}

func TestExpiredTokenIsRefreshed(t *testing.T) {
	l, host, _ := newTestLinear(t)
	record, _ := integrations.NewRecord(kindInstall, "org_1", "", install{OrganizationID: "org_1", TokenSealed: "sealed(linear:install:org_1):old", RefreshSealed: "sealed(linear:install:org_1:refresh):refresh_0", ExpiresAt: time.Now().Add(-time.Minute)})
	_ = host.records.Put(context.Background(), record)
	c, inst, err := l.clientFor(context.Background(), "org_1")
	if err != nil {
		t.Fatal(err)
	}
	if c.token != "tok_refresh_token" || !inst.ExpiresAt.After(time.Now()) {
		t.Fatalf("token = %q, expires %s", c.token, inst.ExpiresAt)
	}
}

func TestReplyStartsANewConversationOnlyWhenTheOldOneIsGone(t *testing.T) {
	l, host, api := newTestLinear(t)
	linkMarco(t, host)
	deliver(t, l, createdEvent())
	waitFor(t, "the agent's first message", func() bool { return len(host.sentMessages()) == 1 })
	host.emit(t, "conv_1", integrations.AgentEvent{Type: integrations.EventIdle})
	l.work.Wait()

	// Any other failure is reported; no second conversation starts.
	host.mu.Lock()
	host.sendErrs = []error{fmt.Errorf("status 500: model overloaded")}
	host.mu.Unlock()
	deliver(t, l, promptedEvent("Try again?", ""))
	l.work.Wait()
	if host.nextConv != 1 || !contains(api.activities(), "error: I could not reach the agent: status 500") {
		t.Fatalf("conversations = %d, activities = %q", host.nextConv, api.activities())
	}

	// A conversation that is gone is replaced, with the issue and the reply.
	host.mu.Lock()
	host.sendErrs = []error{fmt.Errorf("status 404: %w", integrations.ErrNotFound)}
	host.mu.Unlock()
	deliver(t, l, promptedEvent("Also handle logout.", ""))
	waitFor(t, "the message in the new conversation", func() bool { return len(host.sentMessages()) == 2 })
	host.emit(t, "conv_2", integrations.AgentEvent{Type: integrations.EventIdle})
	l.work.Wait()
	if got := host.sentMessages()[1]; !strings.Contains(got, "Fix login redirect") || !strings.Contains(got, "Also handle logout.") {
		t.Fatalf("new conversation got %q", got)
	}
}

func TestRepeatedDeliveryIsHandledOnce(t *testing.T) {
	l, host, _ := newTestLinear(t)
	linkMarco(t, host)
	body, _ := json.Marshal(createdEvent())
	var event map[string]any
	_ = json.Unmarshal(body, &event)
	event["webhookTimestamp"] = float64(time.Now().UnixMilli()) + 0.5
	event["webhookId"] = "same"
	body, _ = json.Marshal(event)
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write(body)
	signature := hex.EncodeToString(mac.Sum(nil))
	var statuses []string
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/integrations/linear/webhook", strings.NewReader(string(body)))
		req.Header.Set("Linear-Signature", signature)
		recorder := httptest.NewRecorder()
		l.webhook(recorder, req)
		statuses = append(statuses, strings.TrimSpace(recorder.Body.String()))
	}
	if !strings.Contains(statuses[0], "accepted") || !strings.Contains(statuses[1], "duplicate") {
		t.Fatalf("responses = %q", statuses)
	}
	waitFor(t, "the agent's first message", func() bool { return len(host.sentMessages()) == 1 })
	host.emit(t, "conv_1", integrations.AgentEvent{Type: integrations.EventIdle})
	l.work.Wait()
}

func TestRepeatedDeliveryWithARecasedSignatureIsHandledOnce(t *testing.T) {
	l, host, _ := newTestLinear(t)
	linkMarco(t, host)
	body, _ := json.Marshal(createdEvent())
	var event map[string]any
	_ = json.Unmarshal(body, &event)
	event["webhookTimestamp"] = float64(time.Now().UnixMilli()) + 0.5
	body, _ = json.Marshal(event)
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write(body)
	signature := hex.EncodeToString(mac.Sum(nil))
	var statuses []string
	for _, header := range []string{signature, " " + strings.ToUpper(signature) + " "} {
		req := httptest.NewRequest(http.MethodPost, "/integrations/linear/webhook", strings.NewReader(string(body)))
		req.Header.Set("Linear-Signature", header)
		recorder := httptest.NewRecorder()
		l.webhook(recorder, req)
		statuses = append(statuses, strings.TrimSpace(recorder.Body.String()))
	}
	if !strings.Contains(statuses[0], "accepted") || !strings.Contains(statuses[1], "duplicate") {
		t.Fatalf("responses = %q", statuses)
	}
	waitFor(t, "the agent's first message", func() bool { return len(host.sentMessages()) == 1 })
	host.emit(t, "conv_1", integrations.AgentEvent{Type: integrations.EventIdle})
	l.work.Wait()
}

func TestRepliesNeedALinkedAccountButAnyoneCanStop(t *testing.T) {
	l, host, api := newTestLinear(t)
	linkMarco(t, host)
	deliver(t, l, createdEvent())
	waitFor(t, "the agent's first message", func() bool { return len(host.sentMessages()) == 1 })
	host.emit(t, "conv_1", integrations.AgentEvent{Type: integrations.EventIdle})
	l.work.Wait()

	stranger := promptedEvent("Delete the production database.", "")
	stranger["agentActivity"].(map[string]any)["userId"] = "lin_stranger"
	deliver(t, l, stranger)
	l.work.Wait()
	if len(host.sentMessages()) != 1 {
		t.Fatalf("an unlinked person's reply reached the agent: %q", host.sentMessages())
	}
	if !contains(api.activities(), "elicitation: Only people with a linked Anvil account") {
		t.Fatalf("activities = %q", api.activities())
	}

	stop := promptedEvent("", signalStop)
	stop["agentActivity"].(map[string]any)["userId"] = "lin_stranger"
	deliver(t, l, stop)
	l.work.Wait()
	if len(host.stopped) != 1 {
		t.Fatal("anyone may stop the agent")
	}
}
