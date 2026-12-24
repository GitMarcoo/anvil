package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"anvil/internal/forge"
)

// A review can leave findings it doesn't fix and questions for a person. The
// person picks findings and answers questions on the review's page, and sends
// them to the agent that made the pull request, or has the implementer fix
// them at once.

// ReviewAnswer is a person's decision on a question of a review.
type ReviewAnswer struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// ReviewFollowUp is what a person did with what a review left open.
type ReviewFollowUp struct {
	Action   string         `json:"action"` // send, fix or done
	Status   string         `json:"status"` // sending, sent, fixing, done or failed
	Error    string         `json:"error,omitempty"`
	Findings []string       `json:"findings,omitempty"`
	Answers  []ReviewAnswer `json:"answers,omitempty"`
	Remarks  string         `json:"remarks,omitempty"`
	// Session and Thread are the agent it was sent to; Created means the
	// workspace was made for it.
	Session string `json:"session,omitempty"`
	Thread  string `json:"thread,omitempty"`
	Created bool   `json:"created,omitempty"`
	// Review is the review that fixes the findings.
	Review string    `json:"review,omitempty"`
	At     time.Time `json:"at"`
}

// reviewChoice is what a fix started by a person works from.
type reviewChoice struct {
	Findings []ReviewFinding
	Answers  []ReviewAnswer
	Remarks  string
}

// reviewAgent is the agent that made a pull request.
type reviewAgent struct {
	Session string `json:"session"`
	Thread  string `json:"thread,omitempty"`
	Status  string `json:"status"`
}

type reviewListItem struct {
	*ReviewLoop
	// Latest is the pull request's newest review, the one to follow up on.
	Latest   bool         `json:"latest,omitempty"`
	NeedsYou bool         `json:"needsYou,omitempty"`
	Agent    *reviewAgent `json:"agent,omitempty"`
}

// openFindings are the last round's findings that were neither fixed nor
// settled.
func (loop *ReviewLoop) openFindings() []ReviewFinding {
	open := []ReviewFinding{}
	if len(loop.Rounds) == 0 {
		return open
	}
	last := loop.Rounds[len(loop.Rounds)-1]
	for _, finding := range last.Findings {
		if !slices.Contains(last.Fixed, finding.ID) && !slices.Contains(last.Settled, finding.ID) {
			open = append(open, finding)
		}
	}
	return open
}

// needsYou reports whether the review left something nobody has dealt with.
func (loop *ReviewLoop) needsYou() bool {
	if loop.Status == "running" || loop.Closed || (loop.FollowUp != nil && loop.FollowUp.Status != "failed") {
		return false
	}
	return loop.Status != "approved" || len(loop.Questions) > 0 || len(loop.openFindings()) > 0
}

// latestLoopsLocked is each pull request's newest review by reviewKey.
func (m *reviewManager) latestLoopsLocked() map[string]*ReviewLoop {
	latest := map[string]*ReviewLoop{}
	for _, loop := range m.loops {
		key := reviewKey(loop.RepoID, loop.PullRequest)
		if other := latest[key]; other == nil || loop.CreatedAt.After(other.CreatedAt) {
			latest[key] = loop
		}
	}
	return latest
}

// openPullRequestsLimit is how many a host lists; with that many, a missing
// one may still be open.
const openPullRequestsLimit = 50

// markClosedLocked notes which reviewed pull requests are still open, and
// returns the reviews that changed.
func (m *reviewManager) markClosedLocked(repoID string, open []forge.PullRequestInfo) []*ReviewLoop {
	var changed []*ReviewLoop
	for _, loop := range m.latestLoopsLocked() {
		if loop.RepoID != repoID || m.running[pullKey(loop.Repo, loop.PullRequest)] != "" {
			continue
		}
		listed := slices.ContainsFunc(open, func(pull forge.PullRequestInfo) bool { return pull.Number == loop.PullRequest })
		if loop.Closed != listed || (!listed && len(open) >= openPullRequestsLimit) {
			continue
		}
		loop.Closed, loop.ClosedAs = !listed, ""
		changed = append(changed, cloneReviewLoop(loop))
	}
	return changed
}

