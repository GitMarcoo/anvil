import { useEffect, useLayoutEffect, useRef, useState, type CSSProperties, type PointerEvent, type ReactNode } from "react";
import type { Terminal } from "@xterm/xterm";
import { sleepLabel } from "./WorkspaceSessions";
import { SparkBurst } from "./SmithingMark";
import { Cubicle, hash, walls } from "./StudioArt";
import { agentsOf, kindLabels, shortRepo, statusText, type Mood, type StudioAgent, type StudioRun, type StudioWorkspace } from "./studioAgents";
import { Lounge, People, useOutings } from "./StudioLounge";
import { usePeopleNames } from "./studioNames";
import { levelFor, noProgress, workedMinutes, xpOf, type Ledger, type Progress } from "./studioProgress";
import { RunConversation } from "./RunConversation";

// --- The agent's screen ----------------------------------------------------

const exitedMarker = "\x1b]777;anvil-exited\x07";
const sizeMarker = /\x1b\]777;anvil-size;(\d+);(\d+)\x07/g;

// WatchScreen shows an agent's terminal live without touching it: it never
// starts the agent, types, or resizes the terminal (see watchTerminal in
// internal/server/terminal.go). The text is scaled to fit, but never below a
// readable size: a wider terminal scrolls sideways instead.
function WatchScreen({ workspaceId, threadId }: { workspaceId: string; threadId?: string }) {
  const elementRef = useRef<HTMLDivElement | null>(null);
  const [status, setStatus] = useState<"connecting" | "live" | "ended" | "lost">("connecting");

  useEffect(() => {
    const element = elementRef.current;
    if (!element) return;
    let disposed = false;
    let terminal: Terminal | undefined;
    let socket: WebSocket | undefined;
    let retry: number | undefined;
    let observer: ResizeObserver | undefined;
    setStatus("connecting");
    void import("@xterm/xterm").then(({ Terminal }) => {
      if (disposed) return;
      const screen = new Terminal({
        cols: 120, rows: 32, convertEol: true, disableStdin: true, cursorBlink: false, scrollback: 2000, fontSize: 12,
        fontFamily: '"JetBrains Mono", "SFMono-Regular", Consolas, "Liberation Mono", monospace',
        theme: { background: "#0b0c0e", foreground: "#e6e7e9", cursor: "#0b0c0e", selectionBackground: "#3a2a1c" }
      });
      terminal = screen;
      screen.open(element);
      const scale = () => {
        if (element.clientWidth === 0) return;
        // A monospace character is about 0.6 of its font size wide.
        const size = (element.clientWidth - 14) / (screen.cols * 0.602);
        screen.options.fontSize = Math.max(12, Math.min(14, Math.floor(size * 4) / 4));
        follow();
      };
      // Keeps the line the agent is at in view when the terminal is taller than
      // the panel, until someone scrolls away from it.
      let followed = 0;
      const follow = () => {
        if (disposed || Math.abs(element.scrollTop - followed) > 4) return;
        const rowHeight = (screen.element?.querySelector(".xterm-screen")?.clientHeight || 0) / screen.rows;
        element.scrollTop = Math.max(0, (screen.buffer.active.cursorY + 4) * rowHeight - element.clientHeight);
        followed = element.scrollTop;
      };
      scale();
      observer = new ResizeObserver(scale);
      observer.observe(element);
      let attempts = 0, ended = false;
      const connect = () => {
        const params = new URLSearchParams({ watch: "true" });
        if (threadId) params.set("thread", threadId);
        const current = new WebSocket(`${window.location.protocol === "https:" ? "wss:" : "ws:"}//${window.location.host}/terminal/${encodeURIComponent(workspaceId)}?${params}`);
        socket = current;
        current.binaryType = "arraybuffer";
        let first = true;
        current.onmessage = (event) => {
          if (disposed) return;
          const data = typeof event.data === "string" ? event.data : new TextDecoder().decode(event.data as ArrayBuffer);
          if (first) { first = false; attempts = 0; screen.reset(); }
          for (const [, cols, rows] of data.matchAll(sizeMarker)) { screen.resize(Number(cols), Number(rows)); scale(); }
          if (data.includes(exitedMarker)) ended = true;
          setStatus(ended ? "ended" : "live");
          screen.write(data, follow);
        };
        current.onclose = () => {
          if (disposed || socket !== current || ended) return;
          if (attempts >= 5) { setStatus("lost"); return; }
          attempts += 1;
          setStatus("connecting");
          retry = window.setTimeout(connect, 1000 * attempts);
        };
      };
      connect();
    });
    return () => {
      disposed = true;
      window.clearTimeout(retry);
      observer?.disconnect();
      socket?.close();
      terminal?.dispose();
    };
  }, [workspaceId, threadId]);

  return <div className="studio-monitor">
    <div className="studio-monitor-bar"><span><i className={status} />{status === "live" ? "Live screen" : status === "connecting" ? "Connecting…" : status === "ended" ? "Agent stopped" : "Connection lost"}</span><small>View only</small></div>
    <div className="studio-monitor-screen" ref={elementRef} />
  </div>;
}

