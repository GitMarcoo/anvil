import { useEffect, useMemo, useState } from "react";

// The Notes page: what a person marked in previews and in Anvil, to give to
// a Claude Code agent one at a time or as a batch.

export type Note = {
  id: string; source: "preview" | "anvil"; repo?: string; sessionId?: string; sessionTitle?: string; port?: number; pageUrl?: string; viewport?: string;
  element?: { selector?: string; text?: string; html?: string }; comment: string; errors?: string[]; screenshot?: boolean;
  status: "open" | "sending" | "sent" | "done"; sent?: { session: string; thread?: string; error?: string; at: string }; createdAt: string;
};
export type NoteWorkspace = { id: string; title: string; repo?: string; status: string; claude: boolean; threads: { id: string; name: string }[] };
type Repository = { cloneUrl: string; fullName: string };

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const response = await fetch(path, { ...init, headers: { "Content-Type": "application/json", ...init.headers } });
  const text = await response.text();
  if (!response.ok) {
    let message = text;
    try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain text */ }
    throw new Error(message || `${response.status} ${response.statusText}`);
  }
  return (text ? JSON.parse(text) : undefined) as T;
}

function relative(value: string) {
  const seconds = Math.round((Date.now() - new Date(value).getTime()) / 1000);
  if (seconds < 60) return "just now";
  if (seconds < 3600) return `${Math.round(seconds / 60)} min ago`;
  if (seconds < 86400) return `${Math.round(seconds / 3600)} h ago`;
  return `${Math.round(seconds / 86400)} d ago`;
}

// sendLimit is how many notes the server takes at once (noteSendLimit).
const sendLimit = 50;

const tabs = [["open", "Open"], ["sent", "Given to an agent"], ["done", "Done"]] as const;

