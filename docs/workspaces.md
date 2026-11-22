# Workspaces, sessions, environments and schedules

Status: mostly built. Accounts, keys and the agent's access to git hosts and
tools are in [accounts-and-connections.md](accounts-and-connections.md). The
desktop layout is a handoff in [design/desktop-layout.md](design/desktop-layout.md).

| Part | State |
| --- | --- |
| Auto-sleep: idle timeout, keep awake, wake on open | Built |
| Several sessions per workspace, each on its own worktree and branch; merge into Main; pull request per session | Built |
| Schedules that follow up on their open pull request (follow-up, skip, fresh) | Built |
| Environments: recipe builder, Docker build on the host, versions, installed tools, agent guide, save from a workspace | Built |
| Desktop layout from the mockups | Handoff only |

### How the build differs from the design below

- **Workspaces are still the existing sessions.** A "session" in the API
  (`/sessions/{id}`) is the workspace; its extra sessions are
  `/sessions/{id}/threads`, each with a git worktree under
  `.git/anvil-sessions/<name>` (inside the folder the sandbox already mounts,
  and invisible to the Main checkout). The workspace's own checkout is Main.
  Main sandboxes and tasks are not merged into one list yet.
- **Extra sessions run terminal agents** (Claude Code, OpenCode or Gemini
  CLI), also in agent-chat workspaces. The preview ports are shared by the
  whole workspace; there is no separate `PORT` per session yet.
- **Limits:** at most 8 extra sessions per workspace. Instructions aren't
  queued and there is no cap on how many sessions work at once.
- **Sleep** uses `ANVIL_IDLE_TIMEOUT` (default 30 minutes; `off` turns it off).
  Anything that touches a workspace counts as use: an open terminal, terminal
  output (an agent working), and requests to its preview, chat, editor and
  API routes, or the broker. The session list itself does not. A sleeping
  workspace wakes when you open it. Auto-start on boot still exists alongside
  sleep.
- **Archiving**, the sandbox limit and the queue described below are not
  built.
- **Environments** extend workspace templates: an environment has
  `kind: recipe` (built by Anvil) or `kind: image` (from a registry). Builds
  need the Docker CLI on the Anvil host. Images are tagged
  `anvil-env/<name>:v<N>` and loaded into Docker Sandboxes with
  `sbx template load`, or pushed to `ANVIL_ENV_REGISTRY` instead. "Snapshot as-is" is not built; "Save
  as environment" reads apt, npm and pip packages from the running sandbox
  and opens the builder with them.

Anvil today has four overlapping ideas: Main sandboxes, disposable sessions,
automated tasks and schedules. They all come down to the same thing: a copy of
a repository that an agent works in. This proposal replaces them with one idea,
the **workspace**, and treats the sandbox as something a workspace uses only
while it is needed.

## The model

| Concept | What it is | Lives for |
| --- | --- | --- |
| **Workspace** | A repository with its environment and sandbox. It holds one or more sessions. | Until you delete it. |
| **Session** | An agent conversation inside a workspace, with its own working copy (a git worktree) on its own branch. Started by you, a task or a schedule. | Until you close it or its work is merged. |
| **Sandbox** | The container a workspace runs in while someone or something is working. All of the workspace's sessions share it. | Minutes to hours. It stops on its own when idle. |
| **Schedule** | An instruction that runs on a timetable and opens or updates a merge request. | Until you turn it off. |
| **Environment** | A prepared sandbox image: an agent plus the tools a kind of work needs, such as slide tooling or a Go and Node toolchain. Every workspace starts from one. | Until you delete it. |

A workspace is permanent and cheap. A sandbox is temporary and costly. Keeping
them apart is the core of this design.

### What goes away

- **Main sandbox / disposable session.** There are workspaces, and sessions
  inside them. You can *pin* a workspace to keep it at the top of the list, but
  pinning does not keep its sandbox running.
- **Automated task as a separate thing.** A task is a session started with an
  instruction, in a new or existing workspace. When the agent finishes, the
  session stays: you can open it, connect and continue, just like one you
  started by hand.
- **"Keep sandbox" / auto-start switches.** Replaced by the sleep rules below.

## Workspace states

```
            open / agent starts               idle timeout
  Sleeping ───────────────────▶ Active ─────────────────────▶ Sleeping
     ▲                           │  ▲
     │                           │  │ agent finishes
     │               agent starts│  │
     │                           ▼  │
     └──────── idle timeout ── Working
```

