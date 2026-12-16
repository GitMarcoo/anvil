import React, { useEffect, useState } from "react";

type SavedRequest = {
  id: string;
  name: string;
  method: string;
  path: string;
  headers: string;
  body: string;
};

type ApiResult = {
  status: number;
  statusText: string;
  elapsedMs: number;
  headers: Array<[string, string]>;
  body: string;
};

type AgentRequest = {
  name: string;
  method: string;
  path: string;
  headers?: Record<string, string>;
  body?: unknown;
};

type ApiClientProps = {
  sessionId: string;
  ports: number[];
  port: number | null;
  onPortChange: (port: number) => void;
};

const storageKey = "anvil.apiClient.requests";
const methods = ["GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"];

function newRequest(): SavedRequest {
  return { id: crypto.randomUUID(), name: "Untitled request", method: "GET", path: "/", headers: "{}", body: "" };
}

function readSavedRequests(): SavedRequest[] {
  try {
    const saved = JSON.parse(window.localStorage.getItem(storageKey) || "[]");
    return Array.isArray(saved) ? saved.filter((item): item is SavedRequest =>
      item && typeof item.id === "string" && typeof item.name === "string" && typeof item.method === "string" &&
      typeof item.path === "string" && typeof item.headers === "string" && typeof item.body === "string"
    ) : [];
  } catch {
    return [];
  }
}

function formatResponseBody(body: string) {
  try {
    return JSON.stringify(JSON.parse(body), null, 2);
  } catch {
    return body;
  }
}

