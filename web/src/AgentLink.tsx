import { useEffect, useState } from "react";
import { CodexRemote } from "./CodexRemote";

type AgentLinkInfo = { agent: string; name?: string; url?: string; listUrl?: string };

export type AgentView = "chat" | "app" | "terminal";

const viewKey = "anvil.agentView.v1";

// The dashboard shows Claude Code sessions as a chat and Codex sessions as a
// link to their own app by default; the terminal stays one tap away (for
// /login, for example).
export function storedAgentView(): AgentView {
  try {
    const stored = localStorage.getItem(viewKey);
    return stored === "terminal" || stored === "app" ? stored : "chat";
  } catch { return "chat"; }
}

// viewFor is the view an agent gets: only Claude Code has the chat.
export function viewFor(view: AgentView, agent: string): AgentView {
  return view === "chat" && agent !== "claude" ? "app" : view;
}

export function storeAgentView(view: AgentView) {
  try { localStorage.setItem(viewKey, view); } catch { /* private mode */ }
}

export function AgentViewToggle({ view, onChange, chat = false }: { view: AgentView; onChange: (view: AgentView) => void; chat?: boolean }) {
  return (
    <div className="agent-view-toggle" role="group" aria-label="Show this session as">
      {chat && <button type="button" aria-pressed={view === "chat"} onClick={() => onChange("chat")}>Chat</button>}
      <button type="button" aria-pressed={view === "app"} onClick={() => onChange("app")}>App</button>
      <button type="button" aria-pressed={view === "terminal"} onClick={() => onChange("terminal")}>Terminal</button>
    </div>
  );
}

async function fetchLink(sessionId: string, thread?: string): Promise<AgentLinkInfo> {
  const query = thread ? `?thread=${encodeURIComponent(thread)}` : "";
  const response = await fetch(`/sessions/${encodeURIComponent(sessionId)}/agent/link${query}`, { signal: AbortSignal.timeout(30000) });
  const text = await response.text();
  if (!response.ok) {
    let message = text;
    try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain text */ }
    throw new Error(message || `Request failed (${response.status})`);
  }
  return JSON.parse(text) as AgentLinkInfo;
}

// AgentLink makes sure the session's agent is running in its sandbox and links
// to where it is continued: the Claude app (Remote Control) or the ChatGPT app.
export function AgentLink({ sessionId, thread, agent, onShowTerminal, onRestarted }: { sessionId: string; thread?: string; agent: "claude" | "codex"; onShowTerminal: () => void; onRestarted: () => void }) {
  const [link, setLink] = useState<AgentLinkInfo | null>(null);
  const [error, setError] = useState("");
  const [copied, setCopied] = useState(false);

  // The agent normally starts with the workspace; this covers sessions whose
  // agent was never opened, or that stopped with the sandbox.
  useEffect(() => {
    void fetch(`/sessions/${encodeURIComponent(sessionId)}/agent/start`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(thread ? { thread } : {}) }).catch(() => undefined);
  }, [sessionId, thread]);

  // Claude Code shows the session's own link once Remote Control connects; until
  // then the button opens the app's session list.
  useEffect(() => {
    if (agent !== "claude") return;
    let cancelled = false;
    let tries = 0;
    let timer = 0;
    const load = () => {
      tries += 1;
      fetchLink(sessionId, thread).then((next) => {
        if (cancelled) return;
        setLink(next); setError("");
        if (!next.url && tries < 24) timer = window.setTimeout(load, 5000);
      }).catch((reason: unknown) => {
        if (cancelled) return;
        setError(reason instanceof Error ? reason.message : String(reason));
        if (tries < 24) timer = window.setTimeout(load, 5000);
      });
    };
    load();
    return () => { cancelled = true; window.clearTimeout(timer); };
  }, [agent, sessionId, thread]);

  async function copy(url: string) {
    try { await navigator.clipboard.writeText(url); setCopied(true); window.setTimeout(() => setCopied(false), 1500); } catch { /* clipboard blocked */ }
  }

  if (agent === "codex") {
    return (
      <div className="agent-link">
        <span className="agent-link-mark" aria-hidden="true">↗</span>
        <h3>Continue in the ChatGPT app</h3>
        <p>Codex runs in this workspace’s sandbox. Sign in with ChatGPT once, then pair the ChatGPT app and open <strong>Codex → Remote</strong> on your phone.</p>
        <div className="agent-link-actions codex"><CodexRemote sessionId={sessionId} thread={thread} onRestarted={onRestarted} /></div>
        <button className="agent-link-secondary" type="button" onClick={onShowTerminal}>Show terminal</button>
      </div>
    );
  }

  const target = link?.url || link?.listUrl || "https://claude.ai/code";
  return (
    <div className="agent-link">
      <span className="agent-link-mark" aria-hidden="true">↗</span>
      <h3>Continue in the Claude app</h3>
      <p>Claude Code runs in this workspace’s sandbox. Chat with it in the Claude app under <strong>Code</strong>{link?.name ? <>, where it’s called <strong>{link.name}</strong></> : null}.</p>
      <div className="agent-link-actions">
        <a className="agent-link-open" href={target} target="_blank" rel="noreferrer">{link?.url ? "Open in Claude app" : "Open Claude sessions"}</a>
        {link?.url && <button className="toolbar-button" type="button" onClick={() => void copy(link.url!)}>{copied ? "Copied" : "Copy link"}</button>}
      </div>
      {link && !link.url && <small className="agent-link-note">The direct link shows up once Remote Control connects. Until then, find the session by name in the list.</small>}
      {error && <small className="agent-link-note error">{error}</small>}
      <small className="agent-link-note">Remote Control needs Claude Code signed in with a Claude account (Pro, Max, Team or Enterprise), not an API key. To sign in, open the terminal and run <code>/login</code> once.</small>
      <button className="agent-link-secondary" type="button" onClick={onShowTerminal}>Show terminal</button>
    </div>
  );
}
