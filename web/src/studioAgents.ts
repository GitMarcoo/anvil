import { waitingText, type WorkspaceLike } from "./workspaceState";

// A StudioRun is a scheduled or one-off task run: it has its own short-lived
// sandbox and no terminal to watch.
export type StudioRun = {
  id: string; status: string; phase?: string; message?: string; error?: string; result?: string; prompt?: string; repo?: string;
  agent?: string; scheduleId?: string; scheduleName?: string; createdAt?: string; startedAt?: string; endedAt?: string;
  branch?: string; pullRequestUrl?: string; changedFiles?: number;
  // A pull request review's run: externalId is its review, reviewStep review or fix.
  externalId?: string; reviewStep?: "review" | "fix"; reviewPullRequest?: number;
  // person is the key of who does it, for a repository's own reviewer or fixer;
  // anyone else is hired for just the run.
  person?: string;
};

export type StudioWorkspace = Omit<WorkspaceLike, "threads"> & {
  id: string; title?: string; repo?: string; mode: string; agent?: string; isMain?: boolean; createdAt?: string;
  publishBranch?: string; pullRequestUrl?: string;
  // agentSubagents are what the Main agent's subagents are doing.
  agentSubagents?: string[];
  // runs is set on the Scheduled runs and Pull request reviews rooms, which
  // aren't real workspaces.
  runs?: StudioRun[];
  threads?: { id: string; name: string; branch: string; agent?: string; instruction?: string; state?: string; waitingFor?: string; stateReported?: boolean; workingSince?: string; outputRate?: number; pullRequestUrl?: string; subagents?: string[] }[];
};

// What an agent is doing, which decides how its cubicle is drawn. "off" is an
// agent that hasn't been started in a running sandbox.
export type Mood = "working" | "needs-you" | "starting" | "idle" | "off" | "sleeping";

export type StudioAgent = {
  // name is what the agent is, such as Main or Reviewer · #59. The Studio adds
  // a person's name to it (see studioNames.ts).
  key: string; workspace: StudioWorkspace; threadId?: string; name: string; kind: string; mood: Mood;
  // watchable agents have a terminal whose screen can be shown.
  watchable: boolean;
  // reported is set when the agent itself said what it is doing; otherwise its
  // mood is a guess from its output.
  reported: boolean;
  // waitingFor is why a running agent needs you; unset when its sandbox failed.
  waitingFor?: string;
  task?: string; branch?: string; since?: string; rate?: number; pullRequestUrl?: string;
  // run is set for an agent doing a scheduled or one-off run.
  run?: StudioRun;
  // helpers are what its subagents are doing, while it works.
  helpers?: string[];
};

export const moodLabels: Record<Mood, string> = { working: "Working", "needs-you": "Needs you", starting: "Starting", idle: "Idle", off: "Not started", sleeping: "Sleeping" };
export const kindLabels: Record<string, string> = { claude: "Claude Code", codex: "Codex", gemini: "Gemini CLI", opencode: "OpenCode" };

function moodFor(workspace: StudioWorkspace, state?: string): Mood {
  if (workspace.status === "failed" || workspace.status === "stale") return "needs-you";
  if (workspace.status === "creating" || workspace.status === "restoring") return "starting";
  if (workspace.status !== "running") return "sleeping";
  if (state === "waiting") return "needs-you";
  return state === "working" ? "working" : state === "idle" ? "idle" : "off";
}

export const scheduledRoomId = "scheduled-runs";
export const reviewRoomId = "pull-request-reviews";
const recentRunHours = 3, maxRuns = 6;

// scheduledRoom puts runs that are going, and those that ended in the last few
// hours, in a room of their own. It is undefined when there are none.
export function scheduledRoom(runs: StudioRun[], now = Date.now()): StudioWorkspace | undefined {
  const recent = runs
    .filter((run) => !run.reviewStep && isRecent(run, now))
    .sort((left, right) => Number(isActive(right)) - Number(isActive(left)) || newestFirst(left, right))
    .slice(0, maxRuns)
    // Oldest first, so a run keeps its desk while newer ones arrive.
    .sort((left, right) => newestFirst(right, left));
  return roomOf(recent, scheduledRoomId, "Scheduled runs");
}

// reviewRoom is the same for the reviewers and fixers of pull request reviews.
// Each repository has one of both, who take on run after run: their desk shows
// the run they are doing, or did last, and the review's page has the others.
// While they are busy, someone else sits in for each further run that is going,
// and for one that failed on another pull request, so none goes unseen.
export function reviewRoom(runs: StudioRun[], now = Date.now()): StudioWorkspace | undefined {
  const teams = new Map<string, StudioRun[]>();
  for (const run of runs) if (run.reviewStep && isRecent(run, now)) {
    const key = `${run.reviewStep}:${run.repo || ""}`;
    teams.set(key, [...(teams.get(key) || []), run]);
  }
  const seated: StudioRun[] = [];
  for (const [key, team] of teams) {
    team.sort(newestFirst);
    // The one started first, so a run keeps its desk while newer ones arrive.
    const main = team.filter((run) => run.status === "running").pop() || team.filter(isActive).pop() || team[0];
    const latestOfPullRequest = (run: StudioRun) => team.find((other) => other.reviewPullRequest === run.reviewPullRequest) === run;
    seated.push({ ...main, person: key }, ...team.filter((run) => run !== main && (isActive(run) || (run.status === "failed" && latestOfPullRequest(run)))));
  }
  // By repository, the reviewer first, so nobody changes desks with each run.
  seated.sort((left, right) => (left.repo || "").localeCompare(right.repo || "") || (right.reviewStep || "").localeCompare(left.reviewStep || "") || Number(!!right.person) - Number(!!left.person) || newestFirst(right, left));
  return roomOf(seated, reviewRoomId, "Pull request reviews");
}

