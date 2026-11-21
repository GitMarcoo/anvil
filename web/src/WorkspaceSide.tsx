import { useEffect, useState } from "react";
import { authRequest } from "./Auth";
import { sleepLabel } from "./WorkspaceSessions";
import type { Task } from "./TasksView";

type GitPermissions = { push: boolean; mergeRequests: boolean; comments: boolean; merge: boolean; tags: boolean };
type Connection = { id: string; kind: "model" | "git" | "mcp" | "env"; provider: string; name: string; baseUrl?: string; envName?: string; permissions?: GitPermissions };
type ScheduleSummary = { id: string; name: string; followUp?: string };

const kindLabels = { model: "Model provider", git: "Git host", mcp: "MCP tools", env: "Environment variable" };
const gitAbilities: [keyof GitPermissions, string][] = [["push", "push branches"], ["mergeRequests", "open and update pull requests"], ["comments", "comment"], ["merge", "merge"], ["tags", "push tags"]];

function host(url?: string) {
  try { return url ? new URL(url).host : ""; } catch { return url || ""; }
}

export type SideWorkspace = { id: string; status: string; isMain?: boolean; autoStart?: boolean; workspacePath?: string; sleepsAt?: string; keepAwakeUntil?: string; sleepReason?: string; mode: string; repo?: string };

// WorkspaceSide is the collapsible right column of an open workspace: the
// sandbox, what the agent may do through your connections, what started the
// work, and the workspace's own options.
export function WorkspaceSide({ workspace, branch, tasks, idleTimeoutMinutes, busy, canRestart, onTogglePin, onToggleAutoStart, onConnectIDE, onStop, onRestart, onDelete, onManageConnections, onOpenSchedules, onClose }: {
  workspace: SideWorkspace; branch?: string; tasks: Task[]; idleTimeoutMinutes?: number; busy: boolean; canRestart: boolean;
  onTogglePin: () => void; onToggleAutoStart: () => void; onConnectIDE: () => void; onStop: () => void; onRestart: () => void; onDelete: () => void;
  onManageConnections: () => void; onOpenSchedules: () => void; onClose: () => void;
}) {
  const [connections, setConnections] = useState<Connection[] | null>(null);
  const [schedules, setSchedules] = useState<ScheduleSummary[]>([]);

  useEffect(() => {
    let cancelled = false;
    authRequest<{ connections: Connection[] }>("/me/connections").then((result) => { if (!cancelled) setConnections(result.connections || []); }).catch(() => { if (!cancelled) setConnections([]); });
    authRequest<{ schedules: ScheduleSummary[] }>("/schedules").then((result) => { if (!cancelled) setSchedules(result.schedules || []); }).catch(() => { /* optional */ });
    return () => { cancelled = true; };
  }, [workspace.id]);

  // A task or schedule run that pushed this branch is what started the work.
  const startedBy = branch ? tasks.find((task) => task.branch === branch && (!workspace.repo || task.repo === workspace.repo)) : undefined;
  const schedule = startedBy?.scheduleId ? schedules.find((item) => item.id === startedBy.scheduleId) : undefined;
  const sleeps = sleepLabel(workspace.sleepsAt);
  const keptAwake = workspace.keepAwakeUntil && !workspace.keepAwakeUntil.startsWith("0001") && Date.parse(workspace.keepAwakeUntil) > Date.now();
  const running = workspace.status === "running";

  return <aside className="workspace-side" aria-label="Workspace details">
    <div className="side-head"><strong>Details</strong><button type="button" className="side-close" aria-label="Hide details" title="Hide details" onClick={onClose}>×</button></div>
    <section className="side-section">
      <h2>Sandbox</h2>
      <div className="side-row"><span>State</span><span className={running ? "side-ok" : ""}>{running ? "Running" : workspace.status === "stopped" && workspace.sleepReason === "idle" ? "Sleeping" : workspace.status.charAt(0).toUpperCase() + workspace.status.slice(1)}</span></div>
      {idleTimeoutMinutes ? <div className="side-row"><span>Idle timeout</span><span>{idleTimeoutMinutes} min</span></div> : null}
      {running && <div className="side-row"><span>Sleep</span><span>{keptAwake ? `Kept awake until ${new Date(workspace.keepAwakeUntil!).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}` : sleeps || "Not scheduled"}</span></div>}
      <p className="side-note">Sleeps when nothing is connected and no run is going. Files, branch and history are kept.</p>
      <div className="side-actions">
        {running && <button type="button" className="danger" disabled={busy} onClick={onStop}>Stop</button>}
        {canRestart && <button type="button" disabled={busy} onClick={onRestart}>{workspace.sleepReason === "idle" ? "Wake" : "Restart"}</button>}
      </div>
    </section>
    <section className="side-section">
      <div className="side-section-head"><h2>Connections</h2><button type="button" className="side-link" onClick={onManageConnections}>Manage</button></div>
      {connections === null ? <p className="side-note">Loading…</p> : connections.length === 0 ? <p className="side-note">No connections of your own. Sandboxes use the server’s defaults.</p> : connections.map((connection) => {
        const allowed = connection.permissions ? gitAbilities.filter(([key]) => connection.permissions![key]).map(([, label]) => label) : [];
        const denied = connection.permissions ? gitAbilities.filter(([key]) => !connection.permissions![key]).map(([, label]) => label) : [];
        return <div className="side-connection" key={connection.id}>
          <strong>{connection.name || connection.provider}{connection.baseUrl ? ` · ${host(connection.baseUrl)}` : ""}</strong>
          {connection.kind === "git" && connection.permissions ? <>
            {allowed.length > 0 && <small className="side-ok">✓ {allowed.join(" · ")}</small>}
            {denied.length > 0 && <small className="side-denied">✗ {denied.join(" · ")}</small>}
          </> : <small>{kindLabels[connection.kind]}{connection.envName ? ` · ${connection.envName}` : ""}</small>}
        </div>;
      })}
    </section>
    <section className="side-section">
      <h2>Started by</h2>
      {startedBy ? <>
        <button type="button" className="side-link block" onClick={onOpenSchedules}>{schedule ? `Schedule · ${schedule.name}` : `Task · ${(startedBy.prompt || startedBy.id).split("\n")[0]}`}</button>
        <p className="side-note">{schedule ? (schedule.followUp === "skip" ? "Skips runs while its pull request is open." : schedule.followUp === "fresh" ? "Opens a new pull request each run." : "Follows up on the open pull request instead of starting a new one.") : `Pushed ${startedBy.branch}.`}</p>
      </> : <p className="side-note">You. No task or schedule pushed {branch ? <code>{branch}</code> : "this branch"}.</p>}
    </section>
    <section className="side-section">
      <h2>Workspace</h2>
      <label className="side-toggle"><span>Pin as Main sandbox</span><input type="checkbox" checked={!!workspace.isMain} onChange={onTogglePin} /></label>
      {["opencode-web", "terminal"].includes(workspace.mode) && <label className="side-toggle"><span>Start when Anvil starts</span><input type="checkbox" checked={!!workspace.autoStart} onChange={onToggleAutoStart} /></label>}
      {workspace.workspacePath && <button type="button" className="side-link block" onClick={onConnectIDE}>Connect IDE</button>}
      <button type="button" className="side-delete" disabled={busy} onClick={onDelete}>Delete workspace</button>
    </section>
  </aside>;
}
