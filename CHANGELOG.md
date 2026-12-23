# Changelog

What changed in each Anvil release. The newest release is at the top.

A release pull request into `public` adds a `## vX.Y.Z` section here. That
section becomes the notes of the Forgejo and GitHub releases, and its version is
the tag the merge gets. Changes not released yet go under `## Unreleased`.

## Unreleased

### Fixed

- **Notes and review messages no longer get lost at startup.** Claude Code asked
  "Make auto mode your default permission mode?" when an agent started, and
  took everything Anvil typed as an answer to it. Anvil now starts it so that
  it doesn't ask, and any other startup question shows the agent as waiting
  for you instead of idle; nothing is typed into it.
- **Notes and review messages arrive sooner.** An agent that just started and
  was already working, for example because you were typing to it, got them only
  after three minutes. Now they are sent about 20 seconds after its start.
- **Notes a stopped agent didn't get to are open again.** An agent that is
  stopped forgets messages still in its queue; its notes now go back to Open
  and say why, instead of staying marked as given.
- **Messages for Main no longer reach another agent.** In sandboxes with tmux,
  a message, screen read or restart meant for Main could go to an extra session
  while Main wasn't running.

### Added

- **Stop from the Studio.** An agent's panel has **Stop agent**, which ends only
  that agent, and **Stop workspace**. Files and conversations are kept. Over
  the API: `POST /sessions/<id>/agent/stop`.
- **Merged and closed pull requests have their own tab** on the Reviews page,
  marked Merged or Closed.
- **Famous names in the Studio.** Agents are now called Albert Einstein, Eren
  Yeager and the like. Everyone gets a new name once.
- **Notes everywhere.** The note button floats in the bottom-right corner, and
  a preview opened in its own tab has one too, which also gives all waiting
  notes to the workspace's agent at once. A note counts as given only once an
  idle agent starts on it.
- **Subagents in the Studio.** An agent's running subagents sit beside its desk
  as small workers with laptops; hover to see what each does.
- **Default model for Claude Code.** Settings → Claude Code picks the model and
  effort for your agents in workspaces and tasks; it starts as Opus 5.6 with
  medium effort.

- **Full-access tokens say so.** Creating an access token without scopes
  shows a warning in Settings and returns one from `POST /me/tokens`.
- **Notes.** Point at something in a preview or in Anvil, say what you noticed,
  and Anvil keeps it with a screenshot, the element and the page's errors.
  Give notes to a Claude Code agent one at a time or as a batch from the new
  Notes page.
- **Build your own automation on Anvil.** The API now has what a separate
  program needs to run work on Anvil: one event stream for all your tasks and
  workspaces, labels, a result file for tasks, tasks that work on an open pull
  request, messages to a workspace's agent with a reply, and access tokens
  limited to reading, tasks or workspaces. See `docs/automation.md`.

- **Send sessions to Brain2.** Under Settings → Brain2, Anvil sends your
  workspaces' and tasks' Claude Code sessions to Brain2, which keeps them as
  notes in your vault. Secrets are removed in the sandbox, and the token stays
  on the server. Repositories can be left out.

- **Pull request reviews.** For a repository set up under Reviews, a reviewer agent reviews every new pull request. When it
  finds something to fix, an implementer agent fixes it on the pull request's
  branch and the reviewer looks again, for at most `max_rounds` rounds. Anvil
  keeps one comment on the pull request with each round, what is still open and
  what needs a person. Settings are in `.anvil/review.yml` on the base branch.
- **GitLab and GitHub for pull requests.** Pull request reviews, pull requests
  opened by tasks, schedules and workspaces, schedule follow-ups, pull request
  states in the Studio, and the agents' `anvil` tools (merge requests, comments,
  issues, merging) now work with GitLab and GitHub connections as well as
  Forgejo and Gitea. GitLab tokens need the `api` scope for this.
- **A page for each pull request review, with the agents' sessions.** Click a
  review under Reviews to see each round: the
  reviewer's summary, every finding by severity and whether it was fixed, the
  fix and its commit, and what needs a person. **Reviewer session** and
  **Fixer session** open that agent's conversation with its tool calls, live
  while it works. The links in the pull request's comment open this page.
  Claude Code task runs now keep their conversation (`GET /tasks/<id>/chat`).
  In the Studio, reviewers and fixers work in a **Pull request reviews** room
  (named like "Reviewer · #59"), and a Claude Code run's panel shows its
  conversation, with **Open review** for review runs.
