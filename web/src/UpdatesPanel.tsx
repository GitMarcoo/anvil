import { useEffect, useRef, useState } from "react";

export type UpdateInfo = {
  current: string;
  latest?: { tag: string; url?: string; notes?: string; publishedAt?: string };
  available: boolean;
  checkedAt?: string;
  checkError?: string;
  configured: boolean;
  autoUpdate: boolean;
  pending?: string;
  status?: { state: string; version?: string; message?: string; at: string };
};

export async function updateRequest(path: string, init: RequestInit = {}): Promise<UpdateInfo> {
  const headers = new Headers(init.headers);
  if (init.body) headers.set("Content-Type", "application/json");
  const response = await fetch(path, { ...init, headers, signal: AbortSignal.timeout(30000) });
  const text = await response.text();
  if (!response.ok) {
    let message = text;
    try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain-text error */ }
    throw new Error(message || `Request failed (${response.status})`);
  }
  return JSON.parse(text) as UpdateInfo;
}

const workingStates = ["downloading", "installing"];

// Anvil hands updates to its root-owned updater and restarts while installing,
// so the panel keeps polling (through the restart) until the updater is done.
export function UpdatesPanel() {
  const [info, setInfo] = useState<UpdateInfo | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");
  const [waiting, setWaiting] = useState(false);
  const [restarting, setRestarting] = useState(false);
  const startedFrom = useRef("");

  async function load(refresh = false) {
    try {
      const next = await updateRequest(`/system/update${refresh ? "?refresh=1" : ""}`);
      setInfo(next); setError(""); setRestarting(false);
      const done = !next.pending && !workingStates.includes(next.status?.state || "");
      if (waiting && done) setWaiting(false);
    } catch (loadError) {
      if (waiting) setRestarting(true);
      else setError(loadError instanceof Error ? loadError.message : String(loadError));
    }
  }

  useEffect(() => { void load(); }, []);
  const working = waiting || !!info?.pending || workingStates.includes(info?.status?.state || "");
  useEffect(() => {
    if (!working) return;
    const timer = window.setInterval(() => void load(), 3000);
    return () => window.clearInterval(timer);
  }, [working, waiting]);

  async function send(action: string, label: string, version?: string) {
    setBusy(label); setError("");
    try {
      startedFrom.current = info?.current || "";
      setInfo(await updateRequest("/system/update", { method: "POST", body: JSON.stringify({ action, version }) }));
      setWaiting(true);
    } catch (sendError) {
      setError(sendError instanceof Error ? sendError.message : String(sendError));
    } finally { setBusy(""); }
  }

  const status = info?.status;
  const updated = startedFrom.current && info && info.current !== startedFrom.current;
  const progress = restarting ? "Anvil is restarting with the new version…"
    : info?.pending ? "Handing the request to the updater…"
    : status && workingStates.includes(status.state) ? status.message : "";

  return <section className="system-panel" aria-labelledby="updates-title">
    <div className="system-panel-heading"><h2 id="updates-title">Updates</h2>
      <button className="toolbar-button" type="button" disabled={!info?.configured || busy !== "" || working} onClick={() => { setBusy("check"); void load(true).finally(() => setBusy("")); }}>{busy === "check" ? "Checking…" : "Check now"}</button>
    </div>
    {!info && !error && <p className="system-note">Checking the installed version…</p>}
    {info && <p className="system-note">
      Running <strong>{info.current}</strong>
      {info.latest ? <> · latest release <strong>{info.latest.tag}</strong>{info.latest.url && <> (<a href={info.latest.url} target="_blank" rel="noreferrer">release notes ↗</a>)</>}</> : null}
      {info.checkedAt && ` · checked ${new Date(info.checkedAt).toLocaleString()}`}
    </p>}
    {info && !info.configured && <p className="system-note">Updates from here need Anvil installed with <code>install.sh</code> from a release bundle; that sets up the updater and where releases come from.</p>}
    {info?.checkError && <p className="inline-error" role="alert">Couldn’t check for updates: {info.checkError}</p>}
    {progress && <p className="task-notice" role="status">{progress}</p>}
    {!working && updated && <p className="task-notice" role="status">Updated to {info!.current}. Reload the page to use the new dashboard.</p>}
    {!working && status?.state === "failed" && <p className="inline-error" role="alert">Last update attempt, {new Date(status.at).toLocaleString()}: {status.message}</p>}
    {info?.configured && info.available && info.latest && !working && <div className="settings-toggle">
      <div><strong>{info.latest.tag} is available</strong><small>Anvil restarts for about a minute. Running workspaces keep running; if the new version doesn’t start, the updater switches back.</small></div>
      <button className="action-button" type="button" disabled={busy !== ""} onClick={() => void send("update", "update", info.latest!.tag)}>{busy === "update" ? "Starting…" : `Update to ${info.latest.tag}`}</button>
    </div>}
    {info?.configured && !info.available && info.latest && !working && <p className="system-note">You’re on the latest release.</p>}
    {info?.configured && <div className="settings-toggle">
      <div><strong>Install updates automatically</strong><small>Checks once a day and installs new releases, with the same health check and rollback.</small></div>
      <button type="button" role="switch" aria-checked={info.autoUpdate} className={`settings-switch${info.autoUpdate ? " on" : ""}`} disabled={busy !== "" || working} onClick={() => void send(info.autoUpdate ? "auto-off" : "auto-on", "auto")}><span /></button>
    </div>}
    {error && <p className="inline-error" role="alert">{error}</p>}
  </section>;
}