- **Active**: the sandbox is running and someone is connected or it was used
  recently.
- **Working**: the sandbox is running and an agent in at least one session is
  working. A workspace never sleeps while it is Working.
- **Sleeping**: the sandbox is stopped. All sessions' files, branches, agent
  history and merge requests are kept. Opening the workspace or giving any
  session an instruction wakes it, which takes a few seconds.
- **Archived**: the merge request was merged or closed, and the workspace
  slept for longer than the archive period. Hidden from the main list but
  still restorable. Deleting removes the files.

### Auto-sleep

A sandbox goes to sleep when all of these hold for the **idle timeout**
(default 30 minutes, set in Settings, and per workspace if needed):

1. No browser tab, terminal, IDE or Claude Remote Control client is attached.
2. No agent is working in any of its sessions.
3. No dev server preview was opened in the last idle period.

Anvil shows "Sleeps in 12 min" on an active workspace, and **Keep awake for
2 h** to extend it once. Nothing stays awake forever. This replaces auto-start:
after an Anvil restart, workspaces simply wake when they are next opened or
a schedule needs them.

## Sessions

A workspace can have several sessions going at once. For example, a backend
workspace might have "fix the orders API", "write integration tests" and a
question about the auth code open side by side.

- **Main** is the session that works directly in the workspace's own checkout
  and branch. Every workspace has one, and it's where you normally work by
  hand.
- **Other sessions** each get their own git worktree on their own branch,
  created from the workspace's branch, under `/workspace/sessions/<name>`.
  Two agents never edit the same files. Worktrees share the repository's git
  objects, so they take seconds to create and little disk.
- **Shared by all sessions**: the sandbox, its installed tools and caches, and
  anything running in it, such as a local database started by the
  environment's start script.
- **Separate per session**: files, branch, agent history, terminal, and the
  preview port. Anvil gives each session its own `PORT`, and the preview panel
  has a session picker.

Sessions are started by:

- **You**: "New session" on a workspace, optionally with a first instruction.
- **Task**: "New workspace → Give it a task", or "New session → Give it a
  task" on an existing workspace. It can open a merge request when done.
- **Schedule**: see below.

A session records its instructions, who started it, its outcome (working,
succeeded, failed, needs input), its commits and its merge request. The
workspace page lists its sessions, and each session shows its history as a
timeline.

When a session needs input (a question or a permission request), it shows
**Needs you**, the workspace shows it in the list, and Anvil sends a
notification. You connect, answer, and it carries on.

### Bringing work together

Each session's branch can become its own merge request. Or **Merge into Main**
merges it into the workspace's branch, so the work of several sessions can go
out in one merge request. When a session's work is merged it is closed, and
its worktree is removed after a day.

### Limits

All sessions share the sandbox's CPU and memory. A workspace runs at most
**3 working sessions** at once (configurable). Further instructions wait in a
queue shown on the workspace, which you can reorder or cancel. Viewing,
terminals and your own commands are never queued.

Use a separate workspace instead when the work needs a different environment.

## Schedules

A schedule is an instruction plus a timetable, for example "Every Monday at
09:00, update dependencies in `anvil` and open a merge request".

Each time it fires:

1. **Pick the session.** A schedule targets a workspace: an existing one
   (for example your backend workspace) or a new one per run. If the
   schedule's previous merge request is still open, it continues in that
   session (*follow-up mode*). Otherwise it starts a new session with its own
   worktree and branch from the base branch.
2. **Wake the sandbox** and give the session the instruction. In follow-up
   mode the agent also gets the merge request's review comments and CI
   results, so it can fix what was wrong. Because the session has its own
   worktree, it never touches your Main checkout or other sessions, so you
   can keep working while it runs.
3. **Publish.** Commit, push and open the merge request, or update the
   existing one.
4. **Sleep.** The workspace goes to sleep after the idle timeout as usual.

Settings per schedule:

- Instruction, workspace (existing, or "new workspace each run" with
  repository and environment), base branch, agent and model.
- Timetable (presets plus cron) and time zone.
- When the previous merge request is still open: **Follow up on it**
  (default), **Skip this run**, or **Start a fresh one**.
- Notify on: failure only (default), every run, or never.

