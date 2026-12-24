import { useCallback, useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { authRequest, type User } from "./Auth";
import { AddConnection, type ConnectionList } from "./Connections";

// The setup checklist walks a new account through what Anvil can't do on its
// own: connecting a git host (agents can't push or open merge requests without
// one), creating an access token for Claude Code on their computer, and, for
// administrators, backing up the master key. Progress comes from the server
// where it can (connections, tokens); the backup and "hide" choices are only
// known to this browser.

type Status = { connections: ConnectionList | null; tokenCount: number; hasPassword: boolean };

function readFlag(key: string) {
  try { return window.localStorage.getItem(key) === "1"; } catch { return false; }
}
function writeFlag(key: string, on: boolean) {
  try { if (on) window.localStorage.setItem(key, "1"); else window.localStorage.removeItem(key); } catch { /* storage unavailable */ }
}
function message(error: unknown) { return error instanceof Error ? error.message : String(error); }

function Copy({ text }: { text: string }) {
  const [copied, setCopied] = useState(false);
  return <button type="button" onClick={() => { void navigator.clipboard.writeText(text).then(() => { setCopied(true); window.setTimeout(() => setCopied(false), 1600); }); }}>{copied ? "Copied" : "Copy"}</button>;
}

function Step({ index, title, done, children }: { index: number; title: string; done: boolean; children: React.ReactNode }) {
  return <li className={`setup-step${done ? " done" : ""}`}>
    <span className="setup-step-mark" aria-hidden="true">{done ? "✓" : index}</span>
    <div className="setup-step-body"><strong>{title}{done && <span className="visually-hidden"> (done)</span>}</strong>{children}</div>
  </li>;
}

function TokenStep({ hasPassword, onCreated, onOpenSettings }: { hasPassword: boolean; onCreated: () => void; onOpenSettings: () => void }) {
  const [form, setForm] = useState({ name: "Claude Code", expiresInDays: 90, password: "" });
  const [token, setToken] = useState("");
  const [warning, setWarning] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const command = `claude mcp add --transport http anvil ${window.location.origin}/anvil/mcp --header "Authorization: Bearer ${token}"`;

  if (token) return <div className="token-reveal" role="status">
    <strong>Run this on your computer. Anvil won’t show the token again.</strong>
    <div className="settings-command"><code>{command}</code><Copy text={command} /></div>
    {warning && <p className="settings-hint token-warning">{warning} Claude Code's Anvil connection needs it.</p>}
    <small>Added Anvil to Claude Code before? Run <code>claude mcp remove anvil</code> first. Scripts that call Anvil’s API can use the same token as <code>Authorization: Bearer …</code>.</small>
    <button type="button" className="system-text-button" onClick={() => { setToken(""); setWarning(""); onCreated(); }}>Done, I’ve run it</button>
  </div>;
  if (!hasPassword) return <p className="settings-hint">Creating a token asks for your Anvil password, and you signed up with a sign-in provider. <button type="button" className="system-text-button" onClick={onOpenSettings}>Set a password in Settings</button></p>;
  return <form className="account-row token-form" onSubmit={(event) => {
    event.preventDefault();
    setBusy(true); setError("");
    authRequest<{ token: string; warning?: string }>("/me/tokens", { method: "POST", body: JSON.stringify(form) })
      .then((result) => { setToken(result.token); setWarning(result.warning || ""); })
      .catch((createError) => setError(message(createError)))
      .finally(() => setBusy(false));
  }}>
    <label className="account-field">Name<input value={form.name} maxLength={80} onChange={(event) => setForm({ ...form, name: event.target.value })} /></label>
    <label className="account-field">Expires<select value={form.expiresInDays} onChange={(event) => setForm({ ...form, expiresInDays: Number(event.target.value) })}><option value={30}>In 30 days</option><option value={90}>In 90 days</option><option value={365}>In a year</option><option value={0}>Never</option></select></label>
    <label className="account-field">Your Anvil password<input type="password" value={form.password} onChange={(event) => setForm({ ...form, password: event.target.value })} autoComplete="current-password" /></label>
    <button type="submit" className="primary" disabled={busy || !form.name.trim() || !form.password}>{busy ? "Creating…" : "Create token"}</button>
    {error && <p className="inline-error" role="alert">{error}</p>}
    <p className="settings-hint">Your Anvil password only confirms it’s you before Anvil creates the token. Claude Code doesn’t need a password: the token goes into the command you copy next, and it tells Anvil the requests are yours.</p>
  </form>;
}

export function SetupChecklist({ user, forgejoUrl, onOpenSettings }: { user: User; forgejoUrl?: string; onOpenSettings: () => void }) {
  const prefix = `anvil:setup:${user.id}:`;
  const [status, setStatus] = useState<Status | null>(null);
  const [hidden, setHidden] = useState(() => readFlag(prefix + "hidden"));
  const [keySaved, setKeySaved] = useState(() => readFlag(prefix + "master-key"));
  const [open, setOpen] = useState(false);
  const [connecting, setConnecting] = useState(false);
  const [connectedNotice, setConnectedNotice] = useState(false);

  const refresh = useCallback(async () => {
    const [connections, tokens, auth] = await Promise.all([
      authRequest<ConnectionList>("/me/connections").catch(() => null),
      authRequest<{ tokens: unknown[] }>("/me/tokens").catch(() => ({ tokens: [] })),
      authRequest<{ hasPassword?: boolean }>("/auth/status").catch(() => ({ hasPassword: true }))
    ]);
    setStatus({ connections, tokenCount: tokens.tokens.length, hasPassword: auth.hasPassword !== false });
  }, []);

  useEffect(() => { void refresh(); }, [refresh]);
  // Steps can also be done in Settings; pick that up when the person returns.
  useEffect(() => {
    const onFocus = () => void refresh();
    window.addEventListener("focus", onFocus);
    return () => window.removeEventListener("focus", onFocus);
  }, [refresh]);

  const isAdmin = user.role === "admin";
  const gitHosts = status?.connections?.connections.filter((connection) => connection.kind === "git") || [];
  const storageReady = status?.connections?.storageReady !== false;
  const storageError = status?.connections?.storageError;
  const checks = [gitHosts.length > 0, (status?.tokenCount || 0) > 0, ...(isAdmin ? [keySaved && storageReady] : [])];
  const done = checks.filter(Boolean).length;
  const complete = done === checks.length;

  // Open once on a new account's first visit in this browser.
  useEffect(() => {
    if (!status || hidden || complete || readFlag(prefix + "seen")) return;
    writeFlag(prefix + "seen", true);
    setOpen(true);
  }, [status, hidden, complete, prefix]);

  useEffect(() => {
    if (!open) return;
    const onKey = (event: KeyboardEvent) => { if (event.key === "Escape") setOpen(false); };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open]);

  if (!status || hidden || (complete && !open)) return null;

  function openSettings() { setOpen(false); onOpenSettings(); }
  function hide() { writeFlag(prefix + "hidden", true); setHidden(true); setOpen(false); }

  const dialog = open && createPortal(<div className="modal-backdrop" role="presentation" onMouseDown={(event) => { if (event.target === event.currentTarget) setOpen(false); }}>
    <section className="new-session-modal setup-modal" role="dialog" aria-modal="true" aria-labelledby="setup-title">
      <button className="modal-close" type="button" aria-label="Close setup checklist" onClick={() => setOpen(false)}>×</button>
      <span className="modal-mark">✳</span>
      <p className="eyebrow">GETTING STARTED · {done} OF {checks.length}</p>
      <h2 id="setup-title">{complete ? "You’re all set" : "Finish setting up Anvil"}</h2>
      <p className="setup-intro">{complete ? "Agents can push and open merge requests, and Claude Code on your computer can reach Anvil." : "A few things Anvil needs from you before agents can push their work. Each one takes a minute."}</p>
      <ol className="setup-steps">
        <Step index={1} title="Connect your git host" done={gitHosts.length > 0}>
          {gitHosts.length > 0 ? <>
            <p>{gitHosts.map((host) => `${host.username ? `${host.username} on ` : ""}${host.baseUrl || host.name}`).join(", ")}. Agents push their own branches and open merge requests through Anvil; they never get the token.</p>
            {connectedNotice && <p className="setup-note">Sessions that were already running pick this up after a restart (Stop, then Start).</p>}
          </> : !storageReady ? <p className="inline-error" role="alert">Storing keys is turned off{isAdmin && storageError ? `: ${storageError}` : ". Ask an administrator to set up Anvil’s master key."}</p>
            : connecting ? <AddConnection kind="git" providers={[]} initialBaseUrl={forgejoUrl} onCancel={() => setConnecting(false)} onDone={async () => { setConnecting(false); setConnectedNotice(true); await refresh(); }} />
            : <>
              <p>Agents push branches and open merge requests with your account. Without this they can only work locally.</p>
              <button type="button" className="action-button compact" onClick={() => setConnecting(true)}>Connect git host</button>
            </>}
        </Step>
        <Step index={2} title="Connect Claude Code on your computer" done={(status.tokenCount || 0) > 0}>
          {(status.tokenCount || 0) > 0
            ? <p>You have an access token. Manage tokens under <button type="button" className="system-text-button" onClick={openSettings}>Settings → Your account</button>.</p>
            : <>
              <p>An access token lets Claude Code start sessions, message agents and create tasks as you.</p>
              <TokenStep hasPassword={status.hasPassword} onCreated={() => void refresh()} onOpenSettings={openSettings} />
            </>}
        </Step>
        {isAdmin && <Step index={3} title="Back up the master key" done={keySaved && storageReady}>
          {!storageReady ? <p className="inline-error" role="alert">{storageError ? storageError.charAt(0).toUpperCase() + storageError.slice(1) : "The master key is not available, so stored keys are turned off."}</p>
            : keySaved ? <p>Saved. Keep it with your database backups; neither is useful without the other.</p>
            : <>
              <p>Anvil encrypts stored tokens with it. If the server is lost, a database backup can’t be read without it. Copy it into a password manager:</p>
              <div className="settings-command"><code>sudo cat /etc/anvil/master.key</code><Copy text="sudo cat /etc/anvil/master.key" /></div>
              <button type="button" className="action-button compact" onClick={() => { writeFlag(prefix + "master-key", true); setKeySaved(true); }}>I’ve saved it</button>
            </>}
        </Step>}
      </ol>
      <div className="setup-footer">
        {complete ? <button type="button" className="action-button" onClick={hide}>Done</button> : <>
          <button type="button" className="system-text-button" onClick={hide}>Don’t show this again</button>
          <button type="button" className="toolbar-button" onClick={() => setOpen(false)}>Later</button>
        </>}
      </div>
    </section>
  </div>, document.body);

  return <>
    <button className="sidebar-nav-button setup-pill" type="button" onClick={() => setOpen(true)}>
      <span aria-hidden="true">✳</span> Finish setup <small>{done}/{checks.length}</small>
    </button>
    {dialog}
  </>;
}
