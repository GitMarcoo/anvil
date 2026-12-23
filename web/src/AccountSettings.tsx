import { useEffect, useState } from "react";
import { authRequest, type SignInOption, type User } from "./Auth";

type AccessToken = { id: string; name: string; last4: string; createdAt: string; expiresAt?: string; lastUsedAt?: string; scopes?: string[] };

// What a token may do. The API takes any combination of read, tasks and sessions; none is full access.
const tokenAccess = [
  { value: "", label: "Everything you can do" },
  { value: "tasks sessions", label: "Tasks and workspaces" },
  { value: "tasks", label: "Tasks only" },
  { value: "read", label: "Read tasks and workspaces" }
];

function accessLabel(scopes?: string[]) {
  if (!scopes?.length) return "full access";
  const known = tokenAccess.find((option) => option.value && option.value.split(" ").sort().join() === [...scopes].sort().join());
  return (known?.label || scopes.join(", ")).toLowerCase();
}
type UserSummary = User & { workspaces: number; running: number };
type Invite = { id: string; email?: string; role: string; expiresAt: string };
type Identity = { providerId: string; email?: string; username?: string; createdAt: string };

function message(error: unknown) {
  return error instanceof Error ? error.message : String(error);
}

function shortDate(value?: string) {
  if (!value || value.startsWith("0001")) return "";
  return new Date(value).toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" });
}

function CopyButton({ text }: { text: string }) {
  const [copied, setCopied] = useState(false);
  return <button type="button" onClick={() => { void navigator.clipboard.writeText(text).then(() => { setCopied(true); window.setTimeout(() => setCopied(false), 1600); }); }}>{copied ? "Copied" : "Copy"}</button>;
}

