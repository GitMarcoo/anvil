import { useEffect, useMemo, useState } from "react";
import { authRequest } from "./Auth";
import { agentsOf, minutesSince, type StudioAgent, type StudioWorkspace } from "./studioAgents";

// Agents earn experience (XP): one for every minute they work, and a lot more
// for a pull request, most of it when the request is merged. The tally is kept
// in this browser and grows while Anvil is open in it.

export const openedXp = 100, mergedXp = 300;
const storageKey = "anvil.studio.progress";

export type Progress = {
  // Minutes of finished stretches of work, and the latest stretch. A stretch is
  // recognised by its start, so counting it again never adds it twice.
  minutes: number; stretch?: { since: string; minutes: number };
  opened: string[]; merged: string[];
};
export type Ledger = Record<string, Progress>;
export const noProgress: Progress = { minutes: 0, opened: [], merged: [] };

export function workedMinutes(progress: Progress) { return progress.minutes + (progress.stretch?.minutes || 0); }
export function xpOf(progress: Progress) { return workedMinutes(progress) + progress.opened.length * openedXp + progress.merged.length * mergedXp; }

const titles: [number, string][] = [[15, "Forgemaster"], [10, "Master smith"], [6, "Smith"], [3, "Journeyman"], [1, "Apprentice"]];

// levelFor turns XP into a level; each level takes more than the one before.
export function levelFor(xp: number, step = 25) {
  const level = Math.floor(Math.sqrt(xp / step)) + 1;
  const from = step * (level - 1) ** 2, to = step * level ** 2;
  return { level, title: titles.find(([least]) => level >= least)![1], from, to, share: (xp - from) / (to - from) };
}

function readLedger(): Ledger {
  try {
    const saved = JSON.parse(window.localStorage.getItem(storageKey) || "{}") as Ledger;
    return saved && typeof saved === "object" ? saved : {};
  } catch { return {}; }
}

function record(progress: Progress, agent: StudioAgent, states: Record<string, string>): Progress {
  let next = progress;
  if (agent.mood === "working" && agent.since && !agent.since.startsWith("0001")) {
    const minutes = minutesSince(agent.since), stretch = progress.stretch;
    if (stretch?.since !== agent.since) next = { ...next, minutes: workedMinutes(progress), stretch: { since: agent.since, minutes } };
    else if (minutes > stretch.minutes) next = { ...next, stretch: { ...stretch, minutes } };
  }
  const url = agent.pullRequestUrl;
  if (url && !next.opened.includes(url)) next = { ...next, opened: [...next.opened, url] };
  if (url && states[url] === "merged" && !next.merged.includes(url)) next = { ...next, merged: [...next.merged, url] };
  return next;
}

// useStudioProgress keeps the tally. It runs on every page, so work counts
// while the Studio isn't open.
// settled is false until everything that already happened is in the ledger, so
// old pull requests and merges aren't taken for news.
export function useStudioProgress(workspaces: StudioWorkspace[], pageVisible: boolean): { ledger: Ledger; settled: boolean } {
  const [tally, setTally] = useState<{ ledger: Ledger; agents?: StudioAgent[]; complete: boolean }>(() => ({ ledger: readLedger(), complete: false }));
  // Undefined until the pull requests were asked about once.
  const [states, setStates] = useState<Record<string, string>>();
  const agents = useMemo(() => workspaces.flatMap(agentsOf), [workspaces]);
  const pullRequests = [...new Set(agents.map((agent) => agent.pullRequestUrl).filter(Boolean))].sort().join("\n");

  useEffect(() => {
    if (!pageVisible || !pullRequests) return;
    let cancelled = false;
    const load = () => authRequest<{ pullRequests: Record<string, string> }>("/me/pull-requests")
      .then((result) => { if (!cancelled) setStates(result.pullRequests); })
      .catch(() => { /* merges are counted on a later try */ if (!cancelled) setStates((current) => current || {}); });
    void load();
    // The server caches these for five minutes.
    const timer = window.setInterval(load, 5 * 60000);
    return () => { cancelled = true; window.clearInterval(timer); };
  }, [pageVisible, pullRequests]);

  useEffect(() => {
    // Start from what is stored, as another tab may have counted more.
    const saved = readLedger();
    let changed = false;
    const next = { ...saved };
    for (const agent of agents) {
      const before = saved[agent.key], after = record(before || noProgress, agent, states || {});
      if (after !== before) { next[agent.key] = after; changed = true; }
    }
    if (changed) try { window.localStorage.setItem(storageKey, JSON.stringify(next)); } catch { /* storage blocked: counts until reload */ }
    setTally({ ledger: next, agents, complete: !!states || !pullRequests });
  }, [agents, states]);
  return { ledger: tally.ledger, settled: tally.complete && tally.agents === agents };
}
