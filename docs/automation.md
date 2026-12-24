# Building automation on Anvil

Status: built.

Anvil runs agents in sandboxes. *What* they should work on and *when* can be
decided by a program of your own: one that reviews pull requests, picks up
issues or runs jobs at night. Such a program needs only Anvil's address and an
access token, not its database, Docker or `sbx`. All routes are described in
`GET /openapi.json`.

| Part | API |
| --- | --- |
| Limited access tokens | `scopes` on `POST /me/tokens` |
| Finding your own work | `labels` on tasks and sessions, `?label=` on the lists |
| Knowing what happens | `GET /events` |
| Getting a result back | `returnOutput` on `POST /tasks` |
| Working on an open pull request | `pullRequest` on `POST /tasks` |
| Talking to a workspace's agent | `POST /sessions/{id}/agent/messages` |

## Token

Create one under Settings → Your account and pick what it may do. It always acts
as your account and sees only your work.

| Scope | Allows |
| --- | --- |
| `read` | Read tasks, workspaces and their events |
| `tasks` | Read, start and cancel tasks |
| `sessions` | Read, create, wake, stop and publish workspaces, and message their agents |

All of them can list your repositories and environments. None reaches settings,
keys, connections, tokens, terminals, previews, the MCP endpoint or deleting a
workspace; only a token without scopes does. A token created without scopes has
full access, and the answer to `POST /me/tokens` then has a `warning` saying so.

**A scope limits the API, not the agent.** An agent started with a `tasks` token
still has the git access your connections give it.

## Labels

`"labels": {"my-tool/review": "42"}` is stored with a task or session and
returned with it. `GET /tasks?label=my-tool/review` lists those with the label,
`?label=my-tool/review=42` those with that value; repeat it to ask for several.

## Events

`GET /events` is a server-sent event stream of your tasks and workspaces, or
with `?label=` only some of them.

| Event | When |
| --- | --- |
| `ready` | First on every connection; its id is where you are |
| `task.queued`, `task.started`, `task.completed`, `task.failed`, … | As in `GET /tasks/{id}/events`, under `task` |
| `session.created`, `session.status`, `session.deleted` | A workspace is made, starts, sleeps or fails, under `session` |
| `session.pull_request` | A workspace opened a pull request |
| `session.agent` | A terminal agent's `agentState` changed: working, waiting, idle or not-started |
| `reset` | You missed events; list tasks and sessions again |

Reconnect with the last id in `Last-Event-ID` to continue where you were. Anvil
keeps the last 2000 events of the whole server, in memory. After a restart or a
long time away you get `reset`. Anvil restarts when it is updated, and tasks
that were running then fail, so always check the list after a `reset`.

## Tasks that return something

With `"returnOutput": true`, Anvil returns what the agent wrote to
`.git/ANVIL_OUTPUT` as the task's `output` (at most 256 KB, text). Tell the agent
in `task` to write it, and in what form. It is only in `GET /tasks/{id}`, not in
the list. Treat it as untrusted: it is whatever the agent wrote, and it may be
empty.

## Tasks on a pull request

With `"pullRequest": 7` the task starts from that pull request's branch. Without
`createPR` nothing is pushed, which suits a review. With `createPR` the changes
are pushed to that branch, never with force.

Anvil looks the branch up on the git host itself. It refuses pull requests that
are closed or come from a fork, the default branch, and branches your git
connection protects.

## Messages to an agent

`POST /sessions/{id}/agent/messages` with `text` (and `thread` for one of the
workspace's extra sessions) wakes the workspace if it sleeps, starts the agent
and sends the text. It answers at once with a message id.
`GET /sessions/{id}/agent/messages/{message}` says what became of it: `sending`,
`sent`, `replied`, `unconfirmed` or `failed` with the reason. `unconfirmed` means
Anvil typed the message but the agent didn't start on it within 30 seconds. It
may still do so, so look in its chat before sending it again.

With `"reply": true` Anvil asks the agent to write its answer to a file and
returns it as `reply`. An agent may never answer, so set your own time limit.

It works for Claude Code and OpenCode chat workspaces. A Claude Code agent that
waits for an answer to a question or permission isn't sent anything, because
the text would answer that. Anvil can't tell that for OpenCode chat, so there
the message is sent as it is.