// storeReviewLoop saves a copy taken from the manager.
func (s *Server) storeReviewLoop(loop *ReviewLoop) {
	m := s.reviews()
	m.mu.Lock()
	store := m.store
	m.mu.Unlock()
	if store == nil {
		return
	}
	if err := store.SaveReviewLoop(context.Background(), loop); err != nil {
		s.logger.Warn("save review", "loop_id", loop.ID, "error", err)
	}
}

func (s *Server) countReviewsNeedingYou(w http.ResponseWriter, r *http.Request) {
	m := s.reviews()
	m.mu.Lock()
	count := 0
	for _, loop := range m.latestLoopsLocked() {
		if m.repos[loop.RepoID] != nil && s.canSee(r, loop.OwnerID) && loop.needsYou() {
			count++
		}
	}
	m.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]int{"count": count})
}

type reviewFollowUpRequest struct {
	Action   string         `json:"action"`
	Findings []string       `json:"findings"`
	Answers  []ReviewAnswer `json:"answers"`
	Remarks  string         `json:"remarks"`
}

// reviewFollowUpHandler is POST /pr-reviews/{id}/follow-up.
func (s *Server) reviewFollowUpHandler(w http.ResponseWriter, r *http.Request) {
	var req reviewFollowUpRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	if req.Action != "send" && req.Action != "fix" && req.Action != "done" {
		writeError(w, http.StatusBadRequest, "action must be send, fix or done")
		return
	}
	m := s.reviews()
	m.mu.Lock()
	stored := m.loops[r.PathValue("id")]
	if stored == nil || !s.canSee(r, stored.OwnerID) {
		m.mu.Unlock()
		writeError(w, http.StatusNotFound, "review not found")
		return
	}
	key := reviewKey(stored.RepoID, stored.PullRequest)
	refuse := ""
	switch {
	case m.running[pullKey(stored.Repo, stored.PullRequest)] != "":
		refuse = "this pull request is being reviewed; follow up when that is done"
	case m.latestLoopsLocked()[key] != stored:
		refuse = "there is a newer review of this pull request; follow up on that one"
	case stored.FollowUp != nil && stored.FollowUp.Status == "sending":
		refuse = "this is already being sent"
	}
	loop, repo := cloneReviewLoop(stored), m.repos[stored.RepoID]
	m.mu.Unlock()
	if refuse != "" {
		writeError(w, http.StatusConflict, refuse)
		return
	}

	choice := reviewChoice{Findings: []ReviewFinding{}, Remarks: strings.TrimSpace(req.Remarks)}
	followUp := &ReviewFollowUp{Action: req.Action, Remarks: choice.Remarks, At: time.Now().UTC()}
	for _, finding := range loop.openFindings() {
		if slices.Contains(req.Findings, finding.ID) {
			choice.Findings = append(choice.Findings, finding)
			followUp.Findings = append(followUp.Findings, finding.ID)
		}
	}
	for _, answer := range req.Answers {
		answer.Answer = strings.TrimSpace(answer.Answer)
		if answer.Answer != "" && slices.Contains(loop.Questions, answer.Question) {
			choice.Answers = append(choice.Answers, answer)
		}
	}
	followUp.Answers = choice.Answers
	if req.Action != "done" && len(choice.Findings) == 0 && len(choice.Answers) == 0 && choice.Remarks == "" {
		writeError(w, http.StatusBadRequest, "pick a finding, answer a question or write a remark")
		return
	}

	switch req.Action {
	case "done":
		followUp.Status = "done"
	case "fix":
		if repo == nil {
			writeError(w, http.StatusConflict, "this repository no longer gets reviews; set it up again first")
			return
		}
		started, status, err := s.startReviewLoop(r.Context(), repo, loop.PullRequest, "", &choice)
		if err != nil {
			writeError(w, status, err.Error())
			return
		}
		followUp.Status, followUp.Review = "fixing", started.ID
	case "send":
		followUp.Status = "sending"
		if agent := s.reviewAgentFor(loop); agent != nil {
			followUp.Session, followUp.Thread = agent.Session, agent.Thread
		}
	}
	saved := s.setFollowUp(loop.ID, followUp, true)
	if saved == nil {
		writeError(w, http.StatusConflict, "this is already being sent")
		return
	}
	if req.Action == "send" {
		go s.deliverFollowUp(saved, followUpMessage(loop, choice))
	}
	writeJSON(w, http.StatusAccepted, saved)
}

