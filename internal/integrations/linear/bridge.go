package linear

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"anvil/internal/integrations"
)

const (
	// startTimeout covers cloning the repository and starting the sandbox.
	startTimeout = 20 * time.Minute
	// turnTimeout is how long Anvil follows one turn of the agent.
	turnTimeout = 12 * time.Hour
	// Linear marks a session stale after 30 minutes without activity.
	heartbeatInterval = 15 * time.Minute
	maxActivityBody   = 20000
)

// watcher follows one turn of the agent in a Linear agent session.
type watcher struct {
	cancel context.CancelFunc
}

func (l *Linear) post(ctx context.Context, c *client, agentSessionID string, a activity) {
	if len(a.Body) > maxActivityBody {
		a.Body = a.Body[:maxActivityBody] + "\n\n… shortened; the full reply is in Anvil."
	}
	if err := c.createActivity(ctx, agentSessionID, a); err != nil {
		l.logger.Warn("post Linear activity", "agent_session", agentSessionID, "type", a.Type, "error", err)
	}
}

// baseURL is where Linear users reach Anvil.
func (l *Linear) baseURL(ctx context.Context) string {
	if config, err := l.loadConfig(ctx); err == nil && config.PublicURL != "" {
		return config.PublicURL
	}
	return trimURL(l.host.PublicURL(nil))
}

// created handles a new agent session: the issue was delegated to Anvil, or
// Anvil was mentioned.
func (l *Linear) created(p webhookPayload) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	c, inst, err := l.clientFor(ctx, p.OrganizationID)
	if err != nil {
		l.logger.Warn("Linear agent session for a workspace Anvil can't use", "organization", p.OrganizationID, "error", err)
		return
	}
	session := &agentSession{ID: p.AgentSession.ID, OrganizationID: p.OrganizationID, IssueID: p.issueID(), Identifier: p.identifier(), CreatorID: p.creatorID(), PromptContext: p.PromptContext, State: stateStarting}
	lock := l.sessionLock(session.ID)
	lock.Lock()
	defer lock.Unlock()
	label := session.Identifier
	if label == "" {
		label = "the issue"
	}
	// Linear expects a first activity within 10 seconds.
	l.post(ctx, c, session.ID, activity{Type: activityThought, Body: "Looking at " + label + "…"})
	l.start(ctx, c, inst, session, p.PromptContext)
}

