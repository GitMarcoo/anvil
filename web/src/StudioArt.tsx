import type { CSSProperties } from "react";
import { sparksFor } from "./SmithingMark";
import { minutesSince, type StudioAgent } from "./studioAgents";

// The Studio's pixel art. Scenes are 48 × 48 blocks drawn as SVG rectangles.

const skins = ["#f3cfb0", "#e0ac82", "#c68b5d", "#94603c", "#6b4329"];
const hairs = ["#2a211d", "#5b3a26", "#a8622f", "#d9ab5c", "#8d94a0", "#8a3b34", "#3d4a73"];
const shirts: Record<string, string> = { claude: "#d97757", codex: "#43a88a", gemini: "#8573d6", opencode: "#5b87d6" };
export const walls = ["#3f5566", "#5a4a66", "#4c5f4b", "#6b5143", "#44506f", "#6a4552"];

export function hash(value: string) {
  let h = 2166136261;
  for (let i = 0; i < value.length; i++) h = Math.imul(h ^ value.charCodeAt(i), 16777619);
  return h >>> 0;
}

// Px is one block of the drawing, in scene pixels.
export function Px({ x, y, w, h, fill, className }: { x: number; y: number; w: number; h: number; fill?: string; className?: string }) {
  return <rect x={x} y={y} width={w} height={h} fill={fill} className={className} />;
}

function looks(agent: StudioAgent) {
  // Looks come from the agent's id, so each agent is always the same person.
  const seed = hash(agent.key);
  return { skin: skins[seed % skins.length], hair: hairs[(seed >>> 4) % hairs.length], style: (seed >>> 8) % 4, shirt: shirts[agent.kind] || "#7d8796" };
}

// Extras are the bun, long hair or headphones around a head whose hair starts at y.
function Extras({ agent, y }: { agent: StudioAgent; y: number }) {
  const { hair, style } = looks(agent);
  return <>
    {style === 1 && <Px x={22} y={y - 2} w={4} h={2} fill={hair} />}
    {style === 2 && <><Px x={18} y={y + 2} w={1} h={8} fill={hair} /><Px x={29} y={y + 2} w={1} h={8} fill={hair} /></>}
    {style === 3 && <><Px x={18} y={y - 1} w={12} h={1} fill="#24272d" /><Px x={17} y={y + 2} w={2} h={4} fill="#f2994a" /><Px x={29} y={y + 2} w={2} h={4} fill="#f2994a" /></>}
  </>;
}

function Face({ agent, worried }: { agent: StudioAgent; worried?: boolean }) {
  const { skin, hair } = looks(agent);
  return <>
    <Px x={19} y={18} w={10} h={9} fill={skin} /><Px x={19} y={17} w={10} h={4} fill={hair} /><Extras agent={agent} y={17} />
    <g className="studio-face"><g className="studio-blink"><Px x={21} y={22} w={1} h={2} fill="#1b1d21" /><Px x={26} y={22} w={1} h={2} fill="#1b1d21" /></g>
      {worried ? <Px x={23} y={25} w={2} h={1} fill="#7c3a2e" /> : <Px x={22} y={25} w={4} h={1} fill="#a5584a" />}</g>
    {/* Only shown when walking away from the viewer */}
    <Px x={19} y={17} w={10} h={9} fill={hair} className="studio-back-of-head" />
  </>;
}

const chair = <><Px x={23} y={39} w={2} h={5} fill="#23262c" /><Px x={18} y={44} w={12} h={2} fill="#23262c" /></>;
const trousers = "#2f3b52", shoes = "#15171a";

