import React, { useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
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
  repo?: string;
  workspacePath?: string;
  sandbox?: Sandbox;
  createdAt?: string;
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
  defaultTemplate?: string;
  defaultWorkspaceRoot?: string;
  forgejoConfigured: boolean;
};

const apiTokenKey = "anvil.apiToken";

function App() {
  const [token, setToken] = useState(localStorage.getItem(apiTokenKey) || "");
  const [draftToken, setDraftToken] = useState(localStorage.getItem(apiTokenKey) || "");
  const [sessions, setSessions] = useState<Session[]>([]);
  const [tasks, setTasks] = useState<Task[]>([]);
  const [config, setConfig] = useState<PublicConfig | null>(null);
  const [selectedSessionIds, setSelectedSessionIds] = useState<string[]>([]);
  const [repo, setRepo] = useState("ssh://git@git.example.com:30222/marco/test-anvil-project-01.git");
  const [taskPrompt, setTaskPrompt] = useState("Make a small useful change and run tests.");
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");

  useEffect(() => {
    localStorage.setItem(apiTokenKey, token);
  }, [token]);

  useEffect(() => {
    void refresh();
    const interval = setInterval(() => void refresh(), 4000);
    return () => clearInterval(interval);
  }, [token]);

  async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
    const response = await fetch(path, {
      ...init,
      headers: {
        "Content-Type": "application/json",
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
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
      setConfig(configData);
    } catch (error) {
      setMessage(error instanceof Error ? error.message : String(error));
    }
  }

  async function createSession() {
    setBusy(true);
    try {
      await request("/sessions", {
        method: "POST",
        body: JSON.stringify({
          repo,
          mode: "opencode-web",
          template: config?.defaultTemplate || "docker/sandbox-templates:opencode-docker",
          workspaceRoot: config?.defaultWorkspaceRoot || "/var/lib/anvil/workspaces",
          keepWorkspace: true,
          model: config?.defaultModel || "openai/gpt-5.5"
        })
      });
      await refresh();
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
          model: config?.defaultModel || "openai/gpt-5.5",
          template: config?.defaultTemplate || "docker/sandbox-templates:opencode-docker",
          workspaceRoot: config?.defaultWorkspaceRoot || "/var/lib/anvil/workspaces",
          validationCommands: ["go test ./..."],
          createPR: true,
          timeout: "30m"
        })
      });
      await refresh();
    } finally {
      setBusy(false);
    }
  }

  async function publishSession(id: string) {
    setBusy(true);
    try {
      const result = await request<{ pullRequestUrl?: string; status: string }>(`/sessions/${id}/publish`, {
        method: "POST",
        body: JSON.stringify({ createPR: true, validationCommands: ["go test ./..."] })
      });
      setMessage(result.pullRequestUrl || `Publish status: ${result.status}`);
      await refresh();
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
    const id = session.sandbox?.openCodeSessionId;
    if (!id) return session.sandbox?.webURL || "#";
    const origin = window.location.origin;
    const proxyBase = `${origin}/opencode/${session.id}`;
    const encoded = btoa(proxyBase);
    return `${proxyBase}/server/${encoded}/session/${id}`;
  }

  function stableNewestFirst<T extends { id: string; createdAt?: string }>(items: T[]) {
    return [...items].sort((left, right) => {
      const rightTime = right.createdAt ? Date.parse(right.createdAt) : 0;
      const leftTime = left.createdAt ? Date.parse(left.createdAt) : 0;
      if (rightTime !== leftTime) return rightTime - leftTime;
      return right.id.localeCompare(left.id);
    });
  }

  if (!token) {
    return (
      <main className="login-page">
        <section className="login-card">
          <p className="eyebrow">Anvil Runner</p>
          <h1>Unlock your runner.</h1>
          <p>Enter the API token from `ANVIL_API_TOKEN`. It is stored only in this browser.</p>
          <label>API token</label>
          <input value={draftToken} onChange={(event) => setDraftToken(event.target.value)} placeholder="Bearer token" type="password" autoFocus />
          <button onClick={() => setToken(draftToken.trim())} disabled={!draftToken.trim()}>Continue</button>
        </section>
      </main>
    );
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

      <section className="panel token row">
        <div>
          <label>API token</label>
          <p>Stored in this browser. API requests use bearer auth.</p>
        </div>
        <button onClick={() => { localStorage.removeItem(apiTokenKey); setToken(""); setDraftToken(""); }}>Log out</button>
      </section>

      {message && <section className="notice">{message}</section>}

      <section className="grid">
        <div className="panel">
          <h2>New Web Session</h2>
          <label>Repository</label>
          <input value={repo} onChange={(event) => setRepo(event.target.value)} />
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
                <th>Mode</th>
                <th>Status</th>
                <th>Repository</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {sessions.map((session) => (
                <tr key={session.id}>
                  <td><input aria-label={`Select session ${session.id}`} type="checkbox" checked={selectedSessionIds.includes(session.id)} onChange={() => toggleSessionSelected(session.id)} /></td>
                  <td><strong>{session.mode}</strong><small>{session.id}</small></td>
                  <td><span className="pill">{session.status}</span>{session.error && <small className="error">{session.error}</small>}</td>
                  <td className="repo-cell">{session.repo}</td>
                  <td>
                    <div className="actions">
                      {session.sandbox?.openCodeSessionId && <a className="button" href={sessionUrl(session)} target="_blank">Open</a>}
                      <button disabled={busy || session.status !== "running"} onClick={() => void publishSession(session.id)}>Publish PR</button>
                      <button className="danger-button" disabled={busy} onClick={() => void deleteSession(session.id)}>Delete</button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>

      <section>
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