// --- Panel and page --------------------------------------------------------

type StudioActions = {
  displayName: (workspace: StudioWorkspace) => string; repoName: (url?: string) => string;
  canWake: (workspace: StudioWorkspace) => boolean;
  onOpen: (workspace: StudioWorkspace, threadId?: string) => void;
  onWake: (workspace: StudioWorkspace) => Promise<void>;
  onStartAgent: (workspace: StudioWorkspace, threadId?: string) => Promise<void>;
  // onStopAgent ends one agent, onStopWorkspace the whole sandbox.
  onStopAgent: (workspace: StudioWorkspace, threadId?: string) => Promise<void>;
  onStopWorkspace: (workspace: StudioWorkspace) => Promise<void>;
  // onOpenRuns shows scheduled and one-off runs on the Schedules page.
  onOpenRuns: () => void;
  // onOpenReview opens a pull request review's page on one of its runs.
  onOpenReview: (review: string, run: string) => void;
  // renderAgent is the workspace page's own chat or terminal for an agent, to
  // talk to it without leaving the Studio.
  renderAgent: (workspace: StudioWorkspace, threadId: string | undefined, kind: string) => ReactNode;
};

type PanelSize = { width: number; onWidth: (width: number) => void; expanded: boolean; onExpand: (expanded: boolean) => void };

const panelWidthKey = "anvil.studioPanelWidth";
const minWidth = 30, maxWidth = 70, defaultWidth = 45;
const clampWidth = (width: number) => Math.round(Math.max(minWidth, Math.min(maxWidth, width)));
// On narrow windows the panel is a sheet over the lower half of the office
// instead of beside it (the same width as in styles.css).
const isSheet = () => window.matchMedia("(max-width: 1050px)").matches;

// PanelDivider resizes the panel by dragging or with the arrow keys. The width
// is a percentage of the Studio.
function PanelDivider({ width, onWidth }: Pick<PanelSize, "width" | "onWidth">) {
  const stop = (event: PointerEvent<HTMLDivElement>) => {
    if (event.currentTarget.hasPointerCapture(event.pointerId)) event.currentTarget.releasePointerCapture(event.pointerId);
    document.body.classList.remove("resizing-workspace");
  };
  useEffect(() => () => document.body.classList.remove("resizing-workspace"), []);
  return <div className="studio-divider" role="separator" aria-label="Resize agent panel" aria-orientation="vertical" aria-valuemin={minWidth} aria-valuemax={maxWidth} aria-valuenow={width} tabIndex={0}
    onPointerDown={(event) => { event.preventDefault(); event.currentTarget.setPointerCapture(event.pointerId); document.body.classList.add("resizing-workspace"); }}
    onPointerMove={(event) => {
      const bounds = event.currentTarget.closest(".studio-view")?.getBoundingClientRect();
      if (bounds && event.currentTarget.hasPointerCapture(event.pointerId)) onWidth(((bounds.right - event.clientX) / bounds.width) * 100);
    }}
    onPointerUp={stop} onPointerCancel={stop}
    onKeyDown={(event) => {
      const next = { ArrowLeft: width + 2, ArrowRight: width - 2, Home: maxWidth, End: minWidth }[event.key];
      if (next !== undefined) { event.preventDefault(); onWidth(next); }
    }} />;
}

