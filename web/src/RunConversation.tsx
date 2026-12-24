import { useEffect, useRef, useState } from "react";
import { call, ChatTurns, RequestError, type ChatItem, type ChatRead } from "./ClaudeChat";
import { SmithingMark } from "./SmithingMark";

// RunConversation shows what a task run's Claude Code did, read-only: live
// from its sandbox while it works, then from the copy Anvil kept when it ended
// (GET /tasks/{id}/chat, internal/server/task_chat.go).

export function RunConversation({ taskId, title, subtitle, onClose }: { taskId: string; title: string; subtitle?: string; onClose?: () => void }) {
  const [items, setItems] = useState<ChatItem[]>([]);
  const [working, setWorking] = useState(false);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState("");
  // retrying is set while a failed read is tried again.
  const [retrying, setRetrying] = useState(false);
  const position = useRef({ file: "", offset: 0 });
  const seen = useRef(new Set<string>());
  const feedRef = useRef<HTMLDivElement>(null);
  const pinnedToBottom = useRef(true);

  useEffect(() => {
    let cancelled = false;
    let timer = 0;
    position.current = { file: "", offset: 0 };
    seen.current = new Set();
    pinnedToBottom.current = true;
    setItems([]); setWorking(false); setLoaded(false); setError(""); setRetrying(false);
    const load = async () => {
      let delay = 0;
      try {
        const query = new URLSearchParams();
        if (position.current.file) { query.set("file", position.current.file); query.set("offset", String(position.current.offset)); }
        const next = await call<ChatRead>(`/tasks/${encodeURIComponent(taskId)}/chat?${query}`);
        if (cancelled) return;
        if (next.reset) seen.current = new Set();
        const fresh = next.items.filter((item) => !seen.current.has(item.id));
        fresh.forEach((item) => seen.current.add(item.id));
        if (next.reset) setItems(fresh);
        else if (fresh.length > 0) setItems((current) => [...current, ...fresh]);
        position.current = { file: next.file || "", offset: next.offset };
        setWorking(next.state === "working"); setLoaded(true); setError(""); setRetrying(false);
        // A finished run is read once; a working one is followed.
        delay = next.more ? 0 : next.state === "working" ? 1500 : -1;
      } catch (err) {
        if (cancelled) return;
        setLoaded(true);
        setError(err instanceof Error ? err.message : String(err));
        // An answer such as "kept no conversation" is final; a lost connection
        // or a server error isn't.
        const final = err instanceof RequestError && err.status < 500;
        setRetrying(!final);
        delay = final ? -1 : 5000;
      }
      if (delay >= 0) timer = window.setTimeout(() => void load(), document.hidden ? Math.max(delay, 8000) : delay);
    };
    void load();
    return () => { cancelled = true; window.clearTimeout(timer); };
  }, [taskId]);

  useEffect(() => {
    const feed = feedRef.current;
    if (feed && pinnedToBottom.current) feed.scrollTop = feed.scrollHeight;
  }, [items, working]);

  return (
    <div className="opencode-chat claude-chat run-conversation">
      <div className="opencode-chat-toolbar">
        <div className="oc-toolbar-left">
          <span className="oc-brand-mark">✳</span>
          <div className="oc-toolbar-title">
            <strong>{title}</strong>
            <span className={`oc-connection ${error ? "offline" : "connected"}`}>{working ? <SmithingMark working /> : <i />}{error ? retrying ? "Reconnecting…" : "Not available" : working ? "Working now" : loaded ? `${items.filter((item) => item.role === "tool").length} tool calls${subtitle ? ` · ${subtitle}` : ""}` : "Loading…"}</span>
          </div>
        </div>
        {onClose && <div className="oc-toolbar-controls"><button type="button" className="oc-new-chat" onClick={onClose} aria-label="Close the agent session">Close</button></div>}
      </div>
      <div className="oc-chat-feed" ref={feedRef} onScroll={(event) => {
        const target = event.currentTarget;
        pinnedToBottom.current = target.scrollHeight - target.scrollTop - target.clientHeight < 96;
      }}>
        {!loaded && <div className="oc-chat-empty"><span className="loader" /><p>Loading the agent's session…</p></div>}
        {loaded && error && items.length === 0 && <div className="oc-chat-empty"><span className="oc-empty-spark">✳</span><strong>{retrying ? "Can't load the session yet" : "No session to show"}</strong><p>{error === "this run kept no conversation" ? "This run ended before Anvil kept agent sessions, or its agent wrote none." : error}</p></div>}
        {loaded && !error && items.length === 0 && <div className="oc-chat-empty"><span className="oc-empty-spark">✳</span><strong>{working ? "The agent is starting" : "Nothing in this session"}</strong>{working && <p>Its conversation shows up here as it works.</p>}</div>}
        <ChatTurns items={items} working={working} you="Anvil" foldLong />
        {working && items.length > 0 && <div className="oc-step-mark claude-working"><SmithingMark working /> Claude is working…</div>}
      </div>
    </div>
  );
}