// Worker is an agent at its desk, or its empty chair.
function Worker({ agent, away }: { agent: StudioAgent; away: boolean }) {
  const { skin, hair, shirt } = looks(agent);
  if (away || agent.mood === "off" || agent.mood === "starting") return <g>{chair}<Px x={18} y={27} w={12} h={10} fill="#353a43" /><Px x={17} y={37} w={14} h={3} fill="#2b2f37" /></g>;
  // Asleep: head on the desk.
  if (agent.mood === "sleeping") return <g>
    {chair}<Px x={17} y={21} w={14} h={14} fill={shirt} /><Px x={13} y={18} w={22} h={4} fill={shirt} />
    <g className="studio-breathe"><Px x={19} y={14} w={10} h={7} fill={hair} /><Extras agent={agent} y={14} /></g>
    <Px x={18} y={30} w={12} h={10} fill="#353a43" />
  </g>;
  // Typing, seen from behind so the screen stays in view.
  if (agent.mood === "working") return <g>
    {chair}
    <g className="studio-hand"><Px x={15} y={21} w={3} h={9} fill={shirt} /><Px x={16} y={18} w={3} h={3} fill={skin} /></g>
    <g className="studio-hand right"><Px x={30} y={21} w={3} h={9} fill={shirt} /><Px x={29} y={18} w={3} h={3} fill={skin} /></g>
    <Px x={17} y={28} w={14} h={10} fill={shirt} /><Px x={22} y={26} w={4} h={2} fill={skin} />
    <g className="studio-nod"><Px x={18} y={22} w={12} h={2} fill={skin} /><Px x={19} y={18} w={10} h={8} fill={hair} /><Extras agent={agent} y={18} /></g>
    <Px x={18} y={32} w={12} h={8} fill="#353a43" />
  </g>;
  // Turned around to face you: idle with a coffee, or waving for help.
  return <g>{chair}<Px x={16} y={27} w={16} h={12} fill="#353a43" /><Standing agent={agent} pose={agent.mood === "needs-you" ? "wave" : "coffee"} /></g>;
}

export type Pose = "walk" | "coffee" | "wave" | "pong" | "sit" | "play" | "cheer";

// Standing is a person away from a keyboard, with its feet at (24, 45).
function Standing({ agent, pose }: { agent: StudioAgent; pose: Pose }) {
  const { skin, hair, shirt } = looks(agent);
  const body = <><Px x={17} y={28} w={14} h={10} fill={shirt} /><Px x={22} y={26} w={4} h={3} fill={skin} /></>;
  const legs = <><g className="studio-leg"><Px x={18} y={37} w={5} h={6} fill={trousers} /><Px x={17} y={43} w={6} h={2} fill={shoes} /></g><g className="studio-leg right"><Px x={25} y={37} w={5} h={6} fill={trousers} /><Px x={25} y={43} w={6} h={2} fill={shoes} /></g></>;
  const leftArm = <><Px x={15} y={29} w={2} h={7} fill={shirt} /><Px x={15} y={36} w={2} h={2} fill={skin} /></>;
  const rightArm = <><Px x={31} y={29} w={2} h={7} fill={shirt} /><Px x={31} y={36} w={2} h={2} fill={skin} /></>;
  // At the arcade, seen from behind.
  if (pose === "play") return <g>{legs}{body}
    <g className="studio-hand"><Px x={15} y={25} w={2} h={8} fill={shirt} /><Px x={15} y={23} w={2} h={2} fill={skin} /></g><g className="studio-hand right"><Px x={31} y={25} w={2} h={8} fill={shirt} /><Px x={31} y={23} w={2} h={2} fill={skin} /></g>
    <g className="studio-nod"><Px x={18} y={21} w={12} h={2} fill={skin} /><Px x={19} y={17} w={10} h={9} fill={hair} /><Extras agent={agent} y={17} /></g>
  </g>;
  return <g className={`studio-pose ${pose}`}>
    {pose === "sit" ? <><Px x={18} y={37} w={5} h={4} fill={trousers} /><Px x={25} y={37} w={5} h={4} fill={trousers} /><Px x={17} y={41} w={6} h={3} fill={shoes} /><Px x={25} y={41} w={6} h={3} fill={shoes} /></> : legs}
    {body}
    {pose === "cheer" ? <><Px x={14} y={20} w={3} h={10} fill={shirt} /><Px x={14} y={17} w={3} h={3} fill={skin} /></> : leftArm}
    {(pose === "walk" || pose === "sit") && rightArm}
    {pose === "coffee" && <><Px x={31} y={29} w={2} h={4} fill={shirt} /><Px x={28} y={32} w={4} h={2} fill={skin} /><Px x={26} y={30} w={4} h={4} fill="#eceef0" /><Px x={27} y={27} w={1} h={2} className="studio-steam" fill="#dfe4ea" /></>}
    {(pose === "wave" || pose === "cheer") && <g className="studio-wave"><Px x={31} y={21} w={3} h={10} fill={shirt} /><Px x={31} y={18} w={3} h={3} fill={skin} /></g>}
    {pose === "pong" && <g className="studio-swing"><Px x={31} y={29} w={4} h={2} fill={shirt} /><Px x={35} y={29} w={1} h={2} fill={skin} /><Px x={35} y={24} w={3} h={5} fill="#d64f4f" /></g>}
    <Face agent={agent} worried={pose === "wave"} />
  </g>;
}

