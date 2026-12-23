import { useEffect, useLayoutEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import { questionOnScreen } from "./askedQuestion";
import { isSending, onQueueChange, queuedMessage, readQueue, sendQueued, writeQueue, type QueuedMessage } from "./chatQueue";
import { SmithingMark } from "./SmithingMark";
import { builtInCommands, matchingCommands, mergeCommands, slashQuery, type SlashCommand } from "./slashCommands";

// ClaudeChat shows a Claude Code session as a chat. Claude Code keeps running
// in its terminal, so the terminal, Remote Control and the Claude app work as
// before: the conversation comes from the transcript Claude Code writes, and
// messages and prompt answers are typed into the same terminal (see
// internal/server/claude_chat.go). Slash commands work as in the terminal.

export type ChatItem = {
  id: string; role: "user" | "assistant" | "tool" | "result" | "system"; text?: string;
  tool?: string; summary?: string; detail?: string; toolUseId?: string; isError?: boolean; time?: string;
  questions?: AskedQuestion[];
};
type AskedQuestion = { question: string; header?: string; multiSelect?: boolean; options: { label: string; description?: string }[] };
type ChatOption = { key: string; label: string };
export type ChatRead = {
  file?: string; offset: number; start?: number; reset?: boolean; more?: boolean; items: ChatItem[];
  state?: string; waitingFor?: string; screen?: string; options?: ChatOption[];
};
type Turn = { id: string; role: "user" | "assistant"; items: ChatItem[]; time?: string };

const waitingTitles: Record<string, string> = { permission: "Claude needs your permission", question: "Claude has a question", error: "Claude stopped with an error", startup: "Claude Code needs you before it starts" };

// RequestError is an answer that refuses the request; other errors from call
// mean no answer came.
export class RequestError extends Error {
  constructor(message: string, readonly status: number) { super(message); }
}

export async function call<T>(url: string, init?: RequestInit): Promise<T> {
  const response = await fetch(url, { ...init, headers: { "Content-Type": "application/json", ...init?.headers }, signal: init?.signal ?? AbortSignal.timeout(30000) });
  const text = await response.text();
  if (!response.ok) {
    let message = text;
    try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain text */ }
    throw new RequestError(message || `Request failed (${response.status})`, response.status);
  }
  return (text ? JSON.parse(text) : {}) as T;
}

// turnsOf groups the items into your messages and Claude's replies; a tool's
// result is shown with the tool call it answers.
function turnsOf(items: ChatItem[]) {
  const turns: Turn[] = [];
  for (const item of items) {
    if (item.role === "result") continue;
    const role = item.role === "user" ? "user" : "assistant";
    const last = turns[turns.length - 1];
    if (role === "assistant" && last?.role === "assistant") last.items.push(item);
    else turns.push({ id: item.id, role, items: [item], time: item.time });
  }
  return turns;
}

function formatTime(value?: string) {
  if (!value) return "";
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? "" : date.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}

function touchKeyboard() {
  return typeof window !== "undefined" && window.matchMedia("(pointer: coarse)").matches;
}

const markdownLinks = { a: ({ href, children }: { href?: string; children?: ReactNode }) => <a href={href} target="_blank" rel="noreferrer">{children}</a> };

function ToolCall({ item, result, running }: { item: ChatItem; result?: ChatItem; running: boolean }) {
  const status = result ? (result.isError ? "error" : "completed") : running ? "running" : "completed";
  return (
    <details className={`oc-tool ${status}`} open={status === "error" || item.tool === "TodoWrite" || item.tool === "ExitPlanMode"}>
      <summary><span className="oc-tool-name">{item.tool}</span><span className={`oc-tool-status ${status}`}>{item.summary || status}</span></summary>
      {item.detail && (item.tool === "Edit" || item.tool === "MultiEdit"
        ? <pre className="oc-tool-input claude-diff">{item.detail.split("\n").map((line, index) => <span key={index} className={line.startsWith("+ ") ? "add" : line.startsWith("- ") ? "del" : ""}>{line}{"\n"}</span>)}</pre>
        : <pre className="oc-tool-input">{item.detail}</pre>)}
      {result?.text && <pre className="oc-tool-output">{result.text}</pre>}
    </details>
  );
}

