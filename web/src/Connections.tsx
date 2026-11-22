import { useEffect, useState } from "react";
import { authRequest } from "./Auth";

type GitPermissions = { push: boolean; mergeRequests: boolean; comments: boolean; merge: boolean; tags: boolean; protectedBranches: string[] | null };
type Connection = {
  id: string; kind: "model" | "git" | "mcp" | "env"; provider: string; name: string; baseUrl?: string; authType: string;
  username?: string; envName?: string; last4?: string; scope?: string[]; permissions?: GitPermissions; detail?: string;
  createdAt: string; lastUsedAt?: string; tokenExpiresAt?: string;
};
export type ConnectionList = { connections: Connection[]; storageReady: boolean; storageError?: string; modelProviders: string[] };
type Discovered = { provider?: string; version?: string; tokenUrl?: string; scopes?: string; reachable: boolean; message?: string };
type AuditEvent = { id: number; action: string; detail?: string; sessionId?: string; createdAt: string };

const providerLabels: Record<string, string> = {
  forgejo: "Forgejo", gitea: "Gitea", github: "GitHub", gitlab: "GitLab",
  anthropic: "Anthropic", openai: "OpenAI", google: "Google Gemini", openrouter: "OpenRouter", groq: "Groq", mistral: "Mistral", xai: "xAI",
  copilot: "GitHub Copilot", cursor: "Cursor", devin: "Devin", droid: "Factory Droid", nebius: "Nebius"
};
const actionLabels: Record<string, string> = {
  "git.push": "Pushed", "git.push.blocked": "Push blocked", "mr.create": "Opened merge request", "mr.merge": "Merged", comment: "Commented",
  "connection.created": "Connected", "connection.updated": "Changed", "connection.deleted": "Removed", "connection.oauth": "Signed in"
};

function message(error: unknown) { return error instanceof Error ? error.message : String(error); }
function when(value?: string) {
  if (!value || value.startsWith("0001")) return "";
  const date = new Date(value);
  const minutes = Math.round((Date.now() - date.getTime()) / 60000);
  if (minutes < 1) return "just now";
  if (minutes < 60) return `${minutes} min ago`;
  if (minutes < 60 * 24) return `${Math.round(minutes / 60)} h ago`;
  return date.toLocaleDateString(undefined, { day: "numeric", month: "short" });
}

function PermissionsEditor({ value, onChange }: { value: GitPermissions; onChange: (next: GitPermissions) => void }) {
  const toggle = (key: keyof Omit<GitPermissions, "protectedBranches">, label: string, note: string) =>
    <label className="permission-row"><input type="checkbox" checked={value[key]} onChange={(event) => onChange({ ...value, [key]: event.target.checked })} /><span>{label}</span><small>{note}</small></label>;
  return <div className="permission-list">
    {toggle("push", "Push their branches", "plain git push, through Anvil")}
    {toggle("mergeRequests", "Open and update merge requests", "create_merge_request tool")}
    {toggle("comments", "Comment on merge requests and issues", "")}
    {toggle("merge", "Merge merge requests", "off by default")}
    {toggle("tags", "Push tags", "off by default")}
    <label className="account-field">Never allow pushing to<input value={(value.protectedBranches ?? []).join(", ")} onChange={(event) => onChange({ ...value, protectedBranches: event.target.value.split(",").map((item) => item.trim()).filter(Boolean) })} placeholder="main, master, release/*" /></label>
  </div>;
}

function Activity({ connectionId }: { connectionId: string }) {
  const [events, setEvents] = useState<AuditEvent[] | null>(null);
  useEffect(() => { authRequest<{ events: AuditEvent[] }>(`/me/activity?connection=${encodeURIComponent(connectionId)}`).then((result) => setEvents(result.events)).catch(() => setEvents([])); }, [connectionId]);
  if (!events) return <p className="system-note loading-note"><span className="loader small" /> Loading activity…</p>;
  if (events.length === 0) return <p className="system-note">No activity yet.</p>;
  return <ul className="activity-list">{events.map((event) => <li key={event.id}><span className={event.action.endsWith("blocked") ? "activity-blocked" : ""}>{actionLabels[event.action] || event.action}</span>{event.detail && <code>{event.detail}</code>}<small>{when(event.createdAt)}</small></li>)}</ul>;
}