const isActive = (run: StudioRun) => run.status === "queued" || run.status === "running";
const isRecent = (run: StudioRun, now: number) => isActive(run) || now - Date.parse(run.endedAt || run.createdAt || "") < recentRunHours * 3600000;
const newestFirst = (left: StudioRun, right: StudioRun) => (right.createdAt || "").localeCompare(left.createdAt || "");

function roomOf(runs: StudioRun[], id: string, title: string): StudioWorkspace | undefined {
  if (runs.length === 0) return undefined;
  return { id, title, mode: "scheduled", status: runs.some(isActive) ? "running" : "stopped", runs };
}

function runMood(run: StudioRun): Mood {
  if (run.status === "running") return "working";
  if (run.status === "queued") return "starting";
  if (run.status === "failed") return "needs-you";
  return run.status === "completed" ? "idle" : "off";
}

// runText says what a run is doing or how it ended.
export function runText(run: StudioRun) {
  switch (run.status) {
    case "queued": return "Queued";
    case "running": return run.phase === "cancelling" ? "Cancelling" : `Running · ${duration(minutesSince(run.startedAt))}`;
    case "failed": return "Run failed";
    case "cancelled": return "Cancelled";
  }
  if (run.pullRequestUrl) return "Opened a pull request";
  return run.result === "no_changes" ? "Done, no changes" : "Done";
}

function runName(run: StudioRun) {
  if (run.reviewStep) return `${run.reviewStep === "fix" ? "Fixer" : "Reviewer"}${run.reviewPullRequest ? ` · #${run.reviewPullRequest}` : ""}`;
  return run.scheduleName || (run.scheduleId ? "Scheduled run" : "One-off run");
}

// agentsOf lists a workspace's agents: Main, then one per extra session.
export function agentsOf(workspace: StudioWorkspace): StudioAgent[] {
  if (workspace.runs) return workspace.runs.map((run) => ({
    key: run.person || `run:${run.id}`, workspace, name: runName(run), kind: run.agent || "opencode",
    mood: runMood(run), watchable: false, reported: true, task: run.prompt, branch: run.branch, since: run.startedAt, pullRequestUrl: run.pullRequestUrl, run
  }));
  // OpenCode's web chat has no agent terminal, so Anvil can't tell whether it
  // is busy; it is shown as "In chat" while its sandbox runs.
  const chat = workspace.mode === "opencode-web";
  const waiting = (state?: string, reason?: string) => workspace.status === "running" && state === "waiting" ? reason || "question" : undefined;
  return [
    {
      key: workspace.id, workspace, name: "Main", kind: workspace.agent || "opencode", mood: moodFor(workspace, chat ? "idle" : workspace.agentState), watchable: !chat,
      reported: !!workspace.agentStateReported, waitingFor: waiting(workspace.agentState, workspace.agentWaitingFor),
      branch: workspace.publishBranch, since: workspace.agentWorkingSince, rate: workspace.agentOutputRate, pullRequestUrl: workspace.pullRequestUrl,
      helpers: workspace.agentSubagents
    },
    ...(workspace.threads || []).map((thread) => ({
      key: `${workspace.id}:${thread.id}`, workspace, threadId: thread.id, name: thread.name, kind: thread.agent || workspace.agent || "claude", mood: moodFor(workspace, thread.state), watchable: true,
      reported: !!thread.stateReported, waitingFor: waiting(thread.state, thread.waitingFor),
      task: thread.instruction, branch: thread.branch, since: thread.workingSince, rate: thread.outputRate, pullRequestUrl: thread.pullRequestUrl,
      helpers: thread.subagents
    }))
  ];
}

// shortRepo is the last part of a repository's name or address, for nameplates.
export function shortRepo(repo: string) {
  return repo.replace(/\/+$/, "").split(/[/:]/).pop()?.replace(/\.git$/, "") || repo;
}

export function minutesSince(value?: string) {
  if (!value || value.startsWith("0001")) return 0;
  const minutes = Math.floor((Date.now() - Date.parse(value)) / 60000);
  return Number.isFinite(minutes) ? Math.max(0, minutes) : 0;
}

export function duration(minutes: number) {
  if (minutes < 1) return "under a minute";
  return minutes < 60 ? `${minutes} min` : `${Math.floor(minutes / 60)} h ${minutes % 60} min`;
}

export function statusText(agent: StudioAgent) {
  if (agent.run) return runText(agent.run);
  if (agent.waitingFor) return waitingText(agent.waitingFor);
  // Quiet is all Anvil knows about an agent that doesn't report.
  if (agent.mood === "idle" && !agent.reported) return agent.watchable ? "Gone quiet" : "In chat";
  const helpers = agent.mood === "working" && agent.helpers?.length ? ` · ${agent.helpers.length} helper${agent.helpers.length === 1 ? "" : "s"}` : "";
  // With helpers there is no room for how long it has been working.
  if (helpers) return `Working${helpers}`;
  return agent.mood === "working" && agent.since ? `Working · ${duration(minutesSince(agent.since))}` : moodLabels[agent.mood];
}
