// Capturing what a note points at: the element under the pointer, a CSS path
// to it, a screenshot of the area around it and the page's recent errors.
// Works on Anvil's own page and on a preview, which Anvil serves from its own
// address, so its document can be read from here.

export type Box = { x: number; y: number; width: number; height: number };
export type Capture = {
  element?: { selector: string; text: string; html: string };
  pageUrl: string; viewport: string; errors: string[]; screenshot?: string;
};

declare global { interface Window { __anvilNotes?: string[] } }

// installErrorRecorder keeps Anvil's own recent errors like the preview's
// recorder does (internal/server/preview_notes.go).
export function installErrorRecorder(win: Window) {
  if (win.__anvilNotes) return;
  const log: string[] = win.__anvilNotes = [];
  const add = (text: string) => { log.push(text.slice(0, 500)); if (log.length > 30) log.shift(); };
  const str = (value: unknown) => { try { return value instanceof Error ? value.stack || value.message : typeof value === "object" ? JSON.stringify(value) : String(value); } catch { return String(value); } };
  const original = console.error;
  console.error = (...args: unknown[]) => { add(args.map(str).join(" ")); original.apply(console, args); };
  win.addEventListener("error", (event) => add(`${event.message || "Error"}${event.filename ? ` at ${event.filename}:${event.lineno}` : ""}`));
  win.addEventListener("unhandledrejection", (event) => add(`Unhandled rejection: ${str(event.reason)}`));
  const fetcher = win.fetch.bind(win);
  win.fetch = async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    const method = init?.method || (input instanceof Request ? input.method : "GET");
    try {
      const response = await fetcher(input, init);
      if (response.status >= 400) add(`${method} ${url} -> ${response.status}`);
      return response;
    } catch (error) { add(`${method} ${url} failed: ${str(error)}`); throw error; }
  };
}

export function recentErrors(win: Window | null) {
  try { return [...(win?.__anvilNotes || [])].slice(-15); } catch { return []; }
}

// cssPath is a short selector for el: an id or test id ends it.
export function cssPath(el: Element): string {
  const parts: string[] = [];
  let node: Element | null = el;
  while (node && node.nodeType === 1 && parts.length < 5 && node.tagName !== "BODY" && node.tagName !== "HTML") {
    if (node.id && /^[A-Za-z][\w-]*$/.test(node.id)) { parts.unshift(`#${node.id}`); break; }
    const testID = node.getAttribute("data-testid");
    if (testID) { parts.unshift(`[data-testid="${testID.replace(/"/g, "")}"]`); break; }
    let part = node.tagName.toLowerCase();
    const classes = [...node.classList].filter((name) => /^[A-Za-z][\w-]*$/.test(name) && name.length < 30).slice(0, 2);
    if (classes.length) part += `.${classes.join(".")}`;
    const parent: Element | null = node.parentElement;
    if (parent) {
      const same = [...parent.children].filter((child) => child.tagName === node!.tagName);
      if (same.length > 1) part += `:nth-of-type(${same.indexOf(node) + 1})`;
    }
    parts.unshift(part);
    node = parent;
  }
  return parts.join(" > ");
}

export function describeElement(el: Element) {
  const shallow = el.cloneNode(false) as Element;
  const tag = shallow.outerHTML.replace(/<\/[^>]+>$/, "");
  const text = ((el as HTMLElement).innerText || el.textContent || "").replace(/\s+/g, " ").trim();
  return { selector: cssPath(el), text: text.slice(0, 200), html: (tag.length > 600 ? `${tag.slice(0, 600)}…` : tag) + (text ? `${text.slice(0, 120)}…` : "") };
}

// around is el's box with some room around it, kept inside the viewport.
export function around(el: Element, win: Window, room = 48): Box {
  const rect = el.getBoundingClientRect();
  const x = Math.max(0, rect.left - room), y = Math.max(0, rect.top - room);
  return { x, y, width: Math.max(1, Math.min(win.innerWidth, rect.right + room) - x), height: Math.max(1, Math.min(win.innerHeight, rect.bottom + room) - y) };
}

