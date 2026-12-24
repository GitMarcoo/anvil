import { useEffect, useState } from "react";
import { authRequest } from "./Auth";

// Brain2 keeps your Claude Code sessions as notes in your Obsidian vault. The
// token stays on Anvil's server: sandboxes only turn a transcript into a
// scrubbed envelope, which the server sends (internal/server/brain2.go).

type Delivery = { at: string; title?: string; status?: string; note?: string; error?: string };
type Brain2 = { url: string; tokenSet: boolean; enabled: boolean; leaveOut: string[]; last?: Delivery; storageReady: boolean; storageError?: string };
type RepositoryOption = { cloneUrl: string; fullName: string };

const exampleURL = "https://brain2.example.com/ingest";

function message(error: unknown) { return error instanceof Error ? error.message : String(error); }

const leftOut = "Its sessions won't be sent.";

function when(value: string) {
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? "" : date.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

export function Brain2Panel() {
  const [brain2, setBrain2] = useState<Brain2 | null>(null);
  const [url, setURL] = useState("");
  const [token, setToken] = useState("");
  const [editingToken, setEditingToken] = useState(false);
  const [repo, setRepo] = useState("");
  const [repositories, setRepositories] = useState<RepositoryOption[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  function show(next: Brain2) { setBrain2(next); setURL(next.url); }
  useEffect(() => {
    authRequest<Brain2>("/brain2").then(show).catch((loadError) => setError(message(loadError)));
    authRequest<{ repositories: RepositoryOption[] }>("/repositories").then((result) => setRepositories(result.repositories || [])).catch(() => undefined);
  }, []);
  useEffect(() => { if (!notice) return; const timer = window.setTimeout(() => setNotice(""), 6000); return () => window.clearTimeout(timer); }, [notice]);

  async function save(body: Record<string, unknown>, done: string | ((saved: Brain2) => string)) {
    setBusy(true); setError("");
    try {
      const saved = await authRequest<Brain2>("/brain2", { method: "PUT", body: JSON.stringify(body) });
      setBrain2(saved);
      // Only what was saved is reset; anything else typed stays.
      if ("url" in body) setURL(saved.url);
      if ("token" in body) { setToken(""); setEditingToken(false); }
      if ("leaveOut" in body && typeof done === "string" && done === leftOut) setRepo("");
      setNotice(typeof done === "string" ? done : done(saved));
    } catch (saveError) { setError(message(saveError)); } finally { setBusy(false); }
  }

  const leaveOut = brain2?.leaveOut || [];
  const urlChanged = !!brain2 && url.trim().replace(/\/+$/, "") !== (brain2.url || "");
  const last = brain2?.last;
  return <section className="system-panel" aria-labelledby="brain2-title">
    <div className="system-panel-heading"><h2 id="brain2-title">Brain2</h2><span>Keep your Claude Code sessions as notes in your vault</span></div>
    <p className="system-note">When a workspace's Claude Code agent has been idle for a few minutes, when the workspace stops, and when a task ends, Anvil sends the session to Brain2. Each session becomes a note under <code>50 Sessions/&lt;repository&gt;</code>; continuing it updates the same note. Secrets are removed inside the sandbox before anything leaves it, and the token stays on Anvil's server. Start a conversation with <code>#no-brain2</code> to keep it out.</p>
    {brain2 && !brain2.storageReady && <p className="inline-error" role="alert">{brain2.storageError || "Anvil can't store secrets."}</p>}
    {error && <p className="inline-error" role="alert">{error}</p>}
    {notice && <p className="task-notice" role="status">{notice}</p>}

    <div className="settings-secret">
      <div className="settings-secret-main">
        <span className={`status-dot ${brain2?.enabled ? "running" : ""}`} />
        <div><strong>{!brain2 ? "Checking…" : brain2.enabled ? "On" : "Off"}</strong><small>{!brain2 ? "" : brain2.enabled ? brain2.url : !brain2.url ? brain2.tokenSet ? "Set the address to turn it on" : "Set the address and token to turn it on" : "Set the token to turn it on"}</small></div>
        {brain2?.enabled && <div className="settings-secret-actions"><button type="button" className="danger" disabled={busy} onClick={() => void save({ token: "" }, "Brain2 is off. The token is removed.")}>Turn off</button></div>}
      </div>
      <form className="settings-secret-form" onSubmit={(event) => { event.preventDefault(); void save({ url }, (saved) => saved.enabled ? "Address saved. Sessions go to Brain2 from now on." : "Address saved. Set the token to turn Brain2 on."); }}>
        <input value={url} onChange={(event) => setURL(event.target.value)} placeholder={exampleURL} aria-label="Brain2 ingest address" spellCheck={false} />
        <button type="submit" disabled={busy || !urlChanged || !url.trim()}>Save</button>
      </form>
      <div className="settings-secret-main brain2-token">
        <div><strong>Token</strong><small>{brain2?.tokenSet ? "Set" : "Not set"}</small></div>
        <div className="settings-secret-actions"><button type="button" disabled={busy || !brain2?.storageReady} onClick={() => { setEditingToken((open) => !open); setToken(""); }}>{editingToken ? "Cancel" : brain2?.tokenSet ? "Replace" : "Set token"}</button></div>
      </div>
      {editingToken && <form className="settings-secret-form" onSubmit={(event) => { event.preventDefault(); void save({ url, token }, (saved) => saved.enabled ? "Token saved. Sessions go to Brain2 from now on." : "Token saved. Set the address to turn Brain2 on."); }}>
        <input type="password" autoComplete="off" value={token} onChange={(event) => setToken(event.target.value)} placeholder="Brain2 token for the anvil source" aria-label="Brain2 token" autoFocus />
        <button type="submit" disabled={busy || !token.trim()}>{busy ? "Saving…" : "Save"}</button>
      </form>}
      {last && <p className={last.error ? "inline-error" : "settings-hint"}>
        Last sent {when(last.at)}{last.title ? <>: <strong>{last.title}</strong></> : null}{" · "}
        {last.error ? last.error : last.status === "forgotten" ? "removed in Brain2 on purpose, so Anvil won't send it again" : last.status === "unchanged" ? "no changes" : last.note || "saved"}
      </p>}
    </div>

    <div className="settings-secret">
      <div className="settings-secret-main"><div><strong>Repositories left out</strong><small>{leaveOut.length ? `${leaveOut.length} left out; their sessions stay in Anvil` : "Sessions of every repository are sent"}</small></div></div>
      {leaveOut.length > 0 && <ul className="brain2-leave-out">{leaveOut.map((item) => <li key={item}>
        <code>{item}</code>
        <button type="button" disabled={busy} onClick={() => void save({ leaveOut: leaveOut.filter((other) => other !== item) }, "Its sessions are sent again.")}>Send again</button>
      </li>)}</ul>}
      <form className="settings-secret-form" onSubmit={(event) => { event.preventDefault(); void save({ leaveOut: [...leaveOut, repo.trim()] }, leftOut); }}>
        <input list="brain2-repositories" value={repo} onChange={(event) => setRepo(event.target.value)} placeholder="https://git.example.com/owner/private-repo.git" aria-label="Repository to leave out" spellCheck={false} />
        <datalist id="brain2-repositories">{repositories.map((item) => <option key={item.cloneUrl} value={item.cloneUrl}>{item.fullName}</option>)}</datalist>
        <button type="submit" disabled={busy || !repo.trim()}>Leave out</button>
      </form>
    </div>
  </section>;
}