// start finds who the work runs as and which repository it is in, starts or
// reuses the issue's workspace and gives the agent the issue.
func (l *Linear) start(ctx context.Context, c *client, inst *install, session *agentSession, prompt string) {
	fail := func(message string) {
		l.post(ctx, c, session.ID, activity{Type: activityError, Body: message})
		session.State = stateFailed
		l.saveSession(ctx, session)
	}
	owner, err := l.ownerFor(ctx, session.CreatorID)
	if err != nil {
		fail("Anvil could not check linked accounts: " + err.Error())
		return
	}
	if owner == "" {
		session.State = stateWaitingLink
		l.saveSession(ctx, session)
		linkURL := l.baseURL(ctx) + "/integrations/linear/link"
		metadata := map[string]any{"url": linkURL, "providerName": "Anvil"}
		if session.CreatorID != "" {
			metadata["userId"] = session.CreatorID
		}
		l.post(ctx, c, session.ID, activity{Type: activityElicitation, Signal: signalAuth, SignalMetadata: metadata,
			Body: "I work as your Anvil account, so link your Linear account in Anvil first: " + linkURL + "\n\nI'll start as soon as you have."})
		return
	}
	session.OwnerID = owner
	if user, err := l.host.User(ctx, owner); err != nil || user.Disabled {
		fail("The Anvil account linked to your Linear account is not available.")
		return
	}
	issue, err := c.issue(ctx, session.IssueID)
	if err != nil {
		fail("I could not read the issue from Linear: " + err.Error())
		return
	}
	session.Identifier = issue.Identifier
	repository, baseBranch := l.repositoryFor(ctx, issue, prompt)
	if repository == "" {
		fail(fmt.Sprintf("I don't know which repository %s belongs to. Reply with a line like `Repository: https://git.example.com/owner/app.git`, or ask an Anvil administrator to set a default repository for the %s team in Settings → Linear.", issue.Identifier, issue.Team.Name))
		return
	}
	workspace, reused := l.workspaceFor(ctx, issue.ID, owner)
	if !reused {
		workspace, err = l.host.StartSession(ctx, owner, integrations.SessionRequest{RepositoryURL: repository, BaseBranch: baseBranch, Title: issue.Identifier + ": " + issue.Title})
		if err != nil {
			fail("I could not start a workspace: " + err.Error())
			return
		}
		if record, err := integrations.NewRecord(kindIssue, issue.ID, owner, issueWorkspace{SessionID: workspace.ID}); err == nil {
			_ = l.records.Put(ctx, record)
		}
		l.host.Audit(ctx, integrations.AuditEvent{Integration: name, UserID: owner, SessionID: workspace.ID, Action: "linear.session", Detail: issue.Identifier + " from Linear"})
	}
	if err := c.setExternalURLs(ctx, session.ID, []externalURL{{Label: "Open in Anvil", URL: l.baseURL(ctx) + l.host.SessionPath(workspace.ID)}}); err != nil {
		l.logger.Warn("link Linear agent session to Anvil", "agent_session", session.ID, "error", err)
	}
	if reused {
		l.post(ctx, c, session.ID, activity{Type: activityThought, Body: "Continuing in the workspace for " + issue.Identifier + "."})
	} else {
		l.post(ctx, c, session.ID, activity{Type: activityThought, Body: "Starting a workspace for " + repository + "."})
	}
	l.markStarted(ctx, c, inst, issue)
	session.State = stateStarting
	l.saveSession(ctx, session)

	if err := l.host.WakeSession(ctx, workspace.ID); err != nil {
		fail("The workspace did not start: " + err.Error())
		return
	}
	branch := workspace.Branch
	if branch == "" && issue.BranchName != "" {
		if err := l.host.UseBranch(ctx, workspace.ID, issue.BranchName); err != nil {
			l.post(ctx, c, session.ID, activity{Type: activityThought, Body: "I could not switch to the branch " + issue.BranchName + " (" + err.Error() + "), so the agent starts on the default branch."})
		} else {
			branch = issue.BranchName
		}
	}
	ref, err := l.host.NewConversation(ctx, workspace.ID, issue.Identifier+": "+issue.Title)
	if err != nil {
		fail("I could not reach the agent: " + err.Error())
		return
	}
	session.Conversation = ref
	if err := l.send(ctx, c, session, buildPrompt(issue, prompt, branch)); err != nil {
		fail("I could not reach the agent: " + err.Error())
	}
}

// workspaceFor returns the issue's existing workspace when it can still be used.
func (l *Linear) workspaceFor(ctx context.Context, issueID, owner string) (integrations.SessionInfo, bool) {
	record, err := l.records.Get(ctx, kindIssue, issueID)
	if err != nil {
		return integrations.SessionInfo{}, false
	}
	var existing issueWorkspace
	if integrations.Load(record, &existing) != nil {
		return integrations.SessionInfo{}, false
	}
	info, err := l.host.Session(ctx, existing.SessionID)
	if err != nil || !info.Usable() || info.OwnerID != owner {
		return integrations.SessionInfo{}, false
	}
	return info, true
}

var repositoryLine = regexp.MustCompile(`(?im)^[\s>*_-]*(?:repo|repository)\s*[:=]\s*(.+?)\s*$`)
var markdownLink = regexp.MustCompile(`^\[[^\]]*\]\(([^)]+)\)$`)

// repositoryIn finds a "Repository: <url>" line in text.
func repositoryIn(text string) string {
	for _, match := range repositoryLine.FindAllStringSubmatch(text, -1) {
		value := strings.Trim(match[1], "`<>*_ ")
		if link := markdownLink.FindStringSubmatch(value); link != nil {
			value = link[1]
		}
		if looksLikeRepository(value) {
			return value
		}
	}
	return ""
}

