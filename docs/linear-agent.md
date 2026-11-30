# Linear agent

Status: stages 1 and 2 built. Builds on [accounts-and-connections.md](accounts-and-connections.md)
and [workspaces.md](workspaces.md).

Delegate a Linear issue to **Anvil**, or @mention it in a comment. Anvil
starts a workspace on the right repository, runs the agent there, and shows
its progress in the issue's agent session in Linear. You can reply from
Linear, or open the workspace in Anvil and work in the same conversation.
Both places show the same work.

| Stage | Contents | State |
| --- | --- | --- |
| 1 | `internal/integrations` package with the host interface; conversation and event code moved out of `mcp.go` into the server; import-graph test. No visible change. | Built |
| 2 | Install the Linear app, link Linear accounts, webhook, start on delegate or mention, follow-ups, stop, **Open in Anvil** link, default repository per Linear team, issue moved to started | Built |
| 3 | Live progress in Linear (actions, plan, questions), Anvil messages shown in Linear, merge request linked to the issue, wake on reply, resume after an Anvil restart | Proposed |
| 4 | Pick a repository from Linear, Linear tools for the agent through the broker, schedules that file bugs in Linear and fix them | Later |

### How the build differs from the design below

- **Linear shows the outcome, not the steps, until stage 3.** It shows
  *Looking at ENG-142…*, *Starting a workspace…*, a *Still working* note
  every 15 minutes, and then the agent's last message (or its error).
  Commands, file edits, the plan and messages typed in Anvil come in stage 3.
- **Replies need a linked account; Stop doesn't.** A reply from someone
  without a linked Anvil account is not passed to the agent; Anvil asks them
  to link first. Any linked person can reply, and the workspace keeps
  running as the person who delegated the issue. Anyone may press Stop.
- **An Anvil restart ends the agent's turn.** The agent's work is lost when
  its sandbox restarts, so instead of reconnecting, Anvil tells Linear the
  work was interrupted; a reply continues it.
- **Everything is in Settings → Linear**: the app, installs, default
  repositories, your link and recent work from Linear. Linking is its own
  Linear sign-in there, not part of Keys & connections.
- **Activity** from Linear is listed in that panel and under
  `/me/activity?connection=integration:linear`.
- **Repeated webhook deliveries** are recognised by their signature, as
  Linear's SDK does, and remembered in memory for five minutes; the
  timestamp check refuses older ones anyway.
- **Checked against Linear's SDK** (`@linear/sdk` 104.0.0): the GraphQL
  fields and inputs used, the activity signals, the webhook payload and how
  webhooks are signed.

## What it looks like

1. In Linear, delegate ENG-142 to Anvil, or write "@Anvil can you look at
   this?" in a comment.
2. Within a few seconds the agent session shows *Starting a workspace for
   owner/app* and an **Open in Anvil** link.
3. Anvil moves the issue to the team's first started status. It creates a
   workspace on the issue's branch name (`eng-142-fix-login-redirect`) and
   sends the issue, its comments and the workspace's agent guidance as the
   first message.
4. While the agent works, Linear shows its steps: commands and file edits as
   actions, its todo list as the plan. When it finishes, its last message is
   the session's response.
5. A reply in Linear goes into the same conversation. **Stop** in Linear
   stops the agent.
6. **Open in Anvil** opens the usual chat, terminal, preview and review.
   What you type there goes into the same conversation, and Linear shows it
   as *Marco in Anvil: …*.
7. When the agent opens a merge request, its link is added to the session
   and attached to the issue.

## Where the code lives

`internal/server` is already the largest package, and Linear won't be the
last integration (Slack, GitHub issues and Jira are likely next). So an
integration gets its own package, and the server only knows a small
interface.

```
internal/integrations/          Host and Integration interfaces, registry. No provider code.
internal/integrations/linear/   OAuth install, webhook, GraphQL client, the bridge.
internal/server/                Implements integrations.Host. Mounts /integrations/{name}/…
cmd/anvil/                      Wires them: integrations.Register(linear.New(host, cfg))
```

Rules:

- `internal/server` never imports a provider package. A test runs
  `go list -deps` and fails if it does.
- A provider reaches Anvil only through `Host`. It doesn't call HTTP
  handlers or read `Session` fields directly.
- A provider keeps its own data in one generic table (below), so
  `internal/store` doesn't learn about Linear either.

`internal/integrations/integrations.go` defines both. In short, `Host` lets
an integration:

- read the signed-in person and Anvil's public address;
- start, look up and wake a workspace, and switch it to a branch;
- open a conversation, send it a message, stop the agent, read its last
  reply and stream its busy, idle and error events;
- keep records, seal secrets with the master key, and write to the
  activity log.