export function AccountPanel({ user, onSignOut }: { user: User; onSignOut: () => void }) {
  const [name, setName] = useState(user.name);
  const [savedName, setSavedName] = useState(user.name);
  const [passwords, setPasswords] = useState({ currentPassword: "", newPassword: "" });
  const [tokens, setTokens] = useState<AccessToken[]>([]);
  const [newToken, setNewToken] = useState({ name: "", expiresInDays: 90, password: "", access: "" });
  const [creating, setCreating] = useState(false);
  const [createdToken, setCreatedToken] = useState("");
  const [tokenWarning, setTokenWarning] = useState("");
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState(() => {
    const linked = new URLSearchParams(window.location.search).get("linked");
    return linked ? `${linked} is now linked to your account.` : "";
  });
  const [hasPassword, setHasPassword] = useState(true);
  const [options, setOptions] = useState<SignInOption[]>([]);
  const [identities, setIdentities] = useState<Identity[]>([]);

  async function loadIdentities() {
    try {
      const [status, linked] = await Promise.all([
        authRequest<{ hasPassword?: boolean; providers?: SignInOption[] }>("/auth/status"),
        authRequest<{ identities: Identity[] }>("/me/identities")
      ]);
      setHasPassword(status.hasPassword !== false); setOptions(status.providers || []); setIdentities(linked.identities);
    } catch { /* optional */ }
  }
  useEffect(() => { void loadIdentities(); }, []);

  async function loadTokens() {
    try { setTokens((await authRequest<{ tokens: AccessToken[] }>("/me/tokens")).tokens); } catch (loadError) { setError(message(loadError)); }
  }
  useEffect(() => { void loadTokens(); }, []);
  useEffect(() => {
    if (!notice) return;
    const timer = window.setTimeout(() => setNotice(""), 6000);
    return () => window.clearTimeout(timer);
  }, [notice]);

  async function run(label: string, action: () => Promise<void>) {
    setBusy(label); setError("");
    try { await action(); } catch (actionError) { setError(message(actionError)); } finally { setBusy(""); }
  }

  return <section className="system-panel" aria-labelledby="account-title">
    <div className="system-panel-heading"><h2 id="account-title">Your account</h2><span>{user.email} · {user.role === "admin" ? "Administrator" : "Member"}</span></div>
    {notice && <p className="task-notice" role="status">{notice}</p>}
    {error && <p className="inline-error" role="alert">{error}</p>}

    <form className="account-row" onSubmit={(event) => { event.preventDefault(); void run("name", async () => { const updated = await authRequest<User>("/me", { method: "PATCH", body: JSON.stringify({ name }) }); setSavedName(updated.name); setNotice("Name saved."); }); }}>
      <label className="account-field">Name<input value={name} maxLength={80} onChange={(event) => setName(event.target.value)} autoComplete="name" /></label>
      <button type="submit" disabled={busy !== "" || !name.trim() || name.trim() === savedName}>{busy === "name" ? "Saving…" : "Save"}</button>
      <button type="button" className="account-signout" onClick={onSignOut}>Sign out</button>
    </form>

    <form className="account-row" onSubmit={(event) => { event.preventDefault(); void run("password", async () => { await authRequest("/me/password", { method: "PUT", body: JSON.stringify(passwords) }); setPasswords({ currentPassword: "", newPassword: "" }); setHasPassword(true); setNotice(hasPassword ? "Password changed. Other browsers were signed out." : "Password set."); }); }}>
      {hasPassword && <label className="account-field">Current password<input type="password" value={passwords.currentPassword} onChange={(event) => setPasswords({ ...passwords, currentPassword: event.target.value })} autoComplete="current-password" /></label>}
      <label className="account-field">{hasPassword ? "New password" : "Set a password"}<input type="password" value={passwords.newPassword} minLength={10} onChange={(event) => setPasswords({ ...passwords, newPassword: event.target.value })} autoComplete="new-password" /></label>
      <button type="submit" disabled={busy !== "" || (hasPassword && !passwords.currentPassword) || passwords.newPassword.length < 10}>{busy === "password" ? "Saving…" : hasPassword ? "Change password" : "Set password"}</button>
    </form>
    {!hasPassword && <p className="settings-hint">You signed up with a sign-in provider. A password also lets you create access tokens.</p>}

    {options.length > 0 && <>
      <div className="system-panel-heading account-subheading"><h3>Linked sign-ins</h3><span>Sign in with these instead of your password</span></div>
      <div className="settings-secrets">{options.map((option) => {
        const identity = identities.find((item) => item.providerId === option.id);
        return <div className="settings-secret" key={option.id}>
          <div className="settings-secret-main">
            <span className={`status-dot ${identity ? "running" : ""}`} />
            <div><strong>{option.name}</strong><small>{identity ? `Linked${identity.username ? ` as ${identity.username}` : ""}${identity.email ? ` · ${identity.email}` : ""}` : "Not linked"}</small></div>
            <div className="settings-secret-actions">{identity
              ? <button type="button" className="danger" disabled={busy !== ""} onClick={() => void run("unlink", async () => { await authRequest(`/me/identities/${encodeURIComponent(option.id)}`, { method: "DELETE" }); await loadIdentities(); setNotice(`${option.name} unlinked.`); })}>Unlink</button>
              : <a className="link-button" href={`/auth/oauth/${encodeURIComponent(option.id)}/start?link=1`}>Link</a>}</div>
          </div>
        </div>;
      })}</div>
    </>}

    <div className="system-panel-heading account-subheading"><h3>Access tokens</h3><span>For scripts, the API and Claude Code’s Anvil MCP connection</span></div>
    {createdToken && <div className="token-reveal" role="status">
      <strong>Copy this token now. Anvil won’t show it again.</strong>
      <div className="settings-command"><code>{createdToken}</code><CopyButton text={createdToken} /></div>
      {tokenWarning && <p className="settings-hint token-warning">{tokenWarning}</p>}
      <button type="button" className="system-text-button" onClick={() => { setCreatedToken(""); setTokenWarning(""); }}>Done</button>
    </div>}
    <div className="settings-secrets">
      {tokens.length === 0 && <p className="system-note">No access tokens yet.</p>}
      {tokens.map((token) => <div className="settings-secret" key={token.id}>
        <div className="settings-secret-main">
          <span className={`status-dot ${token.expiresAt && new Date(token.expiresAt) < new Date() ? "" : "running"}`} />
          <div><strong>{token.name}</strong><small>…{token.last4} · {accessLabel(token.scopes)} · created {shortDate(token.createdAt)}{token.expiresAt && !token.expiresAt.startsWith("0001") ? ` · expires ${shortDate(token.expiresAt)}` : " · no expiry"}{token.lastUsedAt && !token.lastUsedAt.startsWith("0001") ? ` · last used ${shortDate(token.lastUsedAt)}` : " · never used"}</small></div>
          <div className="settings-secret-actions"><button type="button" className="danger" disabled={busy !== ""} onClick={() => { if (window.confirm(`Revoke “${token.name}”? Anything using it stops working.`)) void run("revoke", async () => { await authRequest(`/me/tokens/${token.id}`, { method: "DELETE" }); await loadTokens(); setNotice("Token revoked."); }); }}>Revoke</button></div>
        </div>
      </div>)}
    </div>
    {creating ? <form className="account-row token-form" onSubmit={(event) => { event.preventDefault(); void run("token", async () => { const result = await authRequest<{ token: string; warning?: string }>("/me/tokens", { method: "POST", body: JSON.stringify({ name: newToken.name, expiresInDays: newToken.expiresInDays, password: newToken.password, scopes: newToken.access.split(" ").filter(Boolean) }) }); setCreatedToken(result.token); setTokenWarning(result.warning || ""); setCreating(false); setNewToken({ name: "", expiresInDays: 90, password: "", access: "" }); await loadTokens(); }); }}>
      <label className="account-field">Name<input value={newToken.name} maxLength={80} onChange={(event) => setNewToken({ ...newToken, name: event.target.value })} placeholder="Claude Code on my laptop" autoFocus /></label>
      <label className="account-field">Access<select value={newToken.access} onChange={(event) => setNewToken({ ...newToken, access: event.target.value })}>{tokenAccess.map((option) => <option key={option.value} value={option.value}>{option.label}</option>)}</select>
        {!newToken.access && <small className="token-warning">Full access, including your keys, settings and tokens. Pick less for a script.</small>}</label>
      <label className="account-field">Expires<select value={newToken.expiresInDays} onChange={(event) => setNewToken({ ...newToken, expiresInDays: Number(event.target.value) })}><option value={30}>In 30 days</option><option value={90}>In 90 days</option><option value={365}>In a year</option><option value={0}>Never</option></select></label>
      <label className="account-field">Your password<input type="password" value={newToken.password} onChange={(event) => setNewToken({ ...newToken, password: event.target.value })} autoComplete="current-password" /></label>
      <button type="button" disabled={busy !== ""} onClick={() => setCreating(false)}>Cancel</button>
      <button type="submit" className="primary" disabled={busy !== "" || !newToken.name.trim() || !newToken.password}>{busy === "token" ? "Creating…" : "Create token"}</button>
    </form> : <button type="button" className="system-text-button" onClick={() => setCreating(true)}>+ New access token</button>}
  </section>;
}

