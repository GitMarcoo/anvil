# Accounts, keys and connections

Status: built (all three stages). Builds on [workspaces.md](workspaces.md).

| Stage | Contents | State |
| --- | --- | --- |
| 1 | Accounts with email and password, first-admin setup code, invites, roles, per-user isolation of sessions, tasks, schedules and templates, personal access tokens, MCP acting as the user, `anvil user` CLI | Built |
| 2 | Keys & connections per user with encrypted storage; sign in with Forgejo/Gitea, GitHub, GitLab or OpenID Connect; per-sandbox model keys; members must use their own git connection | Built |
| 3 | Credential broker with session tokens; git fetch and push through an Anvil proxy that enforces push rules; Anvil's git tools for agents; your MCP servers passed through; activity log | Built |

### How the build differs from the design below

- **Git push goes through a proxy, not a credential helper.** A credential
  helper only sees the host, not which branch is pushed, so it couldn't
  enforce "never push to `main`". Instead the sandbox's git sends fetches and
  pushes to `/broker/git/…` on Anvil, which reads the pushed refs, refuses
  protected ones, and forwards the rest with the owner's token. The token
  never enters the sandbox; the sandbox only holds its session token.
- **SSH keys aren't supported as a git connection yet.** Use an access token,
  or sign in with the git host.
- **Agent git tools support Forgejo and Gitea.** Pushing through the proxy
  works for GitHub and GitLab too, but `create_merge_request` and the other
  tools only talk to Forgejo and Gitea for now.
- **MCP servers authenticate with a token.** OAuth sign-in for MCP servers is
  not built.
- **"Anvil stores nothing" is `ANVIL_STORE_CREDENTIALS=false`.** It turns off
  stored keys, connections and sign-in providers. Model keys then only come
  from the server's Docker secret store.
- **The master key is a file or environment variable.** `systemd-creds` /
  TPM binding is not built.

Today Anvil has no sign-in. Whoever can reach it sees everything. There is
one Forgejo token for the whole server (`ANVIL_FORGEJO_TOKEN` in
`/etc/anvil/anvil.env`), model keys live in Docker Sandboxes' global secret
store, and `/anvil/mcp` is protected by one optional shared token.

This proposal gives Anvil its own user accounts. You only ever see your own
workspaces, you manage your own keys, and the agents in your sessions can use
your connections (git host, issue tracker, other tools) without those secrets
being copied into the sandbox.

Everything stays in the single `anvil` binary and its SQLite database. There
is no extra identity service, database or vault to run.

## Accounts

- **First start** shows a setup page that creates the first account, which is
  an administrator. On a headless host, `anvil user create --admin` does the
  same.
- **More users** join through an invite link made by an administrator. Open
  sign-up is off and can be turned on in Settings.
- **Signing in** works with a git host account or with email and password
  (see below). The browser gets an `HttpOnly`, `Secure`, `SameSite=Lax`
  session cookie, and state-changing requests are protected against CSRF.
- **Personal access tokens** are for the API, scripts, the Hermes webhook and
  MCP clients outside Anvil. They have full access to the account or are limited
  to `read`, `tasks` and `sessions` (see [automation.md](automation.md)), can expire, are shown once and stored hashed. They replace
  `ANVIL_MCP_TOKEN`.

### Sign-in options

| Option | Supported by | Notes |
| --- | --- | --- |
| **Sign in with Forgejo / Gitea** | Every Forgejo and Gitea server (built-in OAuth2 and OpenID Connect) | Register Anvil as an OAuth2 application on your server. |
| **Sign in with GitHub** | github.com and GitHub Enterprise (OAuth apps) | |
| **Sign in with GitLab** | gitlab.com and self-hosted GitLab (OAuth2 and OpenID Connect) | |
| **Other OpenID Connect** | Google, Microsoft, Keycloak, Authentik, Authelia, … | One generic option covers any standard OIDC provider. |
| **Email and password** | Always available | Hashed with Argon2id. An admin can turn it off once a provider works. Passkeys (WebAuthn) come later. |

An admin turns providers on in **Settings → Server → Sign-in**, pasting the
client ID and secret from the provider. Anvil shows the callback URL to
register there. Only enabled providers appear on the sign-in page.

