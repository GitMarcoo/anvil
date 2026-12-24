import React, { useCallback, useEffect, useRef, useState } from "react";
import { createRoot } from "react-dom/client";
import type { Terminal } from "@xterm/xterm";
import "@xterm/xterm/css/xterm.css";
import { ApiClient } from "./ApiClient";
import { groupModelOptions, type ModelOption } from "./modelOptions";
import { OpenCodeChat } from "./OpenCodeChat";
import { SystemView } from "./SystemView";
import { SettingsView } from "./SettingsView";
import { updateRequest } from "./UpdatesPanel";
import { TasksView, type Task } from "./TasksView";
import { PullRequestReviews } from "./PullRequestReviews";
import { AuthGate, type User } from "./Auth";
import { SetupChecklist } from "./Onboarding";
import { ThreadActions, WorkspaceSessions, sleepLabel, useWorkspaceThreads } from "./WorkspaceSessions";
import { EnvironmentsPanel, environmentPrefillKey } from "./Environments";
import { WorkspacesHome } from "./WorkspacesHome";
import { Studio } from "./Studio";
import { reviewRoom, scheduledRoom } from "./studioAgents";
import { useStudioProgress } from "./studioProgress";
import { QuickStart } from "./QuickStart";
import { WorkspaceSide } from "./WorkspaceSide";
import { waitingText, workingActivity, workspaceHint, workspaceState } from "./workspaceState";
import { heatFor, SmithingMark, SparkBurst, sparksFor, useWorkingTab } from "./SmithingMark";
import { announceFinish, FinishToasts, playFinishSound, type Finish } from "./FinishAlerts";
import { loadWorkspaceTemplates, startChoiceFor, type WorkspaceTemplate } from "./WorkspaceTemplates";
import { memorableName, sessionDisplayName } from "./sessionNames";
import { CodexRemote } from "./CodexRemote";
import { AgentLink, AgentViewToggle, storeAgentView, storedAgentView, viewFor, type AgentView } from "./AgentLink";
import { ClaudeChat } from "./ClaudeChat";
import { RepositoryPicker, type RepositoryOption, type RepositoryWarning } from "./RepositoryPicker";
import { NoteTaker, type NoteTarget } from "./NoteTaker";
import { NotesView } from "./NotesView";
import { installErrorRecorder } from "./noteCapture";
import "./styles.css";

installErrorRecorder(window);

type Sandbox = {
  name: string;
  webURL?: string;
  openCodeSessionId?: string;
  shellCommand?: string;
  publishedPorts?: string[];
};

type Session = {
  id: string;
  status: string;
  error?: string;
  mode: string;
  agent?: string;
  model?: string;
  debugEnabled?: boolean;
  ideAccessUser?: string;
  isMain?: boolean;
  autoStart?: boolean;
  title?: string;
  repo?: string;
  workspacePath?: string;
  sandbox?: Sandbox;
  publishBranch?: string;
  pullRequestUrl?: string;
  lastPublishedCommit?: string;
  usage?: Usage;
  createdAt?: string;
  sleepReason?: string;
  keepAwakeUntil?: string;
  sleepsAt?: string;
  lastActivityAt?: string;
  template?: string;
  agentState?: string;
  agentWaitingFor?: string;
  agentStateReported?: boolean;
  agentWorkingSince?: string;
  agentOutputRate?: number;
  threads?: { id: string; name: string; branch: string; agent?: string; instruction?: string; state?: string; waitingFor?: string; stateReported?: boolean; workingSince?: string; outputRate?: number; pullRequestUrl?: string }[];
};

type Usage = {
  cost?: number;
  input?: number;
  output?: number;
  reasoning?: number;
  cacheRead?: number;
  cacheWrite?: number;
};


type TaskEvent = { taskId: string; type: string; status: string; phase?: string; message?: string; error?: string };

type ReviewData = {
  branch: { modifiedTracked: string[]; addedUntracked: string[]; deleted: string[]; renamed: { from: string; to: string }[]; diffStat: string };
  diff: string;
};

type GitBranch = {
  name: string;
  remote?: boolean;
  current?: boolean;
};

type GitBranchState = {
  current: string;
  default: string;
  branches: GitBranch[];
};

type PublicConfig = {
  defaultModel: string;
  defaultSmallModel: string;
  defaultTemplate?: string;
  defaultWorkspaceRoot?: string;
  ideAccessUser?: string;
  ideAccessEnabled?: boolean;
  forgejoConfigured: boolean;
  forgejoUrl?: string;
  idleTimeoutMinutes?: number;
};

type View = "start" | "workspace" | "home" | "studio" | "tasks" | "reviews" | "notes" | "environments" | "system" | "settings";
type WorkspaceTab = "agent" | "preview" | "terminal" | "api" | "editor" | "review";
// "tabs" shows one panel at a time under the header's tab row; "split" keeps
// the agent on the left and the tools on the right.
type WorkspaceLayout = "tabs" | "split";
const views: View[] = ["start", "workspace", "home", "studio", "tasks", "reviews", "notes", "environments", "system", "settings"];

// installedApp is true when Anvil runs from the iPhone Home Screen or as a Mac
// or desktop app, where it opens on the Start screen.
function installedApp() {
  try {
    return window.matchMedia("(display-mode: standalone)").matches || (navigator as Navigator & { standalone?: boolean }).standalone === true;
  } catch { return false; }
}

const previewCandidates = [5173, 3000, 4173, 8080, 8000];
const modelOptionsStorageKey = "anvil.connectedModelOptions.v1";

type BrowserCache<T> = { cachedAt: number; value: T };

// Polling a hidden tab (often a phone left open) keeps git and sbx busy on the
// host for nothing, so polls pause while the page is hidden and resume on return.
function usePageVisible() {
  const [visible, setVisible] = useState(() => !document.hidden);
  useEffect(() => {
    const sync = () => setVisible(!document.hidden);
    // Some browsers (embedded views, restored mobile tabs) start a page hidden
    // and never fire visibilitychange when it is shown, which would leave every
    // poll paused. Also sync on focus and pageshow, and re-check periodically.
    document.addEventListener("visibilitychange", sync);
    window.addEventListener("focus", sync);
    window.addEventListener("pageshow", sync);
    const timer = window.setInterval(sync, 3000);
    return () => {
      document.removeEventListener("visibilitychange", sync);
      window.removeEventListener("focus", sync);
      window.removeEventListener("pageshow", sync);
      window.clearInterval(timer);
    };
  }, []);
  return visible;
}

function readBrowserCache<T>(key: string, maxAgeMs = 24 * 60 * 60 * 1000): T | undefined {
  try {
    const raw = window.sessionStorage.getItem(`anvil.cache.${key}`);
    if (!raw) return undefined;
    const cached = JSON.parse(raw) as BrowserCache<T>;
    if (!cached.cachedAt || Date.now() - cached.cachedAt > maxAgeMs) return undefined;
    return cached.value;
  } catch {
    return undefined;
  }
}

function writeBrowserCache<T>(key: string, value: T) {
  try {
    window.sessionStorage.setItem(`anvil.cache.${key}`, JSON.stringify({ cachedAt: Date.now(), value } satisfies BrowserCache<T>));
  } catch {
    // Browser storage is an optimization only.
  }
}

function TerminalSurface({ session, shell, thread, autoFocus }: { session: Pick<Session, "id">; shell: boolean; thread?: string; autoFocus?: boolean }) {
  const elementRef = useRef<HTMLDivElement | null>(null);
  const terminalRef = useRef<Terminal | null>(null);
  // Starting a shell in the sandbox takes several seconds; show that instead of a blank screen.
  const [connecting, setConnecting] = useState(true);

  useEffect(() => {
    const element = elementRef.current;
    if (!element) return;
    // xterm is large and only needed once a terminal is shown, so load it on demand.
    let disposed = false;
    let cleanup: (() => void) | undefined;
    void Promise.all([import("@xterm/xterm"), import("@xterm/addon-fit")]).then(([{ Terminal }, { FitAddon }]) => {
    if (disposed) return;
    const terminal = new Terminal({
      convertEol: true,
      cursorBlink: true,
      scrollback: 10000,
      scrollSensitivity: 5,
      fastScrollSensitivity: 10,
      scrollOnUserInput: true,
      fontSize: window.matchMedia("(max-width: 600px)").matches ? 14 : 13,
      fontFamily: '"JetBrains Mono", "SFMono-Regular", Consolas, "Liberation Mono", monospace',
      theme: { background: "#0b0c0e", foreground: "#e6e7e9", cursor: "#f2994a", selectionBackground: "#3a2a1c" }
    });
    const fit = new FitAddon();
    terminal.loadAddon(fit);
    terminal.open(element);
    fit.fit();
    terminalRef.current = terminal;
    if (autoFocus) terminal.focus();

    const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
    const params = new URLSearchParams();
    if (shell) params.set("shell", "true");
    if (thread) params.set("thread", thread);
    const query = params.toString() ? `?${params}` : "";
    // The sandbox process keeps running when this socket closes. Reconnecting
    // replays its recent output, so a refresh or network blip resumes it.
    const exitedMarker = "\x1b]777;anvil-exited\x07";
    let socket: WebSocket | undefined;
    let reconnectTimer: number | undefined;
    let attempts = 0;
    let exited = false;
    const sendResize = () => {
      if (socket?.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ type: "resize", cols: terminal.cols, rows: terminal.rows }));
    };
    const connect = () => {
      const current = new WebSocket(`${protocol}//${window.location.host}/terminal/${session.id}${query}`);
      socket = current;
      current.binaryType = "arraybuffer";
      let replayed = false;
      current.onmessage = (event) => {
        setConnecting(false);
        if (!replayed) {
          // The first message is the server's replay of the screen so far.
          replayed = true;
          attempts = 0;
          terminal.reset();
        }
        const data = typeof event.data === "string" ? event.data : new TextDecoder().decode(event.data as ArrayBuffer);
        if (data.includes(exitedMarker)) exited = true;
        terminal.write(data);
      };
      current.onopen = () => {
        fit.fit();
        sendResize();
      };
      current.onclose = () => {
        if (disposed || socket !== current) return;
        setConnecting(false);
        if (exited || attempts >= 8) {
          if (!exited) terminal.writeln("\r\n\x1b[90mConnection closed. Reopen the terminal tab to reconnect.\x1b[0m");
          return;
        }
        attempts += 1;
        terminal.writeln(`\r\n\x1b[90mConnection lost. Reconnecting (${attempts})…\x1b[0m`);
        reconnectTimer = window.setTimeout(connect, Math.min(1000 * attempts, 5000));
      };
    };
    connect();
    const input = terminal.onData((data) => {
      if (socket?.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ type: "input", data }));
    });
    const resizeObserver = new ResizeObserver(() => {
      if (element.clientWidth === 0 || element.clientHeight === 0) return;
      fit.fit();
      sendResize();
    });
    resizeObserver.observe(element);
    const onWindowResize = () => {
      fit.fit();
      sendResize();
    };
    window.addEventListener("resize", onWindowResize);

    cleanup = () => {
      window.removeEventListener("resize", onWindowResize);
      resizeObserver.disconnect();
      input.dispose();
      window.clearTimeout(reconnectTimer);
      socket?.close();
      terminalRef.current = null;
      terminal.dispose();
    };
    });
    return () => {
      disposed = true;
      cleanup?.();
    };
  }, [session.id, shell]);

  return (
    <div className="terminal-surface">
      <div className="terminal-screen" ref={elementRef} />
      {connecting && <div className="terminal-connecting" role="status"><span className="forge-loader small"><SmithingMark working size={22} /></span><span>{shell ? "Starting a shell in the sandbox…" : "Starting the agent in the sandbox…"}</span></div>}
      <div className="terminal-scroll-controls" aria-label="Terminal scroll controls">
        <button type="button" title="Scroll to oldest output" aria-label="Scroll to oldest output" onClick={() => terminalRef.current?.scrollToTop()}>↑</button>
        <button type="button" title="Scroll to latest output" aria-label="Scroll to latest output" onClick={() => terminalRef.current?.scrollToBottom()}>↓</button>
      </div>
    </div>
  );
}