const waitingExplanation: Record<string, string> = {
  permission: "It wants your permission before it goes on.",
  question: "It asked you something and waits for your answer.",
  error: "It stopped because of an error. Its screen shows what went wrong.",
  startup: "It shows a dialog before it starts, such as a warning about its settings or whether to trust the folder. Answer it to let it begin."
};

// runNote explains a scheduled or one-off run. It has no screen to watch, but
// a Claude Code run's conversation is shown.
function runNote(run: StudioRun) {
  const review = run.reviewStep === "fix" ? "It fixes what the reviewer found on the pull request's branch. " : run.reviewStep ? "It reviews the pull request. " : "";
  switch (run.status) {
    case "queued": return `${review}Waiting for its turn: Anvil runs one task at a time.`;
    case "running": return run.agent === "claude" ? `${review}Its conversation below follows along as it works.` : `${run.message || "The agent is working"}. A run works on its own in its own sandbox, so there is no screen to watch; it reports back here when it is done.`;
    case "failed": return run.error || "The run failed.";
    case "cancelled": return "This run was cancelled.";
  }
  if (run.reviewStep) return run.reviewStep === "fix" ? "Finished fixing. The review page shows what it fixed and pushed." : "Finished reviewing. The review page shows what it found.";
  if (run.pullRequestUrl) return `Finished and opened a pull request${run.changedFiles ? ` changing ${run.changedFiles} file${run.changedFiles === 1 ? "" : "s"}` : ""}.`;
  return run.result === "no_changes" ? "Finished without changing anything, so there is no pull request." : run.branch ? `Finished and pushed ${run.branch}.` : "Finished.";
}

