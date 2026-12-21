// The fields of a workspace (GET /sessions) that its state is worked out from.
export type WorkspaceLike = {
  status: string;
  error?: string;
  sleepReason?: string;
  sleepsAt?: string;
  agentState?: string;
  agentWaitingFor?: string;
  agentStateReported?: boolean;
  agentWorkingSince?: string;
  agentOutputRate?: number;
  threads?: { state?: string; waitingFor?: string; stateReported?: boolean; workingSince?: string; outputRate?: number }[];
};

export type WorkspaceState = "needs-you" | "working" | "active" | "sleeping";

export const workspaceStateLabels: Record<WorkspaceState, string> = { "needs-you": "Needs you", working: "Working", active: "Active", sleeping: "Sleeping" };

// workspaceState puts a workspace in one of the four groups the sidebar and the
// home table use. An agent that waits for an answer needs you, and so does a
// failed or lost sandbox. Working means an agent says so or, when it can't
// report, printed output in the last 90 seconds (or the sandbox is starting).
export function workspaceState(workspace: WorkspaceLike): WorkspaceState {
  if (workspace.status === "failed" || workspace.status === "stale") return "needs-you";
  if (workspace.status === "creating" || workspace.status === "restoring") return "working";
  if (workspace.status !== "running") return "sleeping";
  if (workspace.agentState === "waiting" || workspace.threads?.some((thread) => thread.state === "waiting")) return "needs-you";
  if (workspace.agentState === "working" || workspace.threads?.some((thread) => thread.state === "working")) return "working";
  return "active";
}

// waitingText says why an agent that reported "waiting" needs someone.
export function waitingText(waitingFor?: string) {
  if (waitingFor === "permission") return "Needs your permission";
  if (waitingFor === "startup") return "Waiting to start";
  return waitingFor === "error" ? "Stopped on an error" : "Asked you a question";
}

// workspaceHint is the short text next to a workspace in the sidebar.
export function workspaceHint(workspace: WorkspaceLike) {
  if (workspace.status === "creating" || workspace.status === "restoring") return "starting";
  const state = workspaceState(workspace);
  if (state === "needs-you") return "needs you";
  return state === "working" ? "working" : "";
}

// sessionCount counts Main plus the workspace's extra sessions.
export function sessionCount(workspace: WorkspaceLike) {
  return 1 + (workspace.threads?.length || 0);
}

// workingActivity is how long a workspace's agents have been working (the
// earliest start among them) and how much output they print together, in
// bytes per second. Both are undefined when no agent is working.
export function workingActivity(workspace: WorkspaceLike): { since?: string; rate?: number } {
  const agents = [
    ...(workspace.agentState === "working" ? [{ since: workspace.agentWorkingSince, rate: workspace.agentOutputRate }] : []),
    ...(workspace.threads || []).filter((thread) => thread.state === "working").map((thread) => ({ since: thread.workingSince, rate: thread.outputRate }))
  ];
  if (agents.length === 0) return {};
  const starts = agents.map((agent) => agent.since).filter((since): since is string => !!since && !since.startsWith("0001")).sort();
  return { since: starts[0], rate: agents.reduce((sum, agent) => sum + (agent.rate || 0), 0) };
}
