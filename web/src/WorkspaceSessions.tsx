import { useEffect, useState } from "react";
import { authRequest } from "./Auth";
import { waitingText } from "./workspaceState";
import { heatFor, SmithingMark, sparksFor } from "./SmithingMark";

export type WorkspaceThread = {
  id: string; name: string; branch: string; agent?: string; instruction?: string;
  pullRequestUrl?: string; createdAt: string; state?: "working" | "waiting" | "idle" | "not-started"; waitingFor?: string; stateReported?: boolean;
  workingSince?: string; outputRate?: number;
};

function message(error: unknown) { return error instanceof Error ? error.message : String(error); }

const stateLabel = { working: "working", waiting: "needs you", idle: "idle", "not-started": "not started" };

// useWorkspaceThreads loads a workspace's extra sessions and keeps them fresh
// while the page is visible.
export function useWorkspaceThreads(workspaceId: string | undefined, pageVisible: boolean) {
  // The list remembers whose it is: right after switching workspaces the old
  // one is still here, and must not make a session of the new one look closed.
  const [list, setList] = useState<{ workspaceId: string; threads: WorkspaceThread[] } | null>(null);
  const [limit, setLimit] = useState(8);

  async function load() {
    if (!workspaceId) return;
    try {
      const result = await authRequest<{ sessions: WorkspaceThread[]; limit: number }>(`/sessions/${encodeURIComponent(workspaceId)}/threads`);
      setList({ workspaceId, threads: result.sessions }); setLimit(result.limit);
    } catch { /* the workspace list shows connection problems */ }
  }
  useEffect(() => {
    if (!workspaceId || !pageVisible) return;
    void load();
    const timer = window.setInterval(() => void load(), 8000);
    return () => window.clearInterval(timer);
  }, [workspaceId, pageVisible]);
  const loaded = !!workspaceId && list?.workspaceId === workspaceId;
  return { threads: loaded ? list.threads : [], limit, loaded, reload: load };
}

// WorkspaceSessions lists Main (the workspace's own checkout) and its extra
// sessions, each on its own branch: a chip bar on phones, a column on desktop.
export function WorkspaceSessions({ workspaceId, threads, limit, running, mainBranch, mainState, mainWorkingSince, mainOutputRate, active, onSelect, onChanged, onNotice }: {
  workspaceId: string; threads: WorkspaceThread[]; limit: number; running: boolean; mainBranch?: string; mainState?: string; mainWorkingSince?: string; mainOutputRate?: number; active: string;
  onSelect: (threadId: string) => void; onChanged: () => Promise<void>; onNotice: (text: string) => void;
}) {
  const [creating, setCreating] = useState(false);
  const [form, setForm] = useState({ name: "", instruction: "", agent: "claude" });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const working = threads.filter((thread) => thread.state === "working").length + (mainState === "working" ? 1 : 0);
  const mainLabel = !running ? "stopped" : mainState === "working" ? "working" : mainState === "waiting" ? "needs you" : "running";

  async function create() {
    setBusy(true); setError("");
    try {
      const created = await authRequest<WorkspaceThread>(`/sessions/${encodeURIComponent(workspaceId)}/threads`, { method: "POST", body: JSON.stringify(form) });
      setCreating(false); setForm({ name: "", instruction: "", agent: form.agent });
      await onChanged();
      onSelect(created.id);
      onNotice(`Session “${created.name}” started on branch ${created.branch}.`);
    } catch (createError) { setError(message(createError)); } finally { setBusy(false); }
  }

  return <section className="workspace-sessions" aria-label="Sessions">
    <div className="ws-column-heading"><h2>Sessions</h2><span>{working > 0 ? `${working} of ${threads.length + 1} working` : `${threads.length + 1} total`}</span></div>
    <div className="workspace-sessions-row" role="tablist" aria-label="Sessions in this workspace">
      <button type="button" role="tab" aria-selected={!active} className={`ws-chip${!active ? " active" : ""}`} onClick={() => onSelect("")}>
        <SmithingMark working={mainState === "working"} heat={heatFor(mainWorkingSince)} sparks={sparksFor(mainOutputRate ?? 0)} fallback={<span className={`status-dot ${!running ? "" : mainState === "waiting" ? "state-needs-you" : "running"}`} />} /><span className="ws-chip-name">Main</span><small className="ws-chip-state">{mainLabel}</small>{mainBranch ? <small className="ws-chip-branch">{mainBranch}</small> : null}
      </button>
      {threads.map((thread) => <button key={thread.id} type="button" role="tab" aria-selected={active === thread.id} className={`ws-chip${active === thread.id ? " active" : ""}`} onClick={() => onSelect(thread.id)} title={`${thread.branch} · ${thread.state === "waiting" ? waitingText(thread.waitingFor) : stateLabel[thread.state || "not-started"]}`}>
        <SmithingMark working={thread.state === "working"} heat={heatFor(thread.workingSince)} sparks={sparksFor(thread.outputRate ?? 0)} fallback={<span className={`status-dot ${thread.state === "waiting" ? "state-needs-you" : thread.state === "idle" ? "running" : ""}`} />} /><span className="ws-chip-name">{thread.name}</span><small className="ws-chip-state">{stateLabel[thread.state || "not-started"]}</small><small className="ws-chip-branch">{thread.branch}</small>
      </button>)}
      {threads.length < limit && <button type="button" className="ws-chip ws-chip-add" disabled={!running} title={running ? "Start another session with its own branch" : "Start the workspace first"} onClick={() => setCreating((open) => !open)}>+ New session</button>}
    </div>
    {creating && <form className="ws-new" onSubmit={(event) => { event.preventDefault(); void create(); }}>
      <input aria-label="Session name" value={form.name} onChange={(event) => setForm({ ...form, name: event.target.value })} placeholder="Name, e.g. fix-preview" autoFocus />
      <input aria-label="First instruction (optional)" className="ws-new-instruction" value={form.instruction} onChange={(event) => setForm({ ...form, instruction: event.target.value })} placeholder="What should the agent do? (optional)" />
      <select aria-label="Agent" value={form.agent} onChange={(event) => setForm({ ...form, agent: event.target.value })}><option value="claude">Claude Code</option><option value="opencode">OpenCode</option><option value="codex">Codex</option><option value="gemini">Gemini CLI</option></select>
      <button type="submit" className="primary" disabled={busy || (!form.name.trim() && !form.instruction.trim())}>{busy ? "Starting…" : "Start"}</button>
      <button type="button" onClick={() => setCreating(false)}>Cancel</button>
    </form>}
    <p className="ws-column-note">Each session has its own working copy and branch. All share this sandbox and its tools.</p>
    {error && <p className="inline-error" role="alert">{error}</p>}
  </section>;
}