An `Integration` has a name, registers routes under `/integrations/<name>/`
(signed-in ones, and public ones for webhooks and OAuth callbacks), and a
`Start` hook that runs after an Anvil restart.

The conversation calls live in `internal/server/agent_chat.go`. They talk to
the workspace's OpenCode server directly; the MCP tools' `send_message` and
`get_messages` use them too, after checking the session belongs to the
caller. `Events` reads OpenCode's `/event` stream, the same one
`web/src/OpenCodeChat.tsx` uses.

Storage is one table:

```sql
CREATE TABLE integration_records (
  provider TEXT NOT NULL,
  kind     TEXT NOT NULL,   -- config, install, link, team, agent-session, issue
  key      TEXT NOT NULL,
  owner_id TEXT NOT NULL DEFAULT '',
  data     TEXT NOT NULL,   -- JSON; secrets inside are sealed with the secret box
  updated_at TEXT NOT NULL,
  PRIMARY KEY (provider, kind, key)
);
```

**Not chosen: a separate `anvil-linear` service** using Anvil's API with an
access token. It would keep the binary smaller, but it needs an event-stream
API that doesn't exist, it is one more service to install and upgrade, and
Anvil's rule is one binary with one database. `Host` is narrow enough to
serve over HTTP later if that changes.

## Setup

**An administrator, once per Anvil server:**

1. In Linear, create an OAuth application (Settings → API → OAuth
   applications). Name it *Anvil* and give it an icon; that is how it appears
   in Linear's assign and mention menus.
   - Callback URL: `<ANVIL_PUBLIC_URL>/integrations/linear/callback`
   - Webhook URL: `<ANVIL_PUBLIC_URL>/integrations/linear/webhook`
   - Webhook categories: **Agent session events**, **Permission changes**,
     **OAuth app revoked**.
2. In Anvil, Settings → Linear: paste the client ID, client secret and
   webhook signing secret.
3. Select **Install in Linear**. Anvil sends the browser to Linear's OAuth
   page with `actor=app` and the scopes `read,write,app:assignable,app:mentionable`.
   A Linear admin approves it and picks the teams Anvil may work in.
   Anvil stores the token (encrypted) and the app user's ID (`viewer { id }`)
   for that Linear workspace.
4. Optional: set a default repository, base branch and environment per
   Linear team.

**Each person:** Settings → Linear → **Link Linear account**.
This is a normal Linear sign-in that only reads your Linear user ID. Work
you delegate then runs as you: your git connection, model keys and
environments, just like a session you start in Anvil.

## How Linear maps onto Anvil

| Linear | Anvil |
| --- | --- |
| Issue | A workspace on the issue's branch. A second session on the same issue reuses it. |
| Agent session | An OpenCode conversation in that workspace |
| `created` webhook | Start or wake the workspace, new conversation, first message is Linear's `promptContext` |
| `prompted` webhook | The text goes into the conversation |
| `prompted` with the `stop` signal | Abort the agent. Respond *Stopped. Work so far is on branch …* |
| Agent runs a command or edits a file | `action` (no result while running, with the result when done) |
| Agent's todo list | The session's `plan` |
| Agent asks for permission | `elicitation` with the `select` signal: Allow / Deny |
| Agent goes idle | `response` with its last message |
| Agent error | `error` |
| Message typed in Anvil | `thought`: *Marco in Anvil: …* (agents can't post as the person). Off when that person turned off **Show my Anvil messages in Linear**. |
| Merge request opened | Added to the session's `externalUrls`, and attached to the issue |

Linear isn't a log viewer, so the bridge leaves things out: file reads and
searches aren't posted, steps are combined, and it posts at most one
activity every two seconds. The full history stays in Anvil.

## Choosing the repository

1. A `Repository: <url>` line in the issue, or in Linear's agent guidance
   for the team.
2. The team's default from Settings → Linear.
3. Stage 4: otherwise Anvil asks in Linear with a `select` elicitation,
   listing your repositories. Until then it answers with an `error` that
   says how to set one.

## Schedules that find bugs (stage 4)

A schedule can look for bugs, for example "every night, run the end-to-end
tests and read the error log". For each bug it finds, it files a Linear
issue and can fix it. You follow the fix from that issue, like any work you
delegated yourself.

**Setting it up.** A schedule gets a **Linear** section:

| Setting | Choices |
| --- | --- |
| Team | The Linear team the issues go to |
| When it finds a bug | **Report and fix** (default): file it and start the fix. **Report**: file the issue in Triage and stop. |
| Limit | At most this many issues per run (default 3) |

**How the agent files a bug.** The agent gets a `report_bug` tool from
Anvil's broker, with a title, description, evidence (failing test, log
lines, steps) and a severity. The agent never holds the Linear token.
Anvil:

1. Checks for a duplicate first. Each bug gets a fingerprint (the failing
   test or the error signature), stored with the issue. If an open issue
   already has that fingerprint, the tool returns that issue instead, and
   the agent adds new evidence to it as a comment. The schedule's prompt
   also lists the open issues it filed earlier, so the agent doesn't
   rediscover them.
2. Creates the issue in the chosen team as Anvil, with the label
   **Found by Anvil**. The schedule's owner is the assignee, so a person
   owns it.
3. **Report:** leaves the issue in Triage. A person decides, and can
   delegate it to Anvil, which then runs the normal flow above.
4. **Report and fix:** delegates the issue to Anvil, opens an agent session
   on it (`agentSessionCreateOnIssue`) and connects it to the run that is
   already going. The agent already knows the bug, so it continues in the
   same workspace on the issue's branch. Linear shows the fix as it
   happens, and the merge request is attached to the issue.

If a run finds several bugs, it fixes the first one and files the rest. A
schedule that fixes several bugs in one run makes merge requests that are
hard to review.

**Next runs.** The schedule's existing follow-up applies: while the fix's
merge request is open, the next run continues it and reads the review
comments first. When the merge request is merged, Linear's git integration
closes the issue (on Forgejo, Anvil moves it to Done itself).

## Timing and reliability

- **Webhooks:** Anvil checks the `Linear-Signature` header (HMAC-SHA256 of
  the raw body with the signing secret), refuses deliveries whose
  `webhookTimestamp` is more than a minute old, and ignores a
  `Linear-Delivery` ID it has already seen. It answers `200` at once (Linear
  waits 5 seconds) and does the work in the background.
- **The 10-second rule:** Linear marks a session unresponsive if there is no
  activity within 10 seconds of `created`. Starting a sandbox takes longer,
  so Anvil first posts a `thought` and the **Open in Anvil** link, then
  starts the workspace.
- **Sleep:** Linear marks a session stale after 30 minutes without activity,
  and Anvil sleeps an idle workspace after 30 minutes. A reply to a sleeping
  workspace posts *Waking the workspace…*, wakes it, then sends the message.
- **Restarts:** each Linear agent session is stored with its workspace and
  conversation. When Anvil starts, it tells Linear about any turn the
  restart interrupted; a reply continues it.
- **Revoked access:** on `OAuthApp revoked` Anvil marks the install revoked
  and shows it under Settings → Linear. Permission changes are not handled
  yet: a team Anvil lost access to fails when Anvil next writes to it.

## Security

- **Only linked people start work.** If someone without a linked Anvil
  account delegates an issue, Anvil answers with an `elicitation` with the
  `auth` signal and a link to Anvil's link page. Once they have linked,
  Anvil continues with a `thought`.
- **The Linear token stays in Anvil.** It never enters the sandbox. The
  bridge makes every Linear call. The agent gets no Linear tools in stages
  2 and 3. In stage 4 it gets a few through the broker: tools for the
  session's own issue, and `report_bug` in schedules, which can only file
  issues in the schedule's team, up to its limit.
- **Issue text is untrusted.** Anyone in the Linear workspace can write it.
  The usual broker rules still apply (no pushes to protected branches), so
  the worst outcome is a branch and a merge request someone has to review.
- **Activity:** every workspace started or stopped from Linear is listed in
  the activity log, with the issue and the person who delegated it.

## Reachability

Linear has to reach the webhook URL over HTTPS. Polling doesn't work
because of the 10-second rule. Only `/integrations/linear/webhook` needs to
be public; the OAuth callback is opened by your own browser.

- **Anvil is public** (`ANVIL_PUBLIC_URL`): nothing to do. This is the
  setup this design is built for.
- **Anvil is on a private network:** publish only the webhook path through
  a tunnel such as Cloudflare Tunnel or Tailscale Funnel, and keep the rest
  of Anvil private. The install guide gets a section for this.

## Decisions

1. **Anvil is public.** The webhook goes straight to `ANVIL_PUBLIC_URL`.
   The tunnel setup is only documented for other installs; it isn't needed
   to build this.
2. **One workspace per issue.** Not a session (worktree) in the
   repository's long-lived workspace. Issues don't share a sandbox, at the
   cost of a slower start and more load on the host.
3. **What you type in Anvil shows in Linear**, so teammates can follow.
   It is a per-person setting, **Show my Anvil messages in Linear**, on by
   default, so it is easy to turn off if it turns out to be noisy.

4. **Bug-finding schedules default to *Report and fix*.** A schedule files
   the issue and starts the fix; *Report* stays available for teams that
   want a person to approve each fix first, as Linear advises for
   automations.
