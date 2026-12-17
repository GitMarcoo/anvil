import { useEffect, useMemo, useState } from "react";
import { RepositoryPicker, type RepositoryOption } from "./RepositoryPicker";
import { workspaceState, workspaceStateLabels } from "./workspaceState";

// QuickStart is the Start screen: describe a task, pick where and which agent,
// and Anvil starts the sandbox and the agent on the server. It is the first
// screen of the installed app (iPhone Home Screen, Mac Dock), so a new session
// never needs the full dashboard. Claude Code and Codex sessions can then be
// followed in the Claude or ChatGPT app.

export type QuickStartWorkspace = {
  id: string; status: string; mode: string; agent?: string; repo?: string; isMain?: boolean;
  createdAt?: string; lastActivityAt?: string; agentState?: string; error?: string; sleepReason?: string;
  threads?: { id: string; name: string; state?: string }[];
};

type Target = "new" | "existing";
type Agent = "claude" | "codex" | "opencode" | "gemini";

const agents: { id: Agent; label: string; prompt: boolean }[] = [
  { id: "claude", label: "Claude Code", prompt: true },
  { id: "codex", label: "Codex", prompt: true },
  { id: "opencode", label: "OpenCode", prompt: false },
  { id: "gemini", label: "Gemini", prompt: false }
];

type Launch = { key: string; sessionId: string; thread?: string; agent: Agent; label: string; phase: "waking" | "starting" | "error"; error?: string };

type Saved = { target?: Target; repo?: string; workspaceId?: string; agent?: Agent };
const storageKey = "anvil.quickStart.v1";

function readSaved(): Saved {
  try { return JSON.parse(window.localStorage.getItem(storageKey) || "{}") as Saved; } catch { return {}; }
}

function sleep(ms: number) {
  return new Promise((resolve) => window.setTimeout(resolve, ms));
}

// threadName names an extra session started without a task.
function threadName() {
  const now = new Date();
  return `session ${String(now.getHours()).padStart(2, "0")}${String(now.getMinutes()).padStart(2, "0")}${String(now.getSeconds()).padStart(2, "0")}`;
}