// repositoryFor is the repository named in the issue, or the team's default.
func (l *Linear) repositoryFor(ctx context.Context, issue issueInfo, prompt string) (string, string) {
	if repository := repositoryIn(prompt); repository != "" {
		return repository, ""
	}
	if repository := repositoryIn(issue.Description); repository != "" {
		return repository, ""
	}
	record, err := l.records.Get(ctx, kindTeam, issue.Team.ID)
	if err != nil {
		return "", ""
	}
	var team teamDefaults
	if integrations.Load(record, &team) != nil {
		return "", ""
	}
	return team.Repository, team.BaseBranch
}

// markStarted moves the issue to the team's first started status and makes
// Anvil its agent, as Linear asks agents to. Failures only get logged.
func (l *Linear) markStarted(ctx context.Context, c *client, inst *install, issue issueInfo) {
	switch issue.State.Type {
	case "started", "completed", "canceled":
	default:
		var first *workflowState
		for i := range issue.Team.States.Nodes {
			state := &issue.Team.States.Nodes[i]
			if state.Type == "started" && (first == nil || state.Position < first.Position) {
				first = state
			}
		}
		if first != nil {
			if err := c.updateIssue(ctx, issue.ID, map[string]any{"stateId": first.ID}); err != nil {
				l.logger.Warn("move Linear issue to started", "issue", issue.Identifier, "error", err)
			}
		}
	}
	// Only take an issue nobody was given; never another agent's.
	if issue.Delegate != nil || inst == nil || inst.AppUserID == "" {
		return
	}
	if err := c.updateIssue(ctx, issue.ID, map[string]any{"delegateId": inst.AppUserID}); err != nil {
		l.logger.Warn("delegate Linear issue to Anvil", "issue", issue.Identifier, "error", err)
	}
}

func buildPrompt(issue issueInfo, context, branch string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You were given the Linear issue %s: %s (%s).\n\n", issue.Identifier, issue.Title, issue.URL)
	if strings.TrimSpace(context) != "" {
		b.WriteString(strings.TrimSpace(context))
	} else {
		b.WriteString(strings.TrimSpace(issue.Description))
	}
	b.WriteString("\n\nHow to work on it:\n")
	if branch != "" {
		fmt.Fprintf(&b, "- You are on the branch `%s`. Commit your work there and push it.\n", branch)
	}
	b.WriteString("- When the change is ready for review, open a merge request with the anvil MCP server's create_merge_request tool, if it is available.\n")
	b.WriteString("- If something is unclear, ask in your reply instead of guessing.\n")
	b.WriteString("- Your last message is posted to the Linear issue, so end with a short summary of what you did and what is left.\n")
	return b.String()
}

// send gives the agent text and follows its turn. It subscribes to the
// agent's events before sending, so a quick reply isn't missed.
func (l *Linear) send(ctx context.Context, c *client, session *agentSession, text string) error {
	if err := l.watch(session); err != nil {
		return err
	}
	if err := l.host.SendMessage(ctx, session.Conversation, text); err != nil {
		l.stopWatching(session.ID)
		return err
	}
	session.State = stateWorking
	l.saveSession(ctx, session)
	return nil
}

func (l *Linear) watch(session *agentSession) error {
	ctx, cancel := context.WithTimeout(context.Background(), turnTimeout)
	events, err := l.host.Events(ctx, session.Conversation)
	if err != nil {
		cancel()
		return err
	}
	w := &watcher{cancel: cancel}
	l.mu.Lock()
	if previous := l.watchers[session.ID]; previous != nil {
		previous.cancel()
	}
	l.watchers[session.ID] = w
	l.mu.Unlock()
	followed := *session
	l.background(func() {
		defer cancel()
		l.follow(ctx, w, followed, events)
	})
	return nil
}

func (l *Linear) stopWatching(agentSessionID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if w := l.watchers[agentSessionID]; w != nil {
		w.cancel()
		delete(l.watchers, agentSessionID)
	}
}