function ConnectionRow({ connection, onChanged, onError }: { connection: Connection; onChanged: (notice: string) => Promise<void>; onError: (error: string) => void }) {
  const [open, setOpen] = useState<"" | "activity" | "permissions" | "token">("");
  const [permissions, setPermissions] = useState<GitPermissions | undefined>(connection.permissions);
  const [token, setToken] = useState("");
  const [busy, setBusy] = useState(false);
  const [test, setTest] = useState<{ ok: boolean; message: string } | null>(null);

  async function run(action: () => Promise<void>) {
    setBusy(true); onError("");
    try { await action(); } catch (actionError) { onError(message(actionError)); } finally { setBusy(false); }
  }
  const label = connection.kind === "git" ? `${providerLabels[connection.provider] || connection.provider} · ${connection.name}` : connection.kind === "model" ? providerLabels[connection.provider] || connection.provider : connection.name;
  const facts = [
    connection.username && `you are @${connection.username}`,
    connection.envName && `${connection.envName}`,
    connection.authType === "oauth" ? "signed in" : connection.last4 && `…${connection.last4}`,
    connection.scope?.length ? `${connection.scope.length} workspace${connection.scope.length === 1 ? "" : "s"}` : "all my workspaces",
    connection.lastUsedAt && !connection.lastUsedAt.startsWith("0001") ? `used ${when(connection.lastUsedAt)}` : "not used yet"
  ].filter(Boolean).join(" · ");
  const rules = connection.kind === "git" && connection.permissions
    ? [connection.permissions.push && "push branches", connection.permissions.mergeRequests && "open merge requests", connection.permissions.merge && "merge"].filter(Boolean).join(", ") + (connection.permissions.protectedBranches?.length ? ` · never ${connection.permissions.protectedBranches.join(", ")}` : "")
    : connection.kind === "env" ? "Set as an environment variable inside the sandbox" : connection.kind === "model" ? "Added to requests by the sandbox proxy; never inside the sandbox" : "Reached through Anvil; the token stays in Anvil";

  return <div className="settings-secret">
    <div className="settings-secret-main">
      <span className={`connection-mark kind-${connection.kind}`} aria-hidden="true">{(providerLabels[connection.provider] || connection.name).slice(0, 1).toUpperCase()}</span>
      <div><strong>{label}</strong><small>{facts}</small><small>{rules}</small></div>
      <div className="settings-secret-actions">
        <button type="button" disabled={busy} onClick={() => void run(async () => { setTest(await authRequest(`/me/connections/${connection.id}/test`, { method: "POST" })); })}>Test</button>
        <button type="button" onClick={() => setOpen(open === "activity" ? "" : "activity")}>Activity</button>
        {connection.kind === "git" && <button type="button" onClick={() => setOpen(open === "permissions" ? "" : "permissions")}>Permissions</button>}
        {connection.authType !== "oauth" && <button type="button" onClick={() => setOpen(open === "token" ? "" : "token")}>Replace</button>}
        <button type="button" className="danger" disabled={busy} onClick={() => { if (window.confirm(`Remove ${label}? Sandboxes lose access when they next start.`)) void run(async () => { await authRequest(`/me/connections/${connection.id}`, { method: "DELETE" }); await onChanged(`${label} removed.`); }); }}>Remove</button>
      </div>
    </div>
    {test && <p className={test.ok ? "settings-hint test-ok" : "inline-error"} role="status">{test.ok ? "✓ " : ""}{test.message}</p>}
    {open === "activity" && <Activity connectionId={connection.id} />}
    {open === "permissions" && permissions && <form className="connection-form" onSubmit={(event) => { event.preventDefault(); void run(async () => { await authRequest(`/me/connections/${connection.id}`, { method: "PATCH", body: JSON.stringify({ permissions }) }); setOpen(""); await onChanged("Permissions saved. They apply immediately."); }); }}>
      <PermissionsEditor value={permissions} onChange={setPermissions} />
      <div className="connection-form-actions"><button type="submit" className="primary" disabled={busy}>Save permissions</button></div>
    </form>}
    {open === "token" && <form className="account-row" onSubmit={(event) => { event.preventDefault(); void run(async () => { await authRequest(`/me/connections/${connection.id}`, { method: "PATCH", body: JSON.stringify({ token }) }); setToken(""); setOpen(""); await onChanged(`${label}: new token stored.`); }); }}>
      <label className="account-field">New token<input type="password" autoComplete="off" value={token} onChange={(event) => setToken(event.target.value)} autoFocus /></label>
      <button type="submit" className="primary" disabled={busy || !token.trim()}>Store</button>
    </form>}
  </div>;
}