- **Reviews in the sidebar, and no webhook needed.** Pull request reviews
  moved out of Schedules to a **Reviews** page of their own. Anvil now also
  checks each repository's open pull requests every minute and reviews the new
  ones, so reviews start even when the git host can't reach Anvil's webhook
  (a private address, a firewall, no admin rights); the webhook still makes
  them start right away. Pull requests already open when a repository is set
  up are left to **Review now**. The list shows when each repository was last
  checked and whether it has a webhook.

- **The reviewer and the agent that made the pull request work it out.** Each
  round's findings and questions go to that agent, which fixes them or says why
  not, and a new reviewer judges the result. You get what the agent can't
  answer and what they still disagree on. `fix_by: implementer` in
  `.anvil/review.yml` keeps using a separate fixer.
- **Fixed review comments are resolved** when the next reviewer agrees. On
  Forgejo and Gitea, whose API can't resolve comments, the comment says what
  became of it instead.
- **Shorter review list.** Recent reviews shows two lines per pull request,
  those that need you first, with earlier reviews folded away.
- **Reviews comment on the code.** Findings are posted on the lines they are
  about, next to the summary comment.
- **New commits start a new review**, with its own `max_rounds`, now that
  `on_push` is on by default. Set `on_push: false` in `.anvil/review.yml` to
  review only new pull requests. A new review knows what the previous one left
  open, and what you answered or dismissed.
- **Follow up on a review from its page.** Tick the findings that should be
  fixed, answer the reviewer's questions, and send them to the agent that made
  the pull request, or have the review's fixer do it at once. The sidebar shows
  how many reviews need you, and a review's page has **Review again**. Findings
  are now kept in full; only the pull request comment shortens them.
- **Slash command suggestions in the Claude Code chat.** Typing `/` lists the
  commands with what they do: Claude Code's built-in ones and the project's and
  your own custom commands and skills, read from the sandbox. ↑↓ choose, Tab or
  Enter fill in, Esc closes.
- **Studio: a panel beside the office, and names for everyone.** Clicking an
  agent no longer covers other desks: the office makes room for the panel, and
  on narrow windows and phones the panel covers the lower half until you expand
  it. Every agent has a first name that stays the same, with what it is (Main, a
  session, a schedule) underneath. A repository's reviewer and fixer are the
  same two people for every pull request, at one desk each; others sit in when
  several are reviewed at once. Reviewers and fixers start again at level 1.

### Fixed

- **The Claude Code chat opens at the bottom right away.** It read the whole
  conversation from the start, a piece at a time, so a long one scrolled
  through its history for a while. It now reads the end first, and "Show
  earlier messages" loads older parts when you want them.
- **Claude Code continues its conversation after the workspace sleeps.**
  Sleeping removes the sandbox, and Claude Code's conversations went with it,
  so waking the workspace started a new one. They are now kept in the
  workspace's `.git/anvil-claude` folder on the host, and ones still in a
  running sandbox move there at its next start.
- **Claude Code no longer warns about Anvil's settings at startup.** The hooks
  Anvil adds included an `Interrupt` event Claude Code doesn't know, so it
  stopped on a "Settings Warning" screen before it began.
- **Dialogs Claude Code shows before it starts appear in the app.** A settings
  warning, the folder trust question and the like now show the agent as
  "Waiting to start", and the chat shows the dialog's choices to answer.
- **The Claude Code chat works in sandboxes without tmux.** Messages and
  answers go through the agent's own terminal, so Enter no longer silently
  fails there, and prompts are read from its output. A message that could not
  be sent now says so until you dismiss it, instead of the error vanishing at
  the next refresh.
- **Questions Claude asks show their choices in the chat.** AskUserQuestion's
  options come from the conversation itself, with their descriptions, as
  buttons to click.

### Changed

- **Messages written while Claude works are queued**, as in Claude Code: they
  go together when it is done. Ctrl+Enter or "Send now" sends one at once.

## v0.5.0

### Added

- **Chat with Claude Code.** Claude Code sessions open as a chat in the
  workspace's Chat panel and the Studio: messages, Claude's replies, tool calls
  with their results and file changes, and permission prompts and questions as
  buttons. Claude Code keeps running in its terminal, so slash commands,
  Remote Control and the Claude app work as before; **Chat · App · Terminal**
  switches views. New: `GET /sessions/<id>/agent/chat` and
  `POST /sessions/<id>/agent/input`.