// follow posts the agent's reply when it goes idle, its error when it fails,
// and a heartbeat while it works.
func (l *Linear) follow(ctx context.Context, w *watcher, session agentSession, events <-chan integrations.AgentEvent) {
	heartbeat := time.NewTicker(heartbeatInterval)
	defer heartbeat.Stop()
	started := l.now()
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				l.finish(w, &session, activityError, "I stopped following the agent after 12 hours. Open the workspace in Anvil to see where it is.")
			}
			return
		case event, ok := <-events:
			if !ok {
				if ctx.Err() == nil {
					l.finish(w, &session, activityError, "The workspace stopped before the agent finished. Reply here to continue.")
				}
				return
			}
			switch event.Type {
			case integrations.EventIdle:
				reply, err := l.host.LastReply(ctx, session.Conversation)
				if err != nil || strings.TrimSpace(reply) == "" {
					reply = "Done. The details are in the workspace in Anvil."
				}
				l.finish(w, &session, activityResponse, reply)
				return
			case integrations.EventError:
				l.finish(w, &session, activityError, event.Text)
				return
			}
		case <-heartbeat.C:
			minutes := int(l.now().Sub(started).Minutes())
			l.postFor(session, activity{Type: activityThought, Ephemeral: true, Body: fmt.Sprintf("Still working (%d min)…", minutes)})
		}
	}
}

// finish posts a turn's outcome, unless a newer turn or a stop replaced the watcher.
func (l *Linear) finish(w *watcher, session *agentSession, kind, body string) {
	lock := l.sessionLock(session.ID)
	lock.Lock()
	defer lock.Unlock()
	l.mu.Lock()
	current := l.watchers[session.ID] == w
	if current {
		delete(l.watchers, session.ID)
	}
	l.mu.Unlock()
	if !current {
		return
	}
	l.postFor(*session, activity{Type: kind, Body: body})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session.State = stateIdle
	l.saveSession(ctx, session)
}

// postFor posts with a fresh client, for work that outlives a webhook.
func (l *Linear) postFor(session agentSession, a activity) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, _, err := l.clientFor(ctx, session.OrganizationID)
	if err != nil {
		l.logger.Warn("post Linear activity", "agent_session", session.ID, "error", err)
		return
	}
	l.post(ctx, c, session.ID, a)
}

// prompted handles a reply in the agent session, including Stop.
func (l *Linear) prompted(p webhookPayload) {
	ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
	defer cancel()
	c, inst, err := l.clientFor(ctx, p.OrganizationID)
	if err != nil {
		l.logger.Warn("Linear reply for a workspace Anvil can't use", "organization", p.OrganizationID, "error", err)
		return
	}
	body, signal := p.prompt()
	lock := l.sessionLock(p.AgentSession.ID)
	lock.Lock()
	defer lock.Unlock()
	session, err := l.loadSession(ctx, p.AgentSession.ID)
	if errors.Is(err, integrations.ErrNotFound) {
		if signal == signalStop {
			return
		}
		// A session Anvil never saw start, for example from before it was set up.
		session = &agentSession{ID: p.AgentSession.ID, OrganizationID: p.OrganizationID, IssueID: p.issueID(), Identifier: p.identifier(), CreatorID: p.creatorID(), PromptContext: p.PromptContext}
		l.start(ctx, c, inst, session, withReply(p.PromptContext, body))
		return
	}
	if err != nil {
		l.logger.Warn("read Linear agent session", "agent_session", p.AgentSession.ID, "error", err)
		return
	}
	if signal == signalStop {
		l.stop(ctx, c, session)
		return
	}
	if session.State != stateWaitingLink && !l.replierLinked(ctx, c, session, p) {
		return
	}
	if session.State == stateWaitingLink || session.State == stateFailed || session.Conversation.SessionID == "" {
		// Start over; the reply may name the repository.
		l.start(ctx, c, inst, session, withReply(session.PromptContext, body))
		return
	}
	info, err := l.host.Session(ctx, session.Conversation.SessionID)
	if err != nil || !info.Usable() {
		l.post(ctx, c, session.ID, activity{Type: activityThought, Body: "The workspace is gone, so I'm starting a new one."})
		session.Conversation = integrations.ConversationRef{}
		l.start(ctx, c, inst, session, withReply(session.PromptContext, body))
		return
	}
	if info.Status != "running" {
		l.post(ctx, c, session.ID, activity{Type: activityThought, Body: "Waking the workspace…"})
	} else {
		l.post(ctx, c, session.ID, activity{Type: activityThought, Ephemeral: true, Body: "Passing that to the agent…"})
	}
	if err := l.host.WakeSession(ctx, info.ID); err != nil {
		l.post(ctx, c, session.ID, activity{Type: activityError, Body: "The workspace did not start: " + err.Error()})
		return
	}
	err = l.send(ctx, c, session, body)
	if err == nil {
		return
	}
	if errors.Is(err, integrations.ErrNotFound) {
		// The conversation did not survive the sandbox restarting.
		var ref integrations.ConversationRef
		ref, err = l.host.NewConversation(ctx, info.ID, session.Identifier)
		if err == nil {
			session.Conversation = ref
			err = l.send(ctx, c, session, withReply(session.PromptContext, body))
		}
	}
	if err != nil {
		l.post(ctx, c, session.ID, activity{Type: activityError, Body: "I could not reach the agent: " + err.Error()})
	}
}

