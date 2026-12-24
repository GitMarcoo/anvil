import { useEffect, useState } from "react";
import { EnvironmentsPanel } from "./Environments";
import { AccountPanel, UsersPanel } from "./AccountSettings";
import { ConnectionsPanel, SignInProvidersPanel } from "./Connections";
import { LinearPanel } from "./LinearSettings";
import { Brain2Panel } from "./Brain2Settings";
import { ClaudeDefaults } from "./ClaudeDefaults";
import type { User } from "./Auth";
import { UpdatesPanel } from "./UpdatesPanel";
import { AlertsPanel } from "./FinishAlerts";

type SecretStatus = { service: string; label: string; configured: boolean; source?: "sandbox" | "environment" };
type Settings = {
  secrets: SecretStatus[];
  secretsError?: string;
  claudeRemoteControl: boolean;
  sandboxError?: string;
  forgejoConfigured: boolean;
  forgejoUrl?: string;
  mcpPath: string;
  mcpTokenRequired: boolean;
  accountsEnabled?: boolean;
  collectedAt: string;
};

const primaryServices = ["anthropic", "openai", "github", "google", "openrouter"];

async function settingsRequest<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (init.body) headers.set("Content-Type", "application/json");
  // sbx commands behind these endpoints can take several seconds each.
  const response = await fetch(path, { ...init, headers, signal: AbortSignal.timeout(90000) });
  const text = await response.text();
  if (!response.ok) {
    let message = text;
    try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain-text error */ }
    throw new Error(message || `Request failed (${response.status})`);
  }
  return (text ? JSON.parse(text) : undefined) as T;
}

function SecretRow({ secret, onSaved, readOnly }: { secret: SecretStatus; onSaved: (message: string) => Promise<void>; readOnly?: boolean }) {
  const [editing, setEditing] = useState(false);
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function save() {
    setBusy(true); setError("");
    try {
      await settingsRequest(`/settings/secrets/${secret.service}`, { method: "PUT", body: JSON.stringify({ value }) });
      setValue(""); setEditing(false);
      await onSaved(`${secret.label} key stored. New sandboxes use it; running ones pick it up after a restart.`);
    } catch (saveError) {
      setError(saveError instanceof Error ? saveError.message : String(saveError));
    } finally { setBusy(false); }
  }

  async function remove() {
    if (!window.confirm(`Remove the stored ${secret.label} key? Agents using it lose access.`)) return;
    setBusy(true); setError("");
    try {
      await settingsRequest(`/settings/secrets/${secret.service}`, { method: "DELETE" });
      await onSaved(`${secret.label} key removed.`);
    } catch (removeError) {
      setError(removeError instanceof Error ? removeError.message : String(removeError));
    } finally { setBusy(false); }
  }

  const status = !secret.configured ? "Not set" : secret.source === "sandbox" ? "Stored in sandbox secrets" : "From /etc/anvil/anvil.env";
  return <div className="settings-secret">
    <div className="settings-secret-main">
      <span className={`status-dot ${secret.configured ? "running" : ""}`} />
      <div><strong>{secret.label}</strong><small>{status}</small></div>
      {!readOnly && <div className="settings-secret-actions">
        <button type="button" disabled={busy} onClick={() => { setEditing((open) => !open); setError(""); }}>{editing ? "Cancel" : secret.source === "sandbox" ? "Replace" : "Set key"}</button>
        {secret.source === "sandbox" && <button type="button" className="danger" disabled={busy} onClick={() => void remove()}>Remove</button>}
      </div>}
    </div>
    {secret.source === "environment" && !editing && !readOnly && <p className="settings-hint">Storing it here keeps the key out of sandboxes: the sandbox proxy adds it to requests, so agents never see it. Then remove it from anvil.env.</p>}
    {editing && <form className="settings-secret-form" onSubmit={(event) => { event.preventDefault(); void save(); }}>
      <input type="password" autoComplete="off" value={value} onChange={(event) => setValue(event.target.value)} placeholder={`${secret.label} API key`} aria-label={`${secret.label} API key`} autoFocus />
      <button type="submit" disabled={busy || !value.trim()}>{busy ? "Saving…" : "Save"}</button>
    </form>}
    {error && <p className="inline-error" role="alert">{error}</p>}
  </div>;
}