// Person is a free-standing agent, for the lounge and the hallway. Its box is
// 28 × 34 scene pixels with the feet at (14, 33).
export function Person({ agent, pose, flip }: { agent: StudioAgent; pose: Pose; flip?: boolean }) {
  return <svg viewBox="10 12 28 34" shapeRendering="crispEdges" aria-hidden="true"><g transform={flip ? "translate(48 0) scale(-1 1)" : undefined}><Standing agent={agent} pose={pose} /></g></svg>;
}

// Helpers are an agent's subagents: small workers on the floor beside its
// desk, each typing on a laptop, up to three and a dot for every more.
function Helpers({ agent }: { agent: StudioAgent }) {
  const count = agent.mood === "working" ? agent.helpers?.length || 0 : 0;
  if (!count) return null;
  const { shirt } = looks(agent);
  const spots = [[33, 26], [40, 26], [36, 36]];
  return <g className="studio-helpers">
    {spots.slice(0, Math.min(count, 3)).map(([x, y], i) => {
      const seed = hash(`${agent.key}:${i}`);
      const skin = skins[seed % skins.length], hair = hairs[(seed >>> 4) % hairs.length];
      return <g key={i} className="studio-helper" style={{ animationDelay: `${i * 0.25}s` }}>
        <Px x={x + 1} y={y} w={4} h={1} fill={hair} /><Px x={x + 1} y={y + 1} w={4} h={3} fill={skin} /><Px x={x + 1} y={y + 1} w={4} h={1} fill={hair} />
        <Px x={x} y={y + 4} w={6} h={4} fill={shirt} />
        <Px x={x + 1} y={y + 5} w={4} h={3} fill="#c9d0d8" /><Px x={x + 2} y={y + 6} w={2} h={1} fill="#7aa2ff" />
        <Px x={x - 1} y={y + 8} w={8} h={1} fill="#8a939e" />
      </g>;
    })}
    {count > 3 && Array.from({ length: Math.min(count - 3, 4) }, (_, i) => <Px key={`more${i}`} x={44 + (i % 2) * 2} y={38 + Math.floor(i / 2) * 2} w={1} h={1} fill="#f2994a" />)}
  </g>;
}

