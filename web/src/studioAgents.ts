import type { WorkspaceLike } from "./workspaceState";

export type StudioWorkspace = Omit<WorkspaceLike, "threads"> & {
  id: string; title?: string; repo?: string; mode: string; agent?: string; isMain?: boolean; createdAt?: string;
  publishBranch?: string; pullRequestUrl?: string;
  threads?: { id: string; name: string; branch: string; agent?: string; instruction?: string; state?: string; workingSince?: string; outputRate?: number; pullRequestUrl?: string }[];
};

// What an agent is doing, which decides how its cubicle is drawn. "off" is an
// agent that hasn't been started in a running sandbox.
export type Mood = "working" | "needs-you" | "starting" | "idle" | "off" | "sleeping";

export type StudioAgent = {
  key: string; workspace: StudioWorkspace; threadId?: string; name: string; kind: string; mood: Mood;
  // watchable agents have a terminal whose screen can be shown.
  watchable: boolean;
  task?: string; branch?: string; since?: string; rate?: number; pullRequestUrl?: string;
};

export const moodLabels: Record<Mood, string> = { working: "Working", "needs-you": "Needs you", starting: "Starting", idle: "Idle", off: "Not started", sleeping: "Sleeping" };
export const kindLabels: Record<string, string> = { claude: "Claude Code", codex: "Codex", gemini: "Gemini CLI", opencode: "OpenCode" };

function moodFor(workspace: StudioWorkspace, state?: string): Mood {
  if (workspace.status === "failed" || workspace.status === "stale") return "needs-you";
  if (workspace.status === "creating" || workspace.status === "restoring") return "starting";
  if (workspace.status !== "running") return "sleeping";
  return state === "working" ? "working" : state === "idle" ? "idle" : "off";
}

// agentsOf lists a workspace's agents: Main, then one per extra session.
export function agentsOf(workspace: StudioWorkspace): StudioAgent[] {
  // OpenCode's web chat has no agent terminal, so Anvil can't tell whether it
  // is busy; it is shown as idle while its sandbox runs.
  const chat = workspace.mode === "opencode-web";
  return [
    {
      key: workspace.id, workspace, name: "Main", kind: workspace.agent || "opencode", mood: moodFor(workspace, chat ? "idle" : workspace.agentState), watchable: !chat,
      branch: workspace.publishBranch, since: workspace.agentWorkingSince, rate: workspace.agentOutputRate, pullRequestUrl: workspace.pullRequestUrl
    },
    ...(workspace.threads || []).map((thread) => ({
      key: `${workspace.id}:${thread.id}`, workspace, threadId: thread.id, name: thread.name, kind: thread.agent || workspace.agent || "claude", mood: moodFor(workspace, thread.state), watchable: true,
      task: thread.instruction, branch: thread.branch, since: thread.workingSince, rate: thread.outputRate, pullRequestUrl: thread.pullRequestUrl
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
  return agent.mood === "working" && agent.since ? `Working · ${duration(minutesSince(agent.since))}` : moodLabels[agent.mood];
}
