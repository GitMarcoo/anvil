import { around, describeElement, recentErrors, screenshot, type Box } from "./noteCapture";

// A note button for an app preview opened in its own tab. Anvil's preview
// proxy adds this script to the app's pages (internal/server/preview_notes.go);
// inside Anvil's own preview panel it stays away, as Anvil has its button.
// Notes go to the workspace's list, and can be given to its agent at once or
// all together, even while it works.

type Session = { id: string; title?: string; mode?: string; agent?: string; repo?: string };
type Note = { id: string; sessionId?: string; status: string };

// sendLimit is how many notes the server takes at once (noteSendLimit).
const sendLimit = 50;

const match = /^\/preview\/([^/]+)\/(\d+)(\/|$)/.exec(location.pathname);

// Requests go without a Referer: the server passes any that come from a
// preview's address on to the app in the sandbox (routeProxyRequests).
async function api<T>(path: string, init: RequestInit = {}): Promise<T> {
  const response = await fetch(path, { ...init, credentials: "same-origin", referrerPolicy: "no-referrer", headers: { "Content-Type": "application/json", ...init.headers } });
  const text = await response.text();
  if (!response.ok) {
    let message = text;
    try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain text */ }
    throw new Error(message || `Request failed (${response.status})`);
  }
  return (text ? JSON.parse(text) : undefined) as T;
}

const css = `
:host { all: initial; }
* { box-sizing: border-box; font-family: Inter, system-ui, -apple-system, sans-serif; }
.dock { position: fixed; right: 16px; bottom: 16px; z-index: 2147483646; display: flex; align-items: center; gap: 8px; }
button { cursor: pointer; font: 600 13px/1 Inter, system-ui, sans-serif; }
.fab { display: flex; align-items: center; gap: 6px; height: 40px; padding: 0 14px; border: 1px solid rgba(237,178,127,.5); border-radius: 20px; background: #1d1a16; color: #f6e5d6; box-shadow: 0 6px 20px rgba(0,0,0,.35); }
.fab:hover { border-color: #f2994a; }
.give { height: 40px; padding: 0 14px; border: 0; border-radius: 20px; background: #f2994a; color: #1a1206; box-shadow: 0 6px 20px rgba(0,0,0,.35); }
.give:disabled { opacity: .6; cursor: default; }
.layer { position: fixed; inset: 0; z-index: 2147483646; cursor: crosshair; touch-action: none; }
.box { position: fixed; z-index: 2147483646; pointer-events: none; border: 2px solid #f2994a; border-radius: 3px; background: rgba(242,153,74,.12); }
.box.area { border-style: dashed; }
.box span { position: absolute; left: -2px; bottom: 100%; padding: 1px 6px; border-radius: 3px 3px 0 0; background: #f2994a; color: #1a1206; font: 600 11px ui-monospace, monospace; }
.hint { position: fixed; z-index: 2147483647; left: 50%; bottom: 16px; transform: translateX(-50%); display: flex; flex-wrap: wrap; align-items: center; justify-content: center; gap: 8px; max-width: calc(100% - 24px); padding: 7px 8px 7px 12px; border: 1px solid rgba(237,178,127,.4); border-radius: 9px; background: rgba(20,21,23,.95); color: #e5e6e8; font-size: 13px; box-shadow: 0 8px 24px rgba(0,0,0,.4); }
.hint button, .actions .secondary { min-height: 30px; padding: 0 10px; border: 1px solid rgba(227,228,231,.2); border-radius: 6px; background: transparent; color: #d4d6da; font-weight: 500; }
.backdrop { position: fixed; inset: 0; z-index: 2147483647; display: grid; place-items: center; padding: 16px; background: rgba(5,5,5,.6); }
.dialog { width: min(100%, 520px); max-height: calc(100vh - 32px); overflow: auto; padding: 20px; border: 1px solid rgba(227,228,231,.14); border-radius: 12px; background: #18191b; color: #e5e6e8; }
.dialog h2 { margin: 0 0 12px; font-size: 18px; }
.shot { display: grid; place-items: center; min-height: 70px; max-height: 260px; overflow: auto; margin-bottom: 8px; border: 1px solid rgba(227,228,231,.1); border-radius: 8px; background: #0f1011; color: #8a8e97; font-size: 13px; }
.shot img { display: block; max-width: 100%; }
.where { margin: 0 0 10px; color: #8a8e97; font-size: 12px; overflow-wrap: anywhere; }
.where code { font: 11px ui-monospace, monospace; color: #b6b9bf; }
.errors { color: #e39b8d; }
textarea { width: 100%; min-height: 76px; padding: 9px 10px; border: 1px solid rgba(227,228,231,.15); border-radius: 7px; background: #121314; color: #e1e2e4; font: 14px/1.5 Inter, system-ui, sans-serif; resize: vertical; }
textarea:focus { outline: 2px solid #f2994a; outline-offset: 0; }
.actions { display: flex; flex-wrap: wrap; gap: 8px; margin-top: 12px; }
.actions .primary { min-height: 34px; padding: 0 14px; border: 0; border-radius: 7px; background: #f2994a; color: #1a1206; }
.actions button:disabled { opacity: .5; cursor: default; }
.error { margin: 8px 0 0; color: #ff8f8f; font-size: 13px; }
.toast { position: fixed; z-index: 2147483647; right: 16px; bottom: 66px; max-width: min(360px, calc(100% - 32px)); padding: 9px 12px; border: 1px solid rgba(237,178,127,.4); border-radius: 9px; background: #1d1a16; color: #f1e2d4; font-size: 13px; box-shadow: 0 8px 24px rgba(0,0,0,.4); }
`;

