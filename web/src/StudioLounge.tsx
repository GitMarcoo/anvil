import { useEffect, useLayoutEffect, useRef, useState, type CSSProperties, type ReactNode, type RefObject } from "react";
import { Person, Px, type Pose } from "./StudioArt";
import type { StudioAgent } from "./studioAgents";

// The lounge is where idle agents go. They walk there from their desk, change
// what they are doing now and then, and walk back when they get work.

// A scene pixel's size on screen is the floor's --px, smaller where space is tight.
function pixelOf(floor: Element) { return parseFloat(getComputedStyle(floor).getPropertyValue("--px")) || 2.75; }
const px = (count: number) => `calc(${count} * var(--px))`;
// How fast people walk, in screen pixels per second.
const pace = 210;

const slotPoses: Record<string, Pose> = { arcade: "play", "pong-left": "pong", "pong-right": "pong", coffee: "coffee", "sofa-left": "sit", "sofa-right": "sit", "rug-1": "coffee", "rug-2": "walk", "rug-3": "coffee" };
const slots = Object.keys(slotPoses);

// A person away from the desk: in a lounge slot, or on the way back ("desk").
type Outing = { spot: string; fromDesk: boolean };
export type Outings = Record<string, Outing>;

function reducedMotion() { return window.matchMedia("(prefers-reduced-motion: reduce)").matches; }
function pick<T>(items: T[]) { return items[Math.floor(Math.random() * items.length)]; }

// useOutings decides who is away from their desk and where. Only agents whose
// idleness Anvil can see go; an OpenCode web chat stays at its desk.
export function useOutings(agents: StudioAgent[], visible: boolean) {
  const [outings, setOutings] = useState<Outings>({});
  const opened = useRef(false);
  const signature = agents.map((agent) => `${agent.key}=${agent.mood}`).join("\n");
  useLayoutEffect(() => {
    if (agents.length === 0) return;
    // People who were already idle are in the lounge when the page opens.
    const fromDesk = opened.current;
    opened.current = true;
    setOutings((current) => {
      const next: Outings = {};
      for (const agent of agents) {
        const outing = current[agent.key];
        const idle = agent.mood === "idle" && agent.watchable;
        if (outing) next[agent.key] = idle || outing.spot === "desk" ? outing : { ...outing, spot: "desk" };
        if (!idle || (outing && outing.spot !== "desk")) continue;
        const taken = new Set([...Object.values(current), ...Object.values(next)].map((item) => item.spot));
        const free = slots.filter((slot) => !taken.has(slot));
        // With every place taken, people stay at their desk.
        if (free.length > 0) next[agent.key] = { spot: free[0], fromDesk: outing ? outing.fromDesk : fromDesk };
      }
      return next;
    });
  }, [signature]);

  useEffect(() => {
    if (!visible || reducedMotion()) return;
    const timer = window.setInterval(() => setOutings((current) => {
      const resting = Object.keys(current).filter((key) => current[key].spot !== "desk");
      const free = slots.filter((slot) => !Object.values(current).some((item) => item.spot === slot));
      if (resting.length === 0 || free.length === 0) return current;
      const key = pick(resting);
      return { ...current, [key]: { ...current[key], spot: pick(free) } };
    }), 7000);
    return () => window.clearInterval(timer);
  }, [visible]);

  const arrive = (key: string) => setOutings((current) => {
    if (current[key]?.spot !== "desk") return current;
    const { [key]: _, ...rest } = current;
    return rest;
  });
  return { outings, arrive };
}

// --- Walking ---------------------------------------------------------------

type Point = { x: number; y: number };

function boxIn(floor: Element, element: Element) {
  const outer = floor.getBoundingClientRect(), box = element.getBoundingClientRect();
  return { left: box.left - outer.left, top: box.top - outer.top, right: box.right - outer.left, bottom: box.bottom - outer.top, width: box.width };
}

function deskOf(floor: Element, key: string) {
  return [...floor.querySelectorAll<HTMLElement>("[data-agent]")].find((desk) => desk.dataset.agent === key);
}

// locate is where someone's feet go for a lounge slot or their own desk.
function locate(floor: Element, spot: string, key: string): Point | undefined {
  if (spot !== "desk") {
    const slot = floor.querySelector(`[data-slot="${spot}"]`);
    if (!slot) return undefined;
    const box = boxIn(floor, slot);
    return { x: box.left, y: box.top };
  }
  const scene = deskOf(floor, key)?.querySelector(".studio-scene");
  if (!scene) return undefined;
  const box = boxIn(floor, scene), scale = box.width / 48;
  return { x: box.left + 24 * scale, y: box.top + 45 * scale };
}

