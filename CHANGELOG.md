# Changelog

What changed in each Anvil release. The newest release is at the top.

A release pull request into `public` adds a `## vX.Y.Z` section here. That
section becomes the notes of the Forgejo and GitHub releases, and its version is
the tag the merge gets. Changes not released yet go under `## Unreleased`.

## v0.6.0

### Added

- **Pull request reviews.** For a repository set up on the new **Reviews** page,
  a reviewer agent reviews every new pull request and every new push to it.
  - The findings go to the agent that made the pull request, which fixes them or
    says why not. A new reviewer then judges the result, for at most
    `max_rounds` rounds. A separate fixer steps in when that agent can't answer,
    or always with `fix_by: implementer`.
  - Findings are comments on the lines they are about, and are resolved once
    fixed; on Forgejo and Gitea, whose API can't do that, the comment says what
    became of it instead. One summary comment lists each round, what is still
    open and what needs a person.
  - Each review has a page with its rounds, findings, fixes and the agents'
    conversations. There you can answer questions, send findings to the agent,
    have them fixed at once, or review again. The sidebar counts the reviews
    that need you, and merged and closed pull requests have their own tab.
  - Anvil checks for new pull requests every minute, so no webhook is needed;
    with one, reviews start right away.
  - Settings are in `.anvil/review.yml` on the base branch. Anvil never merges.
- **GitLab and GitHub for pull requests.** Reviews, pull requests opened by
  tasks, schedules and workspaces, schedule follow-ups, pull request states in
  the Studio and the agents' `anvil` tools now work with GitLab and GitHub, as
  well as Forgejo and Gitea. GitLab tokens need the `api` scope for this.
- **Notes.** Point at something in a preview or in Anvil and say what you
  noticed. Anvil keeps it with a screenshot, the element and the page's errors.
  Give notes to a Claude Code agent one at a time or as a batch from the
  **Notes** page. The note button is also in a preview opened in its own tab.
- **Build your own automation on Anvil.** The API has one event stream for all
  your tasks and workspaces, labels, a result file for tasks, tasks that work on
  an open pull request, messages to a workspace's agent with a reply, and access
  tokens limited to reading, tasks or workspaces. See `docs/automation.md`.
- **Slash command suggestions in the Claude Code chat.** Typing `/` lists Claude
  Code's built-in commands and your own and the project's commands and skills,
  with what they do.
- **Studio: names, subagents and a stop button.** Every agent has the name of
  someone famous, from history or anime. An agent's running subagents sit beside
  its desk as small workers; hover to see what each does. **Stop agent** ends
  only that agent and **Stop workspace** the whole sandbox; files and
  conversations are kept. Over the API: `POST /sessions/<id>/agent/stop`.
- **Default model for Claude Code.** **Settings → Claude Code** picks the model
  and effort for your agents in workspaces and tasks.
- **Send sessions to Brain2.** Under **Settings → Brain2**, Anvil can send your
  Claude Code sessions to Brain2, a separate service that keeps them as notes in
  an Obsidian vault. It is off until you set an address and token. Secrets are
  removed in the sandbox, the token stays on the server, and repositories can be
  left out.

### Changed

- **Claude Code starts with Opus 5.6 and medium effort** unless you pick
  something else under **Settings → Claude Code** or on the workspace or task.
- **Messages written while Claude works are queued**, as in Claude Code: they
  go together when it is done. Ctrl+Enter or "Send now" sends one at once.
  One that may not have arrived is not sent again by itself.
- **The Studio's panel opens beside the office** instead of over it. On narrow
  windows and phones it covers the lower half until you expand it.
- **Full-access tokens say so.** Creating an access token without scopes shows a
  warning in Settings and returns one from `POST /me/tokens`.

### Fixed

- **Claude Code continues its conversation after the workspace sleeps.**
  Sleeping removes the sandbox, and Claude Code's conversations went with it.
  They are now kept in the workspace's `.git/anvil-claude` folder on the host.
- **Questions Claude Code asks at startup no longer swallow messages.** It asked
  "Make auto mode your default permission mode?" and took what Anvil typed as
  the answer. Anvil starts it so that it doesn't ask. Any other startup question,
  such as folder trust, shows the agent as waiting, with the choices in the chat.
- **Claude Code no longer stops on a "Settings Warning" at startup.** Anvil's
  hooks included an event Claude Code doesn't know.
- **The Claude Code chat opens at the bottom right away**, also for long
  conversations. "Show earlier messages" loads older parts.
- **The Claude Code chat works in sandboxes without tmux**, and a message that
  could not be sent says so until you dismiss it.
- **Questions Claude asks show their choices in the chat**, with their
  descriptions, as buttons to click.
- **Messages for Main no longer reach another agent.** In sandboxes with tmux, a
  message, screen read or restart meant for Main could go to an extra session
  while Main wasn't running.
- **Codex sign-in says why it failed** when Codex stops at once, for example
  because device codes are turned off.

- **Messages to an agent are typed one at a time.** Two sent at once could end
  up as one prompt.
- **A stopped agent no longer shows as working**, and a message sent while its
  workspace goes to sleep waits and wakes it again.
- **A schedule on a pull request runs more than once** while that pull request
  is open.

### Security

- **The server's git token only goes to the server's own git host.** With
  another address in the request or in `--forgejo-url`, `ANVIL_FORGEJO_TOKEN` was
  sent there. Such a request now needs its own token.
- **The API tab's request list is read without following links.** Code in a
  sandbox could swap `.anvil/api-requests.json` for a link just as Anvil read it,
  and so make Anvil read another file on the host.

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