export type AddKind = "" | "git" | "model" | "mcp" | "env";

export function AddConnection({ kind, providers, onDone, onCancel, initialBaseUrl = "" }: { kind: Exclude<AddKind, "">; providers: string[]; onDone: (notice: string) => Promise<void>; onCancel: () => void; initialBaseUrl?: string }) {
  const [form, setForm] = useState({ baseUrl: initialBaseUrl, token: "", provider: kind === "model" ? "anthropic" : "", name: "", envName: "" });
  const [discovered, setDiscovered] = useState<Discovered | null>(null);
  const [permissions, setPermissions] = useState<GitPermissions>({ push: true, mergeRequests: true, comments: true, merge: false, tags: false, protectedBranches: ["main", "master"] });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const set = (patch: Partial<typeof form>) => setForm((current) => ({ ...current, ...patch }));

  async function run(action: () => Promise<void>) {
    setBusy(true); setError("");
    try { await action(); } catch (actionError) { setError(message(actionError)); } finally { setBusy(false); }
  }
  async function discover() {
    await run(async () => { setDiscovered(await authRequest<Discovered>("/me/connections/discover", { method: "POST", body: JSON.stringify({ url: form.baseUrl }) })); });
  }
  async function save() {
    await run(async () => {
      const body = { kind, provider: kind === "git" ? discovered?.provider : form.provider, baseUrl: form.baseUrl, token: form.token, name: form.name, envName: form.envName, permissions: kind === "git" ? permissions : undefined };
      await authRequest("/me/connections", { method: "POST", body: JSON.stringify(body) });
      await onDone(kind === "git" ? "Git host connected. New and restarted sandboxes use it." : "Saved. New and restarted sandboxes use it.");
    });
  }

  return <form className="connection-form" onSubmit={(event) => { event.preventDefault(); if (kind === "git" && !discovered?.provider) void discover(); else void save(); }}>
    {kind === "git" && <>
      <label className="account-field">Host URL<span className="input-with-status"><input value={form.baseUrl} onChange={(event) => { set({ baseUrl: event.target.value }); setDiscovered(null); }} placeholder="https://git.example.com" autoFocus spellCheck={false} />{discovered?.provider && <em className="discovered">✓ {discovered.version || providerLabels[discovered.provider]}</em>}</span></label>
      {discovered && !discovered.provider && <p className="inline-error">{discovered.message}</p>}
      {discovered?.provider && <>
        <label className="account-field">Access token<input type="password" autoComplete="off" value={form.token} onChange={(event) => set({ token: event.target.value })} autoFocus /></label>
        <p className="settings-hint">Create it {discovered.tokenUrl ? <a href={discovered.tokenUrl} target="_blank" rel="noreferrer">on {providerLabels[discovered.provider]} ↗</a> : `on ${providerLabels[discovered.provider]}`} with: {discovered.scopes}. Anvil keeps it encrypted; agents never see it.</p>
        <h4 className="connection-subheading">What agents in your sessions may do</h4>
        <PermissionsEditor value={permissions} onChange={setPermissions} />
      </>}
    </>}
    {kind === "model" && <>
      <label className="account-field">Provider<select value={form.provider} onChange={(event) => set({ provider: event.target.value })}>{providers.map((provider) => <option key={provider} value={provider}>{providerLabels[provider] || provider}</option>)}</select></label>
      <label className="account-field">API key<input type="password" autoComplete="off" value={form.token} onChange={(event) => set({ token: event.target.value })} /></label>
      <p className="settings-hint">Only your sandboxes use it, instead of the server’s shared key. The sandbox proxy adds it to requests, so it never enters the sandbox.</p>
    </>}
    {kind === "mcp" && <>
      <label className="account-field">Short name<input value={form.name} onChange={(event) => set({ name: event.target.value.toLowerCase() })} placeholder="linear" autoFocus spellCheck={false} /></label>
      <label className="account-field">MCP server URL<input value={form.baseUrl} onChange={(event) => set({ baseUrl: event.target.value })} placeholder="https://mcp.example.com/mcp" spellCheck={false} /></label>
      <label className="account-field">Token (optional)<input type="password" autoComplete="off" value={form.token} onChange={(event) => set({ token: event.target.value })} /></label>
      <p className="settings-hint">Agents reach it through Anvil, which adds the token, so the sandbox never holds it.</p>
    </>}
    {kind === "env" && <>
      <label className="account-field">Tool name<input value={form.name} onChange={(event) => set({ name: event.target.value })} placeholder="Sentry CLI" autoFocus /></label>
      <label className="account-field">Variable<input value={form.envName} onChange={(event) => set({ envName: event.target.value.toUpperCase() })} placeholder="SENTRY_AUTH_TOKEN" spellCheck={false} /></label>
      <label className="account-field">Value<input type="password" autoComplete="off" value={form.token} onChange={(event) => set({ token: event.target.value })} /></label>
      <p className="settings-hint warning-hint">For tools that only read an environment variable. This value <strong>is copied into your sandboxes</strong>, so the agent can read it.</p>
    </>}
    {error && <p className="inline-error" role="alert">{error}</p>}
    <div className="connection-form-actions">
      <button type="button" disabled={busy} onClick={onCancel}>Cancel</button>
      <button type="submit" className="primary" disabled={busy || (kind === "git" ? !form.baseUrl.trim() || (!!discovered?.provider && !form.token.trim()) : kind === "mcp" ? !form.name || !form.baseUrl : !form.token.trim())}>{busy ? "Working…" : kind === "git" && !discovered?.provider ? "Check host" : "Connect"}</button>
    </div>
  </form>;
}