function AgentPanel({ agent, person, progress, onClose, width, onWidth, expanded, onExpand, displayName, repoName, canWake, onOpen, onWake, onStartAgent, onStopAgent, onStopWorkspace, onOpenRuns, onOpenReview, renderAgent }: StudioActions & PanelSize & { agent: StudioAgent; person: string; progress: Progress; onClose: () => void }) {
  const { workspace, mood } = agent;
  const xp = xpOf(progress), level = levelFor(xp);
  const count = (items: string[]) => `${items.length} pull request${items.length === 1 ? "" : "s"}`;
  const [busy, setBusy] = useState(false);
  const [stopping, setStopping] = useState<"" | "agent" | "workspace">("");
  const [error, setError] = useState("");
  // Watching is the default, because replying resizes the agent's terminal.
  const [replying, setReplying] = useState(false);
  const headingRef = useRef<HTMLHeadingElement | null>(null);
  useEffect(() => headingRef.current?.focus({ preventScroll: true }), []);
  async function run(action: () => Promise<void>) {
    setBusy(true); setError("");
    try { await action(); } catch (actionError) { setError(actionError instanceof Error ? actionError.message : String(actionError)); } finally { setBusy(false); }
  }
  const explanation: Record<Mood, string> = {
    working: "", idle: agent.reported ? "Done, and ready for its next instruction." : agent.watchable ? "Nothing on its screen for 90 seconds, so it is probably done. This agent doesn't report its state to Anvil: look at its screen to be sure." : "",
    off: "This agent isn't running. Starting it continues its conversation, if it has one.", starting: "The sandbox is starting.",
    sleeping: "The sandbox is off. Files, branch and history are kept.", "needs-you": agent.waitingFor ? waitingExplanation[agent.waitingFor] || waitingExplanation.question : workspace.error || "The sandbox stopped with an error."
  };
  const facts: [string, ReactNode][] = [["Agent", kindLabels[agent.kind] || agent.kind], agent.run ? ["Started by", agent.run.reviewStep ? `Review of pull request #${agent.run.reviewPullRequest}` : agent.run.scheduleId ? `Schedule “${agent.name}”` : "A one-off run"] : ["Workspace", displayName(workspace)]];
  const repo = agent.run ? agent.run.repo : workspace.repo;
  if (repo) facts.push(["Repository", repoName(repo)]);
  if (agent.branch) facts.push(["Branch", <code key="branch">{agent.branch}</code>]);
  if (!agent.run && workspace.status === "running" && sleepLabel(workspace.sleepsAt)) facts.push(["Sandbox", sleepLabel(workspace.sleepsAt)]);
  const note = agent.run ? runNote(agent.run) : explanation[mood];
  const running = !agent.run && (mood === "working" || mood === "idle" || !!agent.waitingFor);
  // OpenCode and Claude Code agents have a chat, which never touches the
  // terminal; the others are watched, and replying opens their terminal.
  const chatting = running && (!agent.watchable || agent.kind === "claude");
  const live = chatting || (running && replying);
  // A Claude Code run's conversation, live while it works (GET /tasks/{id}/chat).
  const conversation = agent.run?.agent === "claude" && agent.run.status !== "queued";
  const review = agent.run?.reviewStep ? agent.run.externalId : undefined;
  return <aside className={`studio-panel${running || conversation ? " has-screen" : ""}${expanded ? " expanded" : ""}`} aria-labelledby="studio-panel-title" onKeyDown={(event) => {
    // In the agent's own terminal or chat, Escape is for the agent.
    if (event.key !== "Escape" || (event.target as Element).closest(".studio-live")) return;
    event.stopPropagation();
    onClose();
  }}>
    {!expanded && <PanelDivider width={width} onWidth={onWidth} />}
    <header>
      <div><h2 id="studio-panel-title" ref={headingRef} tabIndex={-1}>{person}</h2><span className={`studio-status ${mood}`}><i />{statusText(agent)}</span><small className="studio-role">{agent.name}{!agent.run && ` · ${displayName(workspace)}`}</small></div>
      <button type="button" className="studio-expand" aria-pressed={expanded} onClick={() => onExpand(!expanded)}>{expanded ? "Shrink" : "Expand"}</button>
      <button type="button" className="studio-close" aria-label="Close" onClick={onClose}>×</button>
    </header>
    {note && <p className={`studio-explain${mood === "needs-you" ? " alert" : ""}`}>{note}</p>}
    {live ? <div className="studio-live">{renderAgent(workspace, agent.threadId, agent.kind)}</div>
      : running ? <WatchScreen key={agent.key} workspaceId={workspace.id} threadId={agent.threadId} />
      : conversation && agent.run && <div className="studio-live studio-run-log"><RunConversation key={agent.run.id} taskId={agent.run.id} title="Conversation" subtitle={repoName(agent.run.repo)} /></div>}
    {error && <p className="inline-error" role="alert">{error}</p>}
    {agent.run ? <footer>
      {review ? <button type="button" className="primary" onClick={() => onOpenReview(review, agent.run!.id)}>Open review</button>
        : <button type="button" className={agent.run.pullRequestUrl ? "" : "primary"} onClick={onOpenRuns}>See runs in Schedules</button>}
      {agent.pullRequestUrl && <a className="primary" href={agent.pullRequestUrl} target="_blank" rel="noreferrer">Pull request ↗</a>}
    </footer> : <footer>
      {canWake(workspace) && <button type="button" className="primary" disabled={busy} onClick={() => void run(() => onWake(workspace))}>{mood === "sleeping" ? "Wake" : "Restart sandbox"}</button>}
      {mood === "off" && agent.watchable && <button type="button" className="primary" disabled={busy} onClick={() => void run(() => onStartAgent(workspace, agent.threadId))}>{busy ? "Starting…" : "Start agent"}</button>}
      {running && !chatting && <button type="button" className={replying ? "" : "primary"} onClick={() => setReplying(!replying)}>{replying ? "Back to watching" : agent.waitingFor ? "Answer here" : "Reply here"}</button>}
      <button type="button" onClick={() => onOpen(workspace, agent.threadId)}>{mood === "sleeping" && workspace.sleepReason === "idle" ? "Wake and open" : "Open workspace"}</button>
      {agent.pullRequestUrl && <a href={agent.pullRequestUrl} target="_blank" rel="noreferrer">Pull request ↗</a>}
      {running && agent.watchable && <button type="button" className="stop" disabled={busy} title="Ends this agent only. Its conversation and files are kept." onClick={() => {
        if (mood === "working" && !window.confirm(`${person} is working. Stop anyway? What it wrote so far is kept.`)) return;
        setStopping("agent"); void run(() => onStopAgent(workspace, agent.threadId)).finally(() => setStopping(""));
      }}>{stopping === "agent" ? "Stopping…" : "Stop agent"}</button>}
      {workspace.status === "running" && <button type="button" className="stop" disabled={busy} title="Stops the sandbox with all its agents. Files, branch and history are kept." onClick={() => {
        const others = agentsOf(workspace).filter((other) => other.key !== agent.key && (other.mood === "working" || other.mood === "idle" || other.waitingFor)).length;
        if (!window.confirm(`Stop the workspace ${displayName(workspace)}?${others ? ` ${others} other agent${others === 1 ? "" : "s"} in it stop${others === 1 ? "s" : ""} too.` : ""} Files, branch and history are kept.`)) return;
        setStopping("workspace"); void run(() => onStopWorkspace(workspace)).finally(() => setStopping(""));
      }}>{stopping === "workspace" ? "Stopping…" : "Stop workspace"}</button>}
    </footer>}
    <details className="studio-details" key={running || conversation ? "screen" : "facts"} open={!running && !conversation}>
      <summary>Task and details</summary>
      <div>
        {agent.task && <div className="studio-task"><h3>Task</h3><p>{agent.task}</p></div>}
        {mood === "working" && !!agent.helpers?.length && <div className="studio-task"><h3>Helpers</h3><ul className="studio-helper-list">{agent.helpers.map((helper, i) => <li key={i}>{helper}</li>)}</ul></div>}
        <dl>{facts.map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value}</dd></div>)}</dl>
        <div className="studio-level">
          <div><strong>Level {level.level} · {level.title}</strong><span>{xp} / {level.to} XP</span></div>
          <XpBar share={level.share} label={`${xp} of ${level.to} XP`} />
          <small>{workedMinutes(progress)} min at work · {count(progress.opened)} opened · {progress.merged.length} merged</small>
        </div>
      </div>
    </details>
  </aside>;
}