export function UsersPanel({ user }: { user: User }) {
  const [users, setUsers] = useState<UserSummary[]>([]);
  const [invites, setInvites] = useState<Invite[]>([]);
  const [inviteForm, setInviteForm] = useState({ email: "", role: "member" });
  const [inviteLink, setInviteLink] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function load() {
    try {
      const [userData, inviteData] = await Promise.all([
        authRequest<{ users: UserSummary[] }>("/admin/users"),
        authRequest<{ invites: Invite[] }>("/admin/invites")
      ]);
      setUsers(userData.users); setInvites(inviteData.invites); setError("");
    } catch (loadError) { setError(message(loadError)); }
  }
  useEffect(() => { void load(); }, []);

  async function run(action: () => Promise<void>) {
    setBusy(true); setError("");
    try { await action(); await load(); } catch (actionError) { setError(message(actionError)); } finally { setBusy(false); }
  }

  return <section className="system-panel" aria-labelledby="users-title">
    <div className="system-panel-heading"><h2 id="users-title">Users</h2><span>Administrators see who uses Anvil, never their workspaces</span></div>
    <p className="system-note">Members connect their own git hosts under Keys &amp; connections; the server’s own git access and Forgejo token are only used by administrators. The server API keys above are shared by everyone who hasn’t added a key of their own.</p>
    {error && <p className="inline-error" role="alert">{error}</p>}
    <div className="settings-secrets">
      {users.map((person) => <div className="settings-secret" key={person.id}>
        <div className="settings-secret-main">
          <span className="user-avatar" aria-hidden="true">{(person.name || person.email).slice(0, 1).toUpperCase()}</span>
          <div><strong>{person.name}{person.id === user.id ? " (you)" : ""}</strong><small>{person.email} · {person.role === "admin" ? "Administrator" : "Member"} · {person.workspaces} workspace{person.workspaces === 1 ? "" : "s"}{person.running ? `, ${person.running} running` : ""}{person.disabled ? " · disabled" : ""}</small></div>
          {person.id !== user.id && <div className="settings-secret-actions">
            <button type="button" disabled={busy} onClick={() => void run(async () => { await authRequest(`/admin/users/${person.id}`, { method: "PATCH", body: JSON.stringify({ role: person.role === "admin" ? "member" : "admin" }) }); })}>{person.role === "admin" ? "Make member" : "Make admin"}</button>
            <button type="button" className={person.disabled ? "" : "danger"} disabled={busy} onClick={() => { if (person.disabled || window.confirm(`Disable ${person.name}? They are signed out and can’t sign in. Their workspaces are kept.`)) void run(async () => { await authRequest(`/admin/users/${person.id}`, { method: "PATCH", body: JSON.stringify({ disabled: !person.disabled }) }); }); }}>{person.disabled ? "Enable" : "Disable"}</button>
          </div>}
        </div>
      </div>)}
    </div>

    <div className="system-panel-heading account-subheading"><h3>Invites</h3><span>Links expire after 7 days and work once</span></div>
    {inviteLink && <div className="token-reveal" role="status">
      <strong>Send this link to the person you’re inviting.</strong>
      <div className="settings-command"><code>{inviteLink}</code><CopyButton text={inviteLink} /></div>
      <button type="button" className="system-text-button" onClick={() => setInviteLink("")}>Done</button>
    </div>}
    {invites.length > 0 && <div className="settings-secrets">{invites.map((invite) => <div className="settings-secret" key={invite.id}>
      <div className="settings-secret-main">
        <span className="status-dot creating" />
        <div><strong>{invite.email || "Anyone with the link"}</strong><small>{invite.role === "admin" ? "Administrator" : "Member"} · expires {shortDate(invite.expiresAt)}</small></div>
        <div className="settings-secret-actions"><button type="button" className="danger" disabled={busy} onClick={() => void run(async () => { await authRequest(`/admin/invites/${invite.id}`, { method: "DELETE" }); })}>Cancel invite</button></div>
      </div>
    </div>)}</div>}
    <form className="account-row" onSubmit={(event) => { event.preventDefault(); void run(async () => { const result = await authRequest<{ path: string }>("/admin/invites", { method: "POST", body: JSON.stringify(inviteForm) }); setInviteLink(`${window.location.origin}${result.path}`); setInviteForm({ email: "", role: "member" }); }); }}>
      <label className="account-field">Email (optional)<input type="email" value={inviteForm.email} onChange={(event) => setInviteForm({ ...inviteForm, email: event.target.value })} placeholder="Only this address can use it" /></label>
      <label className="account-field">Role<select value={inviteForm.role} onChange={(event) => setInviteForm({ ...inviteForm, role: event.target.value })}><option value="member">Member</option><option value="admin">Administrator</option></select></label>
      <button type="submit" className="primary" disabled={busy}>Create invite link</button>
    </form>
  </section>;
}