export function ConnectionsPanel() {
  const [data, setData] = useState<ConnectionList | null>(null);
  const [adding, setAdding] = useState<AddKind>("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  async function load() {
    try { setData(await authRequest<ConnectionList>("/me/connections")); } catch (loadError) { setError(message(loadError)); }
  }
  useEffect(() => { void load(); }, []);
  useEffect(() => { if (!notice) return; const timer = window.setTimeout(() => setNotice(""), 6000); return () => window.clearTimeout(timer); }, [notice]);
  async function changed(text: string) { setNotice(text); setAdding(""); await load(); }

  const groups: { kind: Exclude<AddKind, "">; title: string; sub: string; add: string }[] = [
    { kind: "git", title: "Git hosts", sub: "Agents push and open merge requests through Anvil, with your account", add: "Connect git host" },
    { kind: "model", title: "Model keys", sub: "Your own API keys for your sandboxes", add: "Add key" },
    { kind: "mcp", title: "MCP servers", sub: "Tools your agents can use", add: "Add MCP server" },
    { kind: "env", title: "Tool tokens", sub: "Environment variables for command-line tools", add: "Add tool token" }
  ];
  return <section className="system-panel" aria-labelledby="connections-title">
    <div className="system-panel-heading"><h2 id="connections-title">Keys &amp; connections</h2><span>Only you can see and use these</span></div>
    <p className="system-note">Secrets are encrypted in Anvil and never shown again. Agents use git hosts and MCP servers through Anvil, so those tokens never enter a sandbox. Changes apply to sandboxes when they next start.</p>
    {data && !data.storageReady && <p className="inline-error" role="alert">Storing keys is turned off: {data.storageError}</p>}
    {notice && <p className="task-notice" role="status">{notice}</p>}
    {error && <p className="inline-error" role="alert">{error}</p>}
    {!data && !error && <p className="system-note loading-note"><span className="loader small" /> Loading connections…</p>}
    {data && groups.map((group) => {
      const items = data.connections.filter((connection) => connection.kind === group.kind);
      return <div key={group.kind} className="connection-group">
        <div className="system-panel-heading account-subheading"><h3>{group.title}</h3><span>{group.sub}</span></div>
        <div className="settings-secrets">{items.map((connection) => <ConnectionRow key={connection.id} connection={connection} onChanged={changed} onError={setError} />)}</div>
        {adding === group.kind
          ? <AddConnection kind={group.kind} providers={data.modelProviders} onDone={changed} onCancel={() => setAdding("")} />
          : <button type="button" className="system-text-button" disabled={!data.storageReady} onClick={() => setAdding(group.kind)}>+ {group.add}</button>}
      </div>;
    })}
  </section>;
}

type Provider = { id: string; type: string; name: string; baseUrl: string; clientId: string; scopes: string; connectGit: boolean; enabled: boolean; callbackUrl: string };

