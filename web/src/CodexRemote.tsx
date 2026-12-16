import { useEffect, useRef, useState } from "react";

type PairResult = { code?: string; output: string };
type LoginState = "chatgpt" | "api-key" | "signed-out" | "pending" | "unknown";
type LoginStatus = { state: LoginState; url?: string; code?: string; detail?: string };

async function codexRequest<T>(path: string, init: RequestInit = {}, timeout = 100000): Promise<T> {
  const response = await fetch(path, { ...init, signal: AbortSignal.timeout(timeout) });
  const text = await response.text();
  if (!response.ok) {
    let message = text;
    try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain-text error */ }
    throw new Error(message || `Request failed (${response.status})`);
  }
  return (text ? JSON.parse(text) : undefined) as T;
}

const stateLabel: Record<LoginState, string> = {
  chatgpt: "Signed in with ChatGPT",
  "api-key": "Using an API key",
  "signed-out": "Not signed in",
  pending: "Signing in…",
  unknown: ""
};

// CodexRemote signs Codex in the workspace's sandbox in with ChatGPT (a device
// code, so nothing has to reach the sandbox from the browser) and pairs the
// ChatGPT app's Remote with it.
export function CodexRemote({ sessionId, thread, onRestarted }: { sessionId: string; thread?: string; onRestarted: () => void }) {
  const base = `/sessions/${encodeURIComponent(sessionId)}/codex`;
  const [status, setStatus] = useState<LoginStatus | null>(null);
  const [dialog, setDialog] = useState<"" | "login" | "pair">("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [pairResult, setPairResult] = useState<PairResult | null>(null);
  const [justSignedIn, setJustSignedIn] = useState(false);
  const pollRef = useRef<number | null>(null);

  useEffect(() => {
    let cancelled = false;
    codexRequest<LoginStatus>(`${base}/login`, {}, 60000).then((next) => { if (!cancelled) setStatus(next); }).catch(() => { if (!cancelled) setStatus({ state: "unknown" }); });
    return () => { cancelled = true; };
  }, [base]);

  // While the device code is waiting, check whether the user has entered it.
  useEffect(() => {
    if (status?.state !== "pending") return;
    pollRef.current = window.setInterval(() => {
      void codexRequest<LoginStatus>(`${base}/login`, {}, 60000).then((next) => {
        if (next.state === "pending") return;
        setStatus(next);
        if (next.state === "chatgpt") setJustSignedIn(true);
        else if (next.detail) setError(next.detail);
      }).catch(() => { /* keep polling */ });
    }, 3000);
    return () => { if (pollRef.current) window.clearInterval(pollRef.current); };
  }, [base, status?.state]);

  async function signIn() {
    setDialog("login"); setBusy(true); setError(""); setJustSignedIn(false);
    try {
      const next = await codexRequest<LoginStatus>(`${base}/login`, { method: "POST" });
      setStatus(next);
      if (next.state === "chatgpt") setJustSignedIn(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally { setBusy(false); }
  }

  async function pair() {
    setDialog("pair"); setBusy(true); setError(""); setPairResult(null);
    try {
      setPairResult(await codexRequest<PairResult>(`${base}/pair`, { method: "POST" }));
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally { setBusy(false); }
  }

  async function restart() {
    setBusy(true); setError("");
    try {
      await codexRequest(`${base}/restart${thread ? `?thread=${encodeURIComponent(thread)}` : ""}`, { method: "POST" }, 60000);
      onRestarted();
      setDialog("");
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally { setBusy(false); }
  }

  const signedIn = status?.state === "chatgpt";
  const close = () => setDialog("");

  return <>
    {status && stateLabel[status.state] && <small className={`codex-login-state ${status.state}`}>{stateLabel[status.state]}</small>}
    {!signedIn && <button className="toolbar-button" type="button" title="Sign Codex in with your ChatGPT account" onClick={() => void (status?.state === "pending" ? setDialog("login") : signIn())}>Sign in<span className="codex-long"> with ChatGPT</span></button>}
    <button className="toolbar-button" type="button" title="Continue this Codex session from the ChatGPT app on your phone" onClick={() => void pair()}>Pair phone</button>
    {dialog && <div className="modal-backdrop" role="presentation" onMouseDown={(event) => { if (event.target === event.currentTarget) close(); }}>
      <section className="new-session-modal codex-pair-modal" role="dialog" aria-modal="true" aria-labelledby="codex-dialog-title">
        <button className="modal-close" type="button" aria-label="Close dialog" onClick={close}>×</button>
        {dialog === "login" ? <>
          <p className="eyebrow">CODEX</p><h2 id="codex-dialog-title">{justSignedIn ? "Signed in" : "Sign in with ChatGPT"}</h2>
          {busy && !justSignedIn && <p className="modal-description">Asking Codex for a sign-in code…</p>}
          {status?.state === "pending" && status.url && status.code && <>
            <p className="modal-description">1. Open <a href={status.url} target="_blank" rel="noreferrer">{status.url.replace(/^https:\/\//, "")} ↗</a> and sign in to ChatGPT.</p>
            <p className="modal-description">2. Enter this code:</p>
            <p className="codex-pair-code" aria-label="Sign-in code">{status.code}</p>
            <p className="modal-description"><span className="loader small" /> Waiting for you to finish… The code expires in 15 minutes.</p>
          </>}
          {justSignedIn && <>
            <p className="modal-description">Codex in this workspace now uses your ChatGPT account. Restart Codex so the running terminal picks it up; it continues the same conversation.</p>
            <div className="codex-dialog-actions">
              <button className="action-button" type="button" disabled={busy} onClick={() => void restart()}>{busy ? "Restarting…" : "Restart Codex"}</button>
              <button className="toolbar-button" type="button" onClick={() => void pair()}>Pair phone</button>
            </div>
          </>}
          {error && <p className="inline-error" role="alert">{error}</p>}
          {!justSignedIn && <small className="model-help">Uses ChatGPT’s device code sign-in, so it works inside the sandbox. If it’s refused, turn on device code sign-in in ChatGPT → Settings → Security.</small>}
          {error && !busy && <button className="action-button modal-submit" type="button" onClick={() => void signIn()}>Try again<span>↻</span></button>}
        </> : <>
          <p className="eyebrow">CODEX REMOTE</p><h2 id="codex-dialog-title">Pair the ChatGPT app</h2>
          {busy && <p className="modal-description">Starting remote control in the sandbox…</p>}
          {pairResult?.code && <p className="codex-pair-code" aria-label="Pairing code">{pairResult.code}</p>}
          {pairResult && !pairResult.code && <pre className="codex-pair-output">{pairResult.output || "Codex printed no pairing code."}</pre>}
          {pairResult && <p className="modal-description">In the ChatGPT app on your phone, open <strong>Codex → Remote</strong>, choose <strong>Enter code manually</strong> and type this code. It expires after a few minutes; pair again for a new one.</p>}
          {error && <p className="inline-error" role="alert">{error}</p>}
          {!signedIn && <div className="codex-dialog-actions"><button className="toolbar-button" type="button" onClick={() => void signIn()}>Sign in with ChatGPT first</button></div>}
          <small className="model-help">Remote control needs Codex signed in with ChatGPT, not an API key.</small>
          {!busy && <button className="action-button modal-submit" type="button" onClick={() => void pair()}>{pairResult ? "New code" : "Try again"}<span>↻</span></button>}
        </>}
      </section>
    </div>}
  </>;
}