// route goes around the rooms: out to the hallway below the room, along the
// left side of the floor, and through the open front of the lounge.
function route(floor: Element, start: Point, goal: Point, spot: string, key: string): Point[] {
  const lounge = floor.querySelector(".studio-lounge"), desk = deskOf(floor, key), room = desk?.closest<HTMLElement>(".studio-room");
  if (!lounge || !desk || !room) return [goal];
  const front = boxIn(floor, lounge).bottom, inLounge = start.y < front + 4;
  if (inLounge && spot !== "desk") return [{ x: start.x, y: front - 12 }, { x: goal.x, y: front - 12 }, goal];
  const side = parseFloat(getComputedStyle(floor).paddingLeft) / 2;
  const row = [...floor.querySelectorAll<HTMLElement>(".studio-room")].filter((other) => other.offsetTop === room.offsetTop);
  const hall = Math.max(...row.map((other) => boxIn(floor, other).bottom)) + 18;
  const aisle = boxIn(floor, desk).left, seat = locate(floor, "desk", key)!;
  const entrance = front + 16;
  if (spot === "desk") return [
    ...(inLounge ? [{ x: start.x, y: entrance }, { x: side, y: entrance }] : [{ x: side, y: start.y }]),
    { x: side, y: hall }, { x: aisle, y: hall }, { x: aisle, y: seat.y }, goal
  ];
  const seated = Math.hypot(start.x - seat.x, start.y - seat.y) < 8;
  return [
    ...(seated ? [{ x: aisle, y: seat.y }, { x: aisle, y: hall }, { x: side, y: hall }] : [{ x: side, y: start.y }]),
    { x: side, y: entrance }, { x: goal.x, y: entrance }, goal
  ];
}

const transformAt = (point: Point, pixel: number) => `translate(${(point.x - 14 * pixel).toFixed(1)}px, ${(point.y - 33 * pixel).toFixed(1)}px)`;

function Walker({ agent, person, outing, layout, cheering, onArrive, onSelect }: { agent: StudioAgent; person: string; outing: Outing; layout: number; cheering: boolean; onArrive: (key: string) => void; onSelect: (key: string) => void }) {
  const ref = useRef<HTMLButtonElement | null>(null);
  const at = useRef<Point | null>(null);
  const step = useRef<Animation | null>(null);
  const trip = useRef(0);
  const lastSpot = useRef("");
  const [walking, setWalking] = useState(false);
  const { spot, fromDesk } = outing;

  useLayoutEffect(() => {
    const element = ref.current!, floor = element.closest(".studio-floor")!;
    const current = ++trip.current, pixel = pixelOf(floor);
    const place = (point: Point) => { at.current = point; element.style.transform = transformAt(point, pixel); element.style.zIndex = String(10 + Math.round(point.y)); };
    const interrupted = !!step.current;
    if (step.current) {
      const box = boxIn(floor, element);
      step.current.cancel();
      step.current = null;
      place({ x: box.left + 14 * pixel, y: box.top + 33 * pixel });
    }
    const moved = lastSpot.current !== spot;
    lastSpot.current = spot;
    const goal = locate(floor, spot, agent.key);
    const finish = () => { setWalking(false); if (spot === "desk") onArrive(agent.key); };
    if (!goal) { finish(); return; }
    if (!at.current) place((fromDesk && locate(floor, "desk", agent.key)) || goal);
    // A resize moves people who are standing still along with the furniture.
    if ((!moved && !interrupted) || reducedMotion() || document.hidden) { place(goal); finish(); return; }
    setWalking(true);
    void (async () => {
      for (const next of route(floor, at.current!, goal, spot, agent.key)) {
        const from = at.current!, dx = next.x - from.x, dy = next.y - from.y, distance = Math.hypot(dx, dy);
        if (distance < 1) continue;
        element.dataset.heading = Math.abs(dx) > Math.abs(dy) ? (dx > 0 ? "right" : "left") : dy < 0 ? "up" : "down";
        element.style.zIndex = "5000";
        step.current = element.animate([{ transform: transformAt(from, pixel) }, { transform: transformAt(next, pixel) }], { duration: distance / pace * 1000 });
        try { await step.current.finished; } catch { return; }
        if (trip.current !== current) return;
        step.current = null;
        place(next);
      }
      finish();
    })();
  }, [spot, layout]);
  useEffect(() => () => { trip.current += 1; step.current?.cancel(); }, []);

  const pose = walking ? "walk" : cheering ? "cheer" : slotPoses[spot] || "walk";
  // The desk button already offers the same panel to keyboards and screen readers.
  return <button ref={ref} type="button" className={`studio-walker${walking ? " walking" : ""}`} tabIndex={-1} aria-hidden="true" title={`${person} · ${agent.name}`} onClick={() => onSelect(agent.key)}>
    <Person agent={agent} pose={pose} flip={!walking && spot === "pong-right"} /><span>{person}</span>
  </button>;
}

