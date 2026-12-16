import { useEffect, useState } from "react";
import { sessionDisplayName } from "./sessionNames";

type Inventory = {
  name: string; agent: string; status: string; workspaces?: string[]; ports?: string[];
  sessionId?: string; sessionTitle?: string; sessionRepo?: string; taskId?: string;
  storage?: { workspaceBytes?: number; diskUsedBytes?: number; diskTotalBytes?: number; checkedAt: string };
};
type Snapshot = {
  collectedAt: string; inventoryCollectedAt?: string; version?: string; sandboxError?: string; grafanaUrl?: string;
  host: {
    os: string; cpus: number; cpuPercent?: number; memoryTotal: number; memoryAvailable: number;
    swapTotal: number; swapUsed: number; diskPath: string; diskTotal: number; diskAvailable: number; errors: string[];
  };
  sandboxes: Inventory[];
};
type Diagnostic = { completed: boolean; statuses: Record<string, number>; message: string };

async function systemRequest<T>(path: string, signal: AbortSignal, method = "GET"): Promise<T> {
  const response = await fetch(path, { method, signal });
  const body = await response.json();
  if (!response.ok) throw new Error(body.error || `Request failed (${response.status})`);
  return body;
}

function bytes(value: number) {
  if (value < 1024) return `${value} B`;
  const units = ["KiB", "MiB", "GiB", "TiB"];
  let n = value / 1024, i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return `${n.toFixed(1)} ${units[i]}`;
}

function Storage({ row }: { row: Inventory }) {
  const s = row.storage;
  if (!s) return <small>Measuring…</small>;
  const running = row.status.toLowerCase() === "running";
  return <div className="system-storage" title={`Measured ${new Date(s.checkedAt).toLocaleTimeString()}`}>
    <span>Sandbox disk: {s.diskUsedBytes !== undefined ? <strong>{bytes(s.diskUsedBytes)}</strong> : <small>{running ? "unavailable" : "measured while running"}</small>}{s.diskUsedBytes !== undefined && s.diskTotalBytes ? <small> of {bytes(s.diskTotalBytes)}</small> : null}</span>
    {s.diskUsedBytes !== undefined && s.diskTotalBytes ? <meter min={0} max={s.diskTotalBytes} value={s.diskUsedBytes} aria-label={`${row.name} sandbox disk`} /> : null}
    <span>Workspace: {s.workspaceBytes !== undefined ? <strong>{bytes(s.workspaceBytes)}</strong> : <small>—</small>}</span>
  </div>;
}

function Metric({ label, value, detail, percent }: { label: string; value: string; detail: string; percent?: number }) {
  return <article className="system-metric">
    <span>{label}</span><strong>{value}</strong><small>{detail}</small>
    {percent !== undefined && <meter min={0} max={100} value={Math.max(0, Math.min(100, percent))} aria-label={label} />}
  </article>;
}

