import React, { useCallback, useEffect, useRef, useState } from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import { groupModelOptions, type ModelOption } from "./modelOptions";
import { SmithingMark } from "./SmithingMark";
import type {
  Agent as OpenCodeAgent,
  Event as OpenCodeEvent,
  Message as OpenCodeMessage,
  Part as OpenCodePart,
  Permission as OpenCodePermission,
  Provider as OpenCodeProvider,
  Session as OpenCodeSession,
  SessionStatus as OpenCodeSessionStatus
} from "@opencode-ai/sdk/client";

type ChatWorkspace = {
  id: string;
  title?: string;
  workspacePath?: string;
  status?: string;
};

type MessageEnvelope = {
  info: OpenCodeMessage;
  parts: OpenCodePart[];
};

type PendingFile = {
  id: string;
  file: File;
};

type QueuedPrompt = {
  id: string;
  conversationId: string;
  text: string;
  attachments: PendingFile[];
  missingAttachmentNames?: string[];
  model: string;
  agent: string;
};

type PersistedQueuedPrompt = Omit<QueuedPrompt, "attachments" | "missingAttachmentNames"> & { attachmentNames?: string[] };

type OpenCodeChatCache = {
  conversations?: OpenCodeSession[];
  activeConversationId?: string;
  messages?: Record<string, MessageEnvelope[]>;
  drafts?: Record<string, string>;
  queuedMessages?: PersistedQueuedPrompt[];
  pausedQueueIds?: string[];
};

type OpenCodeChatProps = {
  session: ChatWorkspace;
  model: string;
  models: ModelOption[];
  onModelChange: (model: string) => void;
  onModelsChange: (models: ModelOption[]) => void;
  readOnly?: boolean;
  onRestart?: () => void;
};

function apiURL(base: string, path: string, directory: string) {
  const url = new URL(`${base}${path}`, window.location.origin);
  if (directory) url.searchParams.set("directory", directory);
  return url.toString();
}

async function apiRequest<T>(base: string, directory: string, path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (init.body && !headers.has("Content-Type")) headers.set("Content-Type", "application/json");
  const response = await fetch(apiURL(base, path, directory), { ...init, headers });
  if (!response.ok) {
    const body = await response.text();
    throw new Error(body || `${response.status} ${response.statusText}`);
  }
  if (response.status === 204) return undefined as T;
  return response.json() as Promise<T>;
}

function sessionUpdatedAt(session: OpenCodeSession) {
  return session.time.updated || session.time.created;
}

function formatMessageTime(value?: number) {
  if (!value) return "";
  return new Date(value).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
}

function permissionDetail(permission: OpenCodePermission) {
  const metadata = permission.metadata || {};
  const command = typeof metadata.command === "string" ? metadata.command : "";
  const description = typeof metadata.description === "string" ? metadata.description : "";
  const pattern = Array.isArray(permission.pattern) ? permission.pattern.join(", ") : permission.pattern;
  return command || description || pattern || permission.type;
}

function modelParts(model: string) {
  const slash = model.indexOf("/");
  if (slash < 1 || slash === model.length - 1) return null;
  return { providerID: model.slice(0, slash), modelID: model.slice(slash + 1) };
}

function readFileDataURL(file: File) {
  return new Promise<string>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => typeof reader.result === "string" ? resolve(reader.result) : reject(new Error(`Could not read ${file.name}`));
    reader.onerror = () => reject(reader.error || new Error(`Could not read ${file.name}`));
    reader.readAsDataURL(file);
  });
}