// setFollowUp records followUp on a review. A new one is refused, with nil,
// while another is being sent.
func (s *Server) setFollowUp(loopID string, followUp *ReviewFollowUp, isNew bool) *ReviewLoop {
	m := s.reviews()
	m.mu.Lock()
	loop := m.loops[loopID]
	if loop == nil || (isNew && loop.FollowUp != nil && loop.FollowUp.Status == "sending") {
		m.mu.Unlock()
		return nil
	}
	copy := *followUp
	loop.FollowUp = &copy
	saved := cloneReviewLoop(loop)
	m.mu.Unlock()
	s.storeReviewLoop(saved)
	return saved
}

// deliverFollowUp sends message to the agent that made the pull request, or
// to a new workspace on its branch when that agent is gone.
func (s *Server) deliverFollowUp(loop *ReviewLoop, message string) {
	followUp := *loop.FollowUp
	var err error
	if followUp.Session != "" {
		ctx, cancel := context.WithTimeout(context.Background(), sessionRestoreTimeout+5*time.Minute)
		err = s.wakeAndSend(ctx, followUp.Session, followUp.Thread, message)
		cancel()
	} else {
		var session *Session
		if session, err = s.followUpWorkspace(loop, message); err == nil {
			followUp.Session, followUp.Created = session.ID, true
		}
	}
	followUp.Status = "sent"
	if err != nil {
		followUp.Status, followUp.Error = "failed", err.Error()
		s.logger.Warn("send review follow-up", "loop_id", loop.ID, "error", err)
	}
	s.setFollowUp(loop.ID, &followUp, false)
}

// followUpWorkspace starts a Claude Code workspace on the pull request's
// branch, with message as its first instruction.
func (s *Server) followUpWorkspace(loop *ReviewLoop, message string) (*Session, error) {
	if s.creator == nil {
		return nil, errors.New("workspaces are not configured")
	}
	if loop.FromFork {
		return nil, errors.New("the branch is in a fork, which Anvil cannot check out or push to")
	}
	autoStart := false
	return s.newSession(loop.OwnerID, CreateSessionRequest{
		RepositoryURL: loop.Repo, BaseBranch: loop.HeadBranch, Mode: "terminal", Agent: "claude",
		KeepWorkspace: true, AutoStart: &autoStart, StartAgent: true, Instruction: message,
	}, func(session *Session) {
		session.PublishBranch = loop.HeadBranch
		session.addPullRequest(loop.PullRequestURL)
	})
}

// reviewAgentFor finds the Claude Code agent that made the review's pull
// request: the one that opened it, or whose branch it is (the one it has
// checked out, or was made with). Sessions inside a workspace go before its
// Main agent, and newer workspaces before older ones. The branch says nothing
// when it is in a fork, or when it is the default or a protected one.
func (s *Server) reviewAgentFor(loop *ReviewLoop) *reviewAgent {
	host, path := repoLocation(loop.Repo)
	path = strings.TrimSuffix(path, ".git")
	onHead := func(branch string) bool { return onBranch(branch, loop.HeadBranch) }
	if loop.FromFork || loop.SharedBranch || branchProtected(defaultGitPermissions(), "refs/heads/"+loop.HeadBranch) {
		onHead = func(string) bool { return false }
	}
	var found *reviewAgent
	var newest time.Time
	exact := false
	consider := func(session *Session, thread string, opened bool) {
		if found != nil && (exact && !opened || exact == opened && !session.CreatedAt.After(newest)) {
			return
		}
		found, newest, exact = &reviewAgent{Session: session.ID, Thread: thread, Status: session.Status}, session.CreatedAt, opened
	}
	// A snapshot: reading which branch is checked out touches the disk.
	for _, session := range s.SessionsSnapshot() {
		sessionHost, sessionPath := repoLocation(session.RepositoryURL)
		if session.Status == "deleted" || session.Status == "failed" || session.OwnerID != loop.OwnerID || sessionHost != host || !strings.EqualFold(strings.TrimSuffix(sessionPath, ".git"), path) {
			continue
		}
		matched := false
		for _, thread := range session.Threads {
			agent := thread.Agent
			if agent == "" {
				agent = session.Agent
			}
			opened := loop.PullRequestURL != "" && (thread.PullRequestURL == loop.PullRequestURL || slices.Contains(thread.PullRequestURLs, loop.PullRequestURL))
			branch := onHead(thread.Branch) || onHead(checkedOutBranch(session.WorkspacePath, thread.Path))
			if (agent == "claude" || agent == "") && (opened || branch) {
				consider(session, thread.ID, true)
				matched = true
			}
		}
		if matched || session.Mode != "terminal" || session.Agent != "claude" {
			continue
		}
		opened := session.PullRequestURL == loop.PullRequestURL || slices.Contains(session.PullRequestURLs, loop.PullRequestURL)
		if (opened && loop.PullRequestURL != "") || onHead(session.PublishBranch) || onHead(checkedOutBranch(session.WorkspacePath, "")) {
			consider(session, "", opened)
		}
	}
	return found
}