// Cat wanders through the lounge and likes to be petted.
function Cat({ visible }: { visible: boolean }) {
  const [spot, setSpot] = useState(62);
  const [facing, setFacing] = useState(1);
  const [pets, setPets] = useState(0);
  useEffect(() => {
    if (!visible || reducedMotion()) return;
    const timer = window.setInterval(() => setSpot((current) => { const next = 8 + Math.random() * 80; setFacing(next > current ? 1 : -1); return next; }), 9000);
    return () => window.clearInterval(timer);
  }, [visible]);
  return <button type="button" className="studio-cat" style={{ left: `${spot}%` }} aria-label="Pet the cat" onClick={() => setPets((count) => count + 1)}>
    <svg viewBox="0 0 18 12" shapeRendering="crispEdges" aria-hidden="true"><g transform={facing < 0 ? "translate(18 0) scale(-1 1)" : undefined} fill="#e8a15a">
      <g className="studio-tail"><Px x={0} y={1} w={2} h={6} /></g><Px x={2} y={5} w={10} h={5} /><Px x={10} y={2} w={7} h={6} /><Px x={10} y={0} w={2} h={2} /><Px x={15} y={0} w={2} h={2} /><Px x={4} y={5} w={1} h={3} fill="#b8713a" /><Px x={7} y={5} w={1} h={3} fill="#b8713a" /><Px x={12} y={4} w={1} h={1} fill="#1b1d21" /><Px x={15} y={4} w={1} h={1} fill="#1b1d21" /><Px x={3} y={10} w={2} h={2} /><Px x={9} y={10} w={2} h={2} />
    </g></svg>
    {pets > 0 && <span key={pets} className="studio-heart" aria-hidden="true">♥</span>}
  </button>;
}

// People is everyone away from their desk, drawn over the whole floor.
export function People({ agents, people, outings, floorRef, cheering, onArrive, onSelect }: {
  agents: StudioAgent[]; people: Record<string, string>; outings: Outings; floorRef: RefObject<HTMLDivElement | null>; cheering: Set<string>;
  onArrive: (key: string) => void; onSelect: (key: string) => void;
}) {
  const [layout, setLayout] = useState(0);
  useEffect(() => {
    const floor = floorRef.current;
    if (!floor) return;
    let size = `${floor.clientWidth}x${floor.clientHeight}`;
    const observer = new ResizeObserver(() => {
      const next = `${floor.clientWidth}x${floor.clientHeight}`;
      if (next !== size) { size = next; setLayout((count) => count + 1); }
    });
    observer.observe(floor);
    return () => observer.disconnect();
  }, []);
  return <div className="studio-people">{agents.filter((agent) => outings[agent.key]).map((agent) => <Walker key={agent.key} agent={agent} person={people[agent.key]} outing={outings[agent.key]} layout={layout} cheering={cheering.has(agent.key)} onArrive={onArrive} onSelect={onSelect} />)}</div>;
}

// --- Furniture -------------------------------------------------------------

function Station({ w, h, places, children }: { w: number; h: number; places: [string, number, number][]; children: ReactNode }) {
  return <div className="studio-station" style={{ width: px(w), height: px(h) }}>
    <svg viewBox={`0 0 ${w} ${h}`} shapeRendering="crispEdges" aria-hidden="true">{children}</svg>
    {places.map(([name, x, y]) => <i key={name} data-slot={name} style={{ left: px(x), top: px(y) }} />)}
  </div>;
}

function skyFor(hour: number) { return hour < 6 || hour >= 21 ? "night" : hour < 9 ? "dawn" : hour < 18 ? "day" : "dusk"; }

