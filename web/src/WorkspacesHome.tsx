import { useState } from "react";
import { sleepLabel } from "./WorkspaceSessions";
import { heatFor, SmithingMark, sparksFor } from "./SmithingMark";
import { sessionCount, workingActivity, workspaceState, workspaceStateLabels, type WorkspaceLike, type WorkspaceState } from "./workspaceState";

export type HomeWorkspace = Omit<WorkspaceLike, "threads"> & {
  id: string; title?: string; repo?: string; mode: string; isMain?: boolean; pullRequestUrl?: string; template?: string;
  createdAt?: string; lastActivityAt?: string; threads?: { name: string; state?: string; pullRequestUrl?: string }[];
};

type Filter = "all" | WorkspaceState;
const filters: Filter[] = ["all", "needs-you", "working", "active", "sleeping"];

function ago(value?: string) {
  if (!value || value.startsWith("0001")) return "";
  const minutes = Math.max(0, Math.round((Date.now() - Date.parse(value)) / 60000));
  if (minutes < 1) return "just now";
  if (minutes < 60) return `${minutes} min ago`;
  if (minutes < 60 * 24) return `${Math.round(minutes / 60)} h ago`;
  return new Date(value).toLocaleDateString(undefined, { day: "numeric", month: "short" });
}

// pullRequestLabel shortens a pull request URL to its number, e.g. "#42".
function pullRequestLabel(url: string) {
  const number = url.match(/\/(?:pulls|pull|merge_requests)\/(\d+)/)?.[1];
  return number ? `#${number}` : "Pull request";
}

// WorkspacesHome is the table of all workspaces, shown when none is open.
export function WorkspacesHome({ workspaces, loaded, displayName, repoName, envName, onOpen, onStart, onNew }: {
  workspaces: HomeWorkspace[]; loaded: boolean;
  displayName: (workspace: HomeWorkspace) => string; repoName: (url?: string) => string; envName: (workspace: HomeWorkspace) => string;
  onOpen: (workspace: HomeWorkspace) => void; onStart: (workspace: HomeWorkspace) => void; onNew: () => void;
}) {
  const [filter, setFilter] = useState<Filter>("all");
  const [search, setSearch] = useState("");
  const query = search.trim().toLowerCase();
  const counts = workspaces.reduce<Record<string, number>>((all, workspace) => { const state = workspaceState(workspace); all[state] = (all[state] || 0) + 1; return all; }, {});
  const rows = workspaces
    .filter((workspace) => filter === "all" || workspaceState(workspace) === filter)
    .filter((workspace) => !query || [displayName(workspace), repoName(workspace.repo), workspace.repo, ...(workspace.threads || []).map((thread) => thread.name)].some((value) => value?.toLowerCase().includes(query)));

  return <section className="home-view">
    <div className="home-header">
      <h1>Workspaces</h1>
      <label className="home-search">
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true"><circle cx="11" cy="11" r="7" /><path d="m20 20-3.5-3.5" /></svg>
        <input type="search" aria-label="Search workspaces" value={search} onChange={(event) => setSearch(event.target.value)} placeholder="Search by name, repository or session" />
      </label>
      <button type="button" className="action-button compact" onClick={onNew}>＋ New workspace</button>
    </div>
    <div className="home-filters" role="group" aria-label="Filter by state">
      {filters.map((item) => <button key={item} type="button" aria-pressed={filter === item} className={filter === item ? "active" : ""} onClick={() => setFilter(item)}>
        {item === "all" ? "All" : workspaceStateLabels[item]}<span>{item === "all" ? workspaces.length : counts[item] || 0}</span>
      </button>)}
    </div>
    <div className="home-table-scroll">
      <table className="home-table">
        <thead><tr><th scope="col">Workspace</th><th scope="col">State</th><th scope="col">Sessions</th><th scope="col">Pull requests</th><th scope="col"><span className="sr-only">Action</span></th></tr></thead>
        <tbody>
          {rows.map((workspace) => {
            const state = workspaceState(workspace);
            const threads = workspace.threads || [];
            const working = threads.filter((thread) => thread.state === "working").length + (workspace.agentState === "working" ? 1 : 0);
            const pullRequests = [...new Set([workspace.pullRequestUrl, ...threads.map((thread) => thread.pullRequestUrl)].filter((url): url is string => !!url))];
            const count = sessionCount(workspace);
            const meta = workspace.status === "running" ? [ago(workspace.lastActivityAt) && `active ${ago(workspace.lastActivityAt)}`, sleepLabel(workspace.sleepsAt).toLowerCase()].filter(Boolean).join(" · ")
              : workspace.error || (workspace.sleepReason === "idle" ? `asleep · created ${ago(workspace.createdAt)}` : `${workspace.status} · created ${ago(workspace.createdAt)}`);
            const action = state === "sleeping" ? (workspace.sleepReason === "idle" ? "Wake" : "Start") : state === "needs-you" ? "Check" : "Open";
            const env = envName(workspace);
            return <tr key={workspace.id}>
              <td>
                <button type="button" className="home-name" onClick={() => onOpen(workspace)}>
                  <strong>{workspace.isMain && <svg width="13" height="13" viewBox="0 0 24 24" fill="currentColor" role="img" aria-label="Pinned"><path d="M12 2l3 6 6 .9-4.5 4.2 1 6.4L12 16.8 6.5 19.5l1-6.4L3 8.9 9 8z" /></svg>}{displayName(workspace)}</strong>
                  <small>{[repoName(workspace.repo), env].filter(Boolean).join(" · ") || workspace.mode}</small>
                </button>
              </td>
              <td><span className={`state-pill ${state}`}><SmithingMark working={state === "working"} heat={heatFor(workingActivity(workspace).since)} sparks={sparksFor(workingActivity(workspace).rate)} fallback={<i />} />{workspaceStateLabels[state]}</span></td>
              <td><span className="home-cell"><span>{count} session{count === 1 ? "" : "s"}{working > 0 ? ` · ${working} working` : ""}</span><small>{meta}</small></span></td>
              <td>{pullRequests.length === 0 ? <span className="home-none">—</span> : <span className="home-links">{pullRequests.slice(0, 3).map((url) => <a key={url} href={url} target="_blank" rel="noreferrer">{pullRequestLabel(url)} ↗</a>)}</span>}</td>
              <td className="home-action"><button type="button" className={action === "Open" ? "" : "primary"} onClick={() => action === "Wake" || action === "Start" ? onStart(workspace) : onOpen(workspace)}>{action}</button></td>
            </tr>;
          })}
        </tbody>
      </table>
      {rows.length === 0 && <div className="empty-card">{!loaded ? "Loading workspaces…" : workspaces.length === 0 ? "No workspaces yet. Create one to start." : "No workspace matches."}</div>}
    </div>
    <p className="home-note">Sleeping workspaces keep their files, branch and agent history. Opening one wakes its sandbox in a few seconds.</p>
  </section>;
}