const skipped = new Set(["SCRIPT", "NOSCRIPT", "TEMPLATE", "IFRAME", "OBJECT", "EMBED", "VIDEO", "AUDIO"]);

// screenshot draws the part of doc's viewport in box, through an SVG that
// holds a copy of the page with every element's computed style. Web fonts
// and CSS background images don't come along; images on the page's own
// address do. It gives up (undefined) on very large pages.
export async function screenshot(doc: Document, box: Box, skip?: (el: Element) => boolean): Promise<string | undefined> {
  const win = doc.defaultView;
  if (!win || doc.body.getElementsByTagName("*").length > 8000) return undefined;
  const copy = (node: Node): Node | null => {
    if (node.nodeType === Node.TEXT_NODE) return node.cloneNode(false);
    if (node.nodeType !== Node.ELEMENT_NODE) return null;
    const el = node as Element;
    if (skipped.has(el.tagName) || skip?.(el)) return null;
    const style = win.getComputedStyle(el);
    if (style.display === "none") return null;
    let out: Element;
    if (el instanceof win.HTMLCanvasElement) {
      out = doc.createElement("img");
      try { out.setAttribute("src", el.toDataURL()); } catch { /* tainted */ }
    } else if (el instanceof win.HTMLImageElement) {
      out = doc.createElement("img");
      try {
        const canvas = doc.createElement("canvas");
        canvas.width = el.naturalWidth || el.width; canvas.height = el.naturalHeight || el.height;
        canvas.getContext("2d")?.drawImage(el, 0, 0);
        out.setAttribute("src", canvas.toDataURL());
      } catch { /* another address, or not loaded */ }
    } else {
      out = el.cloneNode(false) as Element;
      out.removeAttribute("id");
      if (el instanceof win.HTMLInputElement || el instanceof win.HTMLTextAreaElement) out.setAttribute("value", el.value);
    }
    let css = "";
    for (let i = 0; i < style.length; i++) { const name = style[i]; css += `${name}:${style.getPropertyValue(name)};`; }
    out.setAttribute("style", css);
    if (!(el instanceof win.HTMLCanvasElement || el instanceof win.HTMLImageElement)) {
      for (const child of el.childNodes) { const copied = copy(child); if (copied) out.appendChild(copied); }
    }
    return out;
  };
  const body = copy(doc.body) as HTMLElement | null;
  if (!body) return undefined;
  const page = doc.documentElement;
  const background = win.getComputedStyle(doc.body).backgroundColor;
  const backdrop = background === "rgba(0, 0, 0, 0)" ? win.getComputedStyle(page).backgroundColor : background;
  body.style.margin = "0";
  const holder = doc.createElement("div");
  holder.setAttribute("style", `position:absolute;left:${-(box.x + win.scrollX)}px;top:${-(box.y + win.scrollY)}px;width:${page.clientWidth}px;`);
  holder.appendChild(body);
  const frame = doc.createElement("div");
  frame.setAttribute("xmlns", "http://www.w3.org/1999/xhtml");
  frame.setAttribute("style", `position:relative;overflow:hidden;width:${box.width}px;height:${box.height}px;background:${backdrop === "rgba(0, 0, 0, 0)" ? "#fff" : backdrop};`);
  frame.appendChild(holder);
  const markup = new XMLSerializer().serializeToString(frame);
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="${box.width}" height="${box.height}"><foreignObject width="100%" height="100%">${markup}</foreignObject></svg>`;
  const image = new Image();
  image.src = `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`;
  try { await image.decode(); } catch { return undefined; }
  for (const scale of [Math.min(2, window.devicePixelRatio || 1), 1]) {
    const canvas = document.createElement("canvas");
    canvas.width = Math.round(box.width * scale); canvas.height = Math.round(box.height * scale);
    const context = canvas.getContext("2d");
    if (!context) return undefined;
    context.scale(scale, scale);
    context.drawImage(image, 0, 0);
    try {
      const url = canvas.toDataURL("image/png");
      if (url.length < 7_500_000) return url;
    } catch { return undefined; }
  }
  return undefined;
}