export function NotesView({ workspaces, repositories, repoName, pageVisible, onOpenWorkspace, onChanged }: {
  workspaces: NoteWorkspace[]; repositories: Repository[]; repoName: (url?: string) => string; pageVisible: boolean;
  onOpenWorkspace: (id: string, thread?: string) => void; onChanged: (open: number) => void;
}) {
  const [notes, setNotes] = useState<Note[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [tab, setTab] = useState<"open" | "sent" | "done">("open");
  const [repoFilter, setRepoFilter] = useState("");
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [destination, setDestination] = useState("");
  const [instruction, setInstruction] = useState("");
  const [editing, setEditing] = useState<{ id: string; text: string } | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState<{ text: string; session?: string; thread?: string } | null>(null);

  async function load() {
    try {
      const result = await request<{ notes: Note[]; open: number }>("/notes");
      setNotes(result.notes || []); onChanged(result.open || 0); setLoaded(true);
    } catch (loadError) { setError(loadError instanceof Error ? loadError.message : String(loadError)); }
  }
  const sending = notes.some((note) => note.status === "sending");
  useEffect(() => {
    if (!pageVisible) return;
    void load();
    const timer = window.setInterval(() => void load(), sending ? 3000 : 20000);
    return () => window.clearInterval(timer);
  }, [pageVisible, sending]);

  const inTab = (note: Note) => tab === "sent" ? note.status === "sent" || note.status === "sending" : note.status === tab;
  const repoKey = (note: Note) => note.repo || (note.source === "anvil" ? "anvil" : "");
  const shown = notes.filter((note) => inTab(note) && (!repoFilter || repoKey(note) === repoFilter));
  const counts = { open: notes.filter((note) => note.status === "open").length, sent: notes.filter((note) => note.status === "sent" || note.status === "sending").length, done: notes.filter((note) => note.status === "done").length };
  const repoKeys = [...new Set(notes.map(repoKey))].filter(Boolean);
  const selected = notes.filter((note) => picked.has(note.id));
  const selectedRepos = [...new Set(selected.map((note) => note.repo).filter((repo): repo is string => !!repo))];

  // Where the picked notes can go: an agent of a workspace on their
  // repository first, or a new workspace.
  const choices = useMemo(() => {
    const agents = workspaces.filter((workspace) => workspace.claude && workspace.status !== "deleted" && workspace.status !== "failed")
      .sort((a, b) => Number(!!b.repo && selectedRepos.includes(b.repo)) - Number(!!a.repo && selectedRepos.includes(a.repo)));
    const options: { value: string; label: string }[] = [];
    for (const workspace of agents) {
      const sleeping = workspace.status === "running" ? "" : " (wakes it)";
      options.push({ value: `w:${workspace.id}:`, label: `${workspace.title} · Main${sleeping}` });
      for (const thread of workspace.threads) options.push({ value: `w:${workspace.id}:${thread.id}`, label: `${workspace.title} · ${thread.name}${sleeping}` });
    }
    const repos = [...new Set([...selectedRepos, ...repositories.map((repository) => repository.cloneUrl)])];
    for (const repo of repos) options.push({ value: `r:${repo}`, label: `New workspace on ${repoName(repo)}` });
    return options;
  }, [workspaces, repositories, selectedRepos.join("|")]);
  useEffect(() => { if (!choices.some((choice) => choice.value === destination)) setDestination(choices[0]?.value || ""); }, [choices]);

  async function act(work: () => Promise<void>) {
    setBusy(true); setError("");
    try { await work(); await load(); return true; } catch (actionError) { setError(actionError instanceof Error ? actionError.message : String(actionError)); return false; } finally { setBusy(false); }
  }
  const update = (id: string, body: object) => act(async () => { await request(`/notes/${encodeURIComponent(id)}`, { method: "PATCH", body: JSON.stringify(body) }); });
  // The text stays open for another try when it could not be saved.
  async function saveEdit(note: Note, text: string) {
    if (text === note.comment || await update(note.id, { comment: text })) setEditing((current) => current?.id === note.id && current.text === text ? null : current);
  }
  function send() {
    const batch = [...picked].slice(0, sendLimit), left = picked.size - batch.length;
    const [kind, ...rest] = destination.split(":");
    const body = kind === "r" ? { ids: batch, repo: rest.join(":"), instruction } : { ids: batch, session: rest[0], thread: rest[1] || undefined, instruction };
    const label = choices.find((choice) => choice.value === destination)?.label || "the agent";
    void act(async () => {
      const result = await request<{ session: string; thread?: string }>("/notes/send", { method: "POST", body: JSON.stringify(body) });
      setNotice({ text: `Giving ${batch.length} note${batch.length === 1 ? "" : "s"} to ${label.replace(/ \(wakes it\)$/, "")}.${left ? ` The other ${left} are still picked; give them next.` : ""}`, session: result.session, thread: result.thread });
      setPicked(new Set([...picked].slice(sendLimit))); if (!left) setInstruction("");
    });
  }
  const workspaceTitle = (id?: string) => workspaces.find((workspace) => workspace.id === id)?.title;

  return <div className="notes">
    <p className="task-base-branch-help">Press <strong>✎ Note</strong> above a preview, in a preview opened in its own tab, or bottom right for Anvil itself, then point at what you noticed. Each note keeps a screenshot, the element and the page's recent errors. Give them to a Claude Code agent one at a time or as a batch; it gets the screenshots in its workspace.</p>
    {notice && <p className="task-notice" role="status">{notice.text} {notice.session && <button type="button" className="link-button" onClick={() => onOpenWorkspace(notice.session!, notice.thread)}>Open workspace</button>}</p>}
    {error && <p className="inline-error" role="alert">{error}</p>}
    <div className="notes-bar">
      <div className="notes-tabs" role="tablist">{tabs.map(([key, label]) => <button key={key} type="button" role="tab" aria-selected={tab === key} className={tab === key ? "active" : ""} onClick={() => { setTab(key); setPicked(new Set()); }}>{label} <span>{counts[key]}</span></button>)}</div>
      {repoKeys.length > 1 && <select aria-label="Show notes of" value={repoFilter} onChange={(event) => setRepoFilter(event.target.value)}>
        <option value="">Everything</option>
        {repoKeys.map((key) => <option key={key} value={key}>{key === "anvil" ? "Anvil itself" : repoName(key)}</option>)}
      </select>}
    </div>

    {tab === "open" && picked.size > 0 && <form className="notes-send" onSubmit={(event) => { event.preventDefault(); send(); }}>
      <strong>Give {picked.size > sendLimit ? `the first ${sendLimit} of ` : ""}{picked.size} note{picked.size === 1 ? "" : "s"} to</strong>
      <select aria-label="Agent" value={destination} onChange={(event) => setDestination(event.target.value)}>{choices.map((choice) => <option key={choice.value} value={choice.value}>{choice.label}</option>)}</select>
      <input value={instruction} onChange={(event) => setInstruction(event.target.value)} placeholder="Anything to add (optional)" aria-label="Anything to add" />
      <button className="action-button" type="submit" disabled={busy || !destination}>{busy ? "Sending…" : "Give to agent"}</button>
      <button className="toolbar-button" type="button" disabled={busy} onClick={() => void act(async () => { for (const id of picked) await request(`/notes/${encodeURIComponent(id)}`, { method: "PATCH", body: JSON.stringify({ status: "done" }) }); setPicked(new Set()); })}>Mark done</button>
    </form>}

    {!loaded ? <div className="empty-card loading-card"><span className="loader small" /> Loading notes…</div>
      : shown.length === 0 ? <div className="empty-card">{tab === "open" ? "Nothing noted. Spot something in a preview or in Anvil? Press ✎ Note and point at it." : tab === "sent" ? "No notes given to an agent yet." : "No notes done yet."}</div>
      : <>
        {tab === "open" && <label className="notes-all"><input type="checkbox" checked={shown.every((note) => picked.has(note.id))} onChange={(event) => setPicked(event.target.checked ? new Set(shown.map((note) => note.id)) : new Set())} /> Pick all {shown.length}</label>}
        <ul className="notes-list">{shown.map((note) => <li key={note.id} className={`note-card${picked.has(note.id) ? " picked" : ""}`}>
          {tab === "open" && <input type="checkbox" aria-label={`Pick note: ${note.comment || "no comment"}`} checked={picked.has(note.id)} onChange={(event) => { const next = new Set(picked); if (event.target.checked) next.add(note.id); else next.delete(note.id); setPicked(next); }} />}
          {note.screenshot ? <a className="note-thumb" href={`/notes/${encodeURIComponent(note.id)}/screenshot`} target="_blank" rel="noreferrer" title="Open the screenshot"><img src={`/notes/${encodeURIComponent(note.id)}/screenshot`} alt="" loading="lazy" /></a> : <span className="note-thumb empty" aria-hidden="true">✎</span>}
          <div className="note-body">
            {editing?.id === note.id ? <textarea autoFocus rows={2} value={editing.text} aria-label="Note" onChange={(event) => setEditing({ id: note.id, text: event.target.value })}
              onBlur={() => void saveEdit(note, editing.text)}
              onKeyDown={(event) => { if (event.key === "Escape") setEditing(null); if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) (event.target as HTMLTextAreaElement).blur(); }} />
              : <button type="button" className="note-comment" title="Edit" onClick={() => setEditing({ id: note.id, text: note.comment })}>{note.comment || <em>No comment; add one</em>}</button>}
            <small>
              {note.source === "anvil" ? "Anvil" : note.sessionTitle || repoName(note.repo)}{note.pageUrl ? ` · ${note.pageUrl}` : ""}
              {note.element?.selector && <> · <code>{note.element.selector}</code></>}
              {!!note.errors?.length && <span className="note-errors" title={note.errors.join("\n")}> · {note.errors.length} error{note.errors.length === 1 ? "" : "s"}</span>}
              {" · "}{relative(note.createdAt)}
            </small>
            {note.status === "sending" && <small className="note-state"><span className="loader small" /> Giving it to {workspaceTitle(note.sent?.session) || "the agent"}… a sleeping workspace takes a minute.</small>}
            {note.status === "sent" && note.sent && <small className="note-state">Given to {workspaceTitle(note.sent.session) || "a workspace"} {relative(note.sent.at)} · <button type="button" className="link-button" onClick={() => onOpenWorkspace(note.sent!.session, note.sent!.thread)}>Open</button></small>}
            {note.status === "open" && note.sent?.error && <small className="inline-error">Not given: {note.sent.error}</small>}
          </div>
          <div className="note-card-actions">
            {(note.status === "done" || note.status === "sent") && <button type="button" disabled={busy} title="Back to the open notes, to give it to an agent again" onClick={() => void update(note.id, { status: "open" })}>Reopen</button>}
            {(note.status === "open" || note.status === "sent") && <button type="button" disabled={busy} onClick={() => void update(note.id, { status: "done" })}>Done</button>}
            {note.status !== "sending" && <button type="button" className="danger" disabled={busy} aria-label="Delete note" onClick={() => void act(async () => { await request(`/notes/${encodeURIComponent(note.id)}`, { method: "DELETE" }); })}>Delete</button>}
          </div>
        </li>)}</ul>
      </>}
  </div>;
}