// --- Celebrations ----------------------------------------------------------

// A Cheer is something worth noticing: text floats up from the agent's desk,
// and big ones also get a banner and confetti.
type Cheer = { id: number; key: string; text: string; banner?: string };

// useCheers watches for finished work, pull requests and new levels. What was
// already so when the page opened is not news.
function useCheers(agents: StudioAgent[], people: Record<string, string>, ledger: Ledger, settled: boolean) {
  const [cheers, setCheers] = useState<Cheer[]>([]);
  const seen = useRef<Map<string, { xp: number; opened: number; merged: number; level: number; mood: Mood }>>(new Map());
  const nextId = useRef(0);
  const timers = useRef<number[]>([]);
  useEffect(() => {
    if (!settled) return;
    const found: Cheer[] = [];
    for (const agent of agents) {
      const progress = ledger[agent.key];
      const xp = xpOf(progress || noProgress), { level, title } = levelFor(xp);
      const now = { xp, opened: progress?.opened.length || 0, merged: progress?.merged.length || 0, level, mood: agent.mood };
      const before = seen.current.get(agent.key);
      seen.current.set(agent.key, now);
      if (!before) continue;
      const add = (text: string) => found.push({ id: nextId.current++, key: agent.key, text });
      const gained = `+${xp - before.xp} XP`;
      const news: string[] = [];
      if (now.merged > before.merged) { add(gained); news.push("got a pull request merged"); }
      else if (now.opened > before.opened) { add(gained); news.push("opened a pull request"); }
      else if (before.mood === "working" && agent.mood === "idle" && agent.reported) add("Done!");
      if (level > before.level) { add(`Level ${level}!`); news.push(`reached level ${level} · ${title}`); }
      if (news.length > 0) found[found.length - 1].banner = `${people[agent.key]} ${news.join(" and ")}`;
    }
    if (found.length === 0) return;
    setCheers((current) => [...current, ...found]);
    const ids = new Set(found.map((cheer) => cheer.id));
    timers.current.push(window.setTimeout(() => setCheers((current) => current.filter((cheer) => !ids.has(cheer.id))), 5000));
  }, [agents.map((agent) => `${agent.key}=${agent.mood}`).join("\n"), ledger, settled]);
  useEffect(() => () => timers.current.forEach((timer) => window.clearTimeout(timer)), []);
  return cheers;
}

const confettiColors = ["#f2994a", "#ffd166", "#6fdca6", "#7aa2ff", "#ee6c8a", "#b497ff"];