// ChatTurns is the conversation itself: your messages, Claude's replies and
// each tool call with its result. A finished run's page shows it read-only.
export function ChatTurns({ items, working, you = "You", foldLong = false }: { items: ChatItem[]; working: boolean; you?: string; foldLong?: boolean }) {
  const turns = useMemo(() => turnsOf(items), [items]);
  const results = useMemo(() => new Map(items.filter((item) => item.role === "result" && item.toolUseId).map((item) => [item.toolUseId!, item])), [items]);
  return <>{turns.map((turn) => (
    <article className={`oc-message ${turn.role}`} key={turn.id}>
      <div className="oc-message-avatar">{turn.role === "user" ? you.slice(0, 1) : "✳"}</div>
      <div className="oc-message-body">
        <div className="oc-message-meta"><strong>{turn.role === "user" ? you : "Claude"}</strong><span>{formatTime(turn.time)}</span></div>
        <div className="oc-message-content">{turn.items.map((item) => item.role === "tool"
          ? <ToolCall key={item.id} item={item} result={item.toolUseId ? results.get(item.toolUseId) : undefined} running={working} />
          : item.role === "system"
            ? <div className="oc-step-mark" key={item.id}>{item.text}</div>
            : <div className="oc-message-text" key={item.id}>{turn.role === "user"
              ? foldLong && (item.text || "").length > 400
                ? <details className="claude-user-folded"><summary>{(item.text || "").split("\n").find((line) => line.trim()) || "Instructions"} <span>Show all</span></summary><p className="claude-user-text">{item.text}</p></details>
                : <p className="claude-user-text">{item.text}</p>
              : <ReactMarkdown remarkPlugins={[remarkGfm]} components={markdownLinks}>{item.text || ""}</ReactMarkdown>}</div>)}
        </div>
      </div>
    </article>
  ))}</>;
}