function el<K extends keyof HTMLElementTagNameMap>(tag: K, props: Record<string, string> = {}, ...children: (Node | string | null | false)[]) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(props)) {
    if (key === "text") node.textContent = value;
    else node.setAttribute(key, value);
  }
  for (const child of children) if (child) node.append(child);
  return node;
}

function start(sessionId: string, port: number) {
  const host = el("div", { "data-note-ui": "", "data-anvil-notes-ui": "" });
  const root = host.attachShadow({ mode: "open" });
  root.append(el("style", { text: css }));
  const dock = el("div", { class: "dock" });
  const give = el("button", { class: "give", type: "button", hidden: "" });
  const fab = el("button", { class: "fab", type: "button", title: "Point at something in this page and note it" }, "✎ Note");
  dock.append(give, fab);
  root.append(dock);
  (document.body || document.documentElement).append(host);

  let session: Session | null = null;
  let open: string[] = [];
  let toastTimer = 0;
  const canSend = () => !!session && session.mode === "terminal" && session.agent === "claude";
  const agentName = () => session?.title || "this workspace's agent";
  function toast(text: string) {
    root.querySelector(".toast")?.remove();
    const node = el("div", { class: "toast", role: "status", text });
    root.append(node);
    clearTimeout(toastTimer);
    toastTimer = window.setTimeout(() => node.remove(), 7000);
  }
  async function refresh() {
    try {
      const result = await api<{ notes: Note[] }>("/notes");
      open = result.notes.filter((note) => note.sessionId === sessionId && note.status === "open").map((note) => note.id).reverse(); // oldest first
    } catch { open = []; }
    give.hidden = !open.length || !canSend();
    give.textContent = `Give ${open.length > sendLimit ? `the first ${sendLimit} of ` : ""}${open.length} note${open.length === 1 ? "" : "s"} to ${agentName()}`;
  }
  api<Session>(`/sessions/${encodeURIComponent(sessionId)}`).then((found) => { session = found; void refresh(); }).catch(() => undefined);

  give.addEventListener("click", async () => {
    give.disabled = true;
    try {
      const batch = open.slice(0, sendLimit), left = open.length - batch.length;
      await api("/notes/send", { method: "POST", body: JSON.stringify({ ids: batch, session: sessionId }) });
      toast(`Giving ${batch.length} note${batch.length === 1 ? "" : "s"} to ${agentName()}${left ? `; ${left} left to give after that` : ""}. If it is busy, it gets them after its current step.`);
    } catch (error) { toast(`Not given: ${error instanceof Error ? error.message : error}`); }
    give.disabled = false;
    void refresh();
  });
  fab.addEventListener("click", () => pick());

  function pick() {
    dock.hidden = true;
    const layer = el("div", { class: "layer" });
    const box = el("div", { class: "box", hidden: "" });
    const label = el("span");
    box.append(label);
    const whole = el("button", { type: "button" }, "Whole page");
    const cancel = el("button", { type: "button" }, "Cancel (Esc)");
    const hint = el("div", { class: "hint", role: "status" }, el("span", { text: "Click what you want to note, or drag a box around it." }), whole, cancel);
    root.append(layer, box, hint);
    let drag: { x: number; y: number } | null = null;
    const done = () => { layer.remove(); box.remove(); hint.remove(); removeEventListener("keydown", keys, true); dock.hidden = false; };
    const keys = (event: KeyboardEvent) => { if (event.key === "Escape") { event.preventDefault(); event.stopPropagation(); done(); } };
    addEventListener("keydown", keys, true);
    const under = (x: number, y: number) => document.elementsFromPoint(x, y).find((node) => node !== host && !node.closest("[data-note-ui]") && node !== document.documentElement && node !== document.body) || null;
    const show = (rect: { left: number; top: number; width: number; height: number }, text: string, area: boolean) => {
      box.hidden = false;
      box.className = `box${area ? " area" : ""}`;
      Object.assign(box.style, { left: `${rect.left}px`, top: `${rect.top}px`, width: `${rect.width}px`, height: `${rect.height}px` });
      label.textContent = text;
      label.hidden = area;
    };
    layer.addEventListener("pointermove", (event) => {
      if (drag) {
        show({ left: Math.min(drag.x, event.clientX), top: Math.min(drag.y, event.clientY), width: Math.abs(event.clientX - drag.x), height: Math.abs(event.clientY - drag.y) }, "", true);
        return;
      }
      const target = under(event.clientX, event.clientY);
      if (target) show(target.getBoundingClientRect(), target.tagName.toLowerCase(), false);
      else box.hidden = true;
    });
    layer.addEventListener("pointerdown", (event) => { layer.setPointerCapture(event.pointerId); drag = { x: event.clientX, y: event.clientY }; });
    layer.addEventListener("pointerup", (event) => {
      const from = drag;
      drag = null;
      if (from && Math.abs(event.clientX - from.x) + Math.abs(event.clientY - from.y) > 12) {
        const x = Math.max(0, Math.min(from.x, event.clientX)), y = Math.max(0, Math.min(from.y, event.clientY));
        const area: Box = { x, y, width: Math.min(innerWidth, Math.max(from.x, event.clientX)) - x, height: Math.min(innerHeight, Math.max(from.y, event.clientY)) - y };
        done();
        compose(area, under(area.x + area.width / 2, area.y + area.height / 2));
        return;
      }
      const target = under(event.clientX, event.clientY);
      if (target) { done(); compose(around(target, window), target); }
    });
    whole.addEventListener("click", () => { done(); compose({ x: 0, y: 0, width: innerWidth, height: innerHeight }, null); });
    cancel.addEventListener("click", done);
  }

  function compose(box: Box, target: Element | null) {
    dock.hidden = true;
    const element = target ? describeElement(target) : undefined;
    const prefix = `/preview/${sessionId}/${port}`;
    const pageUrl = `${location.pathname.slice(prefix.length) || "/"}${location.search}${location.hash}`;
    const viewport = `${innerWidth}×${innerHeight}`;
    const errors = recentErrors(window);
    let shot: string | undefined;
    const shotBox = el("div", { class: "shot" }, "Taking a screenshot…");
    const where = el("p", { class: "where" }, el("code", { text: pageUrl }));
    if (element) where.append(" · ", el("code", { text: element.selector || "element" }));
    if (errors.length) where.append(" · ", el("span", { class: "errors", title: errors.join("\n"), text: `${errors.length} recent error${errors.length === 1 ? "" : "s"} included` }));
    const comment = el("textarea", { placeholder: "The button text is cut off on small screens…", "aria-label": "What you noticed" });
    const error = el("p", { class: "error", role: "alert", hidden: "" });
    const save = el("button", { class: "primary", type: "button", disabled: "" }, "Save note");
    const send = canSend() ? el("button", { class: "secondary", type: "button", disabled: "" }, `Save and give to ${agentName()}`) : null;
    const close = el("button", { class: "secondary", type: "button" }, "Cancel");
    const dialog = el("div", { class: "dialog", role: "dialog", "aria-modal": "true" }, el("h2", { text: "What did you notice?" }), shotBox, where, comment, error, el("div", { class: "actions" }, save, send, close));
    const backdrop = el("div", { class: "backdrop" }, dialog);
    root.append(backdrop);
    comment.focus();
    const finish = () => { backdrop.remove(); dock.hidden = false; };
    close.addEventListener("click", finish);
    backdrop.addEventListener("mousedown", (event) => { if (event.target === backdrop) finish(); });
    comment.addEventListener("keydown", (event) => {
      if (event.key === "Escape") finish();
      if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) save.click();
    });
    screenshot(document, box, (node) => node.hasAttribute("data-note-ui")).then((url) => {
      shot = url;
      shotBox.textContent = "";
      if (url) shotBox.append(el("img", { src: url, alt: "Screenshot of what the note is about" }));
      else shotBox.textContent = "No screenshot of this page; the note still has where you pointed.";
    }).catch(() => { shotBox.textContent = "No screenshot of this page."; }).finally(() => { save.removeAttribute("disabled"); send?.removeAttribute("disabled"); });
    // Set once the note is kept, so trying to send it again doesn't make another.
    let kept: { id: string; comment: string } | null = null;
    async function store(andSend: boolean) {
      save.setAttribute("disabled", ""); send?.setAttribute("disabled", ""); error.hidden = true;
      try {
        const text = comment.value;
        if (!kept) {
          const note = await api<Note>("/notes", { method: "POST", body: JSON.stringify({ source: "preview", sessionId, port, pageUrl, viewport, element, errors, screenshot: shot, comment: text }) });
          kept = { id: note.id, comment: text };
        } else if (kept.comment !== text) {
          await api(`/notes/${encodeURIComponent(kept.id)}`, { method: "PATCH", body: JSON.stringify({ comment: text }) });
          kept.comment = text;
        }
        if (andSend) await api("/notes/send", { method: "POST", body: JSON.stringify({ ids: [kept.id], session: sessionId }) });
        finish();
        toast(andSend ? `Noted and given to ${agentName()}.` : "Noted. Give it to the agent later, alone or with the others.");
        void refresh();
      } catch (failure) {
        error.textContent = failure instanceof Error ? failure.message : String(failure);
        error.hidden = false;
        save.removeAttribute("disabled"); send?.removeAttribute("disabled");
      }
    }
    save.addEventListener("click", () => void store(false));
    send?.addEventListener("click", () => void store(true));
  }
}

if (match && window.top === window && !document.querySelector("[data-anvil-notes-ui]")) {
  const begin = () => start(decodeURIComponent(match[1]), Number(match[2]));
  if (document.body) begin();
  else addEventListener("DOMContentLoaded", begin, { once: true });
}