// ThreadActions are the actions for a selected non-Main session: merge into
// Main, open or update its pull request, and close it.
export function ThreadActions({ workspaceId, thread, className, onSelect, onChanged, onNotice }: {
  workspaceId: string; thread: WorkspaceThread; className: string;
  onSelect: (threadId: string) => void; onChanged: () => Promise<void>; onNotice: (text: string) => void;
}) {
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  async function run(label: string, action: () => Promise<void>) {
    setBusy(label); setError("");
    try { await action(); await onChanged(); } catch (actionError) { setError(message(actionError)); } finally { setBusy(""); }
  }
  const path = `/sessions/${encodeURIComponent(workspaceId)}/threads/${encodeURIComponent(thread.id)}`;
  return <div className={className}>
    <span className="ws-thread-summary">Branch <code>{thread.branch}</code> · own working copy · shares this sandbox</span>
    {thread.pullRequestUrl && <a href={thread.pullRequestUrl} target="_blank" rel="noreferrer">Pull request ↗</a>}
    <button type="button" disabled={busy !== ""} onClick={() => void run("merge", async () => { await authRequest(`${path}/merge`, { method: "POST" }); onNotice(`Merged ${thread.branch} into Main.`); })}>{busy === "merge" ? "Merging…" : "Merge into Main"}</button>
    <button type="button" disabled={busy !== ""} onClick={() => void run("publish", async () => { const result = await authRequest<{ pullRequestUrl?: string; status: string }>(`${path}/publish`, { method: "POST" }); onNotice(result.pullRequestUrl ? `Published: ${result.pullRequestUrl}` : `Publish: ${result.status}`); })}>{busy === "publish" ? "Publishing…" : thread.pullRequestUrl ? "Update pull request" : "Open pull request"}</button>
    <button type="button" className="danger" disabled={busy !== ""} onClick={() => { if (window.confirm(`Close “${thread.name}”? Its working copy is removed; the branch ${thread.branch} is kept.`)) void run("close", async () => { await authRequest(path, { method: "DELETE" }); onSelect(""); onNotice(`Closed “${thread.name}”. Branch ${thread.branch} is kept.`); }); }}>{busy === "close" ? "Closing…" : "Close"}</button>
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