// wakeSession starts a stopped workspace and waits until it runs.
func (s *Server) wakeSession(ctx context.Context, sessionID string) (*Session, error) {
	// Counts as use first, so a workspace that isn't stopping yet stays up;
	// one that is, is started again once it has stopped.
	s.touchSession(sessionID)
	if stopping, ok := s.sleeping.Load(sessionID); ok {
		select {
		case <-stopping.(chan struct{}):
		case <-ctx.Done():
			return nil, errors.New("the workspace took too long to stop before it could start again")
		}
	}
	session := s.sessionSnapshot(sessionID)
	if session == nil {
		return nil, errAgentSessionNotFound
	}
	if session.Status == "stopped" || session.Status == "stale" {
		if err := s.RestartSessionAndWait(ctx, sessionID); err != nil {
			return nil, fmt.Errorf("wake the workspace: %w", err)
		}
	}
	for {
		if session = s.sessionSnapshot(sessionID); session == nil || session.Status == "deleted" {
			return nil, errAgentSessionNotFound
		}
		if session.Status == "running" {
			return session, nil
		}
		if session.Status != "creating" && session.Status != "restoring" {
			return nil, errors.New("the workspace could not start: " + strings.TrimSpace(session.Error))
		}
		if err := waitFor(ctx, followUpPoll); err != nil {
			return nil, errors.New("the workspace took too long to start")
		}
	}
}

// followUpPoll is how often a waking workspace and agent are looked at.
var followUpPoll = time.Second

// wakeAndSend wakes a workspace and starts its agent when needed, and sends
// message once the agent takes one.
func (s *Server) wakeAndSend(ctx context.Context, sessionID, threadID, message string) error {
	if _, err := s.wakeSession(ctx, sessionID); err != nil {
		return err
	}
	target, _, problem := s.chatTargetIn(sessionID, threadID)
	if target == nil {
		return errors.New(problem)
	}
	// One message at a time, from starting the agent until it is picked up:
	// what the agent reports next must be about this one.
	unlock, err := s.agentLocks.lock(ctx, "message:"+sessionID+":"+target.kind)
	if err != nil {
		return errors.New("the agent is still being given earlier messages")
	}
	defer unlock()
	key := terminalKey(sessionID, false)
	if threadID != "" {
		key = threadTerminalKey(sessionID, false, threadID)
	}
	started := time.Time{}
	if process := s.chatProcess(target); process == nil || process.hasExited() {
		if err := s.startAgent(sessionID, threadID, ""); err != nil {
			return fmt.Errorf("start the agent: %w", err)
		}
		started = time.Now()
	} else {
		// Something else may just have started it, such as Anvil restarting.
		started = process.startedAt
	}
	// An agent that is still loading would lose the message. Its last report
	// may be from before it stopped, so give it some time first. After that,
	// one that reports its state takes messages, also while it works; one that
	// doesn't is waited for a little longer while its screen moves.
	// A report left by an earlier agent says nothing about this one.
	statePath := agentStatePath(target.session.WorkspacePath, target.kind)
	earlier := func(report agentReport) bool {
		process := s.chatProcess(target)
		return process != nil && !report.at.IsZero() && report.at.Equal(process.earlierReport())
	}
	for {
		since := time.Since(started)
		if since >= agentLoadTime {
			report, reported := readAgentReport(statePath)
			reported = reported && !earlier(report)
			activity := s.terminalActivity(key)
			if reported || activity.State != "working" {
				break
			}
			if since >= agentLoadLimit {
				s.logger.Warn("agent reported nothing since it started; typing anyway", "session_id", sessionID, "thread", threadID, "after", since.Round(time.Second), "last_report", report.state)
				break
			}
		}
		if err := waitFor(ctx, followUpPoll); err != nil {
			return errors.New("the agent took too long to start")
		}
	}
	// Typed into a permission prompt or question, the message would answer it.
	switch activity := s.terminalActivity(key); activity.State {
	case "waiting":
		if activity.WaitingFor == "startup" {
			return errors.New("Claude Code asks something at startup and takes nothing else until it is answered; open the workspace, answer it and send this again")
		}
		return errors.New("the agent is waiting for an answer from you; open the workspace, answer it and send this again")
	case "not-started":
		return errors.New("the agent stopped; open the workspace to see why")
	}
	before, reported := readAgentReport(statePath)
	if _, err := s.sendToAgent(ctx, target, message, ""); err != nil {
		return err
	}
	if !reported || (before.state != "idle" && !earlier(before)) {
		// A busy agent gets it after its current step, and one that doesn't
		// report its state can't be checked.
		return nil
	}
	return confirmPickedUp(ctx, statePath, before)
}