export function ApiClient({ sessionId, ports, port, onPortChange }: ApiClientProps) {
  const [savedRequests, setSavedRequests] = useState(readSavedRequests);
  const [agentRequests, setAgentRequests] = useState<SavedRequest[]>([]);
  const [agentRequestsLoading, setAgentRequestsLoading] = useState(false);
  const [agentRequestsError, setAgentRequestsError] = useState("");
  const [agentRefreshKey, setAgentRefreshKey] = useState(0);
  const [draft, setDraft] = useState(newRequest);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<ApiResult | null>(null);

  useEffect(() => {
    window.localStorage.setItem(storageKey, JSON.stringify(savedRequests));
  }, [savedRequests]);

  useEffect(() => {
    let cancelled = false;
    const loadAgentRequests = async () => {
      setAgentRequestsLoading(true);
      try {
        const response = await fetch(`/sessions/${encodeURIComponent(sessionId)}/api-requests`);
        if (!response.ok) {
          const text = await response.text();
          let message = text;
          try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain-text error */ }
          throw new Error(message || `${response.status} ${response.statusText}`);
        }
        const data = await response.json() as { requests?: AgentRequest[] };
        const imported = (data.requests || []).map((item) => ({
          id: `agent:${sessionId}:${item.name}`,
          name: item.name,
          method: item.method.toUpperCase(),
          path: item.path,
          headers: JSON.stringify(item.headers || {}, null, 2),
          body: item.body === undefined ? "" : typeof item.body === "string" ? item.body : JSON.stringify(item.body, null, 2)
        }));
        if (!cancelled) {
          setAgentRequests(imported);
          setAgentRequestsError("");
        }
      } catch (loadError) {
        if (!cancelled) setAgentRequestsError(loadError instanceof Error ? loadError.message : String(loadError));
      } finally {
        if (!cancelled) setAgentRequestsLoading(false);
      }
    };
    void loadAgentRequests();
    const timer = window.setInterval(() => void loadAgentRequests(), 15000);
    return () => { cancelled = true; window.clearInterval(timer); };
  }, [agentRefreshKey, sessionId]);

  function updateDraft(update: Partial<SavedRequest>) {
    setDraft((current) => ({ ...current, ...update }));
  }

  function saveRequest() {
    const savedDraft = agentRequests.some((item) => item.id === draft.id) ? { ...draft, id: crypto.randomUUID() } : draft;
    setDraft(savedDraft);
    setSavedRequests((current) => [savedDraft, ...current.filter((item) => item.id !== savedDraft.id)]);
    setError("");
  }

  function selectSavedRequest(id: string) {
    const selected = [...agentRequests, ...savedRequests].find((item) => item.id === id);
    if (!selected) return;
    setDraft({ ...selected });
    setResult(null);
    setError("");
  }

  function removeSavedRequest() {
    setSavedRequests((current) => current.filter((item) => item.id !== draft.id));
    setDraft(newRequest());
  }

  async function sendRequest(event: React.FormEvent) {
    event.preventDefault();
    if (!port) {
      setError("Start an app and select a published preview port first.");
      return;
    }

    let headerValues: Record<string, unknown>;
    try {
      const parsed = JSON.parse(draft.headers || "{}");
      if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) throw new Error("Headers must be a JSON object.");
      headerValues = parsed as Record<string, unknown>;
    } catch (headerError) {
      setError(headerError instanceof Error ? headerError.message : "Headers must be valid JSON.");
      return;
    }

    const headers = new Headers();
    try {
      for (const [name, value] of Object.entries(headerValues)) headers.set(name, String(value));
    } catch (headerError) {
      setError(headerError instanceof Error ? headerError.message : "One or more request headers are invalid.");
      return;
    }

    const path = draft.path.trim() || "/";
    const normalizedPath = path.startsWith("/") ? path : `/${path}`;
    const url = `${window.location.origin}/preview/${encodeURIComponent(sessionId)}/${port}${normalizedPath}`;
    const startedAt = performance.now();
    const controller = new AbortController();
    const timeout = window.setTimeout(() => controller.abort(), 30_000);
    setBusy(true);
    setError("");
    setResult(null);

    try {
      const response = await fetch(url, {
        method: draft.method,
        headers,
        body: ["GET", "HEAD"].includes(draft.method) ? undefined : draft.body,
        signal: controller.signal
      });
      const responseBody = draft.method === "HEAD" || response.status === 204 || response.status === 304
        ? ""
        : await response.text();
      setResult({
        status: response.status,
        statusText: response.statusText,
        elapsedMs: Math.round(performance.now() - startedAt),
        headers: Array.from(response.headers.entries()).sort(([left], [right]) => left.localeCompare(right)),
        body: responseBody
      });
    } catch (requestError) {
      setError(requestError instanceof Error && requestError.name === "AbortError"
        ? "Request timed out after 30 seconds."
        : requestError instanceof Error ? requestError.message : String(requestError));
    } finally {
      window.clearTimeout(timeout);
      setBusy(false);
    }
  }

  const isSaved = savedRequests.some((item) => item.id === draft.id);
  const isAgentRequest = agentRequests.some((item) => item.id === draft.id);

  return (
    <div className="api-client">
      <div className="api-client-toolbar">
        <select aria-label="Saved API requests" value={isSaved || isAgentRequest ? draft.id : ""} onChange={(event) => selectSavedRequest(event.target.value)}>
          <option value="">Requests ({agentRequests.length} from agent · {savedRequests.length} saved)</option>
          {agentRequests.length > 0 && <optgroup label="Prepared by agent">{agentRequests.map((item) => <option value={item.id} key={item.id}>{item.name} · {item.method}</option>)}</optgroup>}
          {savedRequests.length > 0 && <optgroup label="Saved by you">{savedRequests.map((item) => <option value={item.id} key={item.id}>{item.name} · {item.method}</option>)}</optgroup>}
        </select>
        <button type="button" title="Refresh requests prepared by the agent" aria-label="Refresh agent requests" disabled={agentRequestsLoading} onClick={() => setAgentRefreshKey((key) => key + 1)}>{agentRequestsLoading ? "…" : "↻"}</button>
        <button type="button" onClick={() => { setDraft(newRequest()); setResult(null); setError(""); }}>＋ New</button>
        <button type="button" onClick={saveRequest}>Save</button>
        {isSaved && <button type="button" className="api-delete-button" onClick={removeSavedRequest} aria-label="Delete saved request" title="Delete saved request">×</button>}
      </div>

      <div className="api-request-editor">
        <div className="api-request-name-row">
          <label className="sr-only" htmlFor="api-request-name">Request name</label>
          <input id="api-request-name" value={draft.name} onChange={(event) => updateDraft({ name: event.target.value })} aria-label="Request name" placeholder="Request name" />
          <label className="sr-only" htmlFor="api-port">Preview port</label>
          <select id="api-port" value={port || ""} onChange={(event) => onPortChange(Number(event.target.value))} disabled={ports.length === 0} aria-label="Preview port">
            {ports.length === 0 ? <option value="">No app running</option> : ports.map((item) => <option value={item} key={item}>Port {item}</option>)}
          </select>
        </div>
        <form className="api-request-line" onSubmit={(event) => void sendRequest(event)}>
          <label className="sr-only" htmlFor="api-method">HTTP method</label>
          <select id="api-method" value={draft.method} onChange={(event) => updateDraft({ method: event.target.value })}>
            {methods.map((method) => <option key={method} value={method}>{method}</option>)}
          </select>
          <label className="sr-only" htmlFor="api-path">Request path</label>
          <input id="api-path" value={draft.path} onChange={(event) => updateDraft({ path: event.target.value })} placeholder="/api/endpoint?key=value" />
          <button type="submit" className="api-send-button" disabled={busy || !port}>{busy ? "Sending…" : "Send"}</button>
        </form>

        <details className="api-request-section">
          <summary>Headers <small>JSON</small></summary>
          <textarea aria-label="Request headers as JSON" spellCheck={false} value={draft.headers} onChange={(event) => updateDraft({ headers: event.target.value })} placeholder={'{\n  "Authorization": "Bearer …"\n}'} />
        </details>
        {!(["GET", "HEAD"].includes(draft.method)) && <details className="api-request-section" open>
          <summary>Request body</summary>
          <textarea aria-label="Request body" spellCheck={false} value={draft.body} onChange={(event) => updateDraft({ body: event.target.value })} placeholder={'{\n  "name": "example"\n}'} />
        </details>}
        <p className="api-client-hint">Agent requests are loaded from .anvil/api-requests.json. Requests are sent through the selected app preview port.</p>
        {agentRequestsError && <p className="api-agent-error" role="status">Could not load agent requests: {agentRequestsError}</p>}
      </div>

      <section className="api-response" aria-label="API response">
        <div className="api-response-heading">
          <strong>Response</strong>
          {result && <span className={result.status < 400 ? "api-status-ok" : "api-status-error"}>{result.status} {result.statusText} · {result.elapsedMs} ms</span>}
        </div>
        {error ? <div className="api-response-error" role="alert">{error}</div>
          : result ? <>
            <details className="api-response-headers"><summary>Response headers ({result.headers.length})</summary><pre>{result.headers.map(([name, value]) => `${name}: ${value}`).join("\n") || "No response headers."}</pre></details>
            <pre className="api-response-body">{result.body ? formatResponseBody(result.body) : "No response body."}</pre>
          </> : <p className="api-response-empty">Choose a method and path, then send a request to your running app.</p>}
      </section>
    </div>
  );
}