function App({ user, onSignOut }: { user: User | null; onSignOut: () => Promise<void> }) {
  const [sessions, setSessions] = useState<Session[]>(() => readBrowserCache<Session[]>("sessions") || []);
  const [sessionsLoaded, setSessionsLoaded] = useState(() => readBrowserCache<Session[]>("sessions") !== undefined);
  const [tasks, setTasks] = useState<Task[]>(() => readBrowserCache<Task[]>("tasks") || []);
  const [apiOffline, setApiOffline] = useState(false);
  const [taskLoadError, setTaskLoadError] = useState("");
  const [sessionSearch, setSessionSearch] = useState("");
  const [mobileSessionsOpen, setMobileSessionsOpen] = useState(false);
  const [repositories, setRepositories] = useState<RepositoryOption[]>([]);
  const [repositoryWarnings, setRepositoryWarnings] = useState<RepositoryWarning[]>([]);
  const [config, setConfig] = useState<PublicConfig | null>(() => readBrowserCache<PublicConfig>("config", 60 * 60 * 1000) || null);
  const [activeSessionId, setActiveSessionId] = useState<string | null>(() => {
    const requested = new URLSearchParams(window.location.search).get("session");
    if (requested) return requested;
    const cached = readBrowserCache<Session[]>("sessions");
    return cached?.find((session) => session.status === "running")?.id || cached?.[0]?.id || null;
  });
  // ?thread= opens one of the workspace's sessions (links from the Anvil app).
  const [activeThread, setActiveThread] = useState(() => new URLSearchParams(window.location.search).get("thread") || "");
  const [view, setView] = useState<View>(() => {
    const params = new URLSearchParams(window.location.search);
    const requested = params.get("view") as View | null;
    // Review links from before Reviews had a page of its own say view=tasks.
    if (params.get("review")) return "reviews";
    if (requested && views.includes(requested)) return requested;
    return installedApp() && !params.get("session") ? "start" : "workspace";
  });
  // A link to a review or view counts until something else is opened; a reload
  // after that should not go back to it.
  useEffect(() => {
    const next = new URL(window.location.href);
    if (view !== "reviews") { next.searchParams.delete("review"); next.searchParams.delete("run"); }
    if (next.searchParams.get("view") !== view) next.searchParams.delete("view");
    if (next.href !== window.location.href) window.history.replaceState(window.history.state, "", next);
  }, [view]);
  const [workspaceLayout, setWorkspaceLayout] = useState<WorkspaceLayout>(() => {
    try { return window.localStorage.getItem("anvil.workspaceLayout") === "split" ? "split" : "tabs"; } catch { return "tabs"; }
  });
  // Side by side always shows the agent, so its tools start on Preview.
  const [workspaceTab, setWorkspaceTab] = useState<WorkspaceTab>(() => workspaceLayout === "split" ? "preview" : "agent");
  const [sideOpen, setSideOpen] = useState(() => {
    try {
      const saved = window.localStorage.getItem("anvil.workspaceSide");
      return saved ? saved === "open" : window.innerWidth >= 1280;
    } catch { return window.innerWidth >= 1280; }
  });
  const [scheduleCount, setScheduleCount] = useState<number | null>(null);
  const pageVisible = usePageVisible();
  const [renamingSession, setRenamingSession] = useState(false);
  // Which session action is in flight, so its button can say so.
  const [pendingAction, setPendingAction] = useState<"stop" | "restart" | "publish" | "delete" | null>(null);
  const [reviewsNeedYou, setReviewsNeedYou] = useState(0);
  const [openNotes, setOpenNotes] = useState(0);
  const [noteTarget, setNoteTarget] = useState<NoteTarget | null>(null);
  const [noteNotice, setNoteNotice] = useState("");
  const previewFrame = useRef<HTMLIFrameElement>(null);
  const [tasksLoaded, setTasksLoaded] = useState(false);
  const [usageUnavailableFor, setUsageUnavailableFor] = useState<string | null>(null);
  const [renameValue, setRenameValue] = useState("");
  // Enter, blur and Escape all end editing; the ref makes exactly one of them count.
  const renameActiveRef = useRef(false);
  // Terminal and API tools mount the first time their tab is opened for a session,
  // then stay mounted to keep their state. A mounted shell runs an sbx process on the host.
  const [openedTools, setOpenedTools] = useState<Record<string, true>>({});
  const [mobileWorkspacePane, setMobileWorkspacePane] = useState<"chat" | "tools">("chat");
  const [mobileBranchControlsOpen, setMobileBranchControlsOpen] = useState(false);
  const [mobileTopbarExpanded, setMobileTopbarExpanded] = useState(false);
  const topbarRef = useRef<HTMLElement>(null);
  useEffect(() => setMobileTopbarExpanded(false), [activeSessionId, view]);
  useEffect(() => {
    if (!mobileTopbarExpanded) return;
    const closeOutside = (event: PointerEvent) => {
      if (!topbarRef.current?.contains(event.target as Node)) setMobileTopbarExpanded(false);
    };
    document.addEventListener("pointerdown", closeOutside);
    return () => document.removeEventListener("pointerdown", closeOutside);
  }, [mobileTopbarExpanded]);
  const [chatWidth, setChatWidth] = useState(() => {
    const savedWidth = Number(window.localStorage.getItem("anvil.chatWidth"));
    return Number.isFinite(savedWidth) && savedWidth >= 32 && savedWidth <= 78 ? savedWidth : 62;
  });
  const [previewPorts, setPreviewPorts] = useState<number[]>([]);
  const [previewPort, setPreviewPort] = useState<number | null>(null);
  const [previewScanNonce, setPreviewScanNonce] = useState(0);
  const [previewFrameRevision, setPreviewFrameRevision] = useState(0);
  const [branchState, setBranchState] = useState<GitBranchState | null>(null);
  const [branchError, setBranchError] = useState("");
  const [reviewData, setReviewData] = useState<ReviewData | null>(null);
  const [reviewError, setReviewError] = useState("");
  const [reviewLoading, setReviewLoading] = useState(false);
  const [branchName, setBranchName] = useState("");
  const [creatingBranch, setCreatingBranch] = useState(false);
  const [showCommitForm, setShowCommitForm] = useState(false);
  const [commitMessage, setCommitMessage] = useState("Update workspace changes");
  const [gitBusy, setGitBusy] = useState(false);
  const [repo, setRepo] = useState("");
  const [sessionBaseBranch, setSessionBaseBranch] = useState("");
  const [createAsMain, setCreateAsMain] = useState(true);
  const [autoStartNew, setAutoStartNew] = useState(true);
  // Main sandboxes start with Anvil by default; others don't.
  useEffect(() => setAutoStartNew(createAsMain), [createAsMain]);
  const [taskPrefill, setTaskPrefill] = useState<{ repo: string; baseBranch: string; nonce: number } | null>(null);
  const [manualRepo, setManualRepo] = useState(false);
  const [sessionMode, setSessionMode] = useState<"opencode-web" | "terminal">("opencode-web");
  const [sessionAgent, setSessionAgent] = useState("opencode");
  const [workspaceTemplates, setWorkspaceTemplates] = useState<WorkspaceTemplate[]>([]);
  const [selectedTemplateId, setSelectedTemplateId] = useState("");
  const [enableJavaDebug, setEnableJavaDebug] = useState(false);
  const [model, setModel] = useState(() => window.localStorage.getItem("anvil.model") || "");
  const [modelOptions, setModelOptions] = useState<ModelOption[]>(() => {
    try {
      const cached = JSON.parse(window.localStorage.getItem(modelOptionsStorageKey) || "null");
      return Array.isArray(cached) ? cached as ModelOption[] : [];
    } catch {
      return [];
    }
  });
  const [showNewSession, setShowNewSession] = useState(false);
  const [updateAvailable, setUpdateAvailable] = useState("");
  const [ideDialogSessionId, setIdeDialogSessionId] = useState<string | null>(null);
  const [ideHost, setIDEHost] = useState(() => window.localStorage.getItem("anvil.ideHost") || window.location.hostname);
  const [ideAccessBusy, setIDEAccessBusy] = useState(false);
  const [ideAccessError, setIDEAccessError] = useState("");
  const [idePathCopied, setIDEPathCopied] = useState(false);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  // When the last publish opened a pull request, so the button throws sparks.
  const [publishBurst, setPublishBurst] = useState(0);
  // Messages close themselves; failures stay longer so they can be read.
  useEffect(() => {
    if (!message) return;
    const timer = window.setTimeout(() => setMessage(""), /fail|error|not responding/i.test(message) ? 15000 : 6000);
    return () => window.clearTimeout(timer);
  }, [message]);

  const activeSession = sessions.find((session) => session.id === activeSessionId) || null;
  const ideDialogSession = sessions.find((session) => session.id === ideDialogSessionId) || null;
  const normalizedSessionSearch = sessionSearch.trim().toLowerCase();
  // Pinned (Main) workspaces first, then the most recently used.
  const activityTime = (session: Session) => Math.max(session.lastActivityAt && !session.lastActivityAt.startsWith("0001") ? Date.parse(session.lastActivityAt) : 0, session.createdAt ? Date.parse(session.createdAt) : 0);
  const sidebarSessions = sessions
    .filter((session) => !normalizedSessionSearch || [session.title, repositoryName(session.repo), session.repo, session.mode, session.id]
      .some((value) => value?.toLowerCase().includes(normalizedSessionSearch)))
    .sort((left, right) => Number(!!right.isMain) - Number(!!left.isMain) || activityTime(right) - activityTime(left));
  const runningCount = sessions.filter((session) => session.status === "running").length;
  const hasThreads = !!activeSession?.workspacePath && (activeSession.mode === "terminal" || activeSession.mode === "opencode-web");
  const { threads, limit: threadLimit, loaded: threadsLoaded, reload: reloadThreads } = useWorkspaceThreads(hasThreads ? activeSession?.id : undefined, pageVisible);
  const currentThread = threads.find((thread) => thread.id === activeThread);
  // The agent in the Chat panel: an extra session's own agent (Claude Code by
  // default), otherwise the workspace's.
  const chatAgent = activeThread ? currentThread?.agent || activeSession?.agent || "claude" : activeSession?.agent || "";
  const chatHasApp = chatAgent === "claude" || chatAgent === "codex";
  // Bumped to reconnect the agent terminal after its agent was restarted.
  const [agentTerminalRun, setAgentTerminalRun] = useState(0);
  const [agentView, setAgentViewState] = useState<AgentView>(storedAgentView);
  const changeAgentView = (view: AgentView) => { setAgentViewState(view); storeAgentView(view); };
  const shownAgentView = viewFor(agentView, chatAgent);
  useEffect(() => { if (activeThread && threadsLoaded && !currentThread) setActiveThread(""); }, [activeThread, threadsLoaded, currentThread]);
  const selectedModel = model.trim() || config?.defaultModel || "openai/gpt-5.5";
  const availableModelOptions = modelOptions.length > 0
    ? modelOptions
    : [{ value: selectedModel, label: `Anvil default · ${selectedModel}` }];
  const sessionModelOptions = availableModelOptions.some((option) => option.value === selectedModel)
    ? availableModelOptions
    : [{ value: selectedModel, label: `Selected · ${selectedModel}` }, ...availableModelOptions];
  const sessionModelGroups = groupModelOptions(sessionModelOptions);
  const disposableBaseBranch = branchState?.current && branchState.branches.some((branch) => branch.remote && branch.name === `origin/${branchState.current}`)
    ? branchState.current
    : branchState?.default || "";

  useEffect(() => {
    if (model.trim()) window.localStorage.setItem("anvil.model", model.trim());
    else window.localStorage.removeItem("anvil.model");
  }, [model]);

  useEffect(() => {
    window.localStorage.setItem(modelOptionsStorageKey, JSON.stringify(modelOptions));
  }, [modelOptions]);

  useEffect(() => {
    const host = ideHost.trim();
    if (host) window.localStorage.setItem("anvil.ideHost", host);
    else window.localStorage.removeItem("anvil.ideHost");
  }, [ideHost]);

  useEffect(() => {
    if (!model && config?.defaultModel) setModel(config.defaultModel);
  }, [config?.defaultModel, model]);

  // Administrators see a new release in the sidebar. Anvil caches the check for hours,
  // so asking again after leaving Settings (where it can be installed) is cheap.
  const canManageServer = !user || user.role === "admin";
  useEffect(() => {
    if (!canManageServer) return;
    updateRequest("/system/update").then((info) => setUpdateAvailable(info.configured && info.available && info.latest ? info.latest.tag : "")).catch(() => setUpdateAvailable(""));
  }, [canManageServer, view === "settings"]);

  useEffect(() => {
    if (!showNewSession) return;
    setSelectedTemplateId("");
    // Templates are optional; the dialog works without them.
    loadWorkspaceTemplates().then(setWorkspaceTemplates).catch(() => setWorkspaceTemplates([]));
  }, [showNewSession]);

  // The sidebar counts and the header's environment name; refreshed when you
  // leave a page that changes them rather than on a timer.
  useEffect(() => {
    if (view === "environments" || view === "tasks") return;
    loadWorkspaceTemplates().then(setWorkspaceTemplates).catch(() => undefined);
    request<{ schedules: unknown[] }>("/schedules").then((result) => setScheduleCount(result.schedules.length)).catch(() => undefined);
  }, [view === "environments" || view === "tasks"]);

  useEffect(() => {
    try {
      window.localStorage.setItem("anvil.workspaceLayout", workspaceLayout);
      window.localStorage.setItem("anvil.workspaceSide", sideOpen ? "open" : "closed");
    } catch { /* storage is a convenience */ }
  }, [workspaceLayout, sideOpen]);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
        event.preventDefault();
        setSessionBaseBranch("");
        setCreateAsMain(true);
        setShowNewSession(true);
      } else if (event.key === "Escape") {
        setShowNewSession(false);
        setIdeDialogSessionId(null);
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [repo, sessions]);

  const workingCount = sessions.filter((session) => workspaceState(session) === "working").length;
  const workingAgents = sessions.reduce((sum, session) => sum + (session.agentState === "working" ? 1 : 0) + (session.threads || []).filter((thread) => thread.state === "working").length, 0);
  const agentsWorking = workingAgents > 0;
  // A review's runs are tasks, so a running reviewer or fixer counts as one.
  const runningReviews = new Set(tasks.filter((task) => task.status === "running" && task.reviewStep).map((task) => task.externalId)).size;
  // Studio shows the workspaces, then recent scheduled and one-off runs, and
  // the agents of pull request reviews, each in a room of their own.
  const studioWorkspaces = React.useMemo(() => {
    const rooms = [scheduledRoom(tasks), reviewRoom(tasks)].filter((room) => room !== undefined);
    return rooms.length ? [...sessions, ...rooms] : sessions;
  }, [sessions, tasks]);
  const studioProgress = useStudioProgress(studioWorkspaces, pageVisible);
  useWorkingTab(workingCount);

  // A background tab keeps polling, more slowly, while an agent works, so the
  // tab title and finish alerts stay current.
  useEffect(() => {
    if (!pageVisible && !agentsWorking) return;
    let cancelled = false;
    let timer: number | undefined;
    const poll = async () => {
      await refresh();
      if (!cancelled) timer = window.setTimeout(() => void poll(), pageVisible ? 4000 : 20000);
    };
    void poll();
    return () => {
      cancelled = true;
      if (timer !== undefined) window.clearTimeout(timer);
    };
  }, [pageVisible, agentsWorking]);

  // Finish alerts: an agent that was working went idle or
  // waits for someone, or its sandbox failed.
  // Tracking starts with the first list from the server, so states cached from
  // an earlier visit don't raise alerts.
  const [finishes, setFinishes] = useState<Finish[]>([]);
  const agentWorkingRef = useRef<Map<string, boolean> | null>(null);
  const dismissFinish = useCallback((key: string) => setFinishes((current) => current.filter((finish) => finish.key !== key)), []);
  useEffect(() => {
    if (!sessionsLoaded) return;
    const previous = agentWorkingRef.current;
    const next = new Map<string, boolean>();
    const found: Finish[] = [];
    for (const session of sessions) {
      const name = sessionDisplayName(session);
      const failed = session.status === "failed" || session.status === "stale";
      const agents = [
        { key: session.id, threadId: undefined as string | undefined, name, place: repositoryName(session.repo) || session.mode, state: session.agentState, waitingFor: session.agentWaitingFor, reported: session.agentStateReported },
        ...(session.threads || []).map((thread) => ({ key: `${session.id}:${thread.id}`, threadId: thread.id, name: thread.name, place: `Session in ${name}`, state: thread.state, waitingFor: thread.waitingFor, reported: thread.stateReported }))
      ];
      for (const agent of agents) {
        const working = agent.state === "working", waiting = session.status === "running" && agent.state === "waiting";
        next.set(agent.key, working);
        // Stopping a sandbox by hand also ends the work; that is not news.
        if (!previous?.get(agent.key) || working || (!failed && session.status !== "running")) continue;
        found.push({ key: `${agent.key}@${Date.now()}`, workspaceId: session.id, threadId: agent.threadId, name: agent.name, needsYou: failed || waiting, quiet: !agent.reported, detail: failed ? session.error || "The sandbox stopped with an error." : `${agent.place} · ${waiting ? waitingText(agent.waitingFor) : "idle now"}` });
      }
    }
    agentWorkingRef.current = next;
    if (found.length === 0) return;
    setFinishes((current) => [...found, ...current].slice(0, 3));
    found.forEach((finish) => announceFinish(finish, () => openFinish(finish)));
  }, [sessions, sessionsLoaded]);

  function openFinish(finish: Finish) {
    const session = sessions.find((item) => item.id === finish.workspaceId);
    if (!session) return;
    selectSession(session);
    if (finish.threadId) setActiveThread(finish.threadId);
  }

  useEffect(() => {
    if (!pageVisible) return;
    let cancelled = false;
    let timer: number | undefined;
    const pollAuxiliary = async () => {
      await refreshAuxiliary();
      if (!cancelled) timer = window.setTimeout(() => void pollAuxiliary(), 30000);
    };
    void pollAuxiliary();
    return () => {
      cancelled = true;
      if (timer !== undefined) window.clearTimeout(timer);
    };
  }, [pageVisible]);

  const activeTaskIDs = tasks.filter((task) => task.status === "queued" || task.status === "running").map((task) => task.id).join(",");
  useEffect(() => {
    const sources = activeTaskIDs ? activeTaskIDs.split(",").map((id) => {
      const source = new EventSource(`/tasks/${encodeURIComponent(id)}/events`);
      const update = (event: Event) => {
        try {
          const eventData = JSON.parse((event as MessageEvent<string>).data) as TaskEvent;
          setTasks((current) => current.map((task) => task.id === eventData.taskId ? {
            ...task,
            status: eventData.status,
            phase: eventData.phase,
            message: eventData.message,
            error: eventData.error || task.error
          } : task));
        } catch {
          // The periodic task refresh will recover from malformed events.
        }
      };
      for (const type of ["task.queued", "task.started", "task.completed", "task.failed", "task.cancelled"]) source.addEventListener(type, update);
      return source;
    }) : [];
    return () => sources.forEach((source) => source.close());
  }, [activeTaskIDs]);

  // Repositories come from each user's git connections (Forgejo, Gitea, GitHub,
  // GitLab) as well as the server's own Forgejo, so load them either way.
  const configLoaded = Boolean(config);
  useEffect(() => {
    if (configLoaded) void refreshRepositories();
  }, [configLoaded]);

  useEffect(() => {
    if (!activeSession || activeSession.status !== "running") {
      setPreviewPorts([]);
      setPreviewPort(null);
      return;
    }
    if (!pageVisible) return;
    // The open Preview tab needs to notice a dev server quickly; elsewhere only its live dot depends on this.
    const previewPollMs = workspaceTab === "preview" ? 4000 : 15000;
    let cancelled = false;
    let timer: number | undefined;
    const loadPreviewPorts = async () => {
      try {
        const result = await request<{ ports: number[] }>(`/sessions/${activeSession.id}/preview`);
        if (!cancelled) {
          const orderedPorts = previewCandidates.filter((port) => result.ports.includes(port));
          setPreviewPorts(orderedPorts);
          setPreviewPort((current) => current && orderedPorts.includes(current) ? current : orderedPorts[0] || null);
        }
      } catch {
        if (!cancelled) {
          setPreviewPorts([]);
          setPreviewPort(null);
        }
      } finally {
        if (!cancelled) timer = window.setTimeout(() => void loadPreviewPorts(), previewPollMs);
      }
    };
    void loadPreviewPorts();
    return () => {
      cancelled = true;
      if (timer !== undefined) window.clearTimeout(timer);
    };
  }, [activeSession?.id, activeSession?.status, previewScanNonce, pageVisible, workspaceTab === "preview"]);

  useEffect(() => {
    setBranchState(null);
    setBranchError("");
    renameActiveRef.current = false;
    setRenamingSession(false);
  }, [activeSession?.id]);

  useEffect(() => {
    if (!activeSession?.id) return;
    const key = `${activeSession.id}:${workspaceTab}`;
    setOpenedTools((current) => current[key] ? current : { ...current, [key]: true });
  }, [activeSession?.id, workspaceTab]);

  useEffect(() => {
    const sessionId = activeSession?.id;
    if (!sessionId || !activeSession?.workspacePath) {
      setBranchState(null);
      setBranchError("");
      return;
    }
    // The server only answers once the workspace is ready (see canPublishSession);
    // asking while it is still starting leaves a stale "workspace is not available".
    if (!["running", "stopped", "stale"].includes(activeSession.status)) return;
    if (!pageVisible) return;
    let cancelled = false;
    const loadBranches = () => {
      void request<GitBranchState>(`/sessions/${sessionId}/branches`).then((state) => {
        if (cancelled) return;
        setBranchState(state);
        setBranchError("");
      }).catch((error) => {
        if (!cancelled) setBranchError(error instanceof Error ? error.message : String(error));
      });
    };
    loadBranches();
    const timer = window.setInterval(loadBranches, 30000);
    return () => { cancelled = true; window.clearInterval(timer); };
  }, [activeSession?.id, activeSession?.workspacePath, activeSession?.status, pageVisible]);

  useEffect(() => {
    const sessionId = activeSession?.id;
    if (!sessionId || !activeSession?.workspacePath || activeSession.status === "creating") {
      setReviewData(null);
      setReviewError("");
      return;
    }
    if (!pageVisible) return;
    // Each diff runs several git commands; poll fast only while the Review tab is open.
    const diffPollMs = workspaceTab === "review" ? 10000 : 30000;
    let cancelled = false;
    const loadDiff = async () => {
      setReviewLoading(true);
      try {
        const result = await request<ReviewData>(activeThread ? `/sessions/${encodeURIComponent(sessionId)}/threads/${encodeURIComponent(activeThread)}/diff` : `/sessions/${encodeURIComponent(sessionId)}/diff`);
        if (!cancelled) { setReviewData(result); setReviewError(""); }
      } catch (error) {
        if (!cancelled) setReviewError(error instanceof Error ? error.message : String(error));
      } finally {
        if (!cancelled) setReviewLoading(false);
      }
    };
    void loadDiff();
    const timer = window.setInterval(() => void loadDiff(), diffPollMs);
    return () => { cancelled = true; window.clearInterval(timer); };
  }, [activeSession?.id, activeSession?.workspacePath, activeSession?.status, pageVisible, workspaceTab === "review", activeThread]);

  useEffect(() => {
    if (!activeSession || activeSession.mode !== "opencode-web" || activeSession.status !== "running" || !activeSession.sandbox?.webURL || !pageVisible) return;
    let cancelled = false;
    let timer: number | undefined;
    const loadUsage = async () => {
      try {
        const report = await request<{ totals: Usage }>(`/sessions/${activeSession.id}/usage`);
        if (!cancelled) {
          setUsageUnavailableFor((id) => id === activeSession.id ? null : id);
          setSessions((current) => current.map((session) => session.id === activeSession.id ? { ...session, usage: report.totals } : session));
        }
      } catch {
        // No conversation yet (or a transient failure): stop claiming the cost is loading.
        if (!cancelled) setUsageUnavailableFor(activeSession.id);
        // Usage is supplementary; keep the workspace responsive when it is temporarily unavailable.
      } finally {
        if (!cancelled) timer = window.setTimeout(() => void loadUsage(), 30000);
      }
    };
    void loadUsage();
    return () => {
      cancelled = true;
      if (timer !== undefined) window.clearTimeout(timer);
    };
  }, [activeSession?.id, activeSession?.mode, activeSession?.status, activeSession?.sandbox?.webURL, pageVisible]);

  async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
    const headers = new Headers(init.headers);
    if (init.body && !headers.has("Content-Type")) headers.set("Content-Type", "application/json");
    const response = await fetch(path, { ...init, headers, signal: init.signal || AbortSignal.timeout(15000) });
    if (!response.ok) {
      const text = await response.text();
      let message = text;
      try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain-text error */ }
      throw new Error(message || `Request failed (${response.status})`);
    }
    return response.json();
  }

  async function refresh() {
    try {
      const sessionData = await request<{ sessions: Session[] }>("/sessions");
      setApiOffline(false);
      const orderedSessions = stableNewestFirst(sessionData.sessions);
      // The list has no usage; keep what the usage poll last fetched.
      setSessions((current) => orderedSessions.map((session) => session.usage ? session : { ...session, usage: current.find((item) => item.id === session.id)?.usage }));
      writeBrowserCache("sessions", orderedSessions);
      setSessionsLoaded(true);
      setActiveSessionId((id) => id && orderedSessions.some((session) => session.id === id)
        ? id
        : orderedSessions.find((session) => session.status === "running")?.id || orderedSessions[0]?.id || null);
    } catch (error) {
      setSessionsLoaded(true);
      setApiOffline(true);
    }
  }

  async function refreshAuxiliary() {
    request<{ count: number }>("/pr-reviews/needs-you").then((result) => setReviewsNeedYou(result.count)).catch(() => undefined);
    request<{ open: number }>("/notes?count=1").then((result) => setOpenNotes(result.open)).catch(() => undefined);
    const [taskResult, configResult] = await Promise.allSettled([
      request<{ tasks: Task[] }>("/tasks"),
      request<PublicConfig>("/config")
    ]);
    setTasksLoaded(true);
    if (taskResult.status === "fulfilled") {
      const orderedTasks = stableNewestFirst(taskResult.value.tasks);
      setTasks(orderedTasks);
      writeBrowserCache("tasks", orderedTasks);
      setTaskLoadError("");
    } else setTaskLoadError(taskResult.reason instanceof Error ? taskResult.reason.message : String(taskResult.reason));
    if (configResult.status === "fulfilled") {
      setConfig(configResult.value);
      writeBrowserCache("config", configResult.value);
    }
  }

  async function changeIDEAccess(grant: boolean) {
    if (!ideDialogSession) return;
    setIDEAccessBusy(true);
    setIDEAccessError("");
    try {
      const updated = await request<Session>(`/sessions/${ideDialogSession.id}/ide-access`, { method: grant ? "POST" : "DELETE" });
      setSessions((current) => current.map((session) => session.id === updated.id ? updated : session));
      setIDEAccessError("");
    } catch (error) {
      setIDEAccessError(error instanceof Error ? error.message : String(error));
    } finally {
      setIDEAccessBusy(false);
    }
  }

  async function copyIDEWorkspacePath() {
    const path = ideDialogSession?.workspacePath;
    if (!path) return;
    try {
      await navigator.clipboard.writeText(path);
      setIDEPathCopied(true);
      window.setTimeout(() => setIDEPathCopied(false), 1600);
    } catch {
      setIDEAccessError("Clipboard access is unavailable. Select and copy the workspace path manually.");
    }
  }

  async function refreshRepositories(keepSelection = false) {
    try {
      const repoData = await request<{ repositories: RepositoryOption[]; warnings?: RepositoryWarning[] }>("/repositories");
      setRepositories(repoData.repositories);
      setRepositoryWarnings(repoData.warnings || []);
      const first = repoData.repositories[0]?.cloneUrl;
      if (keepSelection) setRepo((current) => current || first || current);
      else setRepo((current) => repoData.repositories.some((repository) => repository.cloneUrl === current) ? current : first || current);
    } catch (error) {
      setMessage(error instanceof Error ? `Load repositories failed: ${error.message}` : `Load repositories failed: ${String(error)}`);
    }
  }

  function openNewSession(options: { repo?: string; isMain?: boolean; baseBranch?: string } = {}) {
    if (options.repo) setRepo(options.repo);
    setSessionBaseBranch(options.baseBranch || "");
    setCreateAsMain(options.isMain ?? true);
    setShowNewSession(true);
    setMessage("");
    // Picks up git hosts connected since the page loaded.
    void refreshRepositories(true);
  }

  function openTaskFromMain() {
    if (!activeSession) return;
    setTaskPrefill({ repo: activeSession.repo || "", baseBranch: disposableBaseBranch, nonce: Date.now() });
    setView("tasks");
  }

  async function setMainSandbox(session: Session) {
    try {
      const updated = await request<Session>(`/sessions/${session.id}/main`, {
        method: "PUT",
        body: JSON.stringify({ isMain: !session.isMain })
      });
      setSessions((current) => current.map((item) => item.repo === updated.repo ? { ...item, isMain: item.id === updated.id && updated.isMain } : item));
      setMessage(updated.isMain ? `${repositoryName(updated.repo)} is now its Main sandbox.` : "Main sandbox unpinned.");
    } catch (error) {
      setMessage(error instanceof Error ? `Main sandbox update failed: ${error.message}` : `Main sandbox update failed: ${String(error)}`);
    }
  }

  function chooseWorkspaceTemplate(id: string) {
    setSelectedTemplateId(id);
    const template = workspaceTemplates.find((item) => item.id === id);
    if (!template) return;
    setSessionMode(template.mode);
    setSessionAgent(template.agent);
    if (template.repo) {
      setRepo(template.repo);
      setManualRepo(!repositories.some((repository) => repository.cloneUrl === template.repo));
    }
    setSessionBaseBranch(template.baseBranch || "");
    // A template workspace is usually a side project, not the repository's Main sandbox.
    setCreateAsMain(false);
  }

  async function createSession() {
    setBusy(true);
    try {
      const selectedTemplate = workspaceTemplates.find((item) => item.id === selectedTemplateId);
      const agent = sessionMode === "terminal" ? sessionAgent : "opencode";
      const created = await request<Session>("/sessions", {
        method: "POST",
        body: JSON.stringify({
          repo,
          baseBranch: sessionBaseBranch.trim(),
          mode: sessionMode,
          agent,
          // The configured default template is an OpenCode image; other agents need their own.
          template: selectedTemplate?.image || (agent === "opencode" ? config?.defaultTemplate || defaultTemplate(agent) : defaultTemplate(agent)),
          workspaceRoot: config?.defaultWorkspaceRoot || "",
          publishPorts: previewCandidates.map(String),
          keepWorkspace: true,
          debugEnabled: enableJavaDebug,
          isMain: createAsMain,
          autoStart: autoStartNew,
          model: agent === "opencode" ? selectedModel : ""
        })
      });
      // Show the new workspace right away instead of waiting for the list refresh.
      setSessions((current) => current.some((session) => session.id === created.id) ? current : [created, ...current]);
      setActiveSessionId(created.id);
      setView("workspace");
      setMobileSessionsOpen(false);
      // Not the Terminal tab: opening it starts a shell process in the sandbox.
      setWorkspaceTab(workspaceLayout === "split" ? "preview" : "agent");
      setMobileWorkspacePane("chat");
      setShowNewSession(false);
      setMessage(selectedTemplate ? `Your ${selectedTemplate.name} workspace is starting.` : createAsMain ? "Your Main sandbox is starting and will stay available for this repository." : "Your disposable session is starting from the latest pushed branch.");
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? `Create session failed: ${error.message}` : `Create session failed: ${String(error)}`);
    } finally {
      setBusy(false);
    }
  }

  async function renameSession(id: string, title: string) {
    if (!renameActiveRef.current) return;
    renameActiveRef.current = false;
    setRenamingSession(false);
    const current = sessions.find((session) => session.id === id);
    if ((current?.title || "") === title.trim()) return;
    try {
      const updated = await request<Session>(`/sessions/${encodeURIComponent(id)}`, { method: "PATCH", body: JSON.stringify({ title }) });
      setSessions((list) => list.map((session) => session.id === id ? { ...session, title: updated.title } : session));
    } catch (error) {
      setMessage(error instanceof Error ? `Rename failed: ${error.message}` : `Rename failed: ${String(error)}`);
    }
  }

  async function publishSession(id: string) {
    setBusy(true);
    setPendingAction("publish");
    try {
      // Publishing runs validation, commits, pushes and opens a pull request: allow minutes.
      const result = await request<{ branch?: string; changedFiles?: number; pullRequestUrl?: string; status: string }>(`/sessions/${id}/publish`, {
        method: "POST",
        body: JSON.stringify({ createPR: true }),
        signal: AbortSignal.timeout(15 * 60 * 1000)
      });
      if (result.pullRequestUrl) { setPublishBurst(Date.now()); playFinishSound(); }
      setMessage(result.pullRequestUrl
        ? `Published ${result.branch ? `branch ${result.branch}` : "changes"} as a pull request. Use Open pull request to review or merge it.`
        : `Publish status: ${result.status}${result.branch ? ` on ${result.branch}` : ""}${typeof result.changedFiles === "number" ? ` (${result.changedFiles} changed file${result.changedFiles === 1 ? "" : "s"})` : ""}`);
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? `Publish failed: ${error.message}` : `Publish failed: ${String(error)}`);
    } finally {
      setBusy(false);
      setPendingAction(null);
    }
  }

  async function switchBranch(branch: string) {
    if (!activeSession) return;
    setGitBusy(true);
    setBranchError("");
    try {
      const state = await request<GitBranchState>(`/sessions/${activeSession.id}/branches`, {
        method: "PUT",
        body: JSON.stringify({ name: branch })
      });
      setBranchState(state);
      setMessage(`Switched to ${state.current}.`);
    } catch (error) {
      setBranchError(error instanceof Error ? error.message : String(error));
    } finally {
      setGitBusy(false);
    }
  }

  async function createBranch(event: React.FormEvent) {
    event.preventDefault();
    if (!activeSession || !branchName.trim()) return;
    setGitBusy(true);
    setBranchError("");
    try {
      const state = await request<GitBranchState>(`/sessions/${activeSession.id}/branches`, {
        method: "POST",
        body: JSON.stringify({ name: branchName.trim() })
      });
      setBranchState(state);
      setBranchName("");
      setCreatingBranch(false);
      setMessage(`Created and switched to ${state.current}.`);
    } catch (error) {
      setBranchError(error instanceof Error ? error.message : String(error));
    } finally {
      setGitBusy(false);
    }
  }

  async function commitAndPushBranch(event: React.FormEvent) {
    event.preventDefault();
    if (!activeSession || !commitMessage.trim()) return;
    setGitBusy(true);
    setBranchError("");
    try {
      const result = await request<{ branch: string; commit?: string; changed: boolean; output?: string }>(`/sessions/${activeSession.id}/commit-push`, {
        method: "POST",
        body: JSON.stringify({ message: commitMessage.trim() }),
        signal: AbortSignal.timeout(3 * 60 * 1000)
      });
      const state = await request<GitBranchState>(`/sessions/${activeSession.id}/branches`);
      setBranchState(state);
      setShowCommitForm(false);
      setMessage(result.changed ? `Committed ${result.commit} and pushed ${result.branch}.` : result.output || "No workspace changes to commit.");
    } catch (error) {
      setBranchError(error instanceof Error ? error.message : String(error));
    } finally {
      setGitBusy(false);
    }
  }

  async function pullDefaultBranch() {
    if (!activeSession) return;
    setGitBusy(true);
    setBranchError("");
    try {
      const result = await request<{ state: GitBranchState; output: string }>(`/sessions/${activeSession.id}/pull-main`, { method: "POST", signal: AbortSignal.timeout(3 * 60 * 1000) });
      setBranchState(result.state);
      setMessage(`Updated ${result.state.current} from ${result.state.default}.${result.output ? ` ${result.output}` : ""}`);
    } catch (error) {
      setBranchError(error instanceof Error ? error.message : String(error));
    } finally {
      setGitBusy(false);
    }
  }

  async function deleteSession(session: Session) {
    if (!confirm(`Delete “${sessionDisplayName(session)}”, its sandbox, and workspace?`)) return;
    setBusy(true);
    setPendingAction("delete");
    try {
      await request(`/sessions/${session.id}`, { method: "DELETE" });
      if (activeSessionId === session.id) setActiveSessionId(null);
      setMessage("Workspace deleted.");
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? `Delete failed: ${error.message}` : `Delete failed: ${String(error)}`);
    } finally {
      setBusy(false);
      setPendingAction(null);
    }
  }

  async function restartSession(id: string) {
    setBusy(true);
    setPendingAction("restart");
    try {
      await request(`/sessions/${id}/restart`, { method: "POST" });
      setMessage("Restarting sandbox…");
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? `Restart failed: ${error.message}` : `Restart failed: ${String(error)}`);
    } finally {
      setBusy(false);
      setPendingAction(null);
    }
  }

  async function toggleAutoStart(session: Session) {
    try {
      const updated = await request<Session>(`/sessions/${session.id}/auto-start`, { method: "PUT", body: JSON.stringify({ autoStart: !session.autoStart }) });
      setSessions((current) => current.map((item) => item.id === updated.id ? { ...item, autoStart: updated.autoStart } : item));
      setMessage(updated.autoStart ? "This sandbox starts again automatically when Anvil restarts." : "Auto-start turned off for this sandbox.");
    } catch (error) {
      setMessage(error instanceof Error ? `Auto-start update failed: ${error.message}` : `Auto-start update failed: ${String(error)}`);
    }
  }

  async function stopSession(id: string) {
    if (!confirm("Stop this sandbox? The workspace and session history will be kept.")) return;
    setBusy(true);
    setPendingAction("stop");
    try {
      // Stopping removes the sandbox, which can take a while on a busy host.
      await request(`/sessions/${id}/stop`, { method: "POST", signal: AbortSignal.timeout(2 * 60 * 1000) });
      setMessage("Sandbox stopped. Its workspace is kept.");
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? `Stop failed: ${error.message}` : `Stop failed: ${String(error)}`);
    } finally {
      setBusy(false);
      setPendingAction(null);
    }
  }

  // saveAsEnvironment reads what was installed in the sandbox and opens the
  // environment builder in Settings with it filled in.
  async function saveAsEnvironment(session: Session) {
    try {
      setMessage("Reading what is installed in the sandbox…");
      const result = await request<{ captured: { apt?: string[]; npm?: string[]; pip?: string[] }; agent: string }>(`/sessions/${encodeURIComponent(session.id)}/environment-capture`, { method: "POST" });
      const prefill = { name: `${sessionDisplayName(session)} environment`, agent: result.agent || session.agent || "claude", apt: (result.captured.apt || []).join(" "), npm: (result.captured.npm || []).join(" "), pip: (result.captured.pip || []).join(" ") };
      window.sessionStorage.setItem(environmentPrefillKey, JSON.stringify(prefill));
      setMessage("Review what to keep, then save and build.");
      setView("environments");
    } catch (error) {
      setMessage(error instanceof Error ? `Could not read the sandbox: ${error.message}` : String(error));
    }
  }

  async function sleepNow(session: Session) {
    setBusy(true);
    setPendingAction("stop");
    try {
      await request(`/sessions/${encodeURIComponent(session.id)}/sleep`, { method: "POST", signal: AbortSignal.timeout(2 * 60 * 1000) });
      setMessage("Workspace is asleep. Files, branch and history are kept; opening it wakes it.");
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? `Sleep failed: ${error.message}` : `Sleep failed: ${String(error)}`);
    } finally {
      setBusy(false);
      setPendingAction(null);
    }
  }

  async function keepAwake(session: Session) {
    try {
      await request(`/sessions/${encodeURIComponent(session.id)}/keep-awake`, { method: "POST", body: JSON.stringify({ hours: 2 }) });
      setMessage("Kept awake for 2 hours.");
      await refresh();
    } catch (error) {
      setMessage(error instanceof Error ? error.message : String(error));
    }
  }

  // envLabel names the environment a workspace started from, with its version.
  function envLabel(session: { template?: string }) {
    if (!session.template) return "";
    const imageName = (image: string) => image.replace(/:[^/:]+$/, "");
    const env = workspaceTemplates.find((item) => item.image && (item.image === session.template || imageName(item.image) === imageName(session.template!)));
    return env ? `${env.name}${env.version ? ` · v${env.version}` : ""}` : "";
  }

  // openFromStart opens a workspace, or one of its sessions, from the Start
  // screen; a workspace that was just created may not be in the list yet.
  function openFromStart(sessionId: string, thread?: string) {
    const session = sessions.find((item) => item.id === sessionId);
    if (session) selectSession(session);
    else { setActiveSessionId(sessionId); setView("workspace"); setMobileSessionsOpen(false); }
    setActiveThread(thread || "");
    setWorkspaceTab("agent");
    setMobileWorkspacePane("chat");
  }

  function openView(next: View) {
    setView(next);
    setMobileSessionsOpen(false);
  }

  function chooseWorkspaceTab(tab: WorkspaceTab) {
    setWorkspaceTab(tab);
    setMobileWorkspacePane(tab === "agent" ? "chat" : "tools");
  }

  function changeWorkspaceLayout(next: WorkspaceLayout) {
    setWorkspaceLayout(next);
    if (next === "split" && workspaceTab === "agent") setWorkspaceTab("preview");
  }

  function selectSession(session: Session) {
    if (session.id !== activeSessionId) setActiveThread("");
    // Opening a sleeping workspace wakes it.
    if (session.status === "stopped" && session.sleepReason === "idle" && canRestart(session)) void restartSession(session.id);
    setActiveSessionId(session.id);
    setView("workspace");
    setMobileWorkspacePane("chat");
    setMobileSessionsOpen(false);
    const next = new URL(window.location.href);
    next.searchParams.set("session", session.id);
    window.history.replaceState({}, "", next);
  }

  function updateChatWidth(nextWidth: number) {
    const width = Math.max(32, Math.min(78, nextWidth));
    setChatWidth(width);
    window.localStorage.setItem("anvil.chatWidth", String(width));
  }

  function startWorkspaceResize(event: React.PointerEvent<HTMLDivElement>) {
    event.preventDefault();
    event.currentTarget.setPointerCapture(event.pointerId);
    document.body.classList.add("resizing-workspace");
  }

  function moveWorkspaceResize(event: React.PointerEvent<HTMLDivElement>) {
    if (!event.currentTarget.hasPointerCapture(event.pointerId)) return;
    const grid = event.currentTarget.parentElement;
    if (!grid) return;
    const bounds = grid.getBoundingClientRect();
    const availableWidth = bounds.width - event.currentTarget.getBoundingClientRect().width;
    if (availableWidth <= 0) return;
    updateChatWidth(((event.clientX - bounds.left) / availableWidth) * 100);
  }

  function stopWorkspaceResize(event: React.PointerEvent<HTMLDivElement>) {
    if (event.currentTarget.hasPointerCapture(event.pointerId)) event.currentTarget.releasePointerCapture(event.pointerId);
    document.body.classList.remove("resizing-workspace");
  }

  function keyboardWorkspaceResize(event: React.KeyboardEvent<HTMLDivElement>) {
    if (event.key === "ArrowLeft") {
      event.preventDefault();
      updateChatWidth(chatWidth - 2);
    } else if (event.key === "ArrowRight") {
      event.preventDefault();
      updateChatWidth(chatWidth + 2);
    } else if (event.key === "Home") {
      event.preventDefault();
      updateChatWidth(32);
    } else if (event.key === "End") {
      event.preventDefault();
      updateChatWidth(78);
    }
  }

  function previewUrl(session: Session, port: number) {
    return `/preview/${session.id}/${port}/`;
  }

  function defaultTemplate(agent: string) {
    switch (agent) {
      case "claude": return "docker/sandbox-templates:claude-code";
      case "gemini": return "docker/sandbox-templates:gemini";
      case "codex": return "docker/sandbox-templates:codex";
      default: return "docker/sandbox-templates:opencode";
    }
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

  function formatRelativeDate(value?: string) {
    if (!value) return "Just now";
    const elapsed = Math.max(0, Date.now() - Date.parse(value));
    if (elapsed < 60_000) return "Just now";
    if (elapsed < 3_600_000) return `${Math.floor(elapsed / 60_000)}m ago`;
    if (elapsed < 86_400_000) return `${Math.floor(elapsed / 3_600_000)}h ago`;
    return `${Math.floor(elapsed / 86_400_000)}d ago`;
  }

  function formatCost(value?: number) {
    if (!value) return "$0.00";
    return value < 0.01 ? "<$0.01" : `$${value.toFixed(2)}`;
  }

  const reviewCount = reviewData ? (reviewData.branch.modifiedTracked?.length ?? 0) + (reviewData.branch.addedUntracked?.length ?? 0) + (reviewData.branch.deleted?.length ?? 0) + (reviewData.branch.renamed?.length ?? 0) : 0;
  // Phones get a bottom tab bar on the session list and the other pages; inside a
  // session the header's Sessions button goes back instead, leaving room for the agent.
  const showMobileNav = mobileSessionsOpen || view !== "workspace" || !activeSession;
  const openMobileView = (next: View) => { setView(next); setMobileSessionsOpen(false); setMobileTopbarExpanded(false); };

  const anyWorking = workingCount > 0;

  const renderSessionRow = (session: Session) => {
    const name = sessionDisplayName(session);
    const main = !!session.isMain;
    const selected = activeSessionId === session.id && view === "workspace";
    const state = workspaceState(session);
    const hint = workspaceHint(session);
    const activity = workingActivity(session);
    return (
      <div className={`session-row${selected ? " selected" : ""}`} key={session.id}>
        <button className={`session-link${selected ? " selected" : ""}`} type="button" aria-current={selected ? "page" : undefined} onClick={() => selectSession(session)}>
          <SmithingMark working={state === "working"} size={14} className="session-smithing" heat={heatFor(activity.since)} sparks={sparksFor(activity.rate)} fallback={<span className={`status-dot state-${state}`} />} />
          <span className="session-link-copy">
            <strong>{name}</strong>
            <small>{main && <i className="session-main-tag">MAIN</i>}{main ? " " : ""}{repositoryName(session.repo) || session.mode} · {session.status === "running" ? (sleepLabel(session.sleepsAt) ? `running · ${sleepLabel(session.sleepsAt).toLowerCase()}` : "running") : session.status === "restoring" ? "starting…" : session.sleepReason === "idle" ? "sleeping · opens on click" : formatRelativeDate(session.createdAt)}</small>
          </span>
          {hint && <span className={`ws-hint state-${state}`}>{hint}</span>}
          {session.autoStart && <svg className="session-auto-start" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinejoin="round" role="img" aria-label="Starts when Anvil starts"><title>Starts when Anvil starts</title><path d="M13 2 4 14h7l-1 8 9-12h-7z" /></svg>}
        </button>
        {session.status === "running" ? (
          <button className="session-quick-action stop" type="button" disabled={busy} aria-label={`Stop ${name}`} title="Stop" onClick={() => void stopSession(session.id)}><svg width="12" height="12" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><rect x="5" y="5" width="14" height="14" rx="2" /></svg></button>
        ) : canRestart(session) ? (
          <button className="session-quick-action start" type="button" disabled={busy} aria-label={`${session.sleepReason === "idle" ? "Wake" : "Start"} ${name}`} title={session.sleepReason === "idle" ? "Wake" : "Start"} onClick={() => void restartSession(session.id)}><svg width="13" height="13" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="M7 4v16l13-8z" /></svg></button>
        ) : null}
      </div>
    );
  };

  const navItem = (target: View, label: string, icon: React.ReactNode, count?: React.ReactNode) => (
    <button className={`sidebar-nav-item${view === target || (target === "home" && view === "workspace") ? " selected" : ""}`} type="button" aria-current={view === target ? "page" : undefined} onClick={() => openView(target)}>
      {icon}<span>{label}</span>{count != null && <small>{count}</small>}
    </button>
  );

  return (
    <main className={`app-shell${sideOpen && view === "workspace" && activeSession ? " side-open" : ""}`}>
      <aside className={`sidebar${mobileSessionsOpen ? " mobile-sessions-open" : " mobile-sessions-collapsed"}`}>
        <button className="brand" type="button" onClick={() => openView("home")} aria-label={anyWorking ? "Anvil home, agents working" : "Anvil home"} title={anyWorking ? "Agents working" : undefined}>
          <span className={`brand-mark${anyWorking ? " working" : ""}`}><SmithingMark working={anyWorking} /></span>
          <span><strong>Anvil</strong></span>
        </button>

        <button className="new-session-button" type="button" aria-label="New workspace" onClick={() => openNewSession()}>
          <span aria-hidden="true">＋</span> <span className="new-session-label">New<span className="new-session-label-long"> workspace</span></span> <kbd>⌘ K</kbd>
        </button>
        <button className="mobile-session-toggle" type="button" aria-expanded={mobileSessionsOpen} onClick={() => setMobileSessionsOpen((open) => !open)}>{mobileSessionsOpen ? "Hide" : "Sessions"}</button>

        {user && <div className="sidebar-setup"><SetupChecklist user={user} forgejoUrl={config?.forgejoUrl} onOpenSettings={() => openView("settings")} /></div>}

        <nav className="sidebar-nav" aria-label="Pages">
          {navItem("start", "Start", <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d="M12 19V5M5 12l7-7 7 7" /></svg>)}
          {navItem("home", "Workspaces", <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinejoin="round" aria-hidden="true"><rect x="3" y="4" width="18" height="16" rx="3" /><path d="m7 9 3 3-3 3M13 15h4" /></svg>, sessions.length)}
          {navItem("studio", "Studio", <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d="M3 21V4h18v17M3 12h18M12 4v8" /><path d="M7.5 21v-4h9v4" /></svg>, workingAgents ? `${workingAgents} working` : null)}
          {navItem("tasks", "Schedules", <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true"><circle cx="12" cy="12" r="9" /><path d="M12 7v5l3 2" /></svg>, scheduleCount)}
          {navItem("reviews", "Reviews", <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><circle cx="6" cy="6" r="2.5" /><circle cx="6" cy="18" r="2.5" /><circle cx="18" cy="18" r="2.5" /><path d="M6 8.5v7M18 15.5V10a3 3 0 0 0-3-3h-4M13 4.5 10.5 7l2.5 2.5" /></svg>, reviewsNeedYou ? <b className="nav-needs-you">{reviewsNeedYou} need{reviewsNeedYou === 1 ? "s" : ""} you</b> : runningReviews ? `${runningReviews} running` : null)}
          {navItem("notes", "Notes", <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d="M12 20h9" /><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z" /></svg>, openNotes || null)}
          {navItem("environments", "Environments", <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinejoin="round" aria-hidden="true"><path d="M12 2 3 7v10l9 5 9-5V7z" /><path d="M3 7l9 5 9-5M12 12v10" /></svg>, workspaceTemplates.length || null)}
          {navItem("system", "System", <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d="M3 12h4l3-8 4 16 3-8h4" /></svg>)}
          {navItem("settings", "Settings", <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true"><path d="M4 21v-7M4 10V3M12 21v-9M12 8V3M20 21v-5M20 12V3M1 14h6M9 8h6M17 16h6" /></svg>)}
        </nav>

        <label className="sr-only" htmlFor="session-search">Search workspaces</label>
        <input id="session-search" className="session-search" type="search" value={sessionSearch} onChange={(event) => setSessionSearch(event.target.value)} placeholder="Search repositories and sessions" />

        <div className="sidebar-label workspace-list-label"><span>Your workspaces</span><span className="workspace-list-count">{sidebarSessions.length}</span><button type="button" className="workspace-list-add" aria-label="New workspace" title="New workspace (⌘ K)" onClick={() => openNewSession()}>+</button></div>
        <nav className="session-list recent-session-list workspace-list" aria-label="Your workspaces">
          {sidebarSessions.map((session) => renderSessionRow(session))}
          {sidebarSessions.length === 0 && <p className="sidebar-empty">{!sessionsLoaded ? "Loading workspaces…" : normalizedSessionSearch ? "No workspace matches." : "No workspaces yet."}</p>}
        </nav>

        {updateAvailable && <button className="sidebar-update" type="button" onClick={() => openView("settings")}><span aria-hidden="true">↑</span> Anvil {updateAvailable} is available</button>}

        <div className="sidebar-capacity">
          <div><span>Sandboxes running</span><strong>{runningCount} <small>of {sessions.length}</small></strong></div>
          <span className="capacity-bar" role="img" aria-label={`${runningCount} of ${sessions.length} sandboxes running`}><i style={{ width: `${sessions.length ? Math.round((runningCount / sessions.length) * 100) : 0}%` }} /></span>
        </div>

        <div className="sidebar-bottom">
          <button className={`sidebar-nav-button${view === "system" ? " selected" : ""}`} type="button" onClick={() => openView("system")}>
            <span aria-hidden="true">▥</span> System
          </button>
          <button className={`sidebar-nav-button${view === "tasks" ? " selected" : ""}`} type="button" onClick={() => openView("tasks")}>
            <span aria-hidden="true">◷</span> Schedules <small>{scheduleCount ?? ""}</small>
          </button>
          <button className={`sidebar-nav-button${view === "settings" ? " selected" : ""}`} type="button" onClick={() => openView("settings")}>
            <span aria-hidden="true">⚙</span> Settings
          </button>
          <div className="connection-state">
            <span className={`status-dot ${config?.forgejoConfigured ? "running" : "stopped"}`} />
            <span>{config?.forgejoConfigured ? "Forgejo connected" : "Anvil workspace"}</span>
          </div>
        </div>
        {user && <button className="sidebar-user" type="button" title="Your account" onClick={() => openView("settings")}>
          <span className="user-avatar" aria-hidden="true">{(user.name || user.email).slice(0, 1).toUpperCase()}</span>
          <span><strong>{user.name}</strong><small>{user.role === "admin" ? "Administrator" : user.email}</small></span>
        </button>}
      </aside>

      <section className="main-shell">
        <header className={`topbar${view === "workspace" && activeSession ? " workspace-header" : ""}`} ref={topbarRef}>
          <div className="topbar-context">
            <span className="topbar-kicker">{view === "start" ? "NEW SESSION" : view === "system" ? "MONITORING" : view === "tasks" || view === "reviews" ? "AUTOMATION" : view === "notes" ? "YOUR NOTES" : view === "settings" || view === "environments" ? "CONFIGURATION" : view === "home" ? "WORKSPACES" : view === "studio" ? "YOUR AGENTS" : "WORKSPACE"}</span>
            {view === "workspace" && activeSession ? (renamingSession ? (
              <form className="session-rename-form" onSubmit={(event) => { event.preventDefault(); void renameSession(activeSession.id, renameValue); }}>
                <input aria-label="Session name" value={renameValue} autoFocus maxLength={80} placeholder={`Automatic (${memorableName(activeSession.id)})`} onChange={(event) => setRenameValue(event.target.value)} onKeyDown={(event) => { if (event.key === "Escape") { event.stopPropagation(); renameActiveRef.current = false; setRenamingSession(false); } }} onBlur={() => void renameSession(activeSession.id, renameValue)} />
              </form>
            ) : (
              <button type="button" className="session-title-button" title="Rename workspace" onClick={() => { setRenameValue(activeSession.title || ""); renameActiveRef.current = true; setRenamingSession(true); }}><strong>{sessionDisplayName(activeSession)}</strong><span aria-hidden="true">✎</span></button>
            )) : <strong>{view === "start" ? "Start" : view === "system" ? "System health" : view === "tasks" ? "Schedules" : view === "reviews" ? "Pull request reviews" : view === "notes" ? "Notes" : view === "settings" ? "Settings" : view === "environments" ? "Environments" : view === "home" ? "All workspaces" : view === "studio" ? "Studio" : "Your coding workspace"}</strong>}
            {view === "workspace" && activeSession && !renamingSession && <span className="breadcrumb-thread"><span aria-hidden="true">›</span>{currentThread ? currentThread.name : "Main"}</span>}
            {activeSession && view === "workspace" && <span className={`topbar-status ${activeSession.status}`}><i />{activeSession.status === "restoring" ? "starting" : activeSession.status === "stopped" && activeSession.sleepReason === "idle" ? "sleeping" : activeSession.status}</span>}
            {activeSession && view === "workspace" && sleepLabel(activeSession.sleepsAt) && <span className="sleep-badge" title="Sandboxes stop after a while without use; files and history are kept">{sleepLabel(activeSession.sleepsAt)}</span>}
            {activeSession && view === "workspace" && activeSession.mode === "terminal" && <span className="agent-badge">{activeSession.agent === "claude" ? "Claude Code · Remote Control" : activeSession.agent === "codex" ? "Codex · Remote" : activeSession.agent === "gemini" ? "Gemini CLI" : "OpenCode terminal"}</span>}
            {activeSession?.model && view === "workspace" && <span className="model-badge" title="Model used by this session">{activeSession.model}</span>}
            {activeSession?.debugEnabled && view === "workspace" && <span className="debug-badge" title="Session commands have ANVIL_JDWP=1">JDWP enabled</span>}
          </div>
          <div className={`topbar-actions${mobileTopbarExpanded ? " mobile-expanded" : ""}`} onClick={(event) => { if ((event.target as HTMLElement).closest("button, a")) setMobileTopbarExpanded(false); }}>
            {activeSession && view === "workspace" && (
              <>
                {activeSession.mode === "opencode-web" && <span className="usage-summary">{activeSession.usage ? `${formatCost(activeSession.usage.cost)} used` : activeSession.status !== "running" ? "Cost unavailable" : usageUnavailableFor === activeSession.id ? "No cost yet" : "Cost loading…"}</span>}
                {activeSession.status === "running" && <button className="toolbar-button" type="button" title="Save what you installed in this sandbox as an environment" onClick={() => void saveAsEnvironment(activeSession)}>Save as environment</button>}
                {activeSession.workspacePath && <button className="toolbar-button ide-connect-button side-dup" type="button" onClick={() => { setIDEAccessError(""); setIdeDialogSessionId(activeSession.id); }}>Connect IDE</button>}
                {activeSession.pullRequestUrl && <a className="toolbar-button pull-request-link meta-dup" href={activeSession.pullRequestUrl} target="_blank" rel="noreferrer" aria-label="Open pull request" title="Open pull request">Open PR ↗</a>}
                {["opencode-web", "terminal"].includes(activeSession.mode) && <button className={`toolbar-button auto-start-button side-dup${activeSession.autoStart ? " on" : ""}`} type="button" aria-pressed={!!activeSession.autoStart} title="Start this sandbox again automatically when Anvil restarts while it was running" onClick={() => void toggleAutoStart(activeSession)}>{activeSession.autoStart ? "Auto-start on" : "Auto-start off"}</button>}
                {activeSession.status === "running" && <button className="toolbar-button stop-button quick-dup side-dup" disabled={busy} type="button" onClick={() => void stopSession(activeSession.id)}>{pendingAction === "stop" ? "Stopping…" : "Stop"}</button>}
                {canRestart(activeSession) && <button className="toolbar-button quick-dup side-dup" disabled={busy} type="button" onClick={() => void restartSession(activeSession.id)}>{pendingAction === "restart" ? "Restarting…" : activeSession.sleepReason === "idle" ? "Wake" : "Restart"}</button>}
                {activeSession.status === "running" && sleepLabel(activeSession.sleepsAt) && <button className="toolbar-button" type="button" title="Keep the sandbox running for two hours" onClick={() => void keepAwake(activeSession)}>Keep awake 2 h</button>}
                {activeSession.status === "running" && <button className="toolbar-button" type="button" disabled={busy} title="Stop the sandbox now; files, branch and history are kept" onClick={() => void sleepNow(activeSession)}>Sleep now</button>}
                <button className={`toolbar-button primary-toolbar-button publish-forge quick-dup${currentThread ? " thread-hidden" : ""}`} disabled={busy || !canPublish(activeSession)} type="button" onClick={() => void publishSession(activeSession.id)}>{pendingAction === "publish" ? <><SmithingMark working />Publishing…</> : "Publish changes"}{publishBurst ? <SparkBurst key={publishBurst} /> : null}</button>
                <button className="icon-button delete-icon side-dup" disabled={busy} type="button" title={pendingAction === "delete" ? "Deleting…" : "Delete workspace"} aria-label={pendingAction === "delete" ? "Deleting workspace" : "Delete workspace"} aria-busy={pendingAction === "delete"} onClick={() => void deleteSession(activeSession)}>{pendingAction === "delete" ? <span className="loader small" /> : "⌫"}</button>
              </>
            )}
            {config?.forgejoConfigured && <span className="forgejo-indicator"><i /> Forgejo</span>}
          </div>
          {activeSession && view === "workspace" && <div className="topbar-meta">
            {(currentThread?.branch || branchState?.current) && <span className="meta-branch" title="Branch"><svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true"><circle cx="6" cy="5" r="2" /><circle cx="6" cy="19" r="2" /><circle cx="18" cy="8" r="2" /><path d="M6 7v10M18 10c0 4-6 3-12 7" /></svg><code>{currentThread ? currentThread.branch : branchState?.current}</code></span>}
            {(currentThread ? currentThread.pullRequestUrl : activeSession.pullRequestUrl) && <a className="meta-link" href={currentThread ? currentThread.pullRequestUrl : activeSession.pullRequestUrl} target="_blank" rel="noreferrer">Pull request ↗</a>}
            {envLabel(activeSession) && <button type="button" className="meta-link" title="Environment this workspace started from" onClick={() => openView("environments")}>{envLabel(activeSession)}</button>}
            {repositoryName(activeSession.repo) && <span className="meta-repo">{repositoryName(activeSession.repo)}</span>}
            {currentThread && <ThreadActions key={currentThread.id} className="topbar-thread-actions" workspaceId={activeSession.id} thread={currentThread} onSelect={setActiveThread} onChanged={reloadThreads} onNotice={setMessage} />}
          </div>}
          {activeSession && view === "workspace" && <div className="mobile-quick-actions">
            {activeSession.status === "running" && <button className="quick-stop" disabled={busy} type="button" onClick={() => void stopSession(activeSession.id)}>{pendingAction === "stop" ? "Stopping…" : "Stop"}</button>}
            {canRestart(activeSession) && <button disabled={busy} type="button" onClick={() => void restartSession(activeSession.id)}>{pendingAction === "restart" ? "Restarting…" : activeSession.status === "running" ? "Restart" : "Start"}</button>}
            <button className="quick-publish publish-forge" disabled={busy || !canPublish(activeSession)} type="button" onClick={() => void publishSession(activeSession.id)}>{pendingAction === "publish" ? <><SmithingMark working />Publishing…</> : "Publish"}{publishBurst ? <SparkBurst key={publishBurst} /> : null}</button>
          </div>}
          {activeSession && view === "workspace" && <button className="mobile-topbar-toggle" type="button" aria-label={mobileTopbarExpanded ? "Hide more workspace actions" : "More workspace actions"} aria-expanded={mobileTopbarExpanded} onClick={() => setMobileTopbarExpanded((expanded) => !expanded)}>{mobileTopbarExpanded ? "×" : "⋯"}</button>}
        </header>

        {(apiOffline || (view === "tasks" && taskLoadError)) && <div className="api-health-banner" role="status">
          <span className="api-health-dot" />
          <div><strong>{apiOffline ? "Anvil API is not responding" : "Automated tasks are temporarily unavailable"}</strong><small>{apiOffline ? "Cached sessions are shown; task and workspace actions need the server. Check the Anvil service and Sandbox daemon." : taskLoadError}</small></div>
          <button type="button" onClick={() => { void refresh(); void refreshAuxiliary(); }}>Retry</button>
        </div>}

        <FinishToasts finishes={finishes} onOpen={openFinish} onDismiss={dismissFinish} />
        {message && <div className="toast" role="status"><span>{message}</span><button type="button" aria-label="Dismiss message" onClick={() => setMessage("")}>×</button></div>}

        {view === "start" ? (
          <QuickStart
            workspaces={sessions}
            loaded={sessionsLoaded}
            repositories={repositories}
            request={request}
            templateFor={(agent) => agent === "opencode" ? config?.defaultTemplate || defaultTemplate(agent) : defaultTemplate(agent)}
            workspaceRoot={config?.defaultWorkspaceRoot || ""}
            displayName={(workspace) => sessionDisplayName(workspace as Session)}
            repoName={repositoryName}
            onOpen={openFromStart}
            onChanged={() => void refresh()}
          />
        ) : view === "system" ? <SystemView onSession={(id) => { const session = sessions.find(item => item.id === id); if (session) selectSession(session); }} onTasks={() => setView("tasks")} /> : view === "settings" ? <SettingsView user={user} onSignOut={() => void onSignOut()} onOpenEnvironments={() => openView("environments")} /> : view === "environments" ? (
          <section className="tasks-view environments-view"><EnvironmentsPanel page /></section>
        ) : view === "home" || (view === "workspace" && !activeSession && sessionsLoaded && sessions.length > 0) ? (
          <WorkspacesHome
            workspaces={[...sessions].sort((left, right) => Number(!!right.isMain) - Number(!!left.isMain) || activityTime(right) - activityTime(left))}
            loaded={sessionsLoaded}
            displayName={(workspace) => sessionDisplayName(workspace as Session)}
            repoName={repositoryName}
            envName={envLabel}
            onOpen={(workspace) => selectSession(workspace as Session)}
            onStart={(workspace) => { const session = workspace as Session; if (session.sleepReason !== "idle" && canRestart(session)) void restartSession(session.id); selectSession(session); }}
            onNew={() => openNewSession()}
          />
        ) : view === "studio" ? (
          <Studio
            workspaces={studioWorkspaces}
            loaded={sessionsLoaded}
            ledger={studioProgress.ledger}
            settled={studioProgress.settled}
            visible={pageVisible}
            displayName={(workspace) => sessionDisplayName(workspace)}
            repoName={repositoryName}
            canWake={(workspace) => canRestart(workspace as Session)}
            onOpen={(workspace, thread) => openFromStart(workspace.id, thread)}
            onWake={(workspace) => restartSession(workspace.id)}
            onStartAgent={async (workspace, thread) => { await request(`/sessions/${encodeURIComponent(workspace.id)}/agent/start`, { method: "POST", body: JSON.stringify({ thread }) }); await refresh(); }}
            onStopAgent={async (workspace, thread) => { await request(`/sessions/${encodeURIComponent(workspace.id)}/agent/stop`, { method: "POST", body: JSON.stringify({ thread }), signal: AbortSignal.timeout(90 * 1000) }); await refresh(); }}
            onStopWorkspace={async (workspace) => { await request(`/sessions/${encodeURIComponent(workspace.id)}/stop`, { method: "POST", signal: AbortSignal.timeout(2 * 60 * 1000) }); await refresh(); }}
            renderAgent={(workspace, thread, kind) => kind === "claude"
              ? <ClaudeChat key={`${workspace.id}-chat-${thread || ""}`} sessionId={workspace.id} thread={thread} autoStart={false} />
              : workspace.mode === "opencode-web" && !thread
              ? <OpenCodeChat key={workspace.id} session={workspace} model={selectedModel} models={modelOptions} onModelChange={setModel} onModelsChange={setModelOptions} readOnly={workspace.status !== "running" || !(workspace as Session).sandbox?.webURL} />
              : <TerminalSurface key={`${workspace.id}-${thread || ""}`} session={workspace} shell={false} thread={thread} autoFocus />}
            onOpenRuns={() => openView("tasks")}
            onOpenReview={(review, run) => {
              // The Reviews page opens on the review from the address.
              const params = new URLSearchParams(window.location.search);
              params.set("view", "reviews"); params.set("review", review); params.set("run", run);
              window.history.replaceState(window.history.state, "", `${window.location.pathname}?${params}`);
              openView("reviews");
            }}
            onNew={() => openNewSession()}
          />
        ) : view === "notes" ? (
          <section className="tasks-view notes-page">
            <div className="schedules-header"><div><h1>Notes</h1></div></div>
            <NotesView repositories={repositories} repoName={repositoryName} pageVisible={pageVisible} onOpenWorkspace={openFromStart} onChanged={setOpenNotes}
              workspaces={sessions.map((session) => ({ id: session.id, title: sessionDisplayName(session), repo: session.repo, status: session.status,
                claude: session.mode === "terminal" && session.agent === "claude",
                threads: (session.threads || []).filter((thread) => (thread.agent || session.agent) === "claude").map((thread) => ({ id: thread.id, name: thread.name })) }))} />
          </section>
        ) : view === "reviews" ? (
          <section className="tasks-view reviews-page">
            <div className="schedules-header"><div><h1>Reviews</h1></div></div>
            <PullRequestReviews repositories={repositories} repoName={repositoryName} pageVisible={pageVisible}
              workspaceName={(id) => { const session = sessions.find((item) => item.id === id); return session && sessionDisplayName(session); }}
              onOpenWorkspace={openFromStart} onChanged={setReviewsNeedYou} />
          </section>
        ) : view === "tasks" ? (
          <TasksView
            key={taskPrefill?.nonce ?? "tasks"}
            tasks={tasks}
            repositories={repositories}
            repoName={repositoryName}
            modelGroups={sessionModelGroups}
            defaultModel={selectedModel || config?.defaultModel || ""}
            defaultTemplate={config?.defaultTemplate}
            defaultWorkspaceRoot={config?.defaultWorkspaceRoot}
            initialRepo={taskPrefill?.repo}
            initialBaseBranch={taskPrefill?.baseBranch}
            pageVisible={pageVisible}
            tasksLoaded={tasksLoaded || tasks.length > 0}
            onTasksChanged={refreshAuxiliary}
          />
        ) : activeSession ? (
          <section className="workspace-area">
            <div className="branch-toolbar">
              <button className="mobile-branch-toggle" type="button" aria-expanded={mobileBranchControlsOpen} onClick={() => setMobileBranchControlsOpen((open) => !open)}>{mobileBranchControlsOpen ? "Hide workspace controls" : `Branch ${branchState?.current || (branchError ? "unavailable" : "loading")} · Controls`}</button>
              <div className={`mobile-branch-controls${mobileBranchControlsOpen ? " mobile-open" : ""}`}>
                <div className="branch-toolbar-main">
                  <span className="branch-toolbar-label">Branch</span>
                  <select aria-label="Current git branch" value={branchState?.current || ""} disabled={gitBusy || !branchState} onChange={(event) => void switchBranch(event.target.value)}>
                    {!branchState?.current && <option value="">{branchState ? "Select a branch…" : branchError ? "Branches unavailable" : "Loading branches…"}</option>}
                    {branchState?.branches.map((branch) => <option key={branch.name} value={branch.name}>{branch.remote ? `Remote · ${branch.name}` : branch.name}</option>)}
                  </select>
                  <button type="button" disabled={!branchState || gitBusy} onClick={() => { setCreatingBranch((open) => !open); setBranchName(""); }}>＋ New branch</button>
                  <button className="pull-main-button" type="button" disabled={!branchState?.default || gitBusy} onClick={() => void pullDefaultBranch()}>{gitBusy ? "Working…" : `Pull ${branchState?.default || "main"}`}</button>
                  <button type="button" disabled={!branchState?.current || gitBusy} onClick={() => { setShowCommitForm((open) => !open); setCommitMessage(`Update ${activeSession.title || "workspace changes"}`); }}>Commit &amp; push</button>
                  <button className={activeSession.isMain ? "main-session-active" : ""} type="button" onClick={() => void setMainSandbox(activeSession)}>{activeSession.isMain ? "Main sandbox ✓" : "Make main"}</button>
                  <button type="button" disabled={!activeSession.repo} onClick={() => openNewSession({ repo: activeSession.repo, isMain: false, baseBranch: disposableBaseBranch })}>New disposable</button>
                  <button type="button" disabled={!activeSession.repo} onClick={openTaskFromMain}>Run task</button>
                </div>
                {creatingBranch && <form className="branch-create-form" onSubmit={(event) => void createBranch(event)}>
                  <label className="sr-only" htmlFor="new-branch-name">New branch name</label>
                  <input id="new-branch-name" autoFocus value={branchName} onChange={(event) => setBranchName(event.target.value)} placeholder="feature/my-change" />
                  <button type="submit" disabled={gitBusy || !branchName.trim()}>Create</button>
                  <button type="button" className="branch-cancel-button" onClick={() => setCreatingBranch(false)}>Cancel</button>
                </form>}
                {showCommitForm && <form className="branch-create-form commit-push-form" onSubmit={(event) => void commitAndPushBranch(event)}>
                  <label className="sr-only" htmlFor="commit-message">Commit message</label>
                  <input id="commit-message" value={commitMessage} onChange={(event) => setCommitMessage(event.target.value)} placeholder="Commit message" />
                  <button type="submit" disabled={gitBusy || !commitMessage.trim()}>{gitBusy ? "Pushing…" : "Commit & push"}</button>
                  <button type="button" className="branch-cancel-button" onClick={() => setShowCommitForm(false)}>Cancel</button>
                </form>}
                {branchError && <p className="branch-error" role="alert">{branchError}</p>}
              </div>
            </div>
            <div className="mobile-workspace-tabs" role="group" aria-label="Workspace views">
              <button className={mobileWorkspacePane === "chat" ? "active" : ""} type="button" aria-pressed={mobileWorkspacePane === "chat"} onClick={() => setMobileWorkspacePane("chat")}>Chat</button>
              <button className={mobileWorkspacePane === "tools" && workspaceTab === "terminal" ? "active" : ""} type="button" aria-pressed={mobileWorkspacePane === "tools" && workspaceTab === "terminal"} onClick={() => { setMobileWorkspacePane("tools"); setWorkspaceTab("terminal"); }}>Shell</button>
              <button className={mobileWorkspacePane === "tools" && workspaceTab === "review" ? "active" : ""} type="button" aria-pressed={mobileWorkspacePane === "tools" && workspaceTab === "review"} onClick={() => { setMobileWorkspacePane("tools"); setWorkspaceTab("review"); }}>Review{reviewCount > 0 && <span className="tab-count">{reviewCount}</span>}</button>
              {previewPort ? <a className="mobile-preview-link" href={previewUrl(activeSession, previewPort)} target="_blank" rel="noreferrer" aria-label={`Open app preview on port ${previewPort} in a new tab`}>Preview ↗</a> : <button type="button" aria-pressed={mobileWorkspacePane === "tools" && workspaceTab === "preview"} onClick={() => { setMobileWorkspacePane("tools"); setWorkspaceTab("preview"); }}>Preview</button>}
              <a className="mobile-preview-link" href={`/sessions/${encodeURIComponent(activeSession.id)}/editor/open`} target="_blank" rel="noreferrer">Editor ↗</a>
            </div>
            <div className="workspace-tabs" role="tablist" aria-label="Workspace panels">
              {workspaceLayout === "tabs" && <button className={workspaceTab === "agent" ? "active" : ""} type="button" role="tab" aria-selected={workspaceTab === "agent"} onClick={() => chooseWorkspaceTab("agent")}>Agent</button>}
              <button className={workspaceTab === "preview" ? "active" : ""} type="button" role="tab" aria-selected={workspaceTab === "preview"} onClick={() => chooseWorkspaceTab("preview")}>Preview{previewPorts.length > 0 && <i className="tab-live-dot" />}</button>
              <button className={workspaceTab === "terminal" ? "active" : ""} type="button" role="tab" aria-selected={workspaceTab === "terminal"} onClick={() => chooseWorkspaceTab("terminal")}>Terminal</button>
              <button className={workspaceTab === "api" ? "active" : ""} type="button" role="tab" aria-selected={workspaceTab === "api"} onClick={() => chooseWorkspaceTab("api")}>API</button>
              <button className={workspaceTab === "review" ? "active" : ""} type="button" role="tab" aria-selected={workspaceTab === "review"} onClick={() => chooseWorkspaceTab("review")}>Review{reviewCount > 0 && <span className="tab-count">{reviewCount}</span>}</button>
              <button className={workspaceTab === "editor" ? "active" : ""} type="button" role="tab" aria-selected={workspaceTab === "editor"} onClick={() => chooseWorkspaceTab("editor")}>Editor</button>
              <span className="workspace-tabs-spacer" />
              <button className="workspace-tabs-toggle" type="button" aria-pressed={workspaceLayout === "split"} title="Show the agent and the tools side by side" onClick={() => changeWorkspaceLayout(workspaceLayout === "split" ? "tabs" : "split")}>Side by side</button>
              <button className="workspace-tabs-toggle details-toggle" type="button" aria-pressed={sideOpen} title={sideOpen ? "Hide details" : "Show connections, sandbox and workspace options"} onClick={() => setSideOpen((open) => !open)}>Details</button>
            </div>
            <div className="workspace-body">
            {hasThreads && <WorkspaceSessions workspaceId={activeSession.id} threads={threads} limit={threadLimit} running={activeSession.status === "running"} mainBranch={branchState?.current} mainState={activeSession.agentState} mainWorkingSince={activeSession.agentWorkingSince} mainOutputRate={activeSession.agentOutputRate} active={activeThread} onSelect={(id) => { setActiveThread(id); setMobileWorkspacePane("chat"); if (workspaceLayout === "tabs") setWorkspaceTab("agent"); }} onChanged={reloadThreads} onNotice={setMessage} />}
            {currentThread && <ThreadActions key={currentThread.id} className="ws-thread-bar" workspaceId={activeSession.id} thread={currentThread} onSelect={setActiveThread} onChanged={reloadThreads} onNotice={setMessage} />}
            <div className={`workspace-grid layout-${workspaceLayout} tab-${workspaceTab}`} style={{ "--chat-width": `${chatWidth}fr`, "--inspector-width": `${100 - chatWidth}fr` } as React.CSSProperties}>
              <section className={`chat-panel${mobileWorkspacePane === "tools" ? " mobile-pane-hidden" : ""}`}>
                {activeSession.status === "creating" || (activeSession.mode === "terminal" && activeSession.status === "restoring") ? (
                  <div className="chat-content">
                    <div className="workspace-placeholder"><span className="forge-loader"><SmithingMark working size={30} /></span><strong>{activeSession.status === "creating" ? "Preparing your sandbox" : "Waking up your sandbox"}</strong><p>Cloning the repository and starting the workspace…</p></div>
                  </div>
                ) : activeSession.status === "running" && (activeSession.mode === "terminal" || activeThread) ? (
                  <>
                    <div className="panel-toolbar chat-toolbar">
                      <div className="panel-heading"><span className="panel-icon chat-icon">›_</span><div><strong>{activeThread ? `Session · ${currentThread?.name || activeThread}` : activeSession.agent === "claude" ? "Claude Code" : activeSession.agent === "codex" ? "Codex" : "Agent terminal"}</strong><small>{activeSession.agent === "claude" ? <>Remote Control starts automatically; continue in the Claude app</> : activeSession.agent === "codex" ? <>Pair the ChatGPT app to continue on your phone</> : `Interactive ${activeSession.agent || "agent"} session`}</small></div></div>
                      {chatAgent === "codex" && shownAgentView === "terminal" && <div className="codex-toolbar"><CodexRemote key={`${activeSession.id}-${activeThread}`} sessionId={activeSession.id} thread={activeThread || undefined} onRestarted={() => setAgentTerminalRun((run) => run + 1)} /></div>}
                      {chatHasApp && <AgentViewToggle view={shownAgentView} onChange={changeAgentView} chat={chatAgent === "claude"} />}
                    </div>
                    <div className="chat-content">
                    {chatHasApp && shownAgentView === "chat"
                      ? <ClaudeChat key={`${activeSession.id}-chat-${activeThread}`} sessionId={activeSession.id} thread={activeThread || undefined} onShowTerminal={() => changeAgentView("terminal")} />
                      : chatHasApp && shownAgentView === "app"
                      ? <AgentLink key={`${activeSession.id}-${activeThread}`} sessionId={activeSession.id} thread={activeThread || undefined} agent={chatAgent as "claude" | "codex"} onShowTerminal={() => changeAgentView("terminal")} onRestarted={() => setAgentTerminalRun((run) => run + 1)} />
                      : <TerminalSurface key={`${activeSession.id}-agent-${activeThread}-${agentTerminalRun}`} session={activeSession} shell={false} thread={activeThread || undefined} />}
                    </div>
                  </>
                ) : activeSession.mode === "opencode-web" ? (
                  <OpenCodeChat key={activeSession.id} session={activeSession} model={selectedModel} models={modelOptions} onModelChange={setModel} onModelsChange={setModelOptions} readOnly={activeSession.status !== "running" || !activeSession.sandbox?.webURL} onRestart={canRestart(activeSession) ? () => void restartSession(activeSession.id) : undefined} />
                ) : (
                  <div className="chat-content">
                    <div className="workspace-placeholder"><span className="placeholder-icon">⌁</span><strong>{activeSession.status === "running" ? "Chat is not available for this session" : activeSession.sleepReason === "idle" ? "This workspace is sleeping" : `Sandbox ${activeSession.status}`}</strong><p>{activeSession.error || (activeSession.sleepReason === "idle" ? "Its sandbox stopped after a while without use. Files, branches and agent history are kept; waking takes a few seconds." : "Restart this session to bring its workspace back online.")}</p>{canRestart(activeSession) && <button className="action-button compact" type="button" onClick={() => void restartSession(activeSession.id)}>{activeSession.sleepReason === "idle" ? "Wake" : "Restart session"}</button>}</div>
                  </div>
                )}
              </section>

              <div className="workspace-divider" role="separator" aria-label="Resize chat and tools panels" aria-orientation="vertical" aria-valuemin={32} aria-valuemax={78} aria-valuenow={Math.round(chatWidth)} tabIndex={0} onPointerDown={startWorkspaceResize} onPointerMove={moveWorkspaceResize} onPointerUp={stopWorkspaceResize} onPointerCancel={stopWorkspaceResize} onKeyDown={keyboardWorkspaceResize} />

              <section className={`inspector-panel${mobileWorkspacePane === "chat" ? " mobile-pane-hidden" : ""}`}>
                <div className="inspector-tabs" role="tablist" aria-label="Workspace tools">
                  <button className={workspaceTab === "preview" ? "active" : ""} type="button" role="tab" aria-selected={workspaceTab === "preview"} onClick={() => { setWorkspaceTab("preview"); setMobileWorkspacePane("tools"); }}><span>▣</span> Preview{previewPorts.length > 0 && <i className="tab-live-dot" />}</button>
                  <button className={workspaceTab === "terminal" ? "active" : ""} type="button" role="tab" aria-selected={workspaceTab === "terminal"} onClick={() => { setWorkspaceTab("terminal"); setMobileWorkspacePane("tools"); }}><span>›_</span> Terminal</button>
                  <button className={workspaceTab === "api" ? "active" : ""} type="button" role="tab" aria-selected={workspaceTab === "api"} onClick={() => { setWorkspaceTab("api"); setMobileWorkspacePane("tools"); }}><span>⇄</span> API</button>
                  <button className={workspaceTab === "editor" ? "active" : ""} type="button" role="tab" aria-selected={workspaceTab === "editor"} onClick={() => { setWorkspaceTab("editor"); setMobileWorkspacePane("tools"); }}>Editor</button>
                  <button className={workspaceTab === "review" ? "active" : ""} type="button" role="tab" aria-selected={workspaceTab === "review"} onClick={() => { setWorkspaceTab("review"); setMobileWorkspacePane("tools"); }}>Review{reviewCount > 0 && <span className="tab-count">{reviewCount}</span>}</button>
                </div>
                <div className={`inspector-content${workspaceTab === "preview" ? " is-active" : ""}`} aria-hidden={workspaceTab !== "preview"}>
                  <div className="preview-toolbar">
                    <div className="address-bar"><span className={`browser-dot${previewPort ? " online" : ""}`} />
                      {previewPort ? <select aria-label="Preview port" value={previewPort} onChange={(event) => setPreviewPort(Number(event.target.value))}>{previewPorts.map((port) => <option value={port} key={port}>localhost:{port}</option>)}</select> : <span className="preview-address-placeholder">Waiting for app…</span>}
                    </div>
                    {previewPort ? <><button className="preview-note-button" type="button" title="Point at something in the preview and note it" onClick={() => { if (previewFrame.current) setNoteTarget({ kind: "preview", frame: previewFrame.current, sessionId: activeSession.id, port: previewPort, thread: currentThread?.id, canSend: chatAgent === "claude" && (!!currentThread || activeSession.mode === "terminal"), agentName: currentThread ? currentThread.name : "this workspace's agent" }); }}>✎ Note</button><button className="preview-icon-button" type="button" title="Reload preview" aria-label="Reload preview" onClick={() => setPreviewFrameRevision((revision) => revision + 1)}>↻</button><a className="preview-icon-button preview-external" href={previewUrl(activeSession, previewPort)} target="_blank" rel="noreferrer" title="Open preview in new tab" aria-label="Open preview in new tab">↗</a></> : <button className="preview-icon-button" type="button" title="Check preview ports again" aria-label="Check preview ports again" onClick={() => setPreviewScanNonce((nonce) => nonce + 1)}>↻</button>}
                  </div>
                  {activeSession.status !== "running" ? (
                    <div className="preview-empty">{activeSession.status === "creating" || activeSession.status === "restoring" ? <span className="forge-loader small"><SmithingMark working size={22} /></span> : <span className="preview-empty-icon">▧</span>}<strong>{activeSession.status === "creating" ? "Preparing your sandbox…" : activeSession.status === "restoring" ? "Restarting your sandbox…" : "The sandbox is not running"}</strong><p>{activeSession.status === "creating" || activeSession.status === "restoring" ? "The preview starts watching for your app once the sandbox is up." : "Restart the session to preview your app."}</p></div>
                  ) : previewPort ? <iframe ref={previewFrame} key={`${activeSession.id}-${previewPort}-${previewFrameRevision}`} className="preview-frame" title={`Application preview on port ${previewPort}`} src={previewUrl(activeSession, previewPort)} /> : (
                    <div className="preview-empty"><span className="preview-empty-icon">▧</span><strong>Your app will appear here</strong><p>Start a dev server in the terminal and Anvil will pick it up automatically.</p><code>npm run dev -- --host 0.0.0.0</code><small>Watching ports 5173, 3000, 4173, 8080 and 8000</small><button type="button" onClick={() => setWorkspaceTab("terminal")}>Open terminal <span>→</span></button></div>
                  )}
                </div>
                <div className={`inspector-content terminal-content${workspaceTab === "terminal" ? " is-active" : ""}`} aria-hidden={workspaceTab !== "terminal"}>
                  <div className="terminal-toolbar"><div><span className="terminal-live-dot" /><strong>Sandbox shell</strong><small>{repositoryName(activeSession.repo) || activeSession.workspacePath || "Workspace"}</small></div><span className="terminal-tools-label">bash</span></div>
                  {activeSession.status === "running" ? (openedTools[`${activeSession.id}:terminal`] ? <TerminalSurface key={`${activeSession.id}-shell-${activeThread}`} session={activeSession} shell thread={activeThread || undefined} /> : null) : <div className="terminal-unavailable">Start or restart the sandbox to open a shell.</div>}
                </div>
                <div className={`inspector-content api-content${workspaceTab === "api" ? " is-active" : ""}`} aria-hidden={workspaceTab !== "api"}>
                  {openedTools[`${activeSession.id}:api`] && <ApiClient key={activeSession.id} sessionId={activeSession.id} ports={previewPorts} port={previewPort} onPortChange={setPreviewPort} />}
                </div>
                <div className={`inspector-content editor-content${workspaceTab === "editor" ? " is-active" : ""}`} aria-hidden={workspaceTab !== "editor"}>
                  <div className="editor-empty"><span className="preview-empty-icon">⌘</span><strong>Open this workspace in VS Code</strong><p>The editor opens in a full-size browser tab and shares this session's files with chat and terminal.</p>{activeSession.status === "running" ? <a className="action-button compact" href={`/sessions/${encodeURIComponent(activeSession.id)}/editor/open`} target="_blank" rel="noreferrer">Open VS Code Web ↗</a> : <p>Start or restart the sandbox before opening the editor.</p>}</div>
                </div>
                <div className={`inspector-content review-content${workspaceTab === "review" ? " is-active" : ""}`} aria-hidden={workspaceTab !== "review"}>
                  <div className="review-toolbar"><div><strong>Working tree review</strong><small>{reviewData?.branch.diffStat || (reviewLoading ? "Loading changes…" : "Compared with HEAD")}</small></div><button type="button" onClick={() => { setReviewError(""); if (activeSession.workspacePath) void request<ReviewData>(`/sessions/${encodeURIComponent(activeSession.id)}/diff`).then(setReviewData).catch((error) => setReviewError(error instanceof Error ? error.message : String(error))); }}>Refresh</button></div>
                  {reviewError ? <div className="review-empty" role="alert">{reviewError}</div> : activeSession.status === "creating" ? <div className="review-empty"><span className="loader" /><span>Changes appear here once the repository is cloned.</span></div> : reviewLoading && !reviewData ? <div className="review-empty">Loading workspace changes…</div> : reviewData && !reviewData.diff && !reviewData.branch.addedUntracked?.length && !reviewData.branch.deleted?.length && !reviewData.branch.renamed?.length ? <div className="review-empty"><strong>No uncommitted changes</strong><span>Changes made in this session will appear here.</span></div> : <>
                    {!!reviewData?.branch.addedUntracked?.length && <div className="review-untracked"><strong>Untracked files</strong>{reviewData.branch.addedUntracked.map((file) => <code key={file}>＋ {file}</code>)}<small>Untracked file contents are not included in the Git diff until staged.</small></div>}
                    {!!reviewData?.branch.deleted?.length && <div className="review-untracked"><strong>Deleted files</strong>{reviewData.branch.deleted.map((file) => <code key={file}>− {file}</code>)}</div>}
                    {reviewData?.diff ? <pre className="review-diff">{reviewData.diff.split("\n").map((line, index) => <span className={line.startsWith("+") && !line.startsWith("+++") ? "added" : line.startsWith("-") && !line.startsWith("---") ? "removed" : line.startsWith("@@") ? "hunk" : line.startsWith("diff ") || line.startsWith("index ") ? "meta" : ""} key={`${index}-${line}`}>{line}{"\n"}</span>)}</pre> : null}
                  </>}
                </div>
              </section>
            </div>
            {sideOpen && <WorkspaceSide
              workspace={activeSession}
              branch={currentThread ? currentThread.branch : branchState?.current}
              tasks={tasks}
              idleTimeoutMinutes={config?.idleTimeoutMinutes}
              busy={busy}
              canRestart={canRestart(activeSession)}
              onTogglePin={() => void setMainSandbox(activeSession)}
              onToggleAutoStart={() => void toggleAutoStart(activeSession)}
              onConnectIDE={() => { setIDEAccessError(""); setIdeDialogSessionId(activeSession.id); }}
              onStop={() => void stopSession(activeSession.id)}
              onRestart={() => void restartSession(activeSession.id)}
              onDelete={() => void deleteSession(activeSession)}
              onManageConnections={() => openView("settings")}
              onOpenSchedules={() => openView("tasks")}
              onClose={() => setSideOpen(false)}
            />}
            </div>
            <footer className="workspace-footer"><span><i className={`status-dot ${activeSession.status}`} /> {activeSession.status === "running" ? "Sandbox running" : activeSession.status}</span><span>{repositoryName(activeSession.repo) || activeSession.repo}</span>{activeSession.mode === "opencode-web" && <span className="workspace-usage-summary">{activeSession.usage ? `${formatCost(activeSession.usage.cost)} used` : activeSession.status !== "running" ? "Cost unavailable" : usageUnavailableFor === activeSession.id ? "No cost yet" : "Cost loading…"}</span>}<span>{activeSession.sandbox?.name || activeSession.id}</span></footer>
          </section>
        ) : !sessionsLoaded ? (
          <section className="welcome-view loading-view" aria-busy="true">
            <div className="workspace-placeholder"><span className="forge-loader"><SmithingMark working size={30} /></span><strong>Loading your workspaces…</strong></div>
          </section>
        ) : (
          <section className="welcome-view">
            <div className="welcome-copy"><span className="welcome-spark">✳</span><p className="eyebrow">YOUR AI CODING WORKSPACE</p><h1>Make something<br /><em>worth shipping.</em></h1><p>Start a session to chat with an agent, run your app, and see the result without leaving your workspace.</p><button className="action-button" type="button" onClick={() => openNewSession()}>Start a new session <span>↗</span></button></div>
            <div className="welcome-art" aria-hidden="true"><div className="art-window"><div className="art-window-top"><i /><i /><i /><span>localhost:5173</span></div><div className="art-window-body"><div className="art-nav" /><div className="art-title" /><div className="art-title short" /><div className="art-cards"><i /><i /><i /></div><div className="art-glow" /></div></div><div className="art-chat"><span>✳</span><i /><i className="short" /><b>Building your idea…</b></div></div>
          </section>
        )}
      </section>

      {ideDialogSession && <div className="modal-backdrop" role="presentation" onMouseDown={(event) => { if (event.target === event.currentTarget) setIdeDialogSessionId(null); }}>
        <section className="new-session-modal ide-connection-modal" role="dialog" aria-modal="true" aria-labelledby="ide-connection-title">
          <button className="modal-close" type="button" aria-label="Close IDE connection details" onClick={() => setIdeDialogSessionId(null)}>×</button>
          <span className="modal-mark">↗</span>
          <p className="eyebrow">REMOTE IDE</p>
          <h2 id="ide-connection-title">Open this session in GoLand</h2>
          <p className="modal-description">JetBrains Gateway connects over SSH and opens the session workspace on the Anvil host. It does not use SSHFS or macFUSE.</p>

          <label htmlFor="ide-ssh-host">SSH host or alias</label>
          <input id="ide-ssh-host" value={ideHost} onChange={(event) => setIDEHost(event.target.value)} placeholder="anvil.example.com" />
          <label>SSH user</label>
          <div className="ide-connection-value">{config?.ideAccessUser || "Not configured on Anvil"}</div>
          <label>Remote project path</label>
          <div className="ide-path-row"><code className="ide-connection-value ide-workspace-path">{ideDialogSession.workspacePath || "Workspace path unavailable"}</code><button className="toolbar-button" type="button" disabled={!ideDialogSession.workspacePath} onClick={() => void copyIDEWorkspacePath()}>{idePathCopied ? "Copied" : "Copy path"}</button></div>

          <ol className="ide-connection-steps">
            <li>In GoLand, choose <strong>Remote Development → SSH</strong>.</li>
            <li>Connect to <code>{ideHost || "your Anvil SSH host"}</code> as <code>{config?.ideAccessUser || "the configured IDE user"}</code>.</li>
            <li>Select GoLand as the backend and open the remote project path above.</li>
          </ol>
          <p className="ide-connection-note">Anvil sessions stay private by default. Granting access applies permissions only to this session’s workspace, including files the agent creates.</p>
          {ideAccessError && <p className="ide-access-error" role="alert">{ideAccessError}</p>}

          {ideDialogSession.ideAccessUser ? (
            <div className="ide-access-controls"><span className="ide-access-status">IDE access granted to {ideDialogSession.ideAccessUser}</span><button className="toolbar-button" type="button" disabled={ideAccessBusy || !config?.ideAccessEnabled} onClick={() => void changeIDEAccess(false)}>{ideAccessBusy ? "Updating…" : "Revoke access"}</button></div>
          ) : config?.ideAccessEnabled ? (
            <button className="action-button ide-access-grant" type="button" disabled={ideAccessBusy || !ideDialogSession.workspacePath} onClick={() => void changeIDEAccess(true)}>{ideAccessBusy ? "Granting access…" : `Grant access to ${config.ideAccessUser}`}</button>
          ) : (
            <div className="ide-access-requirement" role="status">An Anvil administrator must set <code>ANVIL_IDE_USER</code> to enable per-session access grants.</div>
          )}
        </section>
      </div>}

      {showNewSession && <div className="modal-backdrop" role="presentation" onMouseDown={(event) => { if (event.target === event.currentTarget) setShowNewSession(false); }}>
        <section className="new-session-modal" role="dialog" aria-modal="true" aria-labelledby="new-session-title">
          <button className="modal-close" type="button" aria-label="Close dialog" onClick={() => setShowNewSession(false)}>×</button>
          <span className="modal-mark">✳</span><p className="eyebrow">NEW WORKSPACE</p><h2 id="new-session-title">What are we building?</h2><p className="modal-description">Choose a repository. Anvil creates an isolated sandbox for your session.</p>
          <fieldset className="start-cards">
            <legend>Start from</legend>
            <div className="start-card-grid">
              {[
                { key: "claude", name: "Claude Code", sub: "Terminal agent · Remote Control" },
                { key: "codex", name: "Codex", sub: "Terminal agent · ChatGPT Remote" },
                { key: "opencode-web", name: "Agent chat", sub: "OpenCode in the browser" },
                { key: "terminal", name: "Other agent", sub: "OpenCode or Gemini CLI terminal" }
              ].map((choice) => {
                const current = selectedTemplateId ? "" : sessionMode === "opencode-web" ? "opencode-web" : sessionAgent === "claude" ? "claude" : sessionAgent === "codex" ? "codex" : "terminal";
                return <button key={choice.key} type="button" className={`start-card${current === choice.key ? " selected" : ""}`} aria-pressed={current === choice.key} onClick={() => {
                  chooseWorkspaceTemplate("");
                  if (choice.key === "claude" || choice.key === "codex") { setSessionMode("terminal"); setSessionAgent(choice.key); }
                  else if (choice.key === "terminal") { setSessionMode("terminal"); if (sessionAgent === "claude" || sessionAgent === "codex") setSessionAgent("opencode"); }
                  else setSessionMode("opencode-web");
                }}><strong>{choice.name}</strong><small>{choice.sub}</small></button>;
              })}
              {workspaceTemplates.filter((template) => template.image).map((template) => <button key={template.id} type="button" className={`start-card template${selectedTemplateId === template.id ? " selected" : ""}`} aria-pressed={selectedTemplateId === template.id} title={template.image} onClick={() => chooseWorkspaceTemplate(template.id)}><strong>{template.name}</strong><small>{template.description || startChoiceFor(template.mode, template.agent).label}</small></button>)}
            </div>
            <small className="model-help">{workspaceTemplates.length > 0 ? "Your own templates are managed in Settings." : "Add your own sandbox images as templates in Settings."}</small>
          </fieldset>
          <label htmlFor="repo-select">Repository</label>
          {!manualRepo && repositories.length > 0 ? <RepositoryPicker id="repo-select" repositories={repositories} value={repo} onChange={(nextRepo) => { setRepo(nextRepo); setSessionBaseBranch(""); setCreateAsMain(true); }} /> : <input id="repo-select" value={repo} onChange={(event) => { const nextRepo = event.target.value; setRepo(nextRepo); setSessionBaseBranch(""); setCreateAsMain(true); }} placeholder="ssh://git@host/owner/repo.git" />}
          {repositoryWarnings.map((warning) => <p className="repo-picker-warning" role="status" key={warning.source + warning.message}><strong>{warning.source}:</strong> {warning.message}</p>)}
          {repositories.length > 0 && <button className="manual-repo-toggle" type="button" onClick={() => setManualRepo((value) => !value)}>{manualRepo ? "Choose from repository list" : "Enter repository URL instead"}</button>}
          <label className="main-session-toggle"><input type="checkbox" checked={createAsMain} onChange={(event) => setCreateAsMain(event.target.checked)} /><span><strong>Keep as this repository’s Main sandbox</strong><small>One Main sandbox is pinned per repository. Replacing it keeps the previous session available under Disposable sessions.</small></span></label>
          <label className="main-session-toggle"><input type="checkbox" checked={autoStartNew} onChange={(event) => setAutoStartNew(event.target.checked)} /><span><strong>Start automatically when Anvil restarts</strong><small>If Anvil restarts while this sandbox is running, it is started again. Stopping it yourself keeps it stopped.</small></span></label>
          <label htmlFor="session-base-branch">Start from branch (optional)</label>
          <input id="session-base-branch" value={sessionBaseBranch} onChange={(event) => setSessionBaseBranch(event.target.value)} placeholder="Repository default branch" />
          <small className="model-help">Sessions clone the latest pushed version of this branch. Uncommitted changes in another session are not copied.</small>
          {sessionMode === "terminal" && sessionAgent === "claude" && <small className="model-help">Uses the Anthropic key from Settings, or sign in with <code>/login</code>. Remote Control starts automatically, so you can continue in the Claude app on your Mac or phone.</small>}
          <label className="debug-toggle"><input type="checkbox" checked={enableJavaDebug} onChange={(event) => setEnableJavaDebug(event.target.checked)} /><span><strong>Enable JVM remote debugging</strong><small>Sets ANVIL_JDWP=1 for sandbox commands. Configure your app to start JDWP on 127.0.0.1:5005 only when this flag is set.</small></span></label>
          {sessionMode === "terminal" && sessionAgent === "codex" && <small className="model-help">Uses the OpenAI key from Settings, or press <strong>Sign in with ChatGPT</strong> above the terminal once it opens. With a ChatGPT sign-in, <strong>Pair phone</strong> lets you continue in the ChatGPT app on your phone.</small>}
          {sessionMode === "terminal" && sessionAgent !== "claude" && sessionAgent !== "codex" && <><label htmlFor="session-agent">Terminal agent</label><select id="session-agent" disabled={!!selectedTemplateId} value={sessionAgent} onChange={(event) => setSessionAgent(event.target.value)}><option value="opencode">OpenCode</option><option value="gemini">Gemini CLI</option></select></>}
          {(sessionMode === "opencode-web" || sessionAgent === "opencode") && <><label htmlFor="session-model">Provider and model</label><select id="session-model" value={selectedModel} onChange={(event) => setModel(event.target.value)}>{sessionModelGroups.map((group) => <optgroup label={group.providerName} key={group.providerId}>{group.options.map((option) => <option value={option.value} key={option.value}>{option.label}</option>)}</optgroup>)}</select><small className="model-help">{modelOptions.length > 0 ? "Showing models from providers connected to OpenCode. Your choice is remembered." : "Choose Anvil’s configured default. Connected provider models appear here once an OpenCode workspace is available."}</small></>}
          <button className="action-button modal-submit" disabled={busy || !repo.trim()} type="button" onClick={() => void createSession()}>{busy ? "Starting sandbox…" : "Create workspace"}<span>↗</span></button>
        </section>
      </div>}

      <nav className={`mobile-nav${showMobileNav ? " visible" : ""}`} aria-label="Main">
        <button type="button" className={view === "start" ? "active" : ""} aria-current={view === "start" ? "page" : undefined} onClick={() => openMobileView("start")}>
          <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="9" /><path d="M12 16V8M8.5 11.5 12 8l3.5 3.5" /></svg>Start
        </button>
        <button type="button" className={view === "workspace" ? "active" : ""} aria-current={view === "workspace" ? "page" : undefined} onClick={() => { setView("workspace"); setMobileSessionsOpen(true); }}>
          <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><rect x="3" y="4" width="18" height="16" rx="3" /><path d="m7 9 3 3-3 3M13 15h4" /></svg>Sessions
        </button>
        <button type="button" className={view === "studio" ? "active" : ""} aria-current={view === "studio" ? "page" : undefined} onClick={() => openMobileView("studio")}>
          <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d="M3 21V4h18v17M3 12h18M12 4v8" /><path d="M7.5 21v-4h9v4" /></svg>Studio
        </button>
        <button type="button" className={view === "tasks" ? "active" : ""} aria-current={view === "tasks" ? "page" : undefined} onClick={() => openMobileView("tasks")}>
          <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true"><path d="M9 6h11M9 12h11M9 18h11M4 6h.01M4 12h.01M4 18h.01" /></svg>Schedules
        </button>
        <button type="button" className={view === "reviews" ? "active" : ""} aria-current={view === "reviews" ? "page" : undefined} onClick={() => openMobileView("reviews")}>
          <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><circle cx="6" cy="6" r="2.5" /><circle cx="6" cy="18" r="2.5" /><circle cx="18" cy="18" r="2.5" /><path d="M6 8.5v7M18 15.5V10a3 3 0 0 0-3-3h-4M13 4.5 10.5 7l2.5 2.5" /></svg>Reviews
        </button>
        <button type="button" className={view === "notes" ? "active" : ""} aria-current={view === "notes" ? "page" : undefined} onClick={() => openMobileView("notes")}>
          <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d="M12 20h9" /><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z" /></svg>Notes
        </button>
        <button type="button" className={view === "system" ? "active" : ""} aria-current={view === "system" ? "page" : undefined} onClick={() => openMobileView("system")}>
          <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d="M3 12h4l3-8 4 16 3-8h4" /></svg>System
        </button>
        <button type="button" className={view === "settings" ? "active" : ""} aria-current={view === "settings" ? "page" : undefined} onClick={() => openMobileView("settings")}>
          <svg width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden="true"><path d="M4 21v-7M4 10V3M12 21v-9M12 8V3M20 21v-5M20 12V3M1 14h6M9 8h6M17 16h6" /></svg>Settings
        </button>
      </nav>
      {!noteTarget && <button className="note-fab" type="button" data-note-ui onClick={() => setNoteTarget({ kind: "anvil" })} title="Point at something in Anvil and note it" aria-label="Note something on this page"><span aria-hidden="true">✎</span><span className="note-fab-label">Note</span></button>}
      {noteTarget && <NoteTaker target={noteTarget} onClose={() => setNoteTarget(null)} onSaved={(message) => { setNoteTarget(null); setNoteNotice(message); setOpenNotes((count) => count + 1); }} />}
      {noteNotice && <div className="note-toast" role="status" data-note-ui>{noteNotice} <button type="button" className="link-button" onClick={() => { setNoteNotice(""); openView("notes"); }}>Notes</button><button type="button" className="note-toast-close" aria-label="Dismiss" onClick={() => setNoteNotice("")}>×</button></div>}
    </main>
  );
}

createRoot(document.getElementById("root")!).render(<AuthGate>{(user, signOut) => <App user={user} onSignOut={signOut} />}</AuthGate>);