export function SettingsView({ user, onSignOut, onOpenEnvironments }: { user?: User | null; onSignOut?: () => void; onOpenEnvironments?: () => void }) {
  // With accounts on, server-wide keys and switches are for administrators.
  const canManageServer = !user || user.role === "admin";
  const [settings, setSettings] = useState<Settings | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [remoteBusy, setRemoteBusy] = useState(false);
  const [showAll, setShowAll] = useState(false);
  const [copied, setCopied] = useState(false);

  async function load(refresh = false) {
    setLoading(true); setError("");
    try {
      setSettings(await settingsRequest<Settings>(`/settings${refresh ? "?refresh=true" : ""}`));
    } catch (loadError) {
      setError(loadError instanceof Error ? loadError.message : String(loadError));
    } finally { setLoading(false); }
  }

  useEffect(() => { void load(); }, []);

  // Anvil applies its own changes to the cached settings, so reloading
  // without refresh is instant; reading sbx again can take many seconds.
  async function saved(message: string) {
    setNotice(message);
    await load();
  }

  useEffect(() => {
    if (!notice) return;
    const timer = window.setTimeout(() => setNotice(""), 6000);
    return () => window.clearTimeout(timer);
  }, [notice]);

  async function toggleRemoteControl() {
    if (!settings) return;
    setRemoteBusy(true); setError("");
    try {
      await settingsRequest("/settings/sandbox", { method: "PUT", body: JSON.stringify({ claudeRemoteControl: !settings.claudeRemoteControl }) });
      await saved(!settings.claudeRemoteControl ? "Remote Control enabled for Claude Code sandboxes." : "Remote Control disabled.");
    } catch (toggleError) {
      setError(toggleError instanceof Error ? toggleError.message : String(toggleError));
    } finally { setRemoteBusy(false); }
  }

  const mcpURL = `${window.location.origin}${settings?.mcpPath || "/anvil/mcp"}`;
  const mcpTokenVariable = settings?.accountsEnabled ? "$ANVIL_ACCESS_TOKEN" : "$ANVIL_MCP_TOKEN";
  const mcpCommand = `claude mcp add --transport http anvil ${mcpURL}${settings?.mcpTokenRequired ? ` --header "Authorization: Bearer ${mcpTokenVariable}"` : ""}`;
  const secrets = settings?.secrets || [];
  const visibleSecrets = showAll ? secrets : secrets.filter((secret) => primaryServices.includes(secret.service) || secret.configured);

  return <section className="settings-view">
    <div className="system-heading">
      <div><p className="eyebrow">CONFIGURATION</p><h1>Settings</h1><p>API keys for agents, Claude Code and Codex access, workspace templates, and connecting Claude Code to Anvil.</p></div>
      <div className="system-actions"><button className="toolbar-button" disabled={loading} onClick={() => void load(true)}>{loading ? "Loading…" : "Refresh"}</button></div>
    </div>
    {notice && <p className="task-notice" role="status">{notice}</p>}
    {error && <p className="inline-error" role="alert">{error}</p>}

    {user && onSignOut && <AccountPanel user={user} onSignOut={onSignOut} />}
    {user && <ConnectionsPanel />}
    {user && <LinearPanel />}
    <AlertsPanel />
    <Brain2Panel />

    <section className="system-panel" aria-labelledby="keys-title">
      <div className="system-panel-heading"><h2 id="keys-title">API keys</h2><span>{user ? "Server defaults, used when you have no key of your own" : "Shared by all sandboxes"}</span></div>
      <p className="system-note">Keys are stored in Docker Sandboxes’ secret store. Its proxy adds them to agents’ API requests, so the key never enters a sandbox. Anvil never shows a stored key again.</p>
      {loading && !settings && <p className="system-note loading-note"><span className="loader small" /> Reading stored keys… this can take a few seconds.</p>}
      {settings?.secretsError && <p className="inline-error" role="alert">{settings.secretsError}</p>}
      <div className="settings-secrets">{visibleSecrets.map((secret) => <SecretRow key={secret.service} secret={secret} onSaved={saved} readOnly={!canManageServer} />)}</div>
      {secrets.length > visibleSecrets.length || showAll ? <button type="button" className="system-text-button" onClick={() => setShowAll((all) => !all)}>{showAll ? "Show fewer providers" : `Show all ${secrets.length} providers`}</button> : null}
      <div className="settings-secret settings-readonly">
        <div className="settings-secret-main">
          <span className={`status-dot ${settings?.forgejoConfigured ? "running" : ""}`} />
          <div><strong>Forgejo</strong><small>{!settings ? "Checking…" : settings.forgejoConfigured ? `Configured in anvil.env${settings.forgejoUrl ? ` · ${settings.forgejoUrl}` : ""}` : "Not configured"}</small></div>
        </div>
        <p className="settings-hint">Used by Anvil itself for repositories and pull requests, so it stays in /etc/anvil/anvil.env (ANVIL_FORGEJO_URL and ANVIL_FORGEJO_TOKEN).</p>
      </div>
    </section>

    <section className="system-panel" aria-labelledby="claude-title">
      <div className="system-panel-heading"><h2 id="claude-title">Claude Code</h2></div>
      <ClaudeDefaults />
      <ol className="settings-steps">
        <li>Set the <strong>Anthropic</strong> key above, or sign in with your Claude subscription inside the session (run <code>/login</code>).</li>
        <li>Start a session with <strong>Start with → Claude Code</strong>. It opens Claude Code in the session’s terminal.</li>
        <li>To continue on your Mac or phone, turn on Remote Control below. Claude Code sessions then start with Remote Control running; open the session in the Claude app. Remote Control needs a subscription sign-in, not an API key.</li>
      </ol>
      <div className="settings-toggle">
        <div><strong>Remote Control{!settings && loading ? " · checking…" : remoteBusy ? " · saving…" : ""}</strong><small>Lets Claude Code’s Remote Control connect from inside sandboxes. Applies to sessions started after the change.</small></div>
        <button type="button" role="switch" aria-checked={!!settings?.claudeRemoteControl} className={`settings-switch${settings?.claudeRemoteControl ? " on" : ""}`} disabled={!settings || remoteBusy || !!settings.sandboxError || !canManageServer} onClick={() => void toggleRemoteControl()}><span /></button>
      </div>
      {settings?.sandboxError && <p className="inline-error" role="alert">{settings.sandboxError}</p>}
    </section>

    <section className="system-panel" aria-labelledby="codex-title">
      <div className="system-panel-heading"><h2 id="codex-title">Codex</h2></div>
      <ol className="settings-steps">
        <li>Set the <strong>OpenAI</strong> key above, or sign in with your ChatGPT account: start a session with <strong>Start with → Codex</strong> and press <strong>Sign in with ChatGPT</strong> above its terminal. Anvil shows a link and a code; no command to type.</li>
        <li>The sign-in stays in that workspace’s sandbox, also after it restarts. Each new workspace asks once.</li>
        <li>To continue on your phone, press <strong>Pair phone</strong> and enter the code in the ChatGPT app (Codex → Remote → Enter code manually). This needs the ChatGPT sign-in, not an API key.</li>
      </ol>
      <p className="system-note">If ChatGPT refuses the code, turn on device code sign-in in ChatGPT → Settings → Security (a workspace admin may need to allow it).</p>
    </section>

    {onOpenEnvironments ? <section className="system-panel" aria-labelledby="environments-title">
      <div className="system-panel-heading"><h2 id="environments-title">Environments</h2><span>Prepared setups your workspaces start from</span></div>
      <p className="system-note">Environments have their own page now.</p>
      <div className="env-actions"><button type="button" className="system-text-button" onClick={onOpenEnvironments}>Open Environments →</button></div>
    </section> : <EnvironmentsPanel />}

    {user?.role === "admin" && <UsersPanel user={user} />}
    {user?.role === "admin" && <SignInProvidersPanel />}
    {canManageServer && <UpdatesPanel />}

    <section className="system-panel" aria-labelledby="mcp-title">
      <div className="system-panel-heading"><h2 id="mcp-title">Use Anvil from Claude Code</h2></div>
      <p className="system-note">Anvil is an MCP server. Claude Code can then list repositories, start and stop sessions, message their agents, and create tasks and schedules. Run this once on your Mac:</p>
      <div className="settings-command"><code>{mcpCommand}</code><button type="button" onClick={() => { void navigator.clipboard.writeText(mcpCommand).then(() => { setCopied(true); window.setTimeout(() => setCopied(false), 1600); }); }}>{copied ? "Copied" : "Copy"}</button></div>
      <p className="system-note">On your phone, start Claude Code on your Mac with <code>/remote-control</code> and open that session in the Claude app; it can use the same Anvil tools. The phone can’t reach this address directly unless your network is reachable from it (for example through Tailscale).</p>
      <p className="system-note">{settings?.accountsEnabled ? "Create an access token under Your account and set it as ANVIL_ACCESS_TOKEN. The tools then act as you and only see your workspaces." : settings?.mcpTokenRequired ? "Requests need the token from ANVIL_MCP_TOKEN." : "Anvil’s API has no login, so anyone on this network can use these tools. Set ANVIL_MCP_TOKEN in anvil.env to require a token for MCP."}</p>
    </section>
  </section>;
}
