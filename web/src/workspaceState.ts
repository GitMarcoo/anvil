// The fields of a workspace (GET /sessions) that its state is worked out from.
export type WorkspaceLike = {
  status: string;
  error?: string;
  sleepReason?: string;
  sleepsAt?: string;
  agentState?: string;
  threads?: { state?: string }[];
};

export type WorkspaceState = "needs-you" | "working" | "active" | "sleeping";

export const workspaceStateLabels: Record<WorkspaceState, string> = { "needs-you": "Needs you", working: "Working", active: "Active", sleeping: "Sleeping" };

// workspaceState puts a workspace in one of the four groups the sidebar and the
// home table use. Working means an agent terminal printed output in the last
// 90 seconds (or the sandbox is starting); a failed or lost sandbox needs you.
export function workspaceState(workspace: WorkspaceLike): WorkspaceState {
  if (workspace.status === "failed" || workspace.status === "stale") return "needs-you";
  if (workspace.status === "creating" || workspace.status === "restoring") return "working";
  if (workspace.status !== "running") return "sleeping";
  if (workspace.agentState === "working" || workspace.threads?.some((thread) => thread.state === "working")) return "working";
  return "active";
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