function Confetti() {
  return <div className="studio-confetti" aria-hidden="true">{Array.from({ length: 70 }, (_, i) => <i key={i} style={{ left: `${(i * 61.8) % 100}%`, background: confettiColors[i % confettiColors.length], animationDelay: `${(i * 47) % 900}ms`, animationDuration: `${1900 + ((i * 131) % 1300)}ms`, "--drift": `${((i * 53) % 120) - 60}px` } as CSSProperties} />)}</div>;
}

function XpBar({ share, label }: { share: number; label: string }) {
  return <span className="studio-xp" role="img" aria-label={label}><i style={{ width: `${Math.round(Math.max(0, Math.min(1, share)) * 100)}%` }} /></span>;
}

// Studio draws every workspace as a room and every agent as someone at a
// cubicle in it. Clicking an agent opens its live screen or chat.
export function Studio({ workspaces, loaded, ledger, settled, visible, onNew, ...actions }: StudioActions & { workspaces: StudioWorkspace[]; loaded: boolean; ledger: Ledger; settled: boolean; visible: boolean; onNew: () => void }) {
  const [selectedKey, setSelectedKey] = useState("");
  const [expanded, setExpanded] = useState(false);
  const [panelWidth, setPanelWidth] = useState(() => {
    try { return clampWidth(Number(window.localStorage.getItem(panelWidthKey)) || defaultWidth); } catch { return defaultWidth; }
  });
  const floorRef = useRef<HTMLDivElement | null>(null);
  // Pinned rooms first, then the oldest, and scheduled runs last. Rooms don't
  // move when an agent gets busy, so people can remember who sits where.
  const rooms = [...workspaces]
    .sort((left, right) => Number(!!left.runs) - Number(!!right.runs) || Number(!!right.isMain) - Number(!!left.isMain) || (left.createdAt || "").localeCompare(right.createdAt || "") || left.id.localeCompare(right.id))
    .map((workspace) => ({ workspace, agents: agentsOf(workspace) }));
  const agents = rooms.flatMap((room) => room.agents);
  const people = usePeopleNames(agents);
  const selected = agents.find((agent) => agent.key === selectedKey);
  const count = (...moods: Mood[]) => agents.filter((agent) => moods.includes(agent.mood)).length;
  const pullRequests = new Set(agents.map((agent) => agent.pullRequestUrl).filter(Boolean)).size;
  const { outings, arrive } = useOutings(agents, visible);
  const cheers = useCheers(agents, people, ledger, settled);
  const banner = [...cheers].reverse().find((cheer) => cheer.banner);
  // The studio's level counts everyone who ever worked here, closed sessions too.
  const studioXp = Object.values(ledger).reduce((sum, progress) => sum + xpOf(progress), 0), studio = levelFor(studioXp, 100);

  const deskOf = (key: string) => [...(floorRef.current?.querySelectorAll<HTMLButtonElement>("[data-agent]") || [])].find((desk) => desk.dataset.agent === key);
  // Opening the panel rearranges the rooms, so bring the desk back into view.
  useLayoutEffect(() => { if (selectedKey) deskOf(selectedKey)?.scrollIntoView({ block: "nearest" }); }, [selectedKey]);

  function close() {
    const key = selectedKey;
    setSelectedKey("");
    setExpanded(false);
    // After the render, because the desks can't be focused behind an expanded panel.
    window.requestAnimationFrame(() => {
      const desk = deskOf(key);
      desk?.focus({ preventScroll: true });
      desk?.scrollIntoView({ block: "nearest" });
    });
  }

  function resizePanel(width: number) {
    const next = clampWidth(width);
    setPanelWidth(next);
    try { window.localStorage.setItem(panelWidthKey, String(next)); } catch { /* The width just isn't remembered. */ }
  }

  return <section className={`studio-view${selected ? " has-panel" : ""}`} style={{ "--studio-panel": `${panelWidth}%` } as CSSProperties}>
    {banner && <Confetti key={`confetti-${banner.id}`} />}
    <div className="studio-banner-place" role="status">{banner && <div key={banner.id} className="studio-banner"><SparkBurst />★ {banner.banner}</div>}</div>
    <div className="studio-main" inert={!!selected && expanded} onPointerDown={(event) => {
      // A sheet closes like a popover, by clicking the office away from any agent.
      if (selected && isSheet() && !(event.target as Element).closest("button, a, input, select, textarea")) { setSelectedKey(""); setExpanded(false); }
    }}>
      <div className="home-header"><h1>Studio</h1><button type="button" className="action-button compact" onClick={onNew}>＋ New workspace</button></div>
      <ul className="studio-score" aria-label="Studio at a glance">
        <li className="level"><strong>Level {studio.level}</strong><XpBar share={studio.share} label={`${studioXp} of ${studio.to} XP`} /><span>{studioXp} XP</span></li>
        <li className="working"><strong>{count("working")}</strong>working</li>
        <li className="needs-you"><strong>{count("needs-you")}</strong>need{count("needs-you") === 1 ? "s" : ""} you</li>
        <li className="idle"><strong>{count("idle")}</strong>idle</li>
        <li className="sleeping"><strong>{count("sleeping")}</strong>sleeping</li>
        <li className="shipped"><strong>{pullRequests}</strong>pull request{pullRequests === 1 ? "" : "s"}</li>
      </ul>
      <div className="studio-floor" ref={floorRef}>
        {rooms.length > 0 && <Lounge outings={outings} visible={visible} />}
        {rooms.map(({ workspace, agents: team }) => {
          const name = workspace.runs ? workspace.title || "Scheduled runs" : actions.displayName(workspace), repo = shortRepo(workspace.repo || "");
          const dark = !["running", "creating", "restoring", "failed", "stale"].includes(workspace.status);
          return <section key={workspace.id} className={`studio-room${dark ? " dark" : ""}`} aria-label={name} style={{ "--desks": Math.min(team.length, 4) } as CSSProperties}>
            <h2 title={name}>{workspace.isMain && <span role="img" aria-label="Pinned">★</span>}<span>{name}</span>{repo && repo !== name && !name.startsWith(`${repo} ·`) && <small>{repo}</small>}</h2>
            <div className="studio-desks">
              {team.map((agent) => { const level = levelFor(xpOf(ledger[agent.key] || noProgress)).level; return <button key={agent.key} type="button" data-agent={agent.key} className={`studio-desk${selectedKey === agent.key ? " selected" : ""}`} aria-pressed={selectedKey === agent.key} aria-label={`${people[agent.key]}, ${agent.name}, ${kindLabels[agent.kind] || agent.kind}, level ${level}, ${statusText(agent)}`} title={[agent.task ? `${agent.name}: ${agent.task}` : agent.name, ...(agent.mood === "working" ? (agent.helpers || []).map((helper) => `· ${helper}`) : [])].join("\n")} onClick={() => setSelectedKey(selectedKey === agent.key ? "" : agent.key)}>
                <Cubicle agent={agent} wall={walls[hash(workspace.id) % walls.length]} away={!!outings[agent.key]} merged={!!agent.pullRequestUrl && !!ledger[agent.key]?.merged.includes(agent.pullRequestUrl)} />
                {agent.mood === "needs-you" && <span className="studio-bubble" aria-hidden="true">!</span>}
                <strong>{people[agent.key]}</strong>
                <small className="studio-role">{agent.name}</small>
                <em className="studio-badge">{level}</em>
                {cheers.filter((cheer) => cheer.key === agent.key).map((cheer, i) => <span key={cheer.id} className="studio-float" style={{ animationDelay: `${i * 350}ms`, marginTop: i * 26 }} aria-hidden="true">{cheer.text}</span>)}
                <span className={`studio-status ${agent.mood}`}><i />{statusText(agent)}</span>
              </button>; })}
            </div>
          </section>;
        })}
        <People agents={agents} people={people} outings={outings} floorRef={floorRef} cheering={new Set(cheers.map((cheer) => cheer.key))} onArrive={arrive} onSelect={setSelectedKey} />
        {rooms.length === 0 && <div className="empty-card">{loaded ? "The studio is empty. Create a workspace to hire your first agent." : "Opening the studio…"}</div>}
      </div>
      {rooms.length > 0 && <p className="home-note">Agents earn 1 XP a minute at work, 100 for opening a pull request and 300 more when it is merged. The cup on a desk is silver until then, and gold after. XP is kept in this browser.</p>}
    </div>
    {selected && <AgentPanel key={selected.key} agent={selected} person={people[selected.key]} progress={ledger[selected.key] || noProgress} onClose={close} width={panelWidth} onWidth={resizePanel} expanded={expanded} onExpand={setExpanded} {...actions} />}
  </section>;
}