export function SignInProvidersPanel() {
  const [providers, setProviders] = useState<Provider[]>([]);
  const [callbackBase, setCallbackBase] = useState("");
  const [form, setForm] = useState<{ type: string; name: string; baseUrl: string; clientId: string; clientSecret: string; connectGit: boolean } | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function load() {
    try { const result = await authRequest<{ providers: Provider[]; callbackBase: string }>("/admin/sign-in-providers"); setProviders(result.providers); setCallbackBase(result.callbackBase); } catch (loadError) { setError(message(loadError)); }
  }
  useEffect(() => { void load(); }, []);
  async function run(action: () => Promise<void>) {
    setBusy(true); setError("");
    try { await action(); await load(); } catch (actionError) { setError(message(actionError)); } finally { setBusy(false); }
  }
  const typeLabels: Record<string, string> = { forgejo: "Forgejo", gitea: "Gitea", github: "GitHub", gitlab: "GitLab", oidc: "OpenID Connect" };

  return <section className="system-panel" aria-labelledby="providers-title">
    <div className="system-panel-heading"><h2 id="providers-title">Sign-in options</h2><span>Sign in with a git host or single sign-on</span></div>
    <p className="system-note">Register Anvil as an OAuth application on the provider, then paste its client ID and secret here. People link it under Your account, or join with it through an invite. For git hosts, signing in can also connect the host for their agents.</p>
    {error && <p className="inline-error" role="alert">{error}</p>}
    <div className="settings-secrets">{providers.map((provider) => <div className="settings-secret" key={provider.id}>
      <div className="settings-secret-main">
        <span className={`status-dot ${provider.enabled ? "running" : ""}`} />
        <div><strong>{provider.name}</strong><small>{typeLabels[provider.type]} · {provider.baseUrl}{provider.connectGit ? " · also connects the git host" : ""}</small><small>Callback URL: <code>{provider.callbackUrl}</code></small></div>
        <div className="settings-secret-actions">
          <button type="button" disabled={busy} onClick={() => void run(async () => { await authRequest(`/admin/sign-in-providers/${provider.id}`, { method: "PATCH", body: JSON.stringify({ enabled: !provider.enabled }) }); })}>{provider.enabled ? "Turn off" : "Turn on"}</button>
          <button type="button" className="danger" disabled={busy} onClick={() => { if (window.confirm(`Remove ${provider.name}? People who only sign in with it need a password.`)) void run(async () => { await authRequest(`/admin/sign-in-providers/${provider.id}`, { method: "DELETE" }); }); }}>Remove</button>
        </div>
      </div>
    </div>)}</div>
    {form ? <form className="connection-form" onSubmit={(event) => { event.preventDefault(); void run(async () => { await authRequest("/admin/sign-in-providers", { method: "POST", body: JSON.stringify(form) }); setForm(null); }); }}>
      <label className="account-field">Provider<select value={form.type} onChange={(event) => setForm({ ...form, type: event.target.value, connectGit: event.target.value !== "oidc" })}>{Object.entries(typeLabels).map(([value, label]) => <option key={value} value={value}>{label}</option>)}</select></label>
      <label className="account-field">{form.type === "oidc" ? "Issuer URL" : "Server URL"}<input value={form.baseUrl} onChange={(event) => setForm({ ...form, baseUrl: event.target.value })} placeholder={form.type === "github" ? "https://github.com" : "https://git.example.com"} spellCheck={false} /></label>
      <label className="account-field">Button label<input value={form.name} onChange={(event) => setForm({ ...form, name: event.target.value })} placeholder={typeLabels[form.type]} /></label>
      <label className="account-field">Client ID<input value={form.clientId} onChange={(event) => setForm({ ...form, clientId: event.target.value })} spellCheck={false} /></label>
      <label className="account-field">Client secret<input type="password" autoComplete="off" value={form.clientSecret} onChange={(event) => setForm({ ...form, clientSecret: event.target.value })} /></label>
      {form.type !== "oidc" && <label className="permission-row"><input type="checkbox" checked={form.connectGit} onChange={(event) => setForm({ ...form, connectGit: event.target.checked })} /><span>Also connect the git host for agents</span><small>asks for repository access during sign-in</small></label>}
      <p className="settings-hint">Use this callback (redirect) URL on the provider: <code>{callbackBase}&lt;id&gt;/callback</code>. The exact URL appears here after saving. Set ANVIL_PUBLIC_URL if Anvil is reached through another address.</p>
      <div className="connection-form-actions"><button type="button" onClick={() => setForm(null)}>Cancel</button><button type="submit" className="primary" disabled={busy || !form.clientId || !form.clientSecret || (form.type !== "github" && !form.baseUrl)}>Save</button></div>
    </form> : <button type="button" className="system-text-button" onClick={() => setForm({ type: "forgejo", name: "", baseUrl: "", clientId: "", clientSecret: "", connectGit: true })}>+ Add sign-in option</button>}
  </section>;
}