export function QuickStart({ workspaces, loaded, repositories, request, templateFor, workspaceRoot, displayName, repoName, onOpen, onChanged }: {
  workspaces: QuickStartWorkspace[];
  loaded: boolean;
  repositories: RepositoryOption[];
  request: <T>(path: string, init?: RequestInit) => Promise<T>;
  templateFor: (agent: string) => string;
  workspaceRoot: string;
  displayName: (workspace: QuickStartWorkspace) => string;
  repoName: (url?: string) => string;
  onOpen: (sessionId: string, thread?: string) => void;
  onChanged: () => void;
}) {
  const saved = useMemo(readSaved, []);
  const [target, setTarget] = useState<Target>(saved.target || "new");
  const [repo, setRepo] = useState(saved.repo || "");
  const [workspaceId, setWorkspaceId] = useState(saved.workspaceId || "");
  const [agent, setAgent] = useState<Agent>(saved.agent || "claude");
  const [task, setTask] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [launches, setLaunches] = useState<Launch[]>([]);

  // Workspaces a session can be added to: ones with a checkout, running first.
  const candidates = useMemo(() => workspaces
    .filter((workspace) => ["running", "stopped", "stale"].includes(workspace.status) && (workspace.mode === "terminal" || workspace.mode === "opencode-web"))
    .sort((left, right) => Number(right.status === "running") - Number(left.status === "running") || Number(!!right.isMain) - Number(!!left.isMain)), [workspaces]);

  useEffect(() => {
    if (!repo && repositories.length > 0) setRepo(repositories[0].cloneUrl);
  }, [repositories, repo]);
  useEffect(() => {
    if (candidates.length > 0 && !candidates.some((workspace) => workspace.id === workspaceId)) setWorkspaceId(candidates[0].id);
  }, [candidates, workspaceId]);
  useEffect(() => {
    try { window.localStorage.setItem(storageKey, JSON.stringify({ target, repo, workspaceId, agent } satisfies Saved)); } catch { /* storage unavailable */ }
  }, [target, repo, workspaceId, agent]);

  const agentInfo = agents.find((item) => item.id === agent)!;
  const canStart = !busy && (target === "new" ? !!repo.trim() : !!workspaceId);

  function updateLaunch(key: string, change: Partial<Launch>) {
    setLaunches((current) => current.map((launch) => launch.key === key ? { ...launch, ...change } : launch));
  }

  async function waitUntilRunning(id: string) {
    for (let attempt = 0; attempt < 90; attempt++) {
      const session = await request<QuickStartWorkspace>(`/sessions/${encodeURIComponent(id)}`);
      if (session.status === "running") return;
      if (session.status === "failed" || session.status === "stale") throw new Error(session.error || "the workspace could not start");
      await sleep(2000);
    }
    throw new Error("the workspace took too long to start");
  }

  async function start() {
    if (!canStart) return;
    setBusy(true);
    setError("");
    const instruction = task.trim();
    const key = `${Date.now()}`;
    try {
      if (target === "new") {
        const created = await request<QuickStartWorkspace>("/sessions", {
          method: "POST",
          body: JSON.stringify({
            repo: repo.trim(), mode: "terminal", agent, template: templateFor(agent), workspaceRoot,
            keepWorkspace: true, isMain: false, autoStart: false, startAgent: true, instruction
          })
        });
        setLaunches((current) => [{ key, sessionId: created.id, agent, label: repoName(repo), phase: "starting" } as Launch, ...current].slice(0, 4));
      } else {
        const workspace = candidates.find((item) => item.id === workspaceId);
        if (!workspace) throw new Error("choose a workspace");
        const label = displayName(workspace);
        setLaunches((current) => [{ key, sessionId: workspace.id, agent, label, phase: workspace.status === "running" ? "starting" : "waking" } as Launch, ...current].slice(0, 4));
        if (workspace.status !== "running") {
          await request(`/sessions/${encodeURIComponent(workspace.id)}/restart`, { method: "POST" });
          await waitUntilRunning(workspace.id);
          updateLaunch(key, { phase: "starting" });
        }
        const thread = await request<{ id: string; name: string }>(`/sessions/${encodeURIComponent(workspace.id)}/threads`, {
          method: "POST",
          body: JSON.stringify({ name: instruction ? "" : threadName(), agent, instruction, start: true })
        });
        updateLaunch(key, { thread: thread.id, label: `${thread.name} · ${label}` });
      }
      setTask("");
      onChanged();
    } catch (failure) {
      const message = failure instanceof Error ? failure.message : String(failure);
      setError(message);
      updateLaunch(key, { phase: "error", error: message });
    } finally {
      setBusy(false);
    }
  }

  function launchStatus(launch: Launch) {
    if (launch.phase === "error") return { text: launch.error || "Could not start", tone: "bad" };
    if (launch.phase === "waking") return { text: "Waking the workspace…", tone: "busy" };
    const workspace = workspaces.find((item) => item.id === launch.sessionId);
    if (!workspace || workspace.status === "creating" || workspace.status === "restoring") return { text: "Creating the sandbox…", tone: "busy" };
    if (workspace.status === "failed" || workspace.status === "stale") return { text: workspace.error || "The sandbox could not start", tone: "bad" };
    const state = launch.thread ? workspace.threads?.find((thread) => thread.id === launch.thread)?.state : workspace.agentState;
    if (state === "working") return { text: "Agent is working", tone: "good" };
    if (state === "waiting") return { text: "Agent needs you", tone: "busy" };
    if (state === "idle") return { text: "Agent is ready", tone: "good" };
    return { text: "Starting the agent…", tone: "busy" };
  }

  const recent = useMemo(() => [...workspaces]
    .filter((workspace) => workspace.status !== "deleted")
    .sort((left, right) => Date.parse(right.lastActivityAt || right.createdAt || "") - Date.parse(left.lastActivityAt || left.createdAt || "") || 0)
    .slice(0, 8), [workspaces]);

  return (
    <section className="quick-start" aria-labelledby="quick-start-title">
      <header className="qs-hero">
        <h1 id="quick-start-title">What should Anvil work on?</h1>
        <p>Starts a sandbox and an agent on your server. Follow it here, or in the Claude or ChatGPT app.</p>
      </header>

      <form className="qs-composer" onSubmit={(event) => { event.preventDefault(); void start(); }}>
        <label className="sr-only" htmlFor="qs-task">Task</label>
        <textarea id="qs-task" value={task} rows={4} onChange={(event) => setTask(event.target.value)}
          onKeyDown={(event) => { if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) { event.preventDefault(); void start(); } }}
          placeholder={agentInfo.prompt ? "Describe the task, or leave empty to start a blank session" : `${agentInfo.label} starts without a task; type it in the session`}
          disabled={!agentInfo.prompt} />
        <div className="qs-segment" role="radiogroup" aria-label="Where">
          <button type="button" role="radio" aria-checked={target === "new"} className={target === "new" ? "selected" : ""} onClick={() => setTarget("new")}>New<span className="qs-narrow-hide"> workspace</span></button>
          <button type="button" role="radio" aria-checked={target === "existing"} className={target === "existing" ? "selected" : ""} disabled={candidates.length === 0} onClick={() => setTarget("existing")}>Existing<span className="qs-narrow-hide"> workspace</span></button>
        </div>

        {target === "new" ? (
          <div className="qs-field">
            <label htmlFor="qs-repo">Repository</label>
            {repositories.length > 0
              ? <RepositoryPicker id="qs-repo" repositories={repositories} value={repo} onChange={setRepo} />
              : <input id="qs-repo" value={repo} onChange={(event) => setRepo(event.target.value)} placeholder="ssh://git@host/owner/repo.git" autoCapitalize="off" autoCorrect="off" spellCheck={false} />}
          </div>
        ) : (
          <div className="qs-field">
            <label htmlFor="qs-workspace">Workspace</label>
            <select id="qs-workspace" value={workspaceId} onChange={(event) => setWorkspaceId(event.target.value)}>
              {candidates.map((workspace) => <option key={workspace.id} value={workspace.id}>{displayName(workspace)}{workspace.repo ? ` · ${repoName(workspace.repo)}` : ""}{workspace.status !== "running" ? " (wakes it)" : ""}</option>)}
            </select>
            <small>Adds a session on its own branch to this workspace. No new sandbox needed.</small>
          </div>
        )}

        <div className="qs-agents" role="radiogroup" aria-label="Agent">
          {agents.map((item) => (
            <button key={item.id} type="button" role="radio" aria-checked={agent === item.id} className={agent === item.id ? "selected" : ""} onClick={() => setAgent(item.id)}>{item.id === "claude" ? <>Claude<span className="qs-long"> Code</span></> : item.label}</button>
          ))}
        </div>
        {agent === "claude" && <small className="qs-hint">The session appears in the Claude app under Code once the agent is ready.</small>}
        {agent === "codex" && <small className="qs-hint">To continue in the ChatGPT app, open the session and press Pair phone.</small>}

        {error && <p className="qs-error" role="alert">{error}</p>}
        <button className="qs-start" type="submit" disabled={!canStart}>{busy ? "Starting…" : "Start"}<span aria-hidden="true">↑</span></button>
      </form>

      {launches.length > 0 && (
        <section className="qs-launches" aria-label="Just started">
          {launches.map((launch) => {
            const status = launchStatus(launch);
            return (
              <article key={launch.key} className={`qs-launch ${status.tone}`}>
                <span className="qs-dot" aria-hidden="true" />
                <div><strong>{launch.label}</strong><small role="status">{status.text}</small></div>
                {launch.phase !== "error" && <button type="button" onClick={() => onOpen(launch.sessionId, launch.thread)}>Open</button>}
              </article>
            );
          })}
        </section>
      )}

      <section className="qs-recent" aria-labelledby="qs-recent-title">
        <h2 id="qs-recent-title">Recent</h2>
        {!loaded ? <p className="qs-empty">Loading…</p> : recent.length === 0 ? <p className="qs-empty">No workspaces yet. Start one above.</p> : (
          <ul>
            {recent.map((workspace) => {
              const state = workspaceState(workspace);
              return (
                <li key={workspace.id}>
                  <button type="button" onClick={() => onOpen(workspace.id)}>
                    <span className={`qs-state ${state}`} aria-hidden="true" />
                    <span className="qs-recent-name"><strong>{displayName(workspace)}</strong><small>{[repoName(workspace.repo), workspace.threads?.length ? `${workspace.threads.length + 1} sessions` : ""].filter(Boolean).join(" · ")}</small></span>
                    <span className="qs-recent-state">{workspaceStateLabels[state]}</span>
                  </button>
                </li>
              );
            })}
          </ul>
        )}
      </section>
    </section>
  );
}