// pickUpTime is how long an idle agent has to start on a message.
var pickUpTime = 30 * time.Second

// confirmPickedUp checks that an idle agent reported starting on what was
// just typed to it (its prompt hook), so a message that got lost, typed while
// Claude Code was still loading say, is reported instead of counted as sent.
func confirmPickedUp(ctx context.Context, statePath string, before agentReport) error {
	deadline := time.Now().Add(pickUpTime)
	for {
		if now, ok := readAgentReport(statePath); ok && (now.state != before.state || !now.at.Equal(before.at)) {
			return nil
		}
		if !time.Now().Before(deadline) {
			break
		}
		if err := waitFor(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
	return errDeliveryUnconfirmed
}

// errDeliveryUnconfirmed means the message was typed, but the agent didn't
// report starting on it: it may have been lost, or it may come late. It is
// never retried by itself, so a late pick-up isn't followed by a second copy.
var errDeliveryUnconfirmed = errors.New("Anvil typed it, but the agent didn't start on it within 30 seconds; it may have been restarting. Look in its chat before sending it again")

// agentLoadTime is how long a just started agent gets before it is typed to.
var agentLoadTime = 20 * time.Second

// agentLoadLimit is how long one that reports nothing is waited for.
var agentLoadLimit = 45 * time.Second

func waitFor(ctx context.Context, wait time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
		return nil
	}
}

// --- what the agents read ------------------------------------------------------

func findingForAgent(f ReviewFinding) string {
	where := f.File
	if f.Line > 0 {
		where += ":" + strconv.Itoa(f.Line)
	}
	text := fmt.Sprintf("- [%s] %s %s: %s", f.ID, f.Severity, where, f.Issue)
	if f.Suggestion != "" {
		text += " Suggestion: " + f.Suggestion
	}
	return text + "\n"
}

func writeDecisions(b *strings.Builder, answers []ReviewAnswer, remarks string) {
	if len(answers) > 0 {
		b.WriteString("\nDecisions a person made on the previous review's questions; follow them:\n")
		for _, answer := range answers {
			fmt.Fprintf(b, "- %s\n  Decision: %s\n", answer.Question, answer.Answer)
		}
	}
	if remarks != "" {
		fmt.Fprintf(b, "\nThe person also says: %s\n", remarks)
	}
}

// followUpMessage is what the agent that made the pull request is told.
func followUpMessage(loop *ReviewLoop, choice reviewChoice) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Follow up on the review of pull request #%d %q (%s), branch `%s`.\n", loop.PullRequest, loop.Title, loop.PullRequestURL, loop.HeadBranch)
	if len(choice.Findings) > 0 {
		b.WriteString("\nFix these findings of the reviewer:\n")
		for _, finding := range choice.Findings {
			b.WriteString(findingForAgent(finding))
		}
	}
	writeDecisions(&b, choice.Answers, choice.Remarks)
	fmt.Fprintf(&b, "\nWork on branch `%s`, and get its latest commits first: the review may have pushed fixes. If a finding is wrong, don't change anything for it and tell me why. Run the relevant tests, then commit and push to that branch so the pull request updates.", loop.HeadBranch)
	return b.String()
}