- **Security & bug audit schedule.** **Schedules → New schedule → Security & bug
  audit** fills in a weekly run that checks the code and its dependencies, fixes
  confirmed problems with a test for each, and opens a pull request. What it
  can't safely fix is listed in `.anvil/security-report.md` in the same pull
  request.
- **Claude Code for schedules.** Pick **Agent → Claude Code** (and Opus, Sonnet
  or Haiku) for a schedule or a one-off run. It runs headless in a Claude Code
  sandbox and needs the Anthropic key from Settings. The API takes
  `"agent": "claude"`, and `anvil run` takes `--agent claude`.
- **Scheduled runs in the Studio.** Runs that are going, and those that ended in
  the last three hours, get a desk in a **Scheduled runs** room, with their
  status, result and pull request.
- **Studio.** A new page draws your agents as pixel-art people in an office:
  each workspace is a room and each agent has its own cubicle. You can see who
  is typing, idle, asleep or needs you. Click an agent for its live screen;
  looking never starts, resizes or types into the agent. **Reply here** lets you
  type to it in the same floating panel, which you can drag wider or expand. Idle agents walk
  to a shared lounge, and agents level up as they work and get pull requests
  opened and merged (merges count for Forgejo and Gitea).

### Changed

- **Pull requests from schedules and runs say what was done.** The agent
  writes its own summary in `.git/ANVIL_MERGE_REQUEST.md` (a `# Title` line and
  sections such as Why, What Was Implemented and Validation). Anvil uses it for
  the pull request's title, description and commit message, followed by the
  changed files and, folded away, the task the agent was given. Without a
  summary, pull requests look as before. The Security & bug audit lists each fix
  and each open decision in the pull request itself.

### Removed

- **Native app for iPhone, iPad and Mac** (`apps/apple`) and the GitHub
  workflow that built `Anvil-macOS.zip`. Install the dashboard as an app
  instead (Safari → Add to Home Screen or Add to Dock, or the install icon in
  Chrome and Edge). `POST /auth/app-session` stays.

### Security

- **Validation commands run inside the sandbox.** They used to run on the Anvil
  host as the server's user, so anyone who could start a task, schedule or
  publish could run programs there and read its keys and every account's
  tokens, and even ordinary commands such as `go test ./...` ran code the agent
  wrote. A task's commands now run in its own sandbox, which is kept until they
  finish; a workspace's run in the workspace's sandbox. With no sandbox to run
  in, validation is refused.