export function Lounge({ outings, visible }: { outings: Outings; visible: boolean }) {
  const sky = skyFor(new Date().getHours());
  const playing = new Set(Object.values(outings).map((outing) => outing.spot));
  const rally = playing.has("pong-left") && playing.has("pong-right");
  return <div className="studio-lounge">
    <div className="studio-lounge-wall" aria-hidden="true">{Array.from({ length: 6 }, (_, i) => <span key={i} className={`studio-window ${sky}`} style={{ "--star": `${(i * 37) % 70 + 10}%` } as CSSProperties} />)}<b>LOUNGE</b></div>
    <div className="studio-lounge-floor">
      <Station w={42} h={46} places={[["coffee", 30, 44]]}>
        <Px x={2} y={14} w={38} h={4} fill="#d9c7ae" /><Px x={2} y={18} w={38} h={12} fill="#7d5a3b" /><Px x={14} y={20} w={1} h={9} fill="#5f432b" /><Px x={27} y={20} w={1} h={9} fill="#5f432b" />
        <Px x={5} y={2} w={11} h={12} fill="#b5413a" /><Px x={6} y={4} w={9} h={3} fill="#2a1513" /><Px x={8} y={9} w={5} h={5} fill="#2a1513" /><Px x={9} y={11} w={3} h={3} fill="#eceef0" /><Px x={10} y={7} w={1} h={2} className="studio-steam" fill="#fff" /><Px x={14} y={4} w={1} h={1} className="studio-cursor" fill="#6fdca6" />
      </Station>
      <Station w={76} h={46} places={[["pong-left", 9, 42], ["pong-right", 67, 42]]}>
        <Px x={18} y={34} w={3} h={8} fill="#31353c" /><Px x={55} y={34} w={3} h={8} fill="#31353c" />
        <Px x={16} y={24} w={44} h={9} fill="#2f7a5b" /><Px x={16} y={28} w={44} h={1} fill="#dff3ea" /><Px x={16} y={33} w={44} h={2} fill="#1e5540" /><Px x={37} y={20} w={2} h={13} fill="#eceef0" />
        <Px x={21} y={20} w={2} h={2} fill="#ffb454" className={`studio-ball${rally ? " rally" : ""}`} />
      </Station>
      <Station w={28} h={48} places={[["arcade", 14, 46]]}>
        <Px x={4} y={0} w={20} h={32} fill="#5b3f9e" /><Px x={5} y={1} w={18} h={4} fill="#ffd166" /><Px x={6} y={6} w={16} h={11} fill="#101425" />
        <g className="studio-invaders" fill="#6fdca6"><Px x={8} y={8} w={2} h={2} /><Px x={12} y={8} w={2} h={2} /><Px x={16} y={8} w={2} h={2} /></g><Px x={13} y={15} w={3} h={1} fill="#7aa2ff" />
        <Px x={4} y={18} w={20} h={4} fill="#7c5fc4" /><Px x={8} y={19} w={2} h={2} fill="#ff6b6b" /><Px x={18} y={19} w={2} h={2} fill="#6fdca6" />
      </Station>
      <Station w={56} h={42} places={[["sofa-left", 18, 36], ["sofa-right", 38, 36]]}>
        <Px x={4} y={6} w={48} h={14} fill="#a8503f" /><Px x={4} y={6} w={48} h={2} fill="#c4695a" /><Px x={4} y={20} w={48} h={9} fill="#bd5f4c" /><Px x={27} y={20} w={2} h={9} fill="#8f4234" /><Px x={1} y={13} w={5} h={18} fill="#8f4234" /><Px x={50} y={13} w={5} h={18} fill="#8f4234" /><Px x={4} y={29} w={48} h={2} fill="#6e3227" />
      </Station>
      <Station w={66} h={46} places={[["rug-1", 13, 38], ["rug-2", 33, 43], ["rug-3", 53, 38]]}>
        <Px x={4} y={28} w={58} h={16} fill="#3e5c86" /><Px x={7} y={31} w={52} h={10} fill="#527aae" /><Px x={10} y={34} w={46} h={4} fill="#3e5c86" />
        <Px x={28} y={6} w={10} h={9} fill="#a4553a" /><Px x={27} y={0} w={3} h={7} fill="#4f9d62" /><Px x={32} y={-2} w={3} h={9} fill="#62b877" /><Px x={36} y={1} w={3} h={6} fill="#4f9d62" />
      </Station>
    </div>
    <Cat visible={visible} />
  </div>;
}
