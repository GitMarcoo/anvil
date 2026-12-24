import { useEffect, useRef, useState } from "react";
import { around, describeElement, recentErrors, screenshot, type Box, type Capture } from "./noteCapture";

// NoteTaker lets a person point at something in a preview or in Anvil itself
// and write what they noticed. The note waits on the Notes page until it is
// given to an agent, or goes to this workspace's agent right away.

export type NoteTarget =
  | { kind: "preview"; frame: HTMLIFrameElement; sessionId: string; thread?: string; port: number; canSend: boolean; agentName: string }
  | { kind: "anvil" };

export type SavedNote = { id: string; comment: string };

async function post<T>(path: string, body: unknown, method = "POST"): Promise<T> {
  const response = await fetch(path, { method, headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  const text = await response.text();
  if (!response.ok) {
    let message = text;
    try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain text */ }
    throw new Error(message || `Request failed (${response.status})`);
  }
  return (text ? JSON.parse(text) : undefined) as T;
}

type Picked = { element?: Element; box: Box };

export function NoteTaker({ target, onClose, onSaved }: { target: NoteTarget; onClose: () => void; onSaved: (message: string) => void }) {
  const doc = target.kind === "preview" ? target.frame.contentDocument : document;
  const win = doc?.defaultView || null;
  const [picked, setPicked] = useState<Picked | null>(null);
  const [capture, setCapture] = useState<Capture | null>(null);
  const [shooting, setShooting] = useState(false);
  const [comment, setComment] = useState("");
  const [busy, setBusy] = useState("");
  const saving = useRef(false);
  // Set once the note is kept, so trying to send it again doesn't make another.
  const [kept, setKept] = useState<SavedNote | null>(null);
  const [error, setError] = useState(doc && win ? "" : "The preview isn't loaded yet.");

  useEffect(() => {
    if (!picked || !doc || !win) return;
    let cancelled = false;
    const prefix = target.kind === "preview" ? `/preview/${target.sessionId}/${target.port}` : "";
    const where = `${win.location.pathname.replace(prefix, "") || "/"}${win.location.search}${win.location.hash}`;
    const base: Capture = {
      element: picked.element ? describeElement(picked.element) : undefined,
      pageUrl: where, viewport: `${win.innerWidth}×${win.innerHeight}`, errors: recentErrors(win),
    };
    setCapture(base);
    setShooting(true);
    screenshot(doc, picked.box, (el) => el.hasAttribute("data-note-ui"))
      .then((shot) => { if (!cancelled) setCapture({ ...base, screenshot: shot }); })
      .catch(() => undefined)
      .finally(() => { if (!cancelled) setShooting(false); });
    return () => { cancelled = true; };
  }, [picked]);

  async function save(send: boolean) {
    // Ctrl+Enter comes here too, whatever the buttons' state.
    if (!capture || shooting || saving.current) return;
    saving.current = true;
    setBusy(send ? "send" : "save"); setError("");
    try {
      let note = kept;
      if (note && note.comment !== comment) note = await post<SavedNote>(`/notes/${encodeURIComponent(note.id)}`, { comment }, "PATCH");
      if (!note) note = await post<SavedNote>("/notes", {
        source: target.kind, sessionId: target.kind === "preview" ? target.sessionId : undefined, port: target.kind === "preview" ? target.port : undefined,
        pageUrl: capture.pageUrl, viewport: capture.viewport, element: capture.element, errors: capture.errors, screenshot: capture.screenshot, comment,
      });
      setKept({ id: note.id, comment });
      if (send && target.kind === "preview") {
        await post("/notes/send", { ids: [note.id], session: target.sessionId, thread: target.thread });
        onSaved(`Noted and given to ${target.agentName}.`);
      } else onSaved("Noted. It waits on the Notes page until you give it to an agent.");
    } catch (saveError) { setError(saveError instanceof Error ? saveError.message : String(saveError)); setBusy(""); } finally { saving.current = false; }
  }

  if (!picked) return doc && win ? <NotePicker doc={doc} frame={target.kind === "preview" ? target.frame : null} onPick={setPicked} onCancel={onClose} />
    : <div className="modal-backdrop" data-note-ui role="presentation" onMouseDown={onClose}><p className="inline-error">{error}</p></div>;

  return <div className="modal-backdrop" data-note-ui role="presentation" onMouseDown={(event) => { if (event.target === event.currentTarget && !busy) onClose(); }}>
    <section className="new-session-modal note-modal" role="dialog" aria-modal="true" aria-labelledby="note-title">
      <button className="modal-close" type="button" aria-label="Close" onClick={onClose}>×</button>
      <p className="eyebrow">{target.kind === "preview" ? "NOTE ON THE PREVIEW" : "NOTE ON ANVIL"}</p>
      <h2 id="note-title">What did you notice?</h2>
      <div className="note-shot">
        {capture?.screenshot ? <img src={capture.screenshot} alt="Screenshot of what the note is about" />
          : <span>{shooting ? <><span className="loader small" /> Taking a screenshot…</> : "No screenshot of this page; the note still has where you pointed."}</span>}
      </div>
      <p className="note-where">
        <code>{capture?.pageUrl}</code>
        {capture?.element && <> · <code title={capture.element.html}>{capture.element.selector || "element"}</code></>}
        {!!capture?.errors.length && <> · <span className="note-errors" title={capture.errors.join("\n")}>{capture.errors.length} recent error{capture.errors.length === 1 ? "" : "s"} included</span></>}
      </p>
      <form onSubmit={(event) => { event.preventDefault(); void save(false); }}>
        <textarea autoFocus rows={3} value={comment} onChange={(event) => setComment(event.target.value)} placeholder="The button text is cut off on small screens…" aria-label="What you noticed"
          onKeyDown={(event) => { if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) { event.preventDefault(); void save(false); } }} />
        {error && <p className="inline-error" role="alert">{error}</p>}
        <div className="note-actions">
          <button className="action-button" type="submit" disabled={!!busy || shooting || !capture}>{busy === "save" ? "Saving…" : "Save note"}</button>
          {target.kind === "preview" && target.canSend && <button className="toolbar-button" type="button" disabled={!!busy || shooting || !comment.trim()} onClick={() => void save(true)}>{busy === "send" ? "Sending…" : `Save and give to ${target.agentName}`}</button>}
          <button className="toolbar-button" type="button" disabled={!!busy} onClick={() => { setPicked(null); setCapture(null); setKept(null); }}>Point again</button>
        </div>
      </form>
    </section>
  </div>;
}