// replierLinked checks that a reply comes from someone with a linked Anvil
// account, and otherwise asks them to link it. The workspace still runs as
// the person who delegated the issue.
func (l *Linear) replierLinked(ctx context.Context, c *client, session *agentSession, p webhookPayload) bool {
	userID := ""
	if p.AgentActivity != nil {
		userID = p.AgentActivity.UserID
	}
	owner, err := l.ownerFor(ctx, userID)
	if err == nil && owner != "" {
		return true
	}
	linkURL := l.baseURL(ctx) + "/integrations/linear/link"
	metadata := map[string]any{"url": linkURL, "providerName": "Anvil"}
	if userID != "" {
		metadata["userId"] = userID
	}
	l.post(ctx, c, session.ID, activity{Type: activityElicitation, Signal: signalAuth, SignalMetadata: metadata,
		Body: "Only people with a linked Anvil account can give me instructions. Link your Linear account in Anvil: " + linkURL + "\n\nThen send your message again."})
	return false
}

func withReply(context, reply string) string {
	if strings.TrimSpace(reply) == "" {
		return context
	}
	return strings.TrimSpace(context) + "\n\nReply in Linear:\n" + reply
}

// stop aborts the agent after Stop in Linear.
func (l *Linear) stop(ctx context.Context, c *client, session *agentSession) {
	l.stopWatching(session.ID)
	body := "Stopped."
	if session.Conversation.SessionID != "" {
		info, err := l.host.Session(ctx, session.Conversation.SessionID)
		if err == nil && info.Status == "running" {
			if err := l.host.StopAgent(ctx, session.Conversation); err != nil {
				l.logger.Warn("stop agent for Linear", "agent_session", session.ID, "error", err)
			}
		}
		if err == nil && info.Usable() {
			body += " Work so far is in the workspace"
			if info.Branch != "" {
				body += " on the branch `" + info.Branch + "`"
			}
			body += ": " + l.baseURL(ctx) + l.host.SessionPath(info.ID)
		}
	}
	l.post(ctx, c, session.ID, activity{Type: activityResponse, Body: body})
	session.State = stateStopped
	l.saveSession(ctx, session)
}

// resumeWaiting starts the sessions that waited for this Linear user to link.
func (l *Linear) resumeWaiting(linearUserID string) {
	ctx := context.Background()
	records, err := l.records.List(ctx, kindAgentSession)
	if err != nil {
		return
	}
	for _, record := range records {
		var waiting agentSession
		if integrations.Load(&record, &waiting) != nil || waiting.State != stateWaitingLink || waiting.CreatorID != linearUserID {
			continue
		}
		id := waiting.ID
		l.background(func() {
			ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
			defer cancel()
			lock := l.sessionLock(id)
			lock.Lock()
			defer lock.Unlock()
			session, err := l.loadSession(ctx, id)
			if err != nil || session.State != stateWaitingLink {
				return
			}
			c, inst, err := l.clientFor(ctx, session.OrganizationID)
			if err != nil {
				return
			}
			l.post(ctx, c, session.ID, activity{Type: activityThought, Body: "Thanks, your account is linked."})
			l.start(ctx, c, inst, session, session.PromptContext)
		})
	}
}