Signing in with a git host also offers to **connect it as a git host** in
the same step. Anvil asks for the repository and issue scopes during sign-in,
so agents can push and open merge requests without a separate token. You
can decline this and keep sign-in only.

One Anvil account can link several providers (for example Forgejo and
GitHub) from **Profile**. A new person signing in with a provider still
needs an invite, unless open sign-up is on, or the provider is restricted to
an organisation or group the admin chose (for example "members of the
`homelab` Forgejo organisation").

### Roles

| Role | Can |
| --- | --- |
| **Member** | Everything with their own workspaces, sessions, schedules, environments, keys and tokens. |
| **Admin** | Member, plus: manage users and invites, server settings, sign-in providers and shared environments. In the sandbox list an admin sees each running sandbox's **owner, CPU and memory use**, and can stop it to free capacity. Admins never see other users' workspace or session names, files, terminals, agent history or keys. |

## Ownership and isolation

Every workspace, session, schedule, personal environment, key, connection and
token has an owner. All lookups filter by the signed-in user, so another
user's items behave as if they don't exist (`404`, not `403`).

This covers every way into a workspace, not just the API:

- the terminal and agent WebSockets,
- the preview proxy (`/preview/...`) and OpenCode proxy,
- the VS Code editor and the IDE (SSH) access grant,
- schedules, which run as their owner with the owner's connections.

**Sharing a preview** with someone who has no account uses a signed link that
expires (default 24 hours) and only opens that one preview port.

**Environments** are personal by default. An admin can mark one as shared, so
everyone can use it (but not edit it).

**Sandboxes are separated per user.** Each sandbox is its own container with
its own secrets and session token. Workspace folders live under
`<workspace root>/<user id>/` with mode `0700`, readable only by Anvil.

## Keys and connections

Each user has a **Keys & connections** page in Settings with four groups.

| Group | Examples | How the agent gets it |
| --- | --- | --- |
| **Model providers** | Anthropic, OpenAI, Gemini API keys, or a Claude subscription sign-in | Added by the Docker Sandboxes proxy (see below), as today but per sandbox. The key never enters the sandbox. |
| **Git hosts** | Forgejo, Gitea, GitHub, GitLab: URL plus token, or an SSH key | Through Anvil's credential broker (below). |
| **Integrations** | MCP servers (Linear, Sentry, a database tool), plain API tokens for CLIs | MCP through Anvil's MCP gateway. CLI tokens as environment variables, only when you explicitly allow it. |
| **Access tokens** | Personal access tokens for the API and external MCP clients | Not given to agents. |

Every key or connection has:

- a **name**, the **last four characters** of the secret (the full value is
  never shown again), **created** and **last used** times, and a **Test**
  button;
- a **scope**: all my workspaces (default), or chosen workspaces only;
- for git hosts, **what agents may do** (below).

### Two ways keys reach a session without entering the sandbox

1. **The Docker Sandboxes proxy.** All network traffic from a sandbox goes
   through a proxy that Docker Sandboxes runs. For a fixed list of services
   it adds the API key to outgoing requests itself, so the agent can call
   Anthropic without ever holding the key. Anvil already uses this for the
   keys in Settings today. The supported services are Anthropic, OpenAI,
   Google Gemini, GitHub, OpenRouter, Groq, Mistral, xAI, GitHub Copilot,
   Cursor, Devin, Factory Droid and Nebius (the list in
   `internal/server/settings.go`). Anvil will set these per sandbox instead
   of globally, so each user's sandbox gets that user's key.
2. **Anvil's credential broker**, below, for everything the proxy doesn't
   know: your Forgejo, a self-hosted GitLab, Linear, any MCP server, custom
   model endpoints.

### Storage

Secrets are stored encrypted (AES-256-GCM) in Anvil's SQLite database. The
encryption key is in `/etc/anvil/master.key` (mode `0600`, created by the
installer), or in `ANVIL_MASTER_KEY`. A copy of the database alone is useless
without it. Backups of the database must be paired with that key, and the
Settings page says so.

### The credential broker

Real secrets stay in Anvil. Each session gets a **session token**:

- it works only from that session's sandbox,
- it only grants what the session's connections allow,
- it is revoked when the session closes or its workspace sleeps, and a new
  one is issued on wake.

Tools inside the sandbox use the session token to ask Anvil for what they
need:

- **git**: the sandbox's git is configured with `git-credential-anvil`. On
  `git push` it asks Anvil, Anvil checks the rules and returns the user's
  git host token for that host. If the token is stolen from inside the
  sandbox, it still only works for as long as the session exists, because
  Anvil re-checks each request.
- **MCP**: agents connect to `anvil` as an MCP server. Anvil adds its own
  tools (below) and passes the user's other MCP servers through, adding their
  auth headers on the way. The sandbox never holds those tokens.

## Git hosts and merge requests

### Connecting and auto-discovery

Adding a git host asks for its URL. Anvil probes it and recognises the type:
`/api/v1/version` means Forgejo or Gitea, `api.github.com` means GitHub,
`/api/v4/version` means GitLab. Then you choose how to sign in:

- **Access token** (recommended for Forgejo): Anvil lists the token scopes it
  needs (`read:repository`, `write:repository`, `write:issue`).
- **SSH key**: Anvil generates an Ed25519 key pair, shows the public key to
  add to your git host account, and keeps the private key encrypted. This
  only covers push and pull; merge requests still need a token.

**Test** shows who you are on that host, how many repositories you can
reach, and whether the token can open merge requests.

When a workspace is created, Anvil matches the repository's remote URL to
your git hosts by hostname. That gives you:

- push and pull through the broker,
- commit author name and email from your profile,
- the repository list in "New workspace" from each connected host.

### What agents may do

Per git host, and per workspace if you want to override it:

| Permission | Default |
| --- | --- |
| Push to session branches (`anvil/...`, or the session's own branch) | Yes |
| Push to the default or protected branches | **No**, never, enforced by the broker |
| Open and update merge requests | Yes |
| Comment on merge requests and issues | Yes |
| Merge | No |

The broker enforces this, not the agent's instructions. A push to a branch
that isn't allowed fails with a clear message.

### Anvil's git tools for agents

Forgejo has no MCP server of its own, so Anvil provides one for every
connected host type, built on its existing forge client
(`internal/forge`):

- `create_merge_request`, `update_merge_request`
- `merge_request_status` (CI checks, approvals, mergeable)
- `list_merge_request_comments`, `reply_to_comment`
- `list_issues`, `get_issue`, `comment_on_issue`
- `list_repositories`, `get_file` (from other repositories the user can read)

These run as the session's owner. So in a session the agent can do the whole
loop by itself:

```
git checkout -b anvil/fix-preview-proxy
… edit, test …
git commit -am "Fix preview proxy for vite 6"
git push -u origin anvil/fix-preview-proxy      # via git-credential-anvil
→ create_merge_request(title, body, base: main)   # via the anvil MCP server
```

For agents that don't use MCP, the sandbox also has a small `anvil` CLI
(`anvil mr create --fill`, `anvil mr status`) that talks to the same
endpoints with the session token.

## Other integrations

- **Remote MCP servers**: URL plus auth (bearer token or OAuth). They appear to
  agents as tools on the `anvil` MCP server, prefixed with the connection
  name (`linear.create_issue`). OAuth sign-in happens in your browser, and
  Anvil stores and refreshes the tokens.
- **Local MCP servers** (stdio commands): these belong in an environment,
  because they run inside the sandbox. Any secrets they need come from a
  connection, through the broker.
- **CLI tokens**: some tools only read an environment variable
  (`SENTRY_AUTH_TOKEN`). You can allow a token to be set in chosen
  workspaces. These do enter the sandbox, and the page says so.

## What the agent is told

The **Anvil's rules** layer of the agent instructions (see
[workspaces.md](workspaces.md#agent-guide)) lists the connections the session
has, generated by Anvil. For example:

> Git: `git.example.com` (Forgejo) is connected. Commit and push to your
> session branch with plain git; never push to `main`. Open merge requests
> with the `create_merge_request` tool. Linear is connected as
> `linear.*` tools.

The workspace page shows the same thing in a **Connections** panel, with
what is allowed and what isn't.

## Migration

| Today | Becomes |
| --- | --- |
| No sign-in | Setup page creates the first admin. Existing workspaces, sessions, schedules and templates are given to that account. |
| `ANVIL_FORGEJO_TOKEN` | The admin's Forgejo connection, imported on first start. The variable is then ignored, and the log says so. |
| Keys in the sbx global secret store | Imported as the admin's model keys, then set per sandbox from then on. |
| `ANVIL_MCP_TOKEN` | Still accepted for one release, then replaced by personal access tokens. |
| `ANVIL_AUTHOR_NAME/EMAIL` | Defaults for new users' commit identity. |

## Security and threat model

What Anvil protects against, and what it doesn't:

| Threat | Protection |
| --- | --- |
| Another user on the same Anvil | Every lookup is filtered by owner, including terminals, previews, the OpenCode proxy and MCP tools. Other users' items answer `404`. Covered by tests. |
| Someone who can reach Anvil but has no account | Everything except sign-in, the UI's static files and `/healthz` needs a sign-in or access token. The first-admin page needs the setup code from the server log. |
| Password guessing | Argon2id hashes, 8 failed attempts per address or account per 10 minutes, the same response time whether or not an email exists. |
| Another website using your signed-in browser | `SameSite=Lax`, `HttpOnly` cookie, and cookie-authenticated requests whose `Origin` is another site are refused, including WebSocket handshakes. |
| A page served through an app preview (same address as Anvil) | It runs with your sign-in, so it could act as you. Creating access tokens and changing your password need your current password. Serving previews from a separate address would close this fully. |
| A leaked database backup | Sign-in sessions, access tokens and invites are stored as SHA-256 hashes, and passwords as Argon2id. Stage 2 encrypts stored keys with a key kept outside the database. |
| An agent leaking secrets from inside a sandbox | Model keys are added by the Docker Sandboxes proxy and never enter the sandbox. Stage 3 does the same for git and tool credentials through the broker. |
| Someone with root on the Anvil host | Not protected. They control the sandboxes, the database and the master key. Keep the host itself secure. |

Choices made on purpose:

- **Admins can't read other people's work.** They see names, emails, roles
  and how many workspaces someone runs, and in System who owns a sandbox and
  its CPU and memory use, but not workspace or session names.
- **No per-user encryption with the password.** It would stop schedules from
  running while their owner is signed out, for little gain, since the host is
  the real boundary.
- **Prefer short-lived tokens (stage 2).** "Sign in with Forgejo/GitHub/GitLab"
  gives Anvil OAuth tokens that expire and can be revoked on the provider.
  Pasted long-lived tokens are the fallback.
- **An "Anvil stores nothing" mode (stage 2).** An admin can turn off stored
  keys entirely. Model keys then come only from Docker's secret store, and git
  access only from OAuth sign-ins that aren't kept after signing out.

## Database

New tables in the existing SQLite database:
`users`, `invites`, `auth_sessions` (browser sign-ins), `access_tokens`,
`secrets` (encrypted values), `connections` (git hosts, MCP servers, tokens,
with scope and permissions), `session_tokens`. Existing tables gain
`owner_id`.

## API sketch

```
POST   /auth/setup                first admin (only when there are no users)
POST   /auth/login | /auth/logout
GET    /me
GET/POST/DELETE /me/tokens        personal access tokens
GET/POST        /me/connections   {kind: model|git|mcp|env, ...}
PUT/DELETE      /me/connections/{id}
POST            /me/connections/{id}/test
POST            /me/connections/git/discover   {url} → type, version, auth options
POST            /me/ssh-keys                   generate; returns the public key

GET/POST        /admin/users, /admin/invites
GET             /admin/sandboxes               every running sandbox, its owner and load
POST            /admin/sandboxes/{name}/stop

# Inside a sandbox, with the session token:
POST            /broker/git-credential        git credential helper protocol
POST            /anvil/mcp                    Anvil tools + the user's MCP servers
```

## Open questions

- Confirm that `sbx secret set <service> --sandbox <name>` covers every
  service Anvil needs per user. If a service only works globally, it moves to
  the broker.
- Which sign-in provider to build first. Proposal: Forgejo/Gitea and generic
  OIDC together (they share most code), then GitHub and GitLab.
