import React, { useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import "./styles.css";

type Sandbox = {
  name: string;
  webURL?: string;
  openCodeSessionId?: string;
  shellCommand?: string;
};

type Session = {
  id: string;
  status: string;
  error?: string;
  mode: string;
  agent?: string;
  title?: string;
  repo?: string;
  workspacePath?: string;
  sandbox?: Sandbox;
  publishBranch?: string;
  pullRequestUrl?: string;
  lastPublishedCommit?: string;
  usage?: Usage;
  createdAt?: string;
};

type Usage = {
  cost?: number;
  input?: number;
  output?: number;
  reasoning?: number;
  cacheRead?: number;
  cacheWrite?: number;
};

type Task = {
  id: string;
  status: string;
  error?: string;
  mode?: string;
  createdAt?: string;
};

type PublicConfig = {
  defaultModel: string;
  defaultSmallModel: string;
  defaultTemplate?: string;
  defaultWorkspaceRoot?: string;
  forgejoConfigured: boolean;
};

type RepositoryOption = {
  fullName: string;
  cloneUrl: string;
  htmlUrl?: string;
};

function App() {
  const [sessions, setSessions] = useState<Session[]>([]);
  const [tasks, setTasks] = useState<Task[]>([]);
  const [repositories, setRepositories] = useState<RepositoryOption[]>([]);
  const [config, setConfig] = useState<PublicConfig | null>(null);
  const [selectedSessionIds, setSelectedSessionIds] = useState<string[]>([]);
  const [embeddedSessionId, setEmbeddedSessionId] = useState<string | null>(null);
  const [repo, setRepo] = useState("ssh://git@git.example.com:30222/marco/test-anvil-project-01.git");
  const [manualRepo, setManualRepo] = useState(false);
  const [taskPrompt, setTaskPrompt] = useState("Make a small useful change and run tests.");
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  const [sessionMode, setSessionMode] = useState<"opencode-web" | "terminal">("opencode-web");
  const [sessionAgent, setSessionAgent] = useState("opencode");
  const [terminalInput, setTerminalInput] = useState("");
  const [terminalSocket, setTerminalSocket] = useState<WebSocket | null>(null);
  const [terminalElement, setTerminalElement] = useState<HTMLDivElement | null>(null);
  const terminalRef = useRef<Terminal | null>(null);
  const fitRef = useRef<FitAddon | null>(null);
  const terminalSocketRef = useRef<WebSocket | null>(null);

  useEffect(() => {
    if (!terminalElement || !embeddedSessionId) return;
    const terminal = new Terminal({ convertEol: true, cursorBlink: true, fontSize: 13, theme: { background: "#090b0d", foreground: "#d8f5d0" } });
    const fit = new FitAddon();
    terminal.loadAddon(fit);
    terminal.open(terminalElement);
    fit.fit();
    terminalRef.current = terminal;
    fitRef.current = fit;
    const session = sessions.find((item) => item.id === embeddedSessionId);
    if (session) openTerminal(session, terminal, fit);
    const onResize = () => {
      fit.fit();
      const socket = terminalSocketRef.current;
      if (socket?.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ type: "resize", cols: terminal.cols, rows: terminal.rows }));
    };
    window.addEventListener("resize", onResize);
    return () => {
      window.removeEventListener("resize", onResize);
      terminalSocketRef.current?.close();
      terminalRef.current = null;
      fitRef.current = null;
      terminal.dispose();
    };
  }, [terminalElement, embeddedSessionId]);

  useEffect(() => {
    void refresh();
    const interval = setInterval(() => void refresh(), 4000);
    return () => clearInterval(interval);
  }, []);

  useEffect(() => {
    if (config?.forgejoConfigured) void refreshRepositories();
  }, [config?.forgejoConfigured]);

  async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
    const response = await fetch(path, {
      ...init,
      headers: {
        "Content-Type": "application/json",
        ...(init.headers || {})
      }
    });
    if (!response.ok) throw new Error(await response.text());
    return response.json();
  }

  async function refresh() {
    try {
      const [sessionData, taskData, configData] = await Promise.all([
        request<{ sessions: Session[] }>("/sessions"),
        request<{ tasks: Task[] }>("/tasks"),
        request<PublicConfig>("/config")
      ]);
      setSessions(stableNewestFirst(sessionData.sessions));
      setTasks(stableNewestFirst(taskData.tasks));
      setSelectedSessionIds((ids) => ids.filter((id) => sessionData.sessions.some((session) => session.id === id)));
      setEmbeddedSessionId((id) => id && sessionData.sessions.some((session) => session.id === id) ? id : null);
      setConfig(configData);
    } catch (error) {
      setMessage(error instanceof Error ? error.message : String(error));
    }
  }

  async function refreshRepositories() {
    try {
      const repoData = await request<{ repositories: RepositoryOption[] }>("/repositories");
      setRepositories(repoData.repositories);
      setRepo((current) => current || repoData.repositories[0]?.cloneUrl || "");
    } catch (error) {
      setMessage(error instanceof Error ? `Load repositories failed: ${error.message}` : `Load repositories failed: ${String(error)}`);
    }
  }

  async function createSession() {
    setBusy(true);
    try {
      const agent = sessionMode === "terminal" ? sessionAgent : "opencode";
      await request("/sessions", {
        method: "POST",
        body: JSON.stringify({
          repo,
          mode: sessionMode,
          agent,
          template: config?.defaultTemplate || defaultTemplate(agent),
          workspaceRoot: config?.defaultWorkspaceRoot || "/var/lib/anvil/workspaces",
          keepWorkspace: true,
          model: config?.defaultModel || "opencode/gpt-5.6-luna"
        })
      });
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? `Create session failed: ${error.message}` : `Create session failed: ${String(error)}`);
    } finally {
      setBusy(false);
    }
  }

  async function createTask() {
    setBusy(true);
    try {
      await request("/tasks", {
        method: "POST",
        body: JSON.stringify({
          repo,
          task: taskPrompt,
          model: config?.defaultModel || "opencode/gpt-5.6-luna",
          template: config?.defaultTemplate || "docker/sandbox-templates:opencode",
          workspaceRoot: config?.defaultWorkspaceRoot || "/var/lib/anvil/workspaces",
          validationCommands: ["go test ./..."],
          createPR: true,
          timeout: "30m"
        })
      });
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? `Create task failed: ${error.message}` : `Create task failed: ${String(error)}`);
    } finally {
      setBusy(false);
    }
  }

  async function publishSession(id: string) {
    setBusy(true);
    try {
      const result = await request<{ branch?: string; changedFiles?: number; pullRequestUrl?: string; status: string }>(`/sessions/${id}/publish`, {
        method: "POST",
        body: JSON.stringify({ createPR: true })
      });
      setMessage(result.pullRequestUrl || `Publish status: ${result.status}${result.branch ? ` on ${result.branch}` : ""}${typeof result.changedFiles === "number" ? ` (${result.changedFiles} changed file${result.changedFiles === 1 ? "" : "s"})` : ""}`);
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? `Publish failed: ${error.message}` : `Publish failed: ${String(error)}`);
    } finally {
      setBusy(false);
    }
  }

  async function deleteSession(id: string) {
    if (!confirm("Delete this session, sandbox, and workspace?")) return;
    setBusy(true);
    try {
      await request(`/sessions/${id}`, { method: "DELETE" });
      setSelectedSessionIds((ids) => ids.filter((selectedID) => selectedID !== id));
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? `Delete failed: ${error.message}` : `Delete failed: ${String(error)}`);
    } finally {
      setBusy(false);
    }
  }

  async function restartSession(id: string) {
    setBusy(true);
    try {
      await request(`/sessions/${id}/restart`, { method: "POST" });
      setMessage("Restarting session...");
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? `Restart failed: ${error.message}` : `Restart failed: ${String(error)}`);
    } finally {
      setBusy(false);
    }
  }

  async function stopSession(id: string) {
    if (!confirm("Stop this sandbox? The workspace and session record will be kept.")) return;
    setBusy(true);
    try {
      await request(`/sessions/${id}/stop`, { method: "POST" });
      setMessage("Sandbox stopped. Workspace kept.");
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? `Stop failed: ${error.message}` : `Stop failed: ${String(error)}`);
    } finally {
      setBusy(false);
    }
  }

  async function deleteSelectedSessions() {
    if (selectedSessionIds.length === 0) return;
    if (!confirm(`Delete ${selectedSessionIds.length} selected session(s), sandboxes, and workspaces?`)) return;
    setBusy(true);
    try {
      await Promise.all(selectedSessionIds.map((id) => request(`/sessions/${id}`, { method: "DELETE" })));
      setSelectedSessionIds([]);
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? `Delete selected failed: ${error.message}` : `Delete selected failed: ${String(error)}`);
    } finally {
      setBusy(false);
    }
  }

  function toggleSessionSelected(id: string) {
    setSelectedSessionIds((ids) => ids.includes(id) ? ids.filter((selectedID) => selectedID !== id) : [...ids, id]);
  }

  function toggleAllSessionsSelected(checked: boolean) {
    setSelectedSessionIds(checked ? sessions.map((session) => session.id) : []);
  }

  function sessionUrl(session: Session) {
    return `${window.location.origin}/opencode/${session.id}/`;
  }

  function terminalUrl(session: Session) {
    const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
    return `${protocol}//${window.location.host}/terminal/${session.id}`;
  }

  function defaultTemplate(agent: string) {
    switch (agent) {
      case "claude": return "docker/sandbox-templates:claude-code";
      case "gemini": return "docker/sandbox-templates:gemini";
      default: return "docker/sandbox-templates:opencode";
    }
  }

  function openTerminal(session: Session, terminal?: Terminal, fit?: FitAddon) {
    terminalSocketRef.current?.close();
    const socket = new WebSocket(terminalUrl(session));
    socket.onmessage = (event) => (terminal || terminalRef.current)?.write(String(event.data));
    socket.onopen = () => {
      (fit || fitRef.current)?.fit();
      const currentTerminal = terminal || terminalRef.current;
      if (currentTerminal) socket.send(JSON.stringify({ type: "resize", cols: currentTerminal.cols, rows: currentTerminal.rows }));
    };
    socket.onclose = () => {
      if (terminalSocketRef.current === socket) {
        terminalSocketRef.current = null;
        setTerminalSocket(null);
      }
    };
    terminalSocketRef.current = socket;
    setTerminalSocket(socket);
  }

  function sendTerminalInput() {
    if (!terminalSocket || terminalSocket.readyState !== WebSocket.OPEN || !terminalInput) return;
    terminalSocket.send(JSON.stringify({ type: "input", data: terminalInput + "\n" }));
    setTerminalInput("");
  }

  function repositoryName(repositoryUrl?: string) {
    if (!repositoryUrl) return "";
    return repositories.find((repository) => repository.cloneUrl === repositoryUrl)?.fullName || repositoryUrl;
  }

  function canPublish(session: Session) {
    return ["running", "stopped", "stale"].includes(session.status);
  }

  function canRestart(session: Session) {
    return ["opencode-web", "terminal"].includes(session.mode) && ["stopped", "stale", "failed"].includes(session.status);
  }

  function stableNewestFirst<T extends { id: string; createdAt?: string }>(items: T[]) {
    return [...items].sort((left, right) => {
      const rightTime = right.createdAt ? Date.parse(right.createdAt) : 0;
      const leftTime = left.createdAt ? Date.parse(left.createdAt) : 0;
      if (rightTime !== leftTime) return rightTime - leftTime;
      return right.id.localeCompare(left.id);
    });
  }

  function formatCost(value?: number) {
    if (!value) return "$0.00";
    return value < 0.01 ? `<$0.01` : `$${value.toFixed(2)}`;
  }

  function formatTokens(value?: number) {
    if (!value) return "0";
    if (value >= 1_000_000) return `${(value / 1_000_000).toFixed(1)}M`;
    if (value >= 1_000) return `${(value / 1_000).toFixed(1)}k`;
    return String(value);
  }

  function totalTokens(usage?: Usage) {
    if (!usage) return 0;
    return (usage.input || 0) + (usage.output || 0) + (usage.reasoning || 0) + (usage.cacheRead || 0) + (usage.cacheWrite || 0);
  }

  return (
    <main>
      <header>
        <div>
          <p className="eyebrow">Anvil Runner</p>
          <h1>Ship agent work from your phone.</h1>
        </div>
        <span className={config?.forgejoConfigured ? "pill ok" : "pill warn"}>{config?.forgejoConfigured ? "Forgejo ready" : "Forgejo missing"}</span>
      </header>

      {message && <section className="notice">{message}</section>}

      {(() => {
        const embeddedSession = sessions.find((session) => session.id === embeddedSessionId && (session.sandbox?.webURL || session.mode === "terminal"));
        if (!embeddedSession) return null;
        return (
          <section className="workspace-panel">
            <div className="section-title">
              <div>
                <p className="eyebrow">Live workspace</p>
                 <h2>{embeddedSession.title || (embeddedSession.mode === "terminal" ? "Web terminal" : "OpenCode session")}</h2>
              </div>
              <div className="workspace-actions">
                 {embeddedSession.sandbox?.webURL && <a className="button secondary-button" href={sessionUrl(embeddedSession)} target="_blank" rel="noreferrer">Open in tab</a>}
                <button className="secondary-button" type="button" onClick={() => setEmbeddedSessionId(null)}>Close</button>
              </div>
            </div>
             {embeddedSession.mode === "terminal" ? (
               <div className="terminal">
                 <div className="terminal-screen" ref={setTerminalElement} />
                 <div className="terminal-input"><input autoFocus value={terminalInput} onChange={(event) => setTerminalInput(event.target.value)} onKeyDown={(event) => { if (event.key === "Enter") sendTerminalInput(); }} placeholder="Type a command or harness prompt" /><button type="button" onClick={sendTerminalInput}>Send</button></div>
                 <button className="secondary-button" type="button" onClick={() => openTerminal(embeddedSession)}>Reconnect</button>
               </div>
             ) : <iframe className="opencode-frame" title={`OpenCode session ${embeddedSession.title || embeddedSession.id}`} src={sessionUrl(embeddedSession)} />}
          </section>
        );
      })()}

      <section className="grid">
        <div className="panel">
          <h2>New Web Session</h2>
          <label>Repository</label>
          {!manualRepo && repositories.length > 0 ? (
            <select value={repo} onChange={(event) => setRepo(event.target.value)}>
              {repositories.map((repository) => <option key={repository.cloneUrl} value={repository.cloneUrl}>{repository.fullName}</option>)}
            </select>
          ) : (
            <input value={repo} onChange={(event) => setRepo(event.target.value)} placeholder="ssh://git@.../owner/repo.git" />
          )}
          <button className="secondary-button" type="button" onClick={() => setManualRepo((value) => !value)}>{manualRepo ? "Use repository list" : "Enter URL manually"}</button>
          <label>Session interface</label>
          <select value={sessionMode} onChange={(event) => setSessionMode(event.target.value as "opencode-web" | "terminal")}>
            <option value="opencode-web">OpenCode web UI</option>
            <option value="terminal">Web terminal</option>
          </select>
          <label>Terminal harness</label>
          <select value={sessionAgent} onChange={(event) => setSessionAgent(event.target.value)} disabled={sessionMode !== "terminal"}>
            <option value="opencode">OpenCode</option>
            <option value="claude">Claude Code</option>
            <option value="gemini">Gemini CLI</option>
          </select>
          <button disabled={busy} onClick={() => void createSession()}>Start session</button>
        </div>
        <div className="panel">
          <h2>Automated Task</h2>
          <label>Task</label>
          <textarea value={taskPrompt} onChange={(event) => setTaskPrompt(event.target.value)} />
          <button disabled={busy} onClick={() => void createTask()}>Run and create PR</button>
        </div>
      </section>

      <section>
        <div className="section-title">
          <h2>Sessions</h2>
          <button className="danger-button" disabled={busy || selectedSessionIds.length === 0} onClick={() => void deleteSelectedSessions()}>Delete selected</button>
        </div>
        <div className="table-wrap">
          <table>
            <thead>
              <tr>
                <th><input aria-label="Select all sessions" type="checkbox" checked={sessions.length > 0 && selectedSessionIds.length === sessions.length} onChange={(event) => toggleAllSessionsSelected(event.target.checked)} /></th>
                <th>About</th>
                <th>Mode</th>
                <th>Status</th>
                <th>Repository</th>
                <th>Usage</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {sessions.map((session) => (
                <tr key={session.id}>
                  <td><input aria-label={`Select session ${session.id}`} type="checkbox" checked={selectedSessionIds.includes(session.id)} onChange={() => toggleSessionSelected(session.id)} /></td>
                  <td><strong>{session.title || "No title yet"}</strong><small>{session.id}</small></td>
                  <td><span className="pill">{session.mode}</span></td>
                  <td>
                    <span className="pill">{session.status}</span>
                    {session.publishBranch && <small>{session.publishBranch}</small>}
                    {session.pullRequestUrl && <small><a href={session.pullRequestUrl} target="_blank">Open PR</a></small>}
                    {session.error && <small className="error">{session.error}</small>}
                  </td>
                  <td className="repo-cell">{repositoryName(session.repo)}</td>
                  <td className="usage-cell">
                    {session.usage ? (
                      <>
                        <strong>{formatCost(session.usage.cost)}</strong>
                        <small>{formatTokens(totalTokens(session.usage))} tokens</small>
                        <small>in {formatTokens(session.usage.input)} / out {formatTokens(session.usage.output)}</small>
                      </>
                    ) : <small>Not available</small>}
                  </td>
                  <td>
                    <div className="actions">
                       {(session.sandbox?.webURL || session.mode === "terminal") && <button className="button" type="button" onClick={() => { setEmbeddedSessionId(session.id); if (session.mode === "terminal") openTerminal(session); }}>View</button>}
                      {session.sandbox?.webURL && <a className="button secondary-button" href={sessionUrl(session)} target="_blank" rel="noreferrer">Open</a>}
                      {session.status === "running" && <button className="secondary-button" disabled={busy} onClick={() => void stopSession(session.id)}>Stop</button>}
                      {canRestart(session) && <button disabled={busy} onClick={() => void restartSession(session.id)}>Restart</button>}
                      <button disabled={busy || !canPublish(session)} onClick={() => void publishSession(session.id)}>Publish PR</button>
                      {session.pullRequestUrl && <a className="button secondary-button" href={session.pullRequestUrl} target="_blank">Open PR</a>}
                      <button className="danger-button" disabled={busy} onClick={() => void deleteSession(session.id)}>Delete</button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>

      <section className="tasks-section">
        <h2>Tasks</h2>
        <div className="cards">
          {tasks.map((task) => (
            <article className="card" key={task.id}>
              <div className="row"><strong>{task.id}</strong><span className="pill">{task.status}</span></div>
              {task.error && <p className="error">{task.error}</p>}
            </article>
          ))}
        </div>
      </section>
    </main>
  );
}

createRoot(document.getElementById("root")!).render(<App />);