You can always open a schedule's latest session, connect, and continue by
hand. Your commits go into the same merge request.

## Environments

An environment is what a workspace's sandbox starts from. It replaces today's
workspace templates, but you build and manage it in Anvil instead of writing a
Dockerfile and pushing an image yourself. ("Workspace" stays the name for the
checkout you work in, so the two words don't collide.)

### What an environment contains

- **Base**: the agent it runs (Claude Code, OpenCode or Gemini CLI). This is a
  Docker Sandboxes template, for example `docker/sandbox-templates:claude-code`.
- **Tools**: picked from a catalog, with versions. Examples: Node 22, Go 1.25,
  Python 3.12, Java 21, Playwright with browsers, LibreOffice, Marp, PostgreSQL
  client.
- **Extra packages**: apt, npm (global) and pip packages by name.
- **Setup script**: shell commands run once at build time.
- **Start script** (optional): run each time a sandbox wakes, for example to
  start a database.
- **Defaults**: suggested repository, agent model, preview port and environment
  variables. Secrets are referenced by name from Settings, never baked into the
  image.
- **Agent guide**: instructions for the agent on using this environment (see
  below).

Anvil turns this recipe into a Dockerfile, builds the image on the Anvil host
and tags it `anvil-env/<name>:<version>`. The generated Dockerfile is visible
and can be edited under **Advanced** for anything the form can't express.
Building an image from a hand-written Dockerfile or from an existing registry
image (today's templates) still works.

### Agent guide

Every environment has an **agent guide**: a short Markdown note telling the
agent what this environment is for and how to use it. For example: "Build
slides with Marp from `slides/*.md`, export with `marp --pdf`; use LibreOffice
headless for .pptx; keep fonts to Inter and Noto."

- **Drafted for you.** After a build, Anvil writes a first version from what
  is actually installed (tools, versions, commands to run them, the preview
  port). You edit it like any text. "Regenerate" rewrites the generated part
  and keeps your own lines.
- **Saved with the environment version**, so each version's guide matches its
  tools.
- **Captured from a workspace too.** "Save as environment" proposes a guide
  built from what was installed and the commands that worked in that
  workspace.

How the agent receives it: Anvil already writes
`.git/ANVIL_AGENT_INSTRUCTIONS.md` in each workspace and passes it to Claude
Code with `--append-system-prompt` (and to OpenCode and Gemini through their
instruction files). That file is put together from three layers, most general
first:

1. **Anvil's rules**: how to work in a workspace, preview ports, publishing
   (today's `prompts/coding-agent.md`).
2. **Environment guide**: from the environment the workspace runs.
3. **Workspace notes** (optional): a few lines for this workspace only, set
   from the workspace page, for example "the staging database is read-only".

The repository's own `AGENTS.md` or `CLAUDE.md` is still read by the agent as
usual and wins over all three when they disagree, because it is the most
specific. The layers live under `.git/`, so they never show up in commits or
merge requests. The workspace page has a **What the agent is told** view that
shows the combined text.

### Seeing what is set up

Each environment page shows:

- Its status (Ready, Building, Build failed) with the build log.
- The installed tools and versions, read from the built image rather than
  from the recipe, so they are accurate.
- The image size, when it was built, and which workspaces use it.
- Versions. Rebuilding creates a new version, and existing workspaces keep
  theirs until they are next woken, when they move to the latest one if
  "Update on wake" is on (default).

### Making an environment from a workspace

When you have set something up by hand inside a workspace ("I installed
LibreOffice and Marp and now it works"), use **Save as environment** on that
workspace. Anvil offers two ways:

1. **Capture as a recipe** (recommended). Anvil compares the sandbox with its
   environment and lists what was added: apt, npm and pip packages, plus
   shell history lines that installed things. You tick what to keep, and it
   becomes a new environment, or a new version of the current one. It
   rebuilds reproducibly.
2. **Snapshot the sandbox.** Saves the container as an image exactly as it
   is. It's quick, but it can't be rebuilt or updated and may include clutter.
   It's marked as a snapshot in the list.

Workspace files (the repository checkout) are never included in an
environment.

### Where environments show up

- **New workspace** and **New schedule**: pick an environment from cards that
  show its main tools. The default is the plain agent environment.
- **Settings → Environments**: the full list, plus "New environment".
- **Workspace header**: the environment name and version. A notice appears
  when a newer version exists.

## Screens

Design mockups are on the "Workspaces model" page of the design canvas.

- **Sidebar**: always lists your workspaces (pinned first, then by recent
  activity), each with a state dot, so you can switch without going back to
  the list.
- **Workspaces**: one list replaces Main sandboxes, Sessions and Tasks. It
  can be filtered by state (Working, Needs you, Active, Sleeping) and by
  repository. Pinned workspaces come first.
- **Environments**: a library of cards showing tools, status and usage, an
  environment builder (base, tools, packages, scripts, generated Dockerfile,
  build log), and the "Save as environment" dialog on a workspace.
- **Workspace**: a sessions panel (Main, other sessions with their state,
  branch and merge request, "New session"), the agent, preview, terminal and
  review panels for the selected session, a header showing state and the
  sleep countdown, and the selected session's timeline.
- **New workspace**: choose the repository and template, then either
  "Open it" (interactive) or "Give it a task" (instruction, plus an option to
  open a merge request).
- **Schedules**: a list with next run, last result and the open merge
  request, and an editor for the settings above.

## Migration

| Today | Becomes |
| --- | --- |
| Main sandbox | Pinned workspace; its checkout becomes the Main session |
| Disposable session | Workspace with a Main session |
| Automated task | Workspace with one task session |
| Schedule | Schedule, using follow-up mode by default |
| `autoStart` | Dropped. Workspaces wake on use. |
| `KeepSandbox` on tasks | Dropped. The idle timeout applies. |
| Workspace template | Environment of type "Registry image", editable and convertible to a recipe |

The API keeps `/sessions` and `/tasks` working as aliases for a release, so
existing scripts and the Hermes webhook keep working.

## API sketch

```
GET    /workspaces?state=&repo=          list
POST   /workspaces                       create {repo, baseBranch, template, instruction?, openMergeRequest?}
GET    /workspaces/{id}                  detail, including sessions
POST   /workspaces/{id}/wake             start the sandbox
POST   /workspaces/{id}/sleep            stop the sandbox, keep files
POST   /workspaces/{id}/keep-awake       {hours}
GET    /workspaces/{id}/sessions                    list
POST   /workspaces/{id}/sessions                    {name?, instruction?, openMergeRequest?} new worktree session
POST   /workspaces/{id}/sessions/{sid}/messages     send an instruction (queued if at the limit)
POST   /workspaces/{id}/sessions/{sid}/publish      commit, push, open or update its MR
POST   /workspaces/{id}/sessions/{sid}/merge-into-main
DELETE /workspaces/{id}/sessions/{sid}              close it and remove its worktree
PUT    /workspaces/{id}/pin              {pinned}
DELETE /workspaces/{id}

POST   /workspaces/{id}/environment-diff   what was installed since the sandbox started
POST   /workspaces/{id}/save-environment   {mode: recipe|snapshot, name, items[]}

GET/POST       /environments
GET/PUT/DELETE /environments/{id}           recipe, guide, versions, installed tools, used-by
POST           /environments/{id}/guide/draft  regenerate the guide from the built image
GET/PUT        /workspaces/{id}/notes           workspace notes layer
GET            /workspaces/{id}/agent-instructions   the combined text the agent receives
POST           /environments/{id}/build     start a build; GET .../builds/{n}/log streams it

GET/POST       /schedules
PUT/DELETE     /schedules/{id}
POST           /schedules/{id}/run-now
```

## Open questions

- Should a session that ends with uncommitted changes publish automatically,
  or wait for you? Proposal: task and schedule sessions publish, sessions you
  started never do.
- Dependencies per worktree: `node_modules` and similar folders are per
  session, which costs disk and install time. Proposal: share package caches
  (pnpm store, Go module cache) across sessions through the environment.
- How long before a sleeping workspace with a merged merge request is
  archived? Proposal: 7 days.
- Do we need a limit on how many sandboxes run at once, queueing runs beyond
  it? Proposal: yes, default 4, shown in System.
- ~~Can Docker Sandboxes start from an image that was built locally on the
  Anvil host?~~ Not directly: its daemon keeps its own image store. Anvil
  saves each built image with `docker image save` and imports it with
  `sbx template load`, so no registry is needed.
- Is snapshotting supported (`sbx` saving a sandbox as an image, or
  `docker commit` on its container)? If not, ship "Capture as a recipe" only.
