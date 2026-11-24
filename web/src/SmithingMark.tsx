import { useEffect, useRef, useState, type CSSProperties, type ReactNode } from "react";

const anvilPaths = <><path d="M4 9h12l4-3v5l-4 2H9l-2 4h8" /><path d="M7 17v3h10v-3" /></>;

// Where each spark flies from the strike point, in viewBox units.
const sparkPaths = [[-5, -4.5], [-1, -6], [-6.5, -0.5], [3, -5], [-3.5, -6.5], [2.5, -2.5]];

export function prefersReducedMotion() {
  return typeof window !== "undefined" && !!window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
}

// heatFor turns how long an agent has worked into 0 (just started) to 1 (an
// hour or more).
export function heatFor(workingSince?: string) {
  if (!workingSince || workingSince.startsWith("0001")) return 0;
  const minutes = (Date.now() - Date.parse(workingSince)) / 60000;
  return Number.isFinite(minutes) ? Math.min(1, Math.max(0, minutes / 60)) : 0;
}

// sparksFor turns terminal output in bytes per second into sparks per strike:
// none while the agent is quiet, up to six while it streams output.
export function sparksFor(outputRate?: number) {
  if (outputRate === undefined) return 3;
  if (outputRate < 16) return 0;
  return Math.min(sparkPaths.length, Math.max(1, Math.round(Math.log2(outputRate / 16))));
}

const heatStops: [number, number[]][] = [[0, [201, 120, 74]], [0.4, [242, 153, 74]], [0.75, [255, 208, 138]], [1, [255, 244, 224]]];

// heatStyle colours a mark from a dull ember to white-hot.
function heatStyle(heat: number): CSSProperties {
  let color = heatStops[heatStops.length - 1][1];
  for (let i = 1; i < heatStops.length; i++) {
    const [to, end] = heatStops[i];
    if (heat <= to) {
      const [from, start] = heatStops[i - 1];
      const k = (heat - from) / (to - from);
      color = start.map((value, j) => Math.round(value + (end[j] - value) * k));
      break;
    }
  }
  const rgb = `rgb(${color.join(", ")})`;
  return { color: rgb, filter: heat > 0.3 ? `drop-shadow(0 0 ${(heat * 3).toFixed(1)}px ${rgb})` : undefined };
}

// useQuench stays true for a moment after working turns false, so the mark can
// let off steam before it goes back to rest.
function useQuench(working: boolean) {
  const [quenching, setQuenching] = useState(false);
  const wasWorking = useRef(working);
  useEffect(() => {
    const finished = wasWorking.current && !working;
    wasWorking.current = working;
    if (!finished || prefersReducedMotion()) { setQuenching(false); return; }
    setQuenching(true);
    const timer = window.setTimeout(() => setQuenching(false), 1500);
    return () => window.clearTimeout(timer);
  }, [working]);
  return quenching;
}

// SmithingMark is the Anvil mark. While working, a hammer swings down onto the
// anvil and throws sparks; when the work ends it lets off steam, then shows
// fallback (or the plain anvil from the logo).
export function SmithingMark({ working = false, size = 18, className = "", label, heat, sparks = 3, fallback }: {
  working?: boolean; size?: number; className?: string; label?: string;
  // heat (0–1) colours the mark by how long the agent has worked.
  heat?: number;
  // sparks per strike; zero slows the swing down.
  sparks?: number;
  fallback?: ReactNode;
}) {
  const quenching = useQuench(working);
  if (!working && !quenching && fallback !== undefined) return <>{fallback}</>;
  const active = working || quenching;
  const classes = ["smithing-mark", working && "working", quenching && "quenching", working && sparks === 0 && "quiet", className].filter(Boolean).join(" ");
  return <svg className={classes} style={working && heat !== undefined ? heatStyle(heat) : undefined} width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" role={label ? "img" : undefined} aria-label={label} aria-hidden={label ? undefined : true}>
    {label && <title>{label}</title>}
    {anvilPaths}
    {active && <g className="smithing-hammer">
      <path d="M12.6 5.4 19.5 2.6" strokeWidth="1.8" />
      <rect x="9.6" y="3.4" width="3" height="4.2" rx="0.7" fill="currentColor" strokeWidth="1.1" />
    </g>}
    {working && <g className="smithing-sparks" stroke="none">
      {sparkPaths.slice(0, sparks).map(([dx, dy], i) => <circle key={i} cx="11" cy="7.6" r={0.95 - i * 0.07} style={{ "--dx": `${dx}px`, "--dy": `${dy}px`, animationDelay: `${(i % 3) * 18}ms` } as CSSProperties} />)}
    </g>}
    {quenching && <g className="smithing-steam" stroke="none">
      <circle cx="9" cy="7" r="1.7" /><circle cx="12.5" cy="6.5" r="1.4" /><circle cx="15.5" cy="7.2" r="1.5" />
    </g>}
  </svg>;
}