// NotePicker highlights the element under the pointer. A click picks it, a
// drag picks an area, and Escape cancels.
function NotePicker({ doc, frame, onPick, onCancel }: { doc: Document; frame: HTMLIFrameElement | null; onPick: (picked: Picked) => void; onCancel: () => void }) {
  const win = doc.defaultView!;
  const layer = useRef<HTMLDivElement>(null);
  const [offset, setOffset] = useState(() => frame ? frame.getBoundingClientRect() : new DOMRect(0, 0, window.innerWidth, window.innerHeight));
  const [hover, setHover] = useState<{ element: Element; rect: DOMRect } | null>(null);
  const [drag, setDrag] = useState<{ x: number; y: number; x2: number; y2: number } | null>(null);

  useEffect(() => {
    const keys = (event: KeyboardEvent) => { if (event.key === "Escape") { event.preventDefault(); onCancel(); } };
    const place = () => setOffset(frame ? frame.getBoundingClientRect() : new DOMRect(0, 0, window.innerWidth, window.innerHeight));
    window.addEventListener("keydown", keys);
    window.addEventListener("resize", place);
    return () => { window.removeEventListener("keydown", keys); window.removeEventListener("resize", place); };
  }, []);

  // A point on the layer, in the picked document's viewport.
  const inside = (clientX: number, clientY: number) => ({ x: clientX - offset.left, y: clientY - offset.top });
  const elementAt = (x: number, y: number) => doc.elementsFromPoint(x, y).find((el) => !el.closest("[data-note-ui]")) || null;

  function move(event: React.PointerEvent) {
    const point = inside(event.clientX, event.clientY);
    if (drag) { setDrag({ ...drag, x2: point.x, y2: point.y }); return; }
    const element = elementAt(point.x, point.y);
    setHover(element && element !== doc.documentElement && element !== doc.body ? { element, rect: element.getBoundingClientRect() } : null);
  }
  function down(event: React.PointerEvent) {
    const point = inside(event.clientX, event.clientY);
    layer.current?.setPointerCapture(event.pointerId);
    setDrag({ x: point.x, y: point.y, x2: point.x, y2: point.y });
  }
  function up(event: React.PointerEvent) {
    const point = inside(event.clientX, event.clientY);
    const start = drag;
    setDrag(null);
    if (start && Math.abs(point.x - start.x) + Math.abs(point.y - start.y) > 12) {
      const x = Math.max(0, Math.min(start.x, point.x)), y = Math.max(0, Math.min(start.y, point.y));
      const box = { x, y, width: Math.min(win.innerWidth, Math.max(start.x, point.x)) - x, height: Math.min(win.innerHeight, Math.max(start.y, point.y)) - y };
      onPick({ box, element: elementAt(box.x + box.width / 2, box.y + box.height / 2) || undefined });
      return;
    }
    const element = elementAt(point.x, point.y);
    if (element && element !== doc.documentElement && element !== doc.body) onPick({ element, box: around(element, win) });
  }

  const shown = drag ? { left: Math.min(drag.x, drag.x2), top: Math.min(drag.y, drag.y2), width: Math.abs(drag.x2 - drag.x), height: Math.abs(drag.y2 - drag.y) }
    : hover ? { left: hover.rect.left, top: hover.rect.top, width: hover.rect.width, height: hover.rect.height } : null;
  return <div className="note-picker" data-note-ui style={{ left: offset.left, top: offset.top, width: offset.width, height: offset.height }}>
    <div ref={layer} className="note-picker-layer" onPointerMove={move} onPointerDown={down} onPointerUp={up} onPointerLeave={() => !drag && setHover(null)} />
    {shown && <div className={`note-picker-box${drag ? " area" : ""}`} style={shown}>{!drag && hover && <span>{hover.element.tagName.toLowerCase()}</span>}</div>}
    <div className="note-picker-hint" role="status">
      <span>Click what you want to note, or drag a box around it.</span>
      <button type="button" onClick={() => onPick({ box: { x: 0, y: 0, width: win.innerWidth, height: win.innerHeight } })}>Whole page</button>
      <button type="button" onClick={onCancel}>Cancel <kbd>Esc</kbd></button>
    </div>
  </div>;
}