export function SystemView({ onSession, onTasks }: { onSession: (id: string) => void; onTasks: () => void }) {
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null);
  const [error, setError] = useState("");
  const [refresh, setRefresh] = useState(0);
  const [loading, setLoading] = useState(true);
  const [diagnostic, setDiagnostic] = useState<Diagnostic | null>(null);
  const [diagnosticError, setDiagnosticError] = useState("");
  const [diagnosing, setDiagnosing] = useState(false);

  useEffect(() => {
    const controller = new AbortController();
    let timer: number | undefined;
    async function load() {
      if (document.hidden) { timer = window.setTimeout(load, 15000); return; }
      setLoading(true);
      try {
        const result = await systemRequest<Snapshot>("/system", controller.signal);
        if (!controller.signal.aborted) { setSnapshot(result); setError(""); }
      } catch (err) {
        if (!controller.signal.aborted) setError(err instanceof Error ? err.message : String(err));
      } finally {
        if (!controller.signal.aborted) { setLoading(false); timer = window.setTimeout(load, 15000); }
      }
    }
    void load();
    return () => { controller.abort(); window.clearTimeout(timer); };
  }, [refresh]);

  // Abort an in-progress diagnostic if the view is closed.
  const [diagnosticController] = useState(() => new AbortController());
  useEffect(() => () => diagnosticController.abort(), [diagnosticController]);
  async function diagnose() {
    setDiagnosing(true); setDiagnosticError(""); setDiagnostic(null);
    try {
      const result = await systemRequest<Diagnostic>("/system/diagnose", diagnosticController.signal, "POST");
      if (!diagnosticController.signal.aborted) setDiagnostic(result);
    } catch (err) {
      if (!diagnosticController.signal.aborted) setDiagnosticError(err instanceof Error ? err.message : String(err));
    } finally { if (!diagnosticController.signal.aborted) setDiagnosing(false); }
  }

  const h = snapshot?.host;
  const memoryPercent = h?.memoryTotal ? (h.memoryTotal - h.memoryAvailable) / h.memoryTotal * 100 : undefined;
  const diskPercent = h?.diskTotal ? (h.diskTotal - h.diskAvailable) / h.diskTotal * 100 : undefined;

  return <section className="system-view">
    <div className="system-heading">
      <div><p className="eyebrow">MACHINE HEALTH</p><h1>System</h1><p>Live host health and the sandboxes visible to Anvil’s service account.</p></div>
      <div className="system-actions">
        {snapshot?.grafanaUrl && <a className="toolbar-button" href={snapshot.grafanaUrl} target="_blank" rel="noreferrer">Open Grafana ↗</a>}
        <button className="toolbar-button" disabled={loading} onClick={() => setRefresh(n => n + 1)}>{loading ? "Refreshing…" : "Refresh"}</button>
      </div>
    </div>
    <p className="system-note" role="status">{snapshot ? `Sampled ${new Date(snapshot.collectedAt).toLocaleTimeString()} · refreshes every 15 seconds while visible` : loading ? "Collecting machine health…" : "No sample yet"}</p>
    {error && <p className="inline-error" role="alert">{snapshot ? "Showing an older sample. " : ""}{error}</p>}
    {h && <>
      <div className="system-metrics">
        <Metric label="Host CPU" value={h.cpuPercent === undefined ? "Unavailable" : `${h.cpuPercent.toFixed(1)}%`} detail={`${h.cpus} logical CPUs · ${h.os}`} percent={h.cpuPercent} />
        <Metric label="Memory" value={h.memoryTotal ? `${bytes(h.memoryAvailable)} available` : "Unavailable"} detail={h.memoryTotal ? `${bytes(h.memoryTotal)} total` : "No memory sample"} percent={memoryPercent} />
        <Metric label="Swap" value={h.errors.includes("Swap usage unavailable") ? "Unavailable" : h.swapTotal ? `${bytes(h.swapUsed)} used` : "Not configured"} detail={`${bytes(h.swapTotal)} total`} percent={h.swapTotal ? h.swapUsed / h.swapTotal * 100 : undefined} />
        <Metric label="Workspace disk" value={h.diskTotal ? `${bytes(h.diskAvailable)} free` : "Unavailable"} detail={h.diskTotal ? `${bytes(h.diskTotal)} total · ${h.diskPath}` : h.diskPath} percent={diskPercent} />
      </div>
      {h.errors.length > 0 && <ul className="system-warnings">{h.errors.map(item => <li key={item}>{item}</li>)}</ul>}
    </>}
    <p className="system-note">Metrics describe the Anvil host, not individual sandbox VMs. Use Grafana for history and alerts.</p>

    <section className="system-panel" aria-labelledby="sandbox-inventory-title">
      <div className="system-panel-heading"><h2 id="sandbox-inventory-title">Sandboxes</h2><span>{snapshot?.sandboxes.length ?? "—"} visible{snapshot?.version ? ` · sbx ${snapshot.version}` : ""}</span></div>
      {snapshot?.sandboxError && <p className="inline-error" role="alert">{snapshot.sandboxError}{snapshot.inventoryCollectedAt ? ` · Showing inventory from ${new Date(snapshot.inventoryCollectedAt).toLocaleString()}` : " · Inventory unavailable"}</p>}
      <div className="system-table-scroll"><table className="system-table">
        <thead><tr><th>Name / owner</th><th>Agent</th><th>Status</th><th>Storage</th><th>Workspaces</th><th>Published ports</th></tr></thead>
        <tbody>{snapshot?.sandboxes.map(row => <tr key={row.name}>
          <td><strong>{row.name}</strong><div>{row.sessionId ? <button className="system-text-button" onClick={() => onSession(row.sessionId!)}>{sessionDisplayName({ id: row.sessionId, title: row.sessionTitle, repo: row.sessionRepo })} ↗</button> : row.taskId ? <button className="system-text-button" onClick={onTasks}>Anvil task: {row.taskId} ↗</button> : <small>Not managed by Anvil</small>}</div></td>
          <td>{row.agent || "—"}</td><td>{row.status || "Unknown"}</td>
          <td><Storage row={row} /></td>
          <td>{row.workspaces?.length ? row.workspaces.map(path => <code key={path}>{path}</code>) : "—"}</td>
          <td>{row.ports?.length ? row.ports.join(", ") : "—"}</td>
        </tr>)}</tbody>
      </table></div>
      {snapshot && !snapshot.sandboxError && snapshot.sandboxes.length === 0 && <p className="system-note">No sandboxes found.</p>}
      {snapshot && snapshot.sandboxes.length > 0 && <p className="system-note">Storage is measured every 5 minutes. Sandbox disk is the VM's own disk (images, tools and caches), measured while it runs; workspace is the repository folder on the host.</p>}
    </section>

    <section className="system-panel" aria-labelledby="diagnostics-title">
      <div className="system-panel-heading"><h2 id="diagnostics-title">Diagnostics</h2><button className="toolbar-button" disabled={diagnosing} onClick={() => void diagnose()}>{diagnosing ? "Checking…" : "Run diagnostic check"}</button></div>
      <p className="system-note">Runs <code>sbx diagnose --output json</code> on demand. No upload to Docker; raw logs, environment, and credentials are never displayed.</p>
      {diagnosticError && <p className="inline-error" role="alert">{diagnosticError}</p>}
      {diagnostic && <div role="status"><p>{diagnostic.message}</p><ul>{Object.entries(diagnostic.statuses).map(([status, count]) => <li key={status}>{status}: {count}</li>)}</ul>{Object.keys(diagnostic.statuses).length === 0 && <p className="system-note">This CLI version returned no recognized check statuses. Command completion does not mean every check passed.</p>}</div>}
    </section>
  </section>;
}