- **Host git no longer trusts the workspace's `.git`.** The sandbox can
  change anything in it, and git on the Anvil host used to read its config and
  hooks, so code in the sandbox could make Anvil run programs on the host
  (core.fsmonitor, hooks, filter and diff drivers, the SSH command, a local
  remote's receive-pack) the next time it showed changes, committed, pushed or
  merged. Anvil now points host git at a private copy holding only the
  repository's format, remotes and branches, with no hooks; refuses `.git`
  directories that are links or worktrees that point outside their
  repository; and only talks to https, http and ssh remotes.
- **Files in `.git` stay inside the workspace.** Anvil writes start scripts,
  agent state, instructions and the VS Code editor into the workspace's `.git`
  and reads some back. A link planted there could make the host overwrite one
  of its own files or copy one into the sandbox; these now go through a
  workspace root that refuses any path, links included, that leads outside.
- **Fixes from the first weekly Security & bug audit**, each with a test:
  - High: a member's pull request used the server's Forgejo token, also at a
    Forgejo URL the member chose. Members now use their own Forgejo or Gitea
    connection, or the request is refused.
  - High: a branch name starting with `-` reached `git checkout` as an option.
    Such names are refused.
  - High: the preview and OpenCode proxies passed the Anvil sign-in (session
    cookie and access tokens) on to code in the sandbox. Both now remove it.
  - Medium: git fell back to the server's SSH access when a member's token
    could not be read. Members are refused instead.
  - Medium: MCP tools kept the role an account had when it first connected.
    Each call now uses the account as it is, and disabled accounts are refused.
  - Low: a Linear webhook could be replayed by changing the case or spacing of
    its signature.
- `golang.org/x/net` v0.64.0 (GO-2026-7052, GO-2026-7051) and
  `golang.org/x/crypto` v0.60.0; vite 8.4.4 and source-map-js 1.2.2 in the
  dashboard's lockfile.

## v0.4.1

Includes everything in v0.4.0, which has no GitHub release.

### Fixed

- The GitHub release failed on a test whose example links the public export
  removes, so v0.4.0 had no install bundles or Mac app download there.

## v0.4.0

### Added

- **Anvil app for iPhone, iPad and Mac.** Add Anvil to your Home Screen or Dock
  and it opens as its own app, on the new **Start** screen.
- **Native app for iPhone, iPad and Mac** in `apps/apple` (SwiftUI, built
  with Xcode): Start screen, workspace list and the full dashboard, signed in
  with a personal access token. Each GitHub release has an ad-hoc signed
  `Anvil-macOS.zip` (not notarized: open it with right-click → Open the first
  time); on iPhone, build it in Xcode with your Apple ID.
- **Start screen.** Type a task, pick a repository or an existing workspace and
  an agent, and press **Start**. The sandbox and agent start on the server, so a
  Claude Code session shows up in the Claude app without opening the dashboard.
- **Claude Code and Codex sessions open in their own app.** The dashboard's Chat
  panel shows **Open in Claude app** (or ChatGPT pairing for Codex) instead of
  the terminal, which stays one tap away. Each Remote Control session is named
  after its workspace, such as "Anvil · Fix login", so it is easy to find in
  the Claude app. In the native app, tapping a Claude Code workspace or
  session opens it in the Claude app. New: `GET /sessions/<id>/agent/link`.
- Agents can start without a browser: `startAgent` and `instruction` on
  `POST /sessions`, `start` on `POST /sessions/<id>/threads`, and
  `POST /sessions/<id>/agent/start`. The MCP `create_session` tool takes a
  `task` for Claude Code and Codex. `POST /auth/app-session` turns an access
  token into a dashboard sign-in for the app's web view.

## v0.3.0

### Added

- **Codex as a session agent.** Pick **Start with → Codex** for a new workspace,
  an extra session, a workspace template or an environment. Codex gets Anvil's
  workspace instructions and resumes its last conversation after a restart.
- **Codex sign-in from the dashboard.** **Sign in with ChatGPT** shows a link and
  a one-time code (Codex's device-code sign-in), notices when you are done and
  offers to restart Codex. **Settings → Codex** lists the steps.
- **Codex on your phone.** **Pair phone** shows a code to enter in the ChatGPT
  app (Codex → Remote), to follow and steer the session from there.
- **Linear agent.** Delegate a Linear issue to Anvil, or @mention it in a
  comment: it starts a workspace on the issue's repository, runs the agent and
  posts the outcome back in Linear. You can reply from Linear or open the
  workspace in Anvil. Incoming Linear webhooks are logged.
- **Sandbox storage.** Each workspace shows how much disk its sandbox uses.
- The repository picker groups repositories by git host and explains why a
  repository might be missing.

### Fixed

- On iPhone, the **Create workspace** button at the end of the New Workspace
  dialog could not be tapped: the bottom bar covered it. Dialogs now sit above
  the bar, fit the visible screen and scroll from the top on phones.
- iOS no longer zooms in when you tap a form field.
- Error messages show the server's message instead of raw JSON.
- The branch picker says "Branches unavailable" instead of loading forever.
- Native controls (date pickers, selects, scrollbars) and the CPU, memory and
  disk meters are dark, matching the theme.
- On phones, branch actions wrap instead of being cut off, and the action that
  deletes a workspace says "Delete workspace".
- Layout fixes for 320px phones and for iPad-sized screens.
- Public pages open after a sign-in redirect.

## v0.2.0

### Changed

- Each merge into `public` is tagged with the next release version.
- Session links and private host names are kept out of the public export.
- Removed unused code, prompts and CSS.

## v0.1.2

### Added

- The Anvil icon and a social preview image.
- A filtered public export of Anvil to GitHub.

### Fixed

- Forgejo is no longer asked to make a pull request's author its reviewer.

## v0.1.1

### Fixed

- The repository list shows connected repositories and accepts a git host's SSH
  name.
- The installer no longer hangs on sbx, and it sets up the sandbox network
  policy.

## v0.1.0

First release: a web dashboard to run coding agents (OpenCode, Claude Code,
Gemini) in Docker sandboxes, with a browser terminal, VS Code editor, app
preview, branch actions, environments, a setup checklist, an installable
release bundle with in-dashboard updates, and a guide for installing Anvil on a
VM.