// SparkBurst throws sparks out of its parent once, e.g. when a pull request opens.
export function SparkBurst() {
  const [done, setDone] = useState(prefersReducedMotion());
  useEffect(() => { const timer = window.setTimeout(() => setDone(true), 1000); return () => window.clearTimeout(timer); }, []);
  if (done) return null;
  return <span className="spark-burst" aria-hidden="true">
    {Array.from({ length: 14 }, (_, i) => {
      const angle = (-200 + (i * 220) / 13 + (i % 2) * 9) * Math.PI / 180, distance = 26 + ((i * 37) % 30);
      return <i key={i} style={{ "--dx": `${(Math.cos(angle) * distance).toFixed(1)}px`, "--dy": `${(Math.sin(angle) * distance).toFixed(1)}px`, animationDuration: `${520 + ((i * 53) % 280)}ms` } as CSSProperties} />;
    })}
  </span>;
}

const faviconTile = (hammer: string) => `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 48 48"><rect width="48" height="48" rx="12" fill="#f2994a"/><g transform="translate(1.2 -0.7) scale(1.9)" fill="none" stroke="#1a1206" stroke-width="2.7" stroke-linecap="round" stroke-linejoin="round"><path d="M4 9h12l4-3v5l-4 2H9l-2 4h8"/><path d="M7 17v3h10v-3"/>${hammer}</g></svg>`;
const faviconHammer = (transform: string) => `<g transform="${transform}"><path d="M12.6 5.4 19.5 2.6" stroke-width="2"/><rect x="9.6" y="3.4" width="3" height="4.2" rx="0.7" fill="#1a1206" stroke-width="1.2"/></g>`;
const faviconFrames = [
  faviconTile(faviconHammer("rotate(42 19.5 2.6)")),
  faviconTile(faviconHammer("") + `<g fill="#fff4e0" stroke="none"><circle cx="7" cy="4" r="1.3"/><circle cx="10" cy="2" r="1.1"/><circle cx="5" cy="7" r="1"/></g>`)
].map((svg) => `data:image/svg+xml,${encodeURIComponent(svg)}`);

// useWorkingTab puts the number of working agents in the tab title and swings
// the hammer in the favicon, so the tab shows it from the background.
export function useWorkingTab(working: number) {
  useEffect(() => {
    const icon = document.querySelector<HTMLLinkElement>('link[rel="icon"]');
    const restingIcon = icon?.getAttribute("href") || "";
    document.title = working ? `⚒ ${working} working · Anvil` : "Anvil";
    if (!working || !icon) return;
    let frame = 0;
    const swing = () => { icon.setAttribute("href", faviconFrames[frame]); frame = (frame + 1) % faviconFrames.length; };
    swing();
    const timer = prefersReducedMotion() ? undefined : window.setInterval(swing, 550);
    return () => { if (timer !== undefined) window.clearInterval(timer); icon.setAttribute("href", restingIcon); };
  }, [working]);
  useEffect(() => () => { document.title = "Anvil"; }, []);
}