export function ClaudeChat({ sessionId, thread, autoStart = true, onShowTerminal }: { sessionId: string; thread?: string; autoStart?: boolean; onShowTerminal?: () => void }) {
  const [items, setItems] = useState<ChatItem[]>([]);
  const [read, setRead] = useState<ChatRead | null>(null);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState("");
  const [draft, setDraft] = useState("");
  const [sending, setSending] = useState(false);
  // sendError is kept until dismissed; error is the connection's, which the
  // next successful read clears.
  const [sendError, setSendError] = useState("");
  // Messages written while Claude works wait here and go together when it is
  // done, as Claude Code queues them. "Send now" sends one at once.
  const queueKey = `anvil-claude-queue:${sessionId}:${thread || ""}`;
  const [queued, setQueued] = useState<QueuedMessage[]>(() => readQueue(queueKey));
  const flushing = useRef(false);
  const [flushes, setFlushes] = useState(0);
  // questionStep is how many of an AskUserQuestion call's questions were
  // answered here, for when the screen can't be read.
  const [questionStep, setQuestionStep] = useState({ id: "", step: 0 });
  // The prompt that was just answered stays hidden until the screen changes.
  const [answered, setAnswered] = useState("");
  // Slash command suggestions: the built-ins, plus the sandbox's own commands
  // and skills once they have been listed.
  const [commands, setCommands] = useState<SlashCommand[]>(builtInCommands);
  const [highlighted, setHighlighted] = useState(0);
  const [menuClosedFor, setMenuClosedFor] = useState<string | null>(null);
  const commandsLoaded = useRef(false);
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const position = useRef({ file: "", offset: 0 });
  const seen = useRef(new Set<string>());
  const poke = useRef<() => void>(() => undefined);
  const feedRef = useRef<HTMLDivElement>(null);
  const pinnedToBottom = useRef(true);
  // The chat opens at the end of the conversation; earliest is where in its
  // file the oldest item shown begins, and earlier ones load on request.
  const [earliest, setEarliest] = useState(0);
  const [loadingEarlier, setLoadingEarlier] = useState(false);
  // keepFromBottom holds the scroll position while earlier items are added above.
  const keepFromBottom = useRef<number | null>(null);
  const base = `/sessions/${encodeURIComponent(sessionId)}/agent`;

  // The agent normally starts with the workspace; this covers one that was
  // never opened or stopped with the sandbox.
  useEffect(() => {
    if (!autoStart) return;
    void fetch(`${base}/start`, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(thread ? { thread } : {}) }).catch(() => undefined);
  }, [base, thread, autoStart]);

  useEffect(() => {
    let cancelled = false;
    let timer = 0;
    position.current = { file: "", offset: 0 };
    seen.current = new Set();
    pinnedToBottom.current = true;
    setItems([]); setRead(null); setLoaded(false); setError(""); setEarliest(0);
    const load = async () => {
      window.clearTimeout(timer);
      let delay = 3000;
      try {
        const query = new URLSearchParams();
        if (thread) query.set("thread", thread);
        if (position.current.file) { query.set("file", position.current.file); query.set("offset", String(position.current.offset)); }
        const next = await call<ChatRead>(`${base}/chat?${query}`);
        if (cancelled) return;
        if (next.reset) seen.current = new Set();
        const fresh = next.items.filter((item) => !seen.current.has(item.id));
        fresh.forEach((item) => seen.current.add(item.id));
        if (next.reset) { setItems(fresh); setEarliest(next.start || 0); pinnedToBottom.current = true; }
        else if (fresh.length > 0) setItems((current) => [...current, ...fresh]);
        position.current = { file: next.file || "", offset: next.offset };
        setRead(next); setLoaded(true); setError("");
        delay = next.more ? 0 : next.state === "working" ? 1000 : next.state === "waiting" ? 1500 : 3000;
      } catch (err) {
        if (cancelled) return;
        setLoaded(true);
        setError(err instanceof Error ? err.message : String(err));
        delay = 5000;
      }
      if (document.hidden) delay = Math.max(delay, 8000);
      timer = window.setTimeout(() => void load(), delay);
    };
    poke.current = () => { window.clearTimeout(timer); timer = window.setTimeout(() => void load(), 400); };
    void load();
    const visible = () => { if (!document.hidden) poke.current(); };
    document.addEventListener("visibilitychange", visible);
    return () => { cancelled = true; window.clearTimeout(timer); document.removeEventListener("visibilitychange", visible); };
  }, [base, thread]);

  // Before the browser paints, so the chat never shows its top first.
  useLayoutEffect(() => {
    const feed = feedRef.current;
    if (!feed) return;
    if (keepFromBottom.current !== null) {
      feed.scrollTop = feed.scrollHeight - keepFromBottom.current;
      keepFromBottom.current = null;
    } else if (pinnedToBottom.current) feed.scrollTop = feed.scrollHeight;
  }, [items, read?.screen, read?.state, loaded]);

  async function loadEarlier() {
    const { file, offset } = position.current;
    if (!file || earliest <= 0 || loadingEarlier) return;
    setLoadingEarlier(true);
    try {
      const query = new URLSearchParams({ file, offset: String(offset), before: String(earliest) });
      if (thread) query.set("thread", thread);
      const older = await call<ChatRead>(`${base}/chat?${query}`);
      // A conversation that changed meanwhile is replaced by the next read.
      if (older.file !== position.current.file || (older.start ?? earliest) >= earliest) return;
      const fresh = older.items.filter((item) => !seen.current.has(item.id));
      fresh.forEach((item) => seen.current.add(item.id));
      const feed = feedRef.current;
      if (feed) keepFromBottom.current = feed.scrollHeight - feed.scrollTop;
      setItems((current) => [...fresh, ...current]);
      setEarliest(older.start || 0);
    } catch (err) {
      setSendError(`Could not load earlier messages: ${err instanceof Error ? err.message : String(err)}`);
    } finally {
      setLoadingEarlier(false);
    }
  }

  const query = slashQuery(draft);
  const suggestions = useMemo(() => (query === null ? [] : matchingCommands(commands, query)), [commands, query]);
  const menuOpen = query !== null && query !== menuClosedFor && suggestions.length > 0;
  useEffect(() => setHighlighted(0), [query]);
  useEffect(() => {
    if (query === null || commandsLoaded.current) return;
    commandsLoaded.current = true;
    const params = thread ? `?thread=${encodeURIComponent(thread)}` : "";
    void call<{ commands: SlashCommand[] }>(`${base}/commands${params}`).then((found) => setCommands(mergeCommands(found.commands || []))).catch(() => { commandsLoaded.current = false; });
  }, [query, base, thread]);

  function pick(command: SlashCommand) {
    setDraft("/" + command.name + (command.takesArgument ? " " : ""));
    setMenuClosedFor(null);
    textareaRef.current?.focus();
    if (!command.takesArgument) setMenuClosedFor("/" + command.name);
  }

  const turns = useMemo(() => turnsOf(items), [items]);
  const working = read?.state === "working";
  // The question Claude asks with AskUserQuestion, from the conversation
  // itself, so its choices show even when the screen can't be read.
  const asking = useMemo(() => {
    if (read?.state !== "waiting" || read.waitingFor !== "question") return undefined;
    for (let index = items.length - 1; index >= 0; index--) {
      const item = items[index];
      if (item.role === "tool" && item.tool === "AskUserQuestion") return item.questions?.length && !items.some((other) => other.role === "result" && other.toolUseId === item.toolUseId) ? item : undefined;
    }
    return undefined;
  }, [items, read?.state, read?.waitingFor]);
  const step = !asking?.questions ? 0 : read?.screen ? questionOnScreen(asking.questions, read.screen, read.options || []) : questionStep.id === asking.id ? questionStep.step : 0;
  const question = asking?.questions?.[step];
  const waiting = read?.state === "waiting" && (read.screen ? read.screen !== answered : !!question);
  useEffect(() => { if (read && read.state !== "waiting") setAnswered(""); }, [read]);

  useEffect(() => writeQueue(queueKey, queued), [queued, queueKey]);
  // Also hears of a send that a chat opened before this one started.
  useEffect(() => onQueueChange(queueKey, setQueued), [queueKey]);

  // Once Claude is done, the queued messages go as one, as in Claude Code.
  // One whose send failed waits for the person.
  useEffect(() => {
    const batch = queued.filter((message) => !message.tried);
    if (read?.state !== "idle" || batch.length === 0 || sending || flushing.current || queued.some(isSending)) return;
    flushing.current = true;
    void sendQueued(queueKey, batch, (text) => send({ text })).then(() => {
      // Wait for the next read, which shows Claude working on them.
      window.setTimeout(() => { flushing.current = false; setFlushes((count) => count + 1); }, 4000);
    });
  }, [read?.state, queued, sending, flushes]);

  async function send(body: { text?: string; key?: string }) {
    setSending(true);
    try {
      await call(`${base}/input`, { method: "POST", body: JSON.stringify({ ...body, thread }) });
      pinnedToBottom.current = true;
      poke.current();
      setSendError("");
      return true;
    } catch (err) {
      setSendError(`Not sent: ${err instanceof Error ? err.message : String(err)}`);
      return false;
    } finally {
      setSending(false);
    }
  }

  // submit sends the draft, or queues it while Claude works unless now is set.
  async function submit(event: FormEvent | null, now = false) {
    event?.preventDefault();
    const text = draft.trim();
    if (!text || sending) return;
    if (working && !waiting && !now) {
      setQueued((current) => [...current, queuedMessage(text)]);
      setDraft("");
      return;
    }
    if (await send({ text })) setDraft("");
  }

  async function sendQueuedNow(message: QueuedMessage) {
    if (isSending(message)) return;
    await sendQueued(queueKey, [message], (text) => send({ text }));
  }

  async function answer(key: string) {
    if (await send({ key })) setAnswered(read?.screen || "");
  }

  async function choose(key: string) {
    if (!asking) return;
    if (await send({ key }) && !question?.multiSelect) nextQuestion();
  }

  // Hides the answered question until the screen shows what comes after it.
  function nextQuestion() {
    if (!asking) return;
    setAnswered(read?.screen || "");
    setQuestionStep({ id: asking.id, step: step + 1 });
  }

  function newChat() {
    if (!window.confirm("Start a new conversation with Claude? The current one is kept: type /resume to go back to it.")) return;
    void send({ text: "/clear" });
  }

  const status = waiting ? "Needs you" : working ? "Working" : read?.state === "idle" ? "Ready" : read?.state === "not-started" && !error ? "Not running" : loaded && !error ? "Connected" : error ? "Can't reach the agent" : "Connecting…";

  return (
    <div className="opencode-chat claude-chat">
      <div className="opencode-chat-toolbar">
        <div className="oc-toolbar-left">
          <span className="oc-brand-mark">✳</span>
          <div className="oc-toolbar-title">
            <strong>Claude Code</strong>
            <span className={`oc-connection ${error ? "offline" : "connected"}`}>{working ? <SmithingMark working /> : <i />}{status}</span>
          </div>
        </div>
        <div className="oc-toolbar-controls">
          <button className="oc-new-chat" type="button" onClick={newChat} disabled={sending} title="Clear the conversation (/clear)">＋ New chat</button>
        </div>
      </div>

      {(sendError || error) && <div className="oc-chat-error" role="alert"><span>{sendError || error}</span><button type="button" onClick={() => { setSendError(""); setError(""); }} aria-label="Dismiss error">×</button></div>}

      <div className="oc-chat-feed" ref={feedRef} onScroll={(event) => {
        const target = event.currentTarget;
        pinnedToBottom.current = target.scrollHeight - target.scrollTop - target.clientHeight < 96;
      }}>
        {!loaded && <div className="oc-chat-empty"><span className="loader" /><p>Loading the conversation…</p></div>}
        {loaded && earliest > 0 && <button type="button" className="claude-earlier" disabled={loadingEarlier} onClick={() => void loadEarlier()}>{loadingEarlier ? "Loading earlier messages…" : "Show earlier messages"}</button>}
        {loaded && turns.length === 0 && !waiting && <div className="oc-chat-empty"><span className="oc-empty-spark">✳</span><strong>{read?.file ? "What should Claude work on?" : "Claude Code is starting"}</strong><p>{read?.file ? "Describe a change, ask a question, or type a slash command such as /model." : "The conversation shows up here once Claude Code has started. You can already send a message."}</p></div>}
        <ChatTurns items={items} working={working} />
        {working && !waiting && <div className="oc-step-mark claude-working"><SmithingMark working /> Claude is working…</div>}
        {waiting && question && asking && <div className="oc-permission-card claude-prompt claude-question" role="group" aria-label="Claude has a question">
          <div className="oc-permission-heading"><span className="oc-permission-icon">?</span><div><strong>{question.question}</strong><small>{[question.header, (asking.questions?.length || 0) > 1 ? `Question ${step + 1} of ${asking.questions?.length}` : "", question.multiSelect ? "Pick any" : ""].filter(Boolean).join(" · ")}</small></div></div>
          <div className="claude-question-options">
            {question.options.map((option, index) => <button type="button" key={index} disabled={sending} onClick={() => void choose(String(index + 1))}>
              <strong>{index + 1}. {option.label}</strong>{option.description && <span>{option.description}</span>}
            </button>)}
          </div>
          <div className="oc-permission-actions">
            {question.multiSelect && <button type="button" className="allow-once" disabled={sending} onClick={() => void send({ key: "enter" }).then((sent) => { if (sent) nextQuestion(); })}>Done</button>}
            <button type="button" disabled={sending} onClick={() => void answer("escape")}>Cancel (Esc)</button>
            {onShowTerminal && <button type="button" onClick={onShowTerminal}>Answer in the terminal</button>}
          </div>
        </div>}
        {waiting && !question && read && <div className="oc-permission-card claude-prompt" role="group" aria-label={waitingTitles[read.waitingFor || ""] || "Claude is waiting"}>
          <div className="oc-permission-heading"><span className="oc-permission-icon">!</span><div><strong>{waitingTitles[read.waitingFor || ""] || "Claude is waiting"}</strong><small>From Claude Code's screen</small></div></div>
          <pre className="claude-prompt-screen">{read.screen}</pre>
          <div className="oc-permission-actions">
            {(read.options || []).map((option) => <button type="button" key={option.key} className={option.key === "1" ? "allow-once" : ""} disabled={sending} onClick={() => void answer(option.key)}>{option.label}</button>)}
            <button type="button" disabled={sending} onClick={() => void answer("escape")}>{read.options?.length ? "Cancel (Esc)" : "Esc"}</button>
            {!read.options?.length && <button type="button" disabled={sending} onClick={() => void answer("enter")}>Enter</button>}
            {onShowTerminal && <button type="button" onClick={onShowTerminal}>Answer in the terminal</button>}
          </div>
        </div>}
      </div>

      <form className="oc-composer" onSubmit={(event) => void submit(event)}>
        {queued.length > 0 && <ul className="claude-queue" aria-label="Queued messages">
          {queued.map((message) => <li key={message.id}>
            <span className="claude-queue-label">{isSending(message) ? "Sending…" : message.tried ? "May not have arrived; look above before sending it again" : "Sends when Claude is done"}</span>
            <p>{message.text}</p>
            <button type="button" disabled={sending} onClick={() => void sendQueuedNow(message)}>Send now</button>
            <button type="button" aria-label="Remove queued message" disabled={isSending(message)} onClick={() => setQueued((current) => current.filter((other) => other.id !== message.id))}>×</button>
          </li>)}
        </ul>}
        {menuOpen && <div className="claude-slash-menu" role="listbox" id="claude-slash-menu" aria-label="Slash commands">
          {suggestions.map((command, index) => (
            <button type="button" role="option" aria-selected={index === highlighted} key={command.source + command.name} id={`claude-slash-${index}`}
              className={index === highlighted ? "active" : ""} onMouseEnter={() => setHighlighted(index)} onMouseDown={(event) => event.preventDefault()} onClick={() => pick(command)}>
              <code>/{command.name}</code>
              <span className="claude-slash-description">{command.description || (command.kind === "skill" ? "Skill" : "Custom command")}</span>
              <small>{command.source === "built-in" ? (command.menu ? "menu" : "") : command.kind === "skill" ? `${command.source} skill` : command.source}</small>
            </button>
          ))}
        </div>}
        <textarea ref={textareaRef} rows={1} value={draft} onChange={(event) => setDraft(event.target.value)}
          role="combobox" aria-expanded={menuOpen} aria-controls="claude-slash-menu" aria-activedescendant={menuOpen ? `claude-slash-${highlighted}` : undefined} onKeyDown={(event) => {
          if (menuOpen) {
            if (event.key === "ArrowDown" || event.key === "ArrowUp") {
              event.preventDefault();
              const step = event.key === "ArrowDown" ? 1 : -1;
              setHighlighted((current) => (current + step + suggestions.length) % suggestions.length);
              return;
            }
            if (event.key === "Tab" || (event.key === "Enter" && !event.shiftKey && suggestions[highlighted] && "/" + suggestions[highlighted].name !== draft)) {
              event.preventDefault();
              pick(suggestions[highlighted]);
              return;
            }
            if (event.key === "Escape") {
              event.preventDefault();
              setMenuClosedFor(query);
              return;
            }
          }
          // On phones Return adds a line; the Send button sends. Enter that
          // ends an input method's composition is not a send.
          if (event.key === "Enter" && !event.shiftKey && !event.nativeEvent.isComposing && !touchKeyboard()) {
            event.preventDefault();
            void submit(null, event.ctrlKey || event.metaKey);
          }
        }} placeholder={touchKeyboard() ? "Message Claude…" : "Message Claude, or type a slash command…"} aria-label="Message Claude Code" />
        <div className="oc-composer-footer">
          <div className="oc-composer-settings">
            <button type="button" className="oc-attach-button claude-mode-button" title="Switch Claude's mode, as Shift+Tab does in the terminal (auto, accept edits, plan)" disabled={sending} onClick={() => void send({ key: "shift-tab" })}>⇧⇥</button>
          </div>
          <div className="oc-composer-actions">
            {working && <button type="button" className="oc-stop-button" disabled={sending} onClick={() => void send({ key: "escape" })}>Stop</button>}
            <span className="oc-composer-hint">{touchKeyboard() ? "Return adds a line" : working && !waiting ? "Enter queues until Claude is done · Ctrl+Enter sends now" : "Enter to send · Shift+Enter for newline"}</span>
            {working && !waiting && <button type="button" className="oc-send-now" disabled={!draft.trim() || sending} onClick={() => void submit(null, true)}>Send now</button>}
            <button type="submit" className="oc-send-button" disabled={!draft.trim() || sending}>{sending ? "Sending" : working && !waiting ? "Queue" : "Send"}<span>↑</span></button>
          </div>
        </div>
      </form>
    </div>
  );
}
