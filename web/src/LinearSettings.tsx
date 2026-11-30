import { useEffect, useState } from "react";
import { authRequest } from "./Auth";

type Install = { organizationId: string; name: string; urlKey: string; installedAt: string; revoked?: boolean };
type Team = { teamId: string; key: string; name: string; organizationId: string; repository?: string; baseBranch?: string };
type LinearStatus = {
  storageReady: boolean; admin: boolean; configured: boolean; clientId?: string; hasWebhookSecret: boolean;
  callbackUrl: string; webhookUrl: string; warning?: string;
  installs: Install[]; link?: { name: string; email: string; linkedAt: string }; teams: Team[]; teamsError?: string;
};

type Activity = { id: number; action: string; detail?: string; sessionId?: string; createdAt: string };
const activityLabels: Record<string, string> = { "linear.session": "Started a workspace", "linear.link": "Linked your account", "linear.install": "Installed in Linear" };

function message(error: unknown) { return error instanceof Error ? error.message : String(error); }

function initialNotice() {
  const params = new URLSearchParams(window.location.search);
  const result = params.get("linear");
  if (result === "installed") return "Anvil is installed in Linear. People can now delegate issues to it.";
  if (result === "linked") return "Your Linear account is linked. Issues you delegate to Anvil run as you.";
  return "";
}

function CopyField({ label, value }: { label: string; value: string }) {
  const [copied, setCopied] = useState(false);
  return <div className="settings-command" aria-label={label}>
    <code>{value}</code>
    <button type="button" onClick={() => { void navigator.clipboard.writeText(value).then(() => { setCopied(true); window.setTimeout(() => setCopied(false), 1600); }); }}>{copied ? "Copied" : "Copy"}</button>
  </div>;
}

function TeamRow({ team, onSaved, onError }: { team: Team; onSaved: (text: string) => Promise<void>; onError: (text: string) => void }) {
  const [repository, setRepository] = useState(team.repository || "");
  const [baseBranch, setBaseBranch] = useState(team.baseBranch || "");
  const [busy, setBusy] = useState(false);
  const changed = repository !== (team.repository || "") || baseBranch !== (team.baseBranch || "");
  async function save() {
    setBusy(true);
    try {
      await authRequest(`/integrations/linear/teams/${encodeURIComponent(team.teamId)}`, { method: "PUT", body: JSON.stringify({ key: team.key, name: team.name, organizationId: team.organizationId, repository, baseBranch }) });
      await onSaved(repository ? `${team.name} issues go to ${repository}.` : `${team.name} has no default repository now.`);
    } catch (saveError) { onError(message(saveError)); } finally { setBusy(false); }
  }
  return <div className="settings-secret">
    <div className="settings-secret-main">
      <span className={`status-dot ${team.repository ? "running" : ""}`} />
      <div><strong>{team.name}</strong><small>{team.key} · {team.repository ? "default repository set" : "no default repository"}</small></div>
    </div>
    <form className="settings-secret-form" onSubmit={(event) => { event.preventDefault(); void save(); }}>
      <input value={repository} onChange={(event) => setRepository(event.target.value)} placeholder="https://git.example.com/owner/app.git" aria-label={`${team.name} repository`} spellCheck={false} />
      <input value={baseBranch} onChange={(event) => setBaseBranch(event.target.value)} placeholder="default branch" aria-label={`${team.name} base branch`} spellCheck={false} style={{ flex: "0 0 140px" }} />
      <button type="submit" disabled={busy || !changed}>{busy ? "Saving…" : "Save"}</button>
    </form>
  </div>;
}