function formatFileSize(bytes: number) {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(0)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

function readOpenCodeChatCache(sessionId: string): OpenCodeChatCache {
  try {
    const stored = window.localStorage.getItem(`anvil.open-code-chat.${sessionId}`);
    return stored ? JSON.parse(stored) as OpenCodeChatCache : {};
  } catch {
    return {};
  }
}

function updateOpenCodeChatCache(sessionId: string, update: (current: OpenCodeChatCache) => OpenCodeChatCache) {
  try {
    const key = `anvil.open-code-chat.${sessionId}`;
    const stored = window.localStorage.getItem(key);
    const current = stored ? JSON.parse(stored) as OpenCodeChatCache : {};
    window.localStorage.setItem(key, JSON.stringify(update(current)));
  } catch {
    // Chat cache is best effort and must not block sending messages.
  }
}

function restoreQueuedMessages(queuedMessages: PersistedQueuedPrompt[] | undefined): QueuedPrompt[] {
  if (!Array.isArray(queuedMessages)) return [];
  return queuedMessages.map(({ attachmentNames, ...prompt }) => ({
    ...prompt,
    attachments: [],
    missingAttachmentNames: attachmentNames || []
  }));
}

function upsertMessage(messages: MessageEnvelope[], info: OpenCodeMessage): MessageEnvelope[] {
  const index = messages.findIndex((message) => message.info.id === info.id);
  if (index < 0) return [...messages, { info, parts: [] }].sort((left, right) => left.info.time.created - right.info.time.created);
  const next = [...messages];
  next[index] = { ...next[index], info };
  return next;
}

function upsertPart(messages: MessageEnvelope[], part: OpenCodePart, onMissing?: () => void): MessageEnvelope[] {
  const index = messages.findIndex((message) => message.info.id === part.messageID);
  if (index < 0) {
    onMissing?.();
    return messages;
  }
  const next = [...messages];
  const message = next[index];
  const partIndex = message.parts.findIndex((current) => current.id === part.id);
  const parts = [...message.parts];
  if (partIndex < 0) parts.push(part);
  else parts[partIndex] = part;
  next[index] = { ...message, parts };
  return next;
}

type PartDelta = { sessionID?: string; messageID?: string; partID?: string; field?: string; delta?: string };

// Streaming servers send text as message.part.delta events; append them locally
// instead of re-downloading the whole conversation for every token.
function applyPartDelta(messages: MessageEnvelope[], delta: Required<Omit<PartDelta, "sessionID">>, onMissing: () => void): MessageEnvelope[] {
  const index = messages.findIndex((message) => message.info.id === delta.messageID);
  const partIndex = index < 0 ? -1 : messages[index].parts.findIndex((part) => part.id === delta.partID);
  const part = partIndex < 0 ? undefined : messages[index].parts[partIndex] as unknown as Record<string, unknown>;
  if (!part || (part[delta.field] !== undefined && typeof part[delta.field] !== "string")) {
    onMissing();
    return messages;
  }
  const next = [...messages];
  const parts = [...next[index].parts];
  parts[partIndex] = { ...part, [delta.field]: String(part[delta.field] ?? "") + delta.delta } as unknown as OpenCodePart;
  next[index] = { ...next[index], parts };
  return next;
}

function OpenCodePartView({ part }: { part: OpenCodePart }) {
  if (part.type === "text") return <div className="oc-message-text" key={part.id}><ReactMarkdown remarkPlugins={[remarkGfm]} components={{ a: ({ href, children }) => <a href={href} target="_blank" rel="noreferrer">{children}</a> }}>{part.text}</ReactMarkdown></div>;
  if (part.type === "reasoning") return <details className="oc-reasoning" key={part.id}><summary>Reasoning</summary><pre>{part.text}</pre></details>;
  if (part.type === "tool") {
    const state = part.state;
    const status = state.status;
    const output = status === "completed" ? state.output : status === "error" ? state.error : "";
    const title = status === "running" ? state.title : "";
    return (
      <details className={`oc-tool ${status}`} open={status === "running" || status === "error"} key={part.id}>
        <summary><span className="oc-tool-name">{part.tool}</span><span className={`oc-tool-status ${status}`}>{title || status}</span></summary>
        {Object.keys(state.input).length > 0 && <pre className="oc-tool-input">{JSON.stringify(state.input, null, 2)}</pre>}
        {output && <pre className="oc-tool-output">{output}</pre>}
      </details>
    );
  }
  if (part.type === "file") return <div className="oc-file-part" key={part.id}>↳ {part.filename || part.url}</div>;
  if (part.type === "patch") return <div className="oc-file-part" key={part.id}>Files changed</div>;
  if (part.type === "subtask") return <div className="oc-file-part" key={part.id}>Subtask · {part.description}</div>;
  if (part.type === "step-start") return <div className="oc-step-mark" key={part.id}>Working…</div>;
  if (part.type === "step-finish") return null;
  if (part.type === "retry") return <div className="oc-step-mark" key={part.id}>Retrying · {part.attempt}</div>;
  if (part.type === "compaction") return <div className="oc-step-mark" key={part.id}>Conversation context compacted</div>;
  return null;
}

function OpenCodeMessageView({ message }: { message: MessageEnvelope }) {
  const role = message.info.role;
  const messageError = role === "assistant" ? message.info.error : undefined;
  return (
    <article className={`oc-message ${role}`}>
      <div className="oc-message-avatar">{role === "user" ? "Y" : "✳"}</div>
      <div className="oc-message-body">
        <div className="oc-message-meta"><strong>{role === "user" ? "You" : "Anvil"}</strong><span>{formatMessageTime(message.info.time.created)}</span></div>
        <div className="oc-message-content">{message.parts.map((part) => <OpenCodePartView part={part} key={part.id} />)}</div>
        {messageError && <div className="oc-inline-error">{messageError.name}: {"data" in messageError && "message" in messageError.data ? String(messageError.data.message) : "OpenCode reported an error."}</div>}
      </div>
    </article>
  );
}

export function OpenCodeChat({ session, model, models, onModelChange, onModelsChange, readOnly = false, onRestart }: OpenCodeChatProps) {
  const base = `/opencode/${encodeURIComponent(session.id)}`;
  const directory = session.workspacePath || "";
  const [initialCache] = useState(() => readOpenCodeChatCache(session.id));
  const [conversations, setConversations] = useState<OpenCodeSession[]>(() => initialCache.conversations || []);
  const [conversationId, setConversationId] = useState(() => initialCache.activeConversationId || "");
  const [serverConversationIds, setServerConversationIds] = useState<string[]>([]);
  const [messagesByConversation, setMessagesByConversation] = useState<Record<string, MessageEnvelope[]>>(() => initialCache.messages || {});
  const messages = messagesByConversation[conversationId] || [];
  const [agents, setAgents] = useState<OpenCodeAgent[]>([]);
  const [agent, setAgent] = useState("build");
  const [drafts, setDrafts] = useState<Record<string, string>>(() => initialCache.drafts || {});
  const draft = drafts[conversationId] || "";
  const [attachmentsByConversation, setAttachmentsByConversation] = useState<Record<string, PendingFile[]>>({});
  const attachments = attachmentsByConversation[conversationId] || [];
  const [queuedMessages, setQueuedMessages] = useState<QueuedPrompt[]>(() => restoreQueuedMessages(initialCache.queuedMessages));
  const [pausedQueueIds, setPausedQueueIds] = useState<string[]>(() => initialCache.pausedQueueIds || []);
  const [pendingPermissions, setPendingPermissions] = useState<OpenCodePermission[]>([]);
  const [busy, setBusy] = useState(false);
  const [statusConversationId, setStatusConversationId] = useState("");
  const [connection, setConnection] = useState<"connecting" | "connected" | "reconnecting" | "error" | "offline">("connecting");
  const [loadingMessages, setLoadingMessages] = useState(false);
  const [sending, setSending] = useState(false);
  const [respondingPermission, setRespondingPermission] = useState<string | null>(null);
  const [error, setError] = useState("");
  const [diffs, setDiffs] = useState<Array<{ file: string; additions: number; deletions: number }>>([]);
  const [showDiffs, setShowDiffs] = useState(false);
  const feedRef = useRef<HTMLDivElement | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const draftRef = useRef<HTMLTextAreaElement | null>(null);
  const pinnedToBottomRef = useRef(true);
  const autoCreatedConversationRef = useRef(false);
  const queueRef = useRef<QueuedPrompt[]>(queuedMessages);
  const processingQueueRef = useRef(new Set<string>());
  const pausedQueuesRef = useRef(new Set(pausedQueueIds));

  const request = useCallback(<T,>(path: string, init: RequestInit = {}) => apiRequest<T>(base, directory, path, init), [base, directory]);
  const conversationAvailable = !readOnly && serverConversationIds.includes(conversationId);

  const setDraft = useCallback((value: string) => {
    if (!conversationId) return;
    setDrafts((current) => ({ ...current, [conversationId]: value }));
  }, [conversationId]);

  const setAttachments = useCallback((update: PendingFile[] | ((current: PendingFile[]) => PendingFile[])) => {
    if (!conversationId) return;
    setAttachmentsByConversation((current) => {
      const currentAttachments = current[conversationId] || [];
      const next = typeof update === "function" ? update(currentAttachments) : update;
      return { ...current, [conversationId]: next };
    });
  }, [conversationId]);

  const updateMessages = useCallback((id: string, update: (current: MessageEnvelope[]) => MessageEnvelope[]) => {
    setMessagesByConversation((current) => ({ ...current, [id]: update(current[id] || []) }));
  }, []);

  const persistedQueue: PersistedQueuedPrompt[] = queuedMessages.map(({ attachments: files, missingAttachmentNames, ...prompt }) => ({
    ...prompt,
    attachmentNames: [...new Set([...(missingAttachmentNames || []), ...files.map(({ file }) => file.name)])]
  }));
  const cacheSnapshot: OpenCodeChatCache = {
    conversations,
    activeConversationId: conversationId,
    messages: messagesByConversation,
    drafts,
    queuedMessages: persistedQueue,
    pausedQueueIds
  };
  const cacheSnapshotRef = useRef(cacheSnapshot);
  cacheSnapshotRef.current = cacheSnapshot;

  useEffect(() => {
    const timeout = window.setTimeout(() => {
      updateOpenCodeChatCache(session.id, () => cacheSnapshotRef.current);
    }, 250);
    return () => window.clearTimeout(timeout);
  }, [cacheSnapshot, session.id]);

  useEffect(() => () => {
    updateOpenCodeChatCache(session.id, () => cacheSnapshotRef.current);
  }, [session.id]);

  useEffect(() => {
    // Grow the message box with its text, up to the CSS max-height.
    const element = draftRef.current;
    if (!element) return;
    element.style.height = "auto";
    element.style.height = `${element.scrollHeight + 2}px`;
  }, [draft]);

  const loadMessages = useCallback(async (id: string) => {
    if (!id) return;
    try {
      const result = await request<MessageEnvelope[]>(`/session/${encodeURIComponent(id)}/message`);
      updateMessages(id, () => result);
      setError("");
    } catch (loadError) {
      setError(loadError instanceof Error ? loadError.message : String(loadError));
    }
  }, [request, updateMessages]);

  const loadDiffs = useCallback(async (id: string) => {
    if (!id) return;
    try {
      const result = await request<Array<{ file: string; additions: number; deletions: number }>>(`/session/${encodeURIComponent(id)}/diff`);
      setDiffs(result);
    } catch {
      setDiffs([]);
    }
  }, [request]);

  const replaceQueue = useCallback((update: (current: QueuedPrompt[]) => QueuedPrompt[]) => {
    const next = update(queueRef.current);
    queueRef.current = next;
    setQueuedMessages(next);
  }, []);

  const setQueuePaused = useCallback((id: string, paused: boolean) => {
    if (paused) pausedQueuesRef.current.add(id);
    else pausedQueuesRef.current.delete(id);
    setPausedQueueIds((current) => paused
      ? current.includes(id) ? current : [...current, id]
      : current.filter((item) => item !== id));
  }, []);

  const submitPrompt = useCallback(async (prompt: QueuedPrompt) => {
    const chosenModel = modelParts(prompt.model);
    if (!chosenModel) throw new Error("Choose a model using provider/model format.");
    setSending(true);
    setBusy(true);
    setError("");
    try {
      const fileParts = await Promise.all(prompt.attachments.map(async ({ file }) => ({
        type: "file" as const,
        mime: file.type || "application/octet-stream",
        filename: file.name,
        url: await readFileDataURL(file)
      })));
      const parts = [...fileParts, ...(prompt.text ? [{ type: "text" as const, text: prompt.text }] : [])];
      await request<void>(`/session/${encodeURIComponent(prompt.conversationId)}/prompt_async`, {
        method: "POST",
        body: JSON.stringify({ model: chosenModel, agent: prompt.agent, parts })
      });
      setStatusConversationId(prompt.conversationId);
      void loadMessages(prompt.conversationId);
    } catch (sendError) {
      setBusy(false);
      setSending(false);
      throw sendError;
    }
  }, [loadMessages, request]);

  const drainQueue = useCallback(async (id: string) => {
    if (processingQueueRef.current.has(id) || pausedQueuesRef.current.has(id)) return;
    const nextIndex = queueRef.current.findIndex((item) => item.conversationId === id);
    if (nextIndex < 0) return;
    const prompt = queueRef.current[nextIndex];
    if (!prompt) return;
    if (prompt.missingAttachmentNames?.length) {
      setQueuePaused(id, true);
      setError(`Reattach ${prompt.missingAttachmentNames.join(", ")} before sending this queued message.`);
      return;
    }
    processingQueueRef.current.add(id);
    replaceQueue((current) => current.filter((item) => item.id !== prompt.id));
    try {
      await submitPrompt(prompt);
    } catch (sendError) {
      setQueuePaused(id, true);
      replaceQueue((current) => [prompt, ...current]);
      setError(sendError instanceof Error ? sendError.message : String(sendError));
    } finally {
      processingQueueRef.current.delete(id);
    }
  }, [replaceQueue, setQueuePaused, submitPrompt]);

  useEffect(() => {
    let cancelled = false;
    if (readOnly) {
      setConnection("offline");
      setBusy(false);
      setSending(false);
      setLoadingMessages(false);
      setStatusConversationId("");
      return () => { cancelled = true; };
    }
    const bootstrap = async () => {
      setConnection("connecting");
      setError("");
      try {
        const listed = await request<OpenCodeSession[]>("/session");
        if (cancelled) return;
        const matching = listed.filter((item) => item.directory === directory).sort((left, right) => sessionUpdatedAt(right) - sessionUpdatedAt(left));
        if (matching.length > 0) {
          setConversations(matching);
          setServerConversationIds(matching.map((item) => item.id));
          setConversationId((current) => matching.some((item) => item.id === current) ? current : matching[0].id);
          setConnection("connected");
        } else if (initialCache.conversations?.length) {
          const cached = [...initialCache.conversations].sort((left, right) => sessionUpdatedAt(right) - sessionUpdatedAt(left));
          setConversations(cached);
          setServerConversationIds([]);
          setConversationId((current) => cached.some((item) => item.id === current)
            ? current
            : cached.some((item) => item.id === initialCache.activeConversationId)
              ? initialCache.activeConversationId || ""
              : cached[0].id);
          setConnection("offline");
          setError("");
        } else if (!readOnly && !autoCreatedConversationRef.current) {
          // A new workspace opens straight into a chat instead of an empty state.
          // No title, so OpenCode generates one from the first message.
          autoCreatedConversationRef.current = true;
          const created = await request<OpenCodeSession>("/session", { method: "POST", body: "{}" });
          if (cancelled) return;
          setConversations([created]);
          setServerConversationIds([created.id]);
          setConversationId(created.id);
          setConnection("connected");
        } else {
          setConversations([]);
          setServerConversationIds([]);
          setConversationId("");
          setConnection("connected");
        }
      } catch (loadError) {
        if (!cancelled) {
          setConnection("error");
          setError(loadError instanceof Error ? loadError.message : String(loadError));
        }
      }
    };
    void bootstrap();
    void request<OpenCodeAgent[]>("/agent").then((items) => {
      if (cancelled) return;
      const primary = items.filter((item) => item.mode !== "subagent");
      setAgents(primary);
      if (primary.length > 0 && !primary.some((item) => item.name === agent)) setAgent(primary.find((item) => item.name === "build")?.name || primary[0].name);
    }).catch(() => undefined);
    void request<{ all: OpenCodeProvider[]; connected: string[] }>("/provider").then((result) => {
      if (cancelled) return;
      const connectedProviders = new Set(result.connected);
      const options = result.all.filter((provider) => connectedProviders.has(provider.id)).flatMap((provider) => Object.values(provider.models)
        .filter((item) => item.status !== "deprecated")
        .map((item) => ({ value: `${provider.id}/${item.id}`, label: item.name, providerId: provider.id, providerName: provider.name })));
      const sortedOptions = options.sort((left, right) => `${left.providerName} ${left.label}`.localeCompare(`${right.providerName} ${right.label}`));
      onModelsChange(sortedOptions);
    }).catch(() => undefined);
    return () => { cancelled = true; };
  }, [directory, initialCache.activeConversationId, initialCache.conversations, onModelsChange, readOnly, request, session.title]);

  useEffect(() => {
    if (!conversationId || !conversationAvailable) {
      setStatusConversationId("");
      setBusy(false);
      setSending(false);
      setLoadingMessages(false);
      return;
    }
    let cancelled = false;
    setStatusConversationId("");
    setBusy(true);
    setLoadingMessages(true);
    setPendingPermissions([]);
    void loadMessages(conversationId).finally(() => setLoadingMessages(false));
    void loadDiffs(conversationId);
    void request<Record<string, OpenCodeSessionStatus>>("/session/status").then((statuses) => {
      if (cancelled) return;
      setBusy(statuses[conversationId]?.type === "busy" || statuses[conversationId]?.type === "retry");
      setStatusConversationId(conversationId);
    }).catch(() => {
      if (!cancelled) {
        setBusy(false);
        setStatusConversationId(conversationId);
      }
    });

    // Events already carry message and part updates, so a full reload is only
    // needed when a turn ends, after a reconnect, or when an event refers to
    // something not loaded yet. Reloading on every streamed part re-downloaded
    // the whole conversation many times per answer.
    let refreshTimer: number | null = null;
    let refreshMessages = false;
    let refreshDiffs = false;
    const scheduleRefresh = (messages: boolean, diffs: boolean) => {
      refreshMessages ||= messages;
      refreshDiffs ||= diffs;
      if (refreshTimer !== null) window.clearTimeout(refreshTimer);
      refreshTimer = window.setTimeout(() => {
        refreshTimer = null;
        if (refreshMessages) void loadMessages(conversationId);
        if (refreshDiffs) void loadDiffs(conversationId);
        refreshMessages = false;
        refreshDiffs = false;
      }, 250);
    };
    const scheduleMessagesRefresh = () => scheduleRefresh(true, false);
    let reconnecting = false;
    const eventSource = new EventSource(apiURL(base, "/event", directory));
    eventSource.onopen = () => {
      setConnection("connected");
      if (reconnecting) scheduleRefresh(true, true);
      reconnecting = false;
    };
    eventSource.onerror = () => {
      reconnecting = true;
      setConnection("reconnecting");
    };
    eventSource.onmessage = (messageEvent) => {
      let event: OpenCodeEvent;
      try {
        event = JSON.parse(messageEvent.data) as OpenCodeEvent;
      } catch {
        return;
      }
      switch (event.type) {
        case "message.updated":
          if (event.properties.info.sessionID !== conversationId) return;
          updateMessages(conversationId, (current) => upsertMessage(current, event.properties.info));
          break;
        case "message.part.updated":
          if (event.properties.part.sessionID !== conversationId) return;
          updateMessages(conversationId, (current) => upsertPart(current, event.properties.part, scheduleMessagesRefresh));
          break;
        case "message.part.removed":
          if (event.properties.sessionID !== conversationId) return;
          scheduleMessagesRefresh();
          break;
        case "permission.updated":
          if (event.properties.sessionID !== conversationId) return;
          setPendingPermissions((current) => current.some((item) => item.id === event.properties.id) ? current : [...current, event.properties]);
          setBusy(true);
          break;
        case "permission.replied":
          if (event.properties.sessionID !== conversationId) return;
          setPendingPermissions((current) => current.filter((item) => item.id !== event.properties.permissionID));
          break;
        case "session.status":
          if (event.properties.sessionID === conversationId) {
            const isBusy = event.properties.status.type !== "idle";
            setBusy(isBusy);
            setStatusConversationId(conversationId);
            if (!isBusy) {
              setSending(false);
              scheduleRefresh(true, true);
            }
          }
          break;
        case "session.idle":
          if (event.properties.sessionID !== conversationId) return;
          setBusy(false);
          setSending(false);
          setStatusConversationId(conversationId);
          scheduleRefresh(true, true);
          break;
        case "session.error":
          if (event.properties.sessionID && event.properties.sessionID !== conversationId) return;
          setBusy(false);
          setSending(false);
          setStatusConversationId(conversationId);
          if (event.properties.error) setError(formatOpenCodeError(event.properties.error));
          break;
        case "session.updated":
          if (event.properties.info.directory !== directory) return;
          setConversations((current) => current.some((item) => item.id === event.properties.info.id)
            ? current.map((item) => item.id === event.properties.info.id ? event.properties.info : item).sort((left, right) => sessionUpdatedAt(right) - sessionUpdatedAt(left))
            : [event.properties.info, ...current]);
          setServerConversationIds((current) => current.includes(event.properties.info.id) ? current : [event.properties.info.id, ...current]);
          break;
        case "file.edited":
          scheduleRefresh(false, true);
          break;
        default: {
          const raw = event as unknown as { type: string; properties?: PartDelta };
          const delta = raw.properties;
          if (raw.type !== "message.part.delta" || delta?.sessionID !== conversationId) return;
          const { messageID, partID, field } = delta;
          if (messageID && partID && field && typeof delta.delta === "string") {
            const text = delta.delta;
            updateMessages(conversationId, (current) => applyPartDelta(current, { messageID, partID, field, delta: text }, scheduleMessagesRefresh));
          }
        }
      }
    };
    return () => {
      cancelled = true;
      eventSource.close();
      if (refreshTimer !== null) window.clearTimeout(refreshTimer);
    };
  }, [base, conversationAvailable, conversationId, directory, loadDiffs, loadMessages, request, updateMessages]);

  useEffect(() => {
    if (conversationAvailable && statusConversationId === conversationId && !busy && !sending) void drainQueue(conversationId);
  }, [busy, conversationAvailable, conversationId, drainQueue, sending, statusConversationId]);

  useEffect(() => {
    const feed = feedRef.current;
    if (feed && pinnedToBottomRef.current) feed.scrollTop = feed.scrollHeight;
  }, [messages, pendingPermissions]);

  async function createConversation() {
    if (readOnly) return;
    setError("");
    try {
      const created = await request<OpenCodeSession>("/session", {
        method: "POST",
        // No title: OpenCode names the chat after its first message.
        body: "{}"
      });
      setConversations((current) => [created, ...current.filter((item) => item.id !== created.id)]);
      setServerConversationIds((current) => current.includes(created.id) ? current : [created.id, ...current]);
      setConversationId(created.id);
      setConnection("connected");
    } catch (createError) {
      setError(createError instanceof Error ? createError.message : String(createError));
    }
  }

  async function sendMessage(event: React.FormEvent) {
    event.preventDefault();
    const text = draft.trim();
    if ((!text && attachments.length === 0) || !conversationAvailable) return;
    const chosenModel = modelParts(model);
    if (!chosenModel) {
      setError("Choose a model using provider/model format.");
      return;
    }
    const prompt: QueuedPrompt = {
      id: crypto.randomUUID(),
      conversationId,
      text,
      attachments: [...attachments],
      model,
      agent
    };
    setError("");
    const hasEarlierQueuedPrompt = queueRef.current.some((item) => item.conversationId === conversationId);
    if (busy || sending || statusConversationId !== conversationId || pausedQueuesRef.current.has(conversationId) || hasEarlierQueuedPrompt) {
      replaceQueue((current) => [...current, prompt]);
      setDraft("");
      setAttachments([]);
      return;
    }
    setDraft("");
    setAttachments([]);
    try {
      await submitPrompt(prompt);
    } catch (sendError) {
      setDraft(text);
      setAttachments(prompt.attachments);
      setError(sendError instanceof Error ? sendError.message : String(sendError));
    }
  }

  async function stopGeneration() {
    if (!conversationId) return;
    try {
      await request<boolean>(`/session/${encodeURIComponent(conversationId)}/abort`, { method: "POST" });
      setBusy(false);
      setSending(false);
      setQueuePaused(conversationId, true);
    } catch (abortError) {
      setError(abortError instanceof Error ? abortError.message : String(abortError));
    }
  }

  async function answerPermission(permission: OpenCodePermission, response: "once" | "always" | "reject") {
    setRespondingPermission(permission.id);
    setError("");
    try {
      await request<boolean>(`/session/${encodeURIComponent(conversationId)}/permissions/${encodeURIComponent(permission.id)}`, {
        method: "POST",
        body: JSON.stringify({ response })
      });
      setPendingPermissions((current) => current.filter((item) => item.id !== permission.id));
    } catch (permissionError) {
      setError(permissionError instanceof Error ? permissionError.message : String(permissionError));
    } finally {
      setRespondingPermission(null);
    }
  }

  const activeQueue = queuedMessages.filter((item) => item.conversationId === conversationId);
  const modelGroups = groupModelOptions(models);
  const queuePaused = pausedQueueIds.includes(conversationId);
  const queueNeedsAttachments = activeQueue[0]?.missingAttachmentNames?.length;
  const showingCachedConversation = !readOnly && connection === "offline" && conversationId !== "" && !conversationAvailable;

  return (
    <div className="opencode-chat">
      <div className="opencode-chat-toolbar">
        <div className="oc-toolbar-left">
          <span className="oc-brand-mark">✳</span>
          <div className="oc-toolbar-title">
            <strong>Agent chat</strong>
            <span className={`oc-connection ${connection}`}>{connection === "connected" && busy ? <SmithingMark working /> : <i />}{connection === "connected" ? (busy ? "Working" : "Connected") : connection === "connecting" ? "Connecting…" : connection === "reconnecting" ? "Reconnecting…" : connection === "offline" ? (readOnly ? "Sandbox offline" : "Saved copy") : "Disconnected"}</span>
          </div>
        </div>
        <div className="oc-toolbar-controls">
          <select aria-label="OpenCode conversation" value={conversationId} onChange={(event) => setConversationId(event.target.value)} disabled={conversations.length === 0}>
            {conversations.map((item) => <option key={item.id} value={item.id}>{item.title || "Untitled conversation"}</option>)}
          </select>
          <button className="oc-new-chat" type="button" onClick={() => void createConversation()} title="Start another chat" disabled={readOnly}>＋ New chat</button>
        </div>
      </div>

      {readOnly && (session.status === "restoring" || session.status === "running") && <div className="oc-offline-banner" role="status">
        <span className="loader small" aria-hidden="true" />
        <div className="oc-offline-copy"><strong>{session.status === "restoring" ? "Restarting the sandbox…" : "Connecting to the sandbox…"}</strong><small>Saved messages are shown below. You can chat again in a few seconds.</small></div>
      </div>}
      {readOnly && session.status !== "restoring" && session.status !== "running" && <div className="oc-offline-banner" role="status">
        <span aria-hidden="true">◷</span>
        <div className="oc-offline-copy"><strong>Saved chat preview</strong><small>{messages.length > 0 ? "Messages saved in this browser are shown below. Restart to sync the full history and continue chatting." : conversations.length > 0 ? "This browser has the conversation list, but not its messages. Restart to load the saved history." : "Restart the sandbox to load its saved conversations and continue chatting."}</small></div>
        {onRestart && <button type="button" onClick={onRestart}>Restart session</button>}
      </div>}
      {showingCachedConversation && <div className="oc-offline-banner warning" role="status">
        <span aria-hidden="true">!</span>
        <div className="oc-offline-copy"><strong>OpenCode did not return this conversation</strong><small>The locally saved copy is shown. Start a new chat or restart the sandbox to retry syncing history.</small></div>
      </div>}

      {diffs.length > 0 && <details className="oc-changes">
        <summary>Changed files <span>{diffs.length}</span></summary>
        <div className="oc-change-list">{diffs.map((diff) => <div className="oc-change-row" key={diff.file}><code>{diff.file}</code><span><i>+{diff.additions}</i> <b>−{diff.deletions}</b></span></div>)}</div>
      </details>}

      {error && <div className="oc-chat-error" role="alert"><span>{error}</span><button type="button" onClick={() => setError("")} aria-label="Dismiss error">×</button></div>}

      <div className="oc-chat-feed" ref={feedRef} onScroll={(event) => {
        const target = event.currentTarget;
        pinnedToBottomRef.current = target.scrollHeight - target.scrollTop - target.clientHeight < 96;
      }}>
        {!readOnly && connection === "connecting" && messages.length === 0 && <div className="oc-chat-empty"><span className="loader" /><p>{conversationId ? "Loading conversation…" : "Connecting to OpenCode…"}</p></div>}
        {(readOnly || connection !== "connecting") && loadingMessages && messages.length === 0 && <div className="oc-chat-empty"><span className="loader" /><p>Loading conversation…</p></div>}
        {!loadingMessages && messages.length === 0 && readOnly && <div className="oc-chat-empty"><span className="oc-empty-spark">◷</span><strong>{conversations.length > 0 ? "No saved messages on this device" : "Chat history is on the sandbox"}</strong><p>{conversations.length > 0 ? "Restart the sandbox to retrieve the full conversation from OpenCode." : "Restart the sandbox to load your previous conversations and continue where you left off."}</p>{onRestart && <button className="action-button compact" type="button" onClick={onRestart}>Restart session</button>}</div>}
        {!loadingMessages && messages.length === 0 && !readOnly && connection !== "connecting" && <div className="oc-chat-empty"><span className="oc-empty-spark">✳</span><strong>{conversationId ? "What should we work on?" : "Start a conversation"}</strong><p>{conversationId ? "Describe a change, ask a question, or have the agent explore the project." : "Choose + New chat to start an OpenCode conversation in this workspace."}</p></div>}
        {messages.map((message) => <OpenCodeMessageView key={message.info.id} message={message} />)}
        {activeQueue.length > 0 && <section className="oc-queue-list" aria-label="Queued messages">
          <div className="oc-queue-heading"><strong>{activeQueue.length} queued {activeQueue.length === 1 ? "message" : "messages"}</strong>{queuePaused && !queueNeedsAttachments && !readOnly && conversationAvailable && <button type="button" disabled={busy || sending} onClick={() => { setQueuePaused(conversationId, false); void drainQueue(conversationId); }}>Resume queue</button>}</div>
          {queueNeedsAttachments && <p className="oc-queue-note">Reattach {activeQueue[0].missingAttachmentNames?.join(", ")} or remove this message to continue the queue.</p>}
          {activeQueue.map((item, index) => <div className="oc-queued-message" key={item.id}>
            <span className="oc-queue-position">{index + 1}</span>
            <p>{item.text || item.attachments.map(({ file }) => file.name).join(", ") || item.missingAttachmentNames?.join(", ")}</p>
            <button type="button" title="Remove queued message" aria-label="Remove queued message" onClick={() => replaceQueue((current) => current.filter((queued) => queued.id !== item.id))}>×</button>
          </div>)}
        </section>}
        {pendingPermissions.map((permission) => <div className="oc-permission-card" key={permission.id}>
          <div className="oc-permission-heading"><span className="oc-permission-icon">!</span><div><strong>Permission required</strong><small>{permission.title || permission.type}</small></div></div>
          <p>{permissionDetail(permission)}</p>
          {permission.pattern && <code className="oc-permission-pattern">{Array.isArray(permission.pattern) ? permission.pattern.join(", ") : permission.pattern}</code>}
          <div className="oc-permission-actions">
            <button type="button" disabled={respondingPermission === permission.id} onClick={() => void answerPermission(permission, "reject")}>Reject</button>
            <button type="button" disabled={respondingPermission === permission.id} onClick={() => void answerPermission(permission, "always")}>Always allow</button>
            <button type="button" className="allow-once" disabled={respondingPermission === permission.id} onClick={() => void answerPermission(permission, "once")}>{respondingPermission === permission.id ? "Sending…" : "Allow once"}</button>
          </div>
        </div>)}
      </div>

      <form className="oc-composer" onSubmit={(event) => void sendMessage(event)}>
        {attachments.length > 0 && <div className="oc-attachments">{attachments.map(({ id, file }) => <span className="oc-attachment" key={id}><span>▧</span><span className="oc-attachment-name">{file.name}<small>{formatFileSize(file.size)}</small></span><button type="button" aria-label={`Remove ${file.name}`} onClick={() => setAttachments((current) => current.filter((item) => item.id !== id))}>×</button></span>)}</div>}
        <textarea ref={draftRef} rows={1} value={draft} onChange={(event) => setDraft(event.target.value)} onKeyDown={(event) => {
          // On phones Return adds a line; the Send button sends.
          if (event.key === "Enter" && !event.shiftKey && !touchKeyboard()) {
            event.preventDefault();
            event.currentTarget.form?.requestSubmit();
          }
        }} placeholder={readOnly ? "Restart the sandbox to continue chatting…" : touchKeyboard() ? "Message the agent…" : "Ask the agent to build, fix, or explain something…"} aria-label="Message the OpenCode agent" disabled={!conversationAvailable} />
        <div className="oc-composer-footer">
          <div className="oc-composer-settings">
            <input ref={fileInputRef} className="oc-file-input" type="file" multiple disabled={readOnly || !conversationAvailable} onChange={(event) => {
              const selected = Array.from(event.target.files || []);
              const oversized = selected.find((file) => file.size > 15 * 1024 * 1024);
              if (oversized) setError(`${oversized.name} is larger than the 15 MB attachment limit.`);
              else setAttachments((current) => [...current, ...selected.map((file) => ({ id: crypto.randomUUID(), file }))]);
              event.target.value = "";
            }} />
            <button className="oc-attach-button" type="button" title="Attach files or images" aria-label="Attach files or images" disabled={readOnly || !conversationAvailable} onClick={() => fileInputRef.current?.click()}>＋</button>
            <label className="sr-only" htmlFor={`oc-agent-${session.id}`}>Agent</label>
            <select id={`oc-agent-${session.id}`} value={agent} disabled={readOnly} onChange={(event) => setAgent(event.target.value)} aria-label="OpenCode agent">
              {agents.length > 0 ? agents.map((item) => <option key={item.name} value={item.name}>{item.name}</option>) : <><option value="build">build</option><option value="plan">plan</option></>}
            </select>
            <label className="sr-only" htmlFor={`oc-model-${session.id}`}>Model</label>
            <select id={`oc-model-${session.id}`} className="oc-model-select" value={model} disabled={readOnly} onChange={(event) => onModelChange(event.target.value)} aria-label="OpenCode provider and model">
              {model && !models.some((item) => item.value === model) && <option value={model}>{model}</option>}
              {modelGroups.map((group) => <optgroup label={group.providerName} key={group.providerId}>
                {group.options.map((item) => <option value={item.value} key={item.value}>{item.label}</option>)}
              </optgroup>)}
            </select>
          </div>
          <div className="oc-composer-actions">
            {busy && <button type="button" className="oc-stop-button" onClick={() => void stopGeneration()}>Stop</button>}
            <span className="oc-composer-hint">{touchKeyboard() ? "Return adds a line" : "Enter to send · Shift+Enter for newline"}</span>
            <button type="submit" className="oc-send-button" disabled={(!draft.trim() && attachments.length === 0) || !conversationAvailable || statusConversationId !== conversationId}>{busy || sending ? "Queue" : "Send"}<span>↑</span></button>
          </div>
        </div>
      </form>
    </div>
  );
}

function formatOpenCodeError(error: unknown) {
  if (typeof error === "string") return error;
  if (error && typeof error === "object" && "data" in error) {
    const data = (error as { data?: unknown }).data;
    if (data && typeof data === "object" && "message" in data) return String((data as { message: unknown }).message);
  }
  return "OpenCode reported an error.";
}

function touchKeyboard() {
  return typeof window !== "undefined" && window.matchMedia("(pointer: coarse)").matches;
}