// Cubicle draws a desk and whoever sits at it. The chair is empty while its
// agent is away in the lounge.
export function Cubicle({ agent, wall, away, merged }: { agent: StudioAgent; wall: string; away: boolean; merged: boolean }) {
  const seed = hash(agent.key);
  const { mood } = agent;
  // One more empty cup for every 20 minutes of unbroken work.
  const cups = mood === "working" ? Math.min(3, Math.floor(minutesSince(agent.since) / 20)) : 0;
  const speed = { "--studio-type": `${(1.1 - sparksFor(agent.rate ?? 0) * 0.14).toFixed(2)}s` } as CSSProperties;
  return <svg className={`studio-scene ${mood}`} viewBox="0 0 48 48" shapeRendering="crispEdges" style={speed} aria-hidden="true">
    <Px x={1} y={1} w={46} h={14} fill={wall} /><Px x={1} y={1} w={46} h={1} fill="rgba(255,255,255,.28)" />
    <Px x={0} y={1} w={2} h={40} fill={wall} /><Px x={46} y={1} w={2} h={40} fill={wall} />
    <Px x={0} y={39} w={2} h={2} fill="rgba(0,0,0,.35)" /><Px x={46} y={39} w={2} h={2} fill="rgba(0,0,0,.35)" />
    {seed & 1 ? <><Px x={5} y={4} w={3} h={3} fill="#f4d35e" /><Px x={9} y={6} w={3} h={3} fill="#ee9ca7" /></> : <><Px x={5} y={4} w={7} h={5} fill="#dfe4ea" /><Px x={6} y={6} w={3} h={2} fill="#6fa8dc" /><Px x={9} y={5} w={2} h={3} fill="#7fc08a" /></>}
    <Px x={2} y={14} w={44} h={7} fill="#b98a5e" /><Px x={2} y={14} w={44} h={1} fill="#cfa377" /><Px x={2} y={21} w={44} h={2} fill="#7d5a3b" /><Px x={3} y={23} w={2} h={9} fill="#644730" /><Px x={43} y={23} w={2} h={9} fill="#644730" />
    {/* Monitor */}
    <Px x={14} y={2} w={20} h={12} fill="#17191d" /><Px x={22} y={14} w={4} h={1} fill="#17191d" />
    <Px x={15} y={3} w={18} h={9} className="studio-screen" />
    {mood === "working" && !away && <g className="studio-code"><Px x={16} y={4} w={7} h={1} fill="#7aa2ff" /><Px x={18} y={6} w={11} h={1} fill="#6fdca6" /><Px x={18} y={8} w={6} h={1} fill="#f2c27a" /><Px x={16} y={10} w={9} h={1} fill="#c9cdd2" /></g>}
    {mood === "idle" && <Px x={16} y={10} w={2} h={1} className="studio-cursor" fill="#6fdca6" />}
    {mood === "needs-you" && <><Px x={23} y={4} w={2} h={4} fill="#fff1e0" /><Px x={23} y={9} w={2} h={2} fill="#fff1e0" /></>}
    {mood === "starting" && <><Px x={17} y={7} w={14} h={2} fill="#2c3442" /><Px x={17} y={7} w={14} h={2} className="studio-loading" fill="#7aa2ff" /></>}
    <Px x={19} y={17} w={10} h={2} fill="#31353c" />
    {/* Desk things: a plant or books, and what the agent earned */}
    {seed & 2 ? <><Px x={5} y={15} w={4} h={4} fill="#a4553a" /><Px x={4} y={11} w={2} h={4} fill="#4f9d62" /><Px x={6} y={9} w={2} h={6} fill="#62b877" /><Px x={8} y={11} w={2} h={4} fill="#4f9d62" /></> : <><Px x={4} y={17} w={7} h={2} fill="#b5564f" /><Px x={5} y={15} w={6} h={2} fill="#4e79a7" /></>}
    {/* A silver cup for an open pull request, gold once it is merged */}
    {agent.pullRequestUrl && <g fill={merged ? "#ffd166" : "#b9c4d0"}><Px x={38} y={10} w={5} h={4} /><Px x={37} y={10} w={1} h={2} /><Px x={43} y={10} w={1} h={2} /><Px x={40} y={14} w={1} h={2} /><Px x={38} y={16} w={5} h={2} fill="#5a4030" /></g>}
    {Array.from({ length: cups }, (_, i) => <Px key={i} x={36 + i * 3} y={18} w={2} h={2} fill="#eceef0" />)}
    <Worker agent={agent} away={away} />
    {!away && <Helpers agent={agent} />}
    {mood === "sleeping" && <g className="studio-zzz" fill="#b9c4d6"><path d="M31 11h4v1h-1v1h-1v1h2v1h-4v-1h1v-1h1v-1h-2z" /><path d="M36 5h5v1h-1v1h-1v1h-1v1h3v1h-5V9h1V8h1V7h1V6h-3z" /></g>}
  </svg>;
}