export function LinearPanel() {
  const [status, setStatus] = useState<LinearStatus | null>(null);
  const [form, setForm] = useState<{ clientId: string; clientSecret: string; webhookSecret: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(() => new URLSearchParams(window.location.search).get("linearError") || "");
  const [notice, setNotice] = useState(initialNotice);
  const [activity, setActivity] = useState<Activity[]>([]);

  async function load() {
    try { setStatus(await authRequest<LinearStatus>("/integrations/linear/status")); } catch (loadError) { setError(message(loadError)); }
    try { setActivity((await authRequest<{ events: Activity[] }>("/me/activity?connection=integration:linear")).events.slice(0, 10)); } catch { /* optional */ }
  }
  useEffect(() => { void load(); }, []);
  useEffect(() => { if (!notice) return; const timer = window.setTimeout(() => setNotice(""), 8000); return () => window.clearTimeout(timer); }, [notice]);
  async function changed(text: string) { setNotice(text); setError(""); await load(); }
  async function run(action: () => Promise<void>) {
    setBusy(true); setError("");
    try { await action(); } catch (actionError) { setError(message(actionError)); } finally { setBusy(false); }
  }

  const activeInstalls = status?.installs.filter((install) => !install.revoked) || [];
  return <section className="system-panel" aria-labelledby="linear-title">
    <div className="system-panel-heading"><h2 id="linear-title">Linear</h2><span>Delegate issues to Anvil, or mention it in a comment</span></div>
    <p className="system-note">Anvil starts a workspace on the issue’s repository, works on the issue’s branch, and reports in the issue. Reply in Linear to steer it, or open the workspace in Anvil. Work runs as the Anvil account linked to whoever delegated the issue.</p>
    {notice && <p className="task-notice" role="status">{notice}</p>}
    {error && <p className="inline-error" role="alert">{error}</p>}
    {!status && !error && <p className="system-note loading-note"><span className="loader small" /> Loading Linear…</p>}

    {status && <div className="connection-group">
      <div className="system-panel-heading account-subheading"><h3>Your Linear account</h3><span>Delegated work runs as you</span></div>
      <div className="settings-secrets"><div className="settings-secret">
        <div className="settings-secret-main">
          <span className={`status-dot ${status.link ? "running" : ""}`} />
          <div><strong>{status.link ? status.link.name : "Not linked"}</strong><small>{status.link ? status.link.email : activeInstalls.length ? "Link it so issues you delegate can start." : "An administrator has to install Anvil in Linear first."}</small></div>
          <div className="settings-secret-actions">
            {status.link
              ? <button type="button" className="danger" disabled={busy} onClick={() => { if (window.confirm("Unlink your Linear account? Issues you delegate to Anvil won't start until you link it again.")) void run(async () => { await authRequest("/integrations/linear/link", { method: "DELETE" }); await changed("Your Linear account is unlinked."); }); }}>Unlink</button>
              : <button type="button" disabled={!status.configured || !status.storageReady} onClick={() => { window.location.href = "/integrations/linear/link"; }}>Link Linear account</button>}
          </div>
        </div>
      </div></div>
    </div>}

    {activity.length > 0 && <div className="connection-group">
      <div className="system-panel-heading account-subheading"><h3>Recent work from Linear</h3><span>Workspaces Linear started for you</span></div>
      <ul className="activity-list">{activity.map((event) => <li key={event.id}>
        <span>{activityLabels[event.action] || event.action}</span>
        {event.detail && (event.sessionId ? <a href={`/ui/?session=${encodeURIComponent(event.sessionId)}`}><code>{event.detail}</code></a> : <code>{event.detail}</code>)}
        <small>{new Date(event.createdAt).toLocaleString(undefined, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" })}</small>
      </li>)}</ul>
    </div>}

    {status?.admin && <div className="connection-group">
      <div className="system-panel-heading account-subheading"><h3>Linear app</h3><span>For administrators, once per Anvil server</span></div>
      {!status.storageReady && <p className="inline-error" role="alert">Anvil can’t store secrets because the master key is not available. Set it up before connecting Linear.</p>}
      {status.warning && <p className="inline-error" role="alert">{status.warning}</p>}
      <ol className="settings-steps">
        <li>In Linear, open Settings → API → OAuth applications and create an application named <strong>Anvil</strong>. Its name and icon are how it appears in Linear’s assign and mention menus.</li>
        <li>Use this callback URL:<CopyField label="Callback URL" value={status.callbackUrl} /></li>
        <li>Turn on webhooks with this URL, and choose <strong>Agent session events</strong>, <strong>Permission changes</strong> and <strong>OAuth app revoked</strong>:<CopyField label="Webhook URL" value={status.webhookUrl} /></li>
        <li>Paste the client ID, client secret and webhook signing secret below, then select <strong>Install in Linear</strong>. A Linear admin approves it and picks the teams Anvil may work in.</li>
      </ol>
      <div className="settings-secrets"><div className="settings-secret">
        <div className="settings-secret-main">
          <span className={`status-dot ${status.configured ? "running" : ""}`} />
          <div><strong>OAuth application</strong><small>{status.configured ? `Client ID ${status.clientId}` : "Not set up"}</small></div>
          <div className="settings-secret-actions">
            <button type="button" disabled={busy || !status.storageReady} onClick={() => setForm(form ? null : { clientId: status.clientId || "", clientSecret: "", webhookSecret: "" })}>{form ? "Cancel" : status.configured ? "Change" : "Set up"}</button>
            {status.configured && <button type="button" disabled={busy} onClick={() => { window.location.href = "/integrations/linear/install"; }}>{activeInstalls.length ? "Install in another workspace" : "Install in Linear"}</button>}
          </div>
        </div>
        {form && <form className="connection-form" onSubmit={(event) => { event.preventDefault(); void run(async () => { await authRequest("/integrations/linear/config", { method: "PUT", body: JSON.stringify(form) }); setForm(null); await changed("Linear app saved. Now install it in Linear."); }); }}>
          <label className="account-field">Client ID<input value={form.clientId} onChange={(event) => setForm({ ...form, clientId: event.target.value })} spellCheck={false} autoFocus /></label>
          <label className="account-field">Client secret<input type="password" autoComplete="off" value={form.clientSecret} onChange={(event) => setForm({ ...form, clientSecret: event.target.value })} placeholder={status.configured ? "Leave empty to keep the stored one" : ""} /></label>
          <label className="account-field">Webhook signing secret<input type="password" autoComplete="off" value={form.webhookSecret} onChange={(event) => setForm({ ...form, webhookSecret: event.target.value })} placeholder={status.hasWebhookSecret ? "Leave empty to keep the stored one" : ""} /></label>
          <div className="connection-form-actions"><button type="button" onClick={() => setForm(null)}>Cancel</button><button type="submit" className="primary" disabled={busy || !form.clientId || (!status.configured && (!form.clientSecret || !form.webhookSecret))}>Save</button></div>
        </form>}
      </div>
      {status.installs.map((install) => <div className="settings-secret" key={install.organizationId}>
        <div className="settings-secret-main">
          <span className={`status-dot ${install.revoked ? "" : "running"}`} />
          <div><strong>{install.name}</strong><small>{install.revoked ? "Access revoked in Linear. Install again to reconnect." : `Installed ${new Date(install.installedAt).toLocaleDateString(undefined, { day: "numeric", month: "short", year: "numeric" })}`}</small></div>
          <div className="settings-secret-actions">
            <button type="button" className="danger" disabled={busy} onClick={() => { if (window.confirm(`Disconnect ${install.name}? Also remove the Anvil app in Linear’s settings.`)) void run(async () => { await authRequest(`/integrations/linear/installs/${encodeURIComponent(install.organizationId)}`, { method: "DELETE" }); await changed(`${install.name} is disconnected.`); }); }}>Disconnect</button>
          </div>
        </div>
      </div>)}</div>
    </div>}

    {status?.admin && activeInstalls.length > 0 && <div className="connection-group">
      <div className="system-panel-heading account-subheading"><h3>Default repositories</h3><span>Where each team’s issues are worked on</span></div>
      <p className="system-note">An issue can also name its repository with a line like <code>Repository: https://git.example.com/owner/app.git</code>.</p>
      {status.teamsError && <p className="inline-error" role="alert">{status.teamsError}</p>}
      <div className="settings-secrets">{status.teams.map((team) => <TeamRow key={team.teamId} team={team} onSaved={changed} onError={setError} />)}</div>
    </div>}
  </section>;
}
