import { useEffect, useState } from "react";
import { authRequest } from "./Auth";

export type WorkspaceThread = {
  id: string; name: string; branch: string; agent?: string; instruction?: string;
  pullRequestUrl?: string; createdAt: string; state?: "working" | "idle" | "not-started";
};

function message(error: unknown) { return error instanceof Error ? error.message : String(error); }

// WorkspaceSessions is the bar above a workspace's panels: Main (the
// workspace's own checkout) and its extra sessions, each on its own branch.
export function WorkspaceSessions({ workspaceId, running, mainBranch, active, onSelect, onNotice }: {
  workspaceId: string; running: boolean; mainBranch?: string; active: string;
  onSelect: (threadId: string) => void; onNotice: (text: string) => void;
}) {
  const [threads, setThreads] = useState<WorkspaceThread[]>([]);
  const [limit, setLimit] = useState(8);
  const [creating, setCreating] = useState(false);
  const [form, setForm] = useState({ name: "", instruction: "", agent: "claude" });
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");

  async function load() {
    try {
      const result = await authRequest<{ sessions: WorkspaceThread[]; limit: number }>(`/sessions/${encodeURIComponent(workspaceId)}/threads`);
      setThreads(result.sessions); setLimit(result.limit);
      if (active && !result.sessions.some((thread) => thread.id === active)) onSelect("");
    } catch { /* the workspace list shows connection problems */ }
  }
  useEffect(() => {
    setThreads([]); void load();
    const timer = window.setInterval(() => void load(), 8000);
    return () => window.clearInterval(timer);
  }, [workspaceId]);

  async function run(label: string, action: () => Promise<void>) {
    setBusy(label); setError("");
    try { await action(); await load(); } catch (actionError) { setError(message(actionError)); } finally { setBusy(""); }
  }
  const current = threads.find((thread) => thread.id === active);
  const stateLabel = { working: "working", idle: "idle", "not-started": "not started" };

  return <div className="workspace-sessions">
    <div className="workspace-sessions-row" role="tablist" aria-label="Sessions in this workspace">
      <button type="button" role="tab" aria-selected={!active} className={`ws-chip${!active ? " active" : ""}`} onClick={() => onSelect("")}>
        <span className={`status-dot ${running ? "running" : ""}`} />Main{mainBranch ? <small>{mainBranch}</small> : null}
      </button>
      {threads.map((thread) => <button key={thread.id} type="button" role="tab" aria-selected={active === thread.id} className={`ws-chip${active === thread.id ? " active" : ""}`} onClick={() => onSelect(thread.id)} title={`${thread.branch} · ${stateLabel[thread.state || "not-started"]}`}>
        <span className={`status-dot ${thread.state === "working" ? "creating" : thread.state === "idle" ? "running" : ""}`} />{thread.name}<small>{stateLabel[thread.state || "not-started"]}</small>
      </button>)}
      {threads.length < limit && <button type="button" className="ws-chip ws-chip-add" disabled={!running} title={running ? "Start another session with its own branch" : "Start the workspace first"} onClick={() => setCreating((open) => !open)}>+ New session</button>}
    </div>
    {creating && <form className="ws-new" onSubmit={(event) => {
      event.preventDefault();
      void run("create", async () => {
        const created = await authRequest<WorkspaceThread>(`/sessions/${encodeURIComponent(workspaceId)}/threads`, { method: "POST", body: JSON.stringify(form) });
        setCreating(false); setForm({ name: "", instruction: "", agent: form.agent });
        onSelect(created.id);
        onNotice(`Session “${created.name}” started on branch ${created.branch}.`);
      });
    }}>
      <input aria-label="Session name" value={form.name} onChange={(event) => setForm({ ...form, name: event.target.value })} placeholder="Name, e.g. fix-preview" autoFocus />
      <input aria-label="First instruction (optional)" className="ws-new-instruction" value={form.instruction} onChange={(event) => setForm({ ...form, instruction: event.target.value })} placeholder="What should the agent do? (optional)" />
      <select aria-label="Agent" value={form.agent} onChange={(event) => setForm({ ...form, agent: event.target.value })}><option value="claude">Claude Code</option><option value="opencode">OpenCode</option><option value="gemini">Gemini CLI</option></select>
      <button type="submit" className="primary" disabled={busy !== "" || (!form.name.trim() && !form.instruction.trim())}>{busy === "create" ? "Starting…" : "Start"}</button>
      <button type="button" onClick={() => setCreating(false)}>Cancel</button>
    </form>}
    {current && <div className="ws-thread-bar">
      <span>Branch <code>{current.branch}</code> · own working copy · shares this sandbox</span>
      {current.pullRequestUrl && <a href={current.pullRequestUrl} target="_blank" rel="noreferrer">Pull request ↗</a>}
      <button type="button" disabled={busy !== ""} onClick={() => void run("merge", async () => { await authRequest(`/sessions/${encodeURIComponent(workspaceId)}/threads/${current.id}/merge`, { method: "POST" }); onNotice(`Merged ${current.branch} into Main.`); })}>{busy === "merge" ? "Merging…" : "Merge into Main"}</button>
      <button type="button" disabled={busy !== ""} onClick={() => void run("publish", async () => { const result = await authRequest<{ pullRequestUrl?: string; status: string }>(`/sessions/${encodeURIComponent(workspaceId)}/threads/${current.id}/publish`, { method: "POST" }); onNotice(result.pullRequestUrl ? `Published: ${result.pullRequestUrl}` : `Publish: ${result.status}`); })}>{busy === "publish" ? "Publishing…" : current.pullRequestUrl ? "Update pull request" : "Open pull request"}</button>
      <button type="button" className="danger" disabled={busy !== ""} onClick={() => { if (window.confirm(`Close “${current.name}”? Its working copy is removed; the branch ${current.branch} is kept.`)) void run("close", async () => { await authRequest(`/sessions/${encodeURIComponent(workspaceId)}/threads/${current.id}`, { method: "DELETE" }); onSelect(""); onNotice(`Closed “${current.name}”. Branch ${current.branch} is kept.`); }); }}>Close</button>
    </div>}
    {error && <p className="inline-error" role="alert">{error}</p>}
  </div>;
}

// sleepLabel describes when a running workspace goes to sleep.
export function sleepLabel(sleepsAt?: string) {
  if (!sleepsAt || sleepsAt.startsWith("0001")) return "";
  const minutes = Math.max(0, Math.round((Date.parse(sleepsAt) - Date.now()) / 60000));
  if (minutes >= 90) return `Sleeps in ${Math.round(minutes / 60)} h`;
  return minutes <= 1 ? "Sleeps soon" : `Sleeps in ${minutes} min`;
}
