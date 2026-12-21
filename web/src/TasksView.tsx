import { useEffect, useMemo, useRef, useState } from "react";
import { scheduleTemplates, type ScheduleTemplate } from "./scheduleTemplates";
import { PullRequestReviews } from "./PullRequestReviews";

export type Task = {
  id: string;
  status: string;
  phase?: string;
  message?: string;
  error?: string;
  mode?: string;
  createdAt?: string;
  startedAt?: string;
  endedAt?: string;
  repo?: string;
  prompt?: string;
  baseBranch?: string;
  agent?: string;
  model?: string;
  scheduleId?: string;
  scheduleName?: string;
  result?: string;
  branch?: string;
  commit?: string;
  pullRequestUrl?: string;
  changedFiles?: number;
};

type TaskRequest = {
  repo: string;
  task: string;
  baseBranch?: string;
  agent?: RunAgent;
  model?: string;
  template?: string;
  workspaceRoot?: string;
  validationCommands?: string[];
  createPR?: boolean;
  timeout?: string;
};

type Schedule = {
  id: string;
  name: string;
  cron: string;
  timezone?: string;
  enabled: boolean;
  task: TaskRequest;
  nextRunAt?: string;
  lastRunAt?: string;
  lastTaskId?: string;
  lastError?: string;
  followUp?: "follow-up" | "skip" | "fresh";
  lastSkipped?: string;
};

// The agents a run can use. Claude Code takes its own model names, so it has
// its own list; "" leaves the choice to Claude Code.
export type RunAgent = "opencode" | "claude";
export const runAgentLabels: Record<RunAgent, string> = { opencode: "OpenCode", claude: "Claude Code" };
const claudeModels = [{ value: "", label: "Claude Code's default" }, { value: "opus", label: "Opus" }, { value: "sonnet", label: "Sonnet" }, { value: "haiku", label: "Haiku" }];

const followUpLabels = { "follow-up": "Follow up on it", skip: "Skip runs while it's open", fresh: "Open a new one each time" } as const;
const followUpNotes = {
  "follow-up": "The next run continues that branch: the agent first reads the review comments and CI results, fixes what was wrong, and pushes to the same pull request.",
  skip: "Nothing runs until the pull request is merged or closed.",
  fresh: "Every run opens its own pull request."
} as const;

type ModelGroup = { providerId: string; providerName: string; options: { value: string; label: string }[] };
type Repository = { fullName: string; cloneUrl: string };
type Frequency = "hourly" | "daily" | "weekdays" | "weekly" | "custom";
const frequencyLabels: Record<Frequency, string> = { hourly: "Every hour", daily: "Every day", weekdays: "Weekdays", weekly: "Every week", custom: "Custom cron" };

const weekdays = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];

async function apiRequest<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers);
  if (init.body) headers.set("Content-Type", "application/json");
  const response = await fetch(path, { ...init, headers, signal: init.signal || AbortSignal.timeout(20000) });
  const text = await response.text();
  if (!response.ok) {
    let message = text;
    try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain-text error */ }
    throw new Error(message || `Request failed (${response.status})`);
  }
  return (text ? JSON.parse(text) : undefined) as T;
}

function cronFor(frequency: Frequency, time: string, weekday: number, custom: string) {
  const [hour, minute] = (time || "08:00").split(":").map((part) => Number(part) || 0);
  switch (frequency) {
    case "hourly": return `${minute} * * * *`;
    case "daily": return `${minute} ${hour} * * *`;
    case "weekdays": return `${minute} ${hour} * * 1-5`;
    case "weekly": return `${minute} ${hour} * * ${weekday}`;
    default: return custom.trim();
  }
}

// whenFromCron is cronFor in reverse, so an existing schedule opens in the
// editor with its preset selected; other expressions open as custom.
function whenFromCron(cron: string): { frequency: Frequency; time: string; weekday: number; custom: string } {
  const fallback = { frequency: "custom" as Frequency, time: "08:00", weekday: 1, custom: cron };
  const parts = cron.trim().split(/\s+/);
  if (parts.length !== 5 || !/^\d+$/.test(parts[0]) || parts[2] !== "*" || parts[3] !== "*") return fallback;
  const [minute, hour, , , dow] = parts;
  if (hour === "*" && dow === "*") return { ...fallback, frequency: "hourly", time: `00:${minute.padStart(2, "0")}` };
  if (!/^\d+$/.test(hour)) return fallback;
  const time = `${hour.padStart(2, "0")}:${minute.padStart(2, "0")}`;
  if (dow === "*") return { ...fallback, frequency: "daily", time };
  if (dow === "1-5") return { ...fallback, frequency: "weekdays", time };
  if (/^[0-6]$/.test(dow)) return { ...fallback, frequency: "weekly", time, weekday: Number(dow) };
  return fallback;
}

// describeCron turns the presets above back into words; other expressions are shown as-is.
function describeCron(cron: string) {
  const parts = cron.trim().split(/\s+/);
  const descriptors: Record<string, string> = { "@hourly": "Every hour", "@daily": "Every day at 00:00", "@midnight": "Every day at 00:00", "@weekly": "Every Sunday at 00:00", "@monthly": "Monthly on the 1st" };
  if (descriptors[cron.trim()]) return descriptors[cron.trim()];
  if (parts.length !== 5 || !/^\d+$/.test(parts[0])) return `Cron ${cron}`;
  const [minute, hour, dom, month, dow] = parts;
  const time = /^\d+$/.test(hour) ? `${hour.padStart(2, "0")}:${minute.padStart(2, "0")}` : "";
  if (hour === "*" && dom === "*" && month === "*" && dow === "*") return `Every hour at :${minute.padStart(2, "0")}`;
  if (!time || dom !== "*" || month !== "*") return `Cron ${cron}`;
  if (dow === "*") return `Every day at ${time}`;
  if (dow === "1-5") return `Weekdays at ${time}`;
  if (/^[0-6]$/.test(dow)) return `Every ${weekdays[Number(dow)]} at ${time}`;
  return `Cron ${cron}`;
}

function relative(value?: string) {
  if (!value) return "";
  const date = new Date(value);
  if (Number.isNaN(date.getTime()) || date.getFullYear() < 2000) return "";
  const seconds = Math.round((date.getTime() - Date.now()) / 1000);
  const format = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
  const abs = Math.abs(seconds);
  if (abs < 60) return format.format(seconds, "second");
  if (abs < 3600) return format.format(Math.round(seconds / 60), "minute");
  if (abs < 86400) return format.format(Math.round(seconds / 3600), "hour");
  return format.format(Math.round(seconds / 86400), "day");
}

function duration(task: Task) {
  if (!task.startedAt) return "";
  const start = new Date(task.startedAt).getTime();
  const end = task.endedAt && new Date(task.endedAt).getFullYear() > 2000 ? new Date(task.endedAt).getTime() : Date.now();
  const minutes = Math.max(0, Math.round((end - start) / 60000));
  return minutes < 1 ? "under a minute" : `${minutes} min`;
}

function resultLabel(task: Task) {
  switch (task.result) {
    case "no_changes": return "No changes made";
    case "skipped": return "Nothing published";
    default: return task.branch ? `Pushed ${task.branch}${task.changedFiles ? ` · ${task.changedFiles} file${task.changedFiles === 1 ? "" : "s"}` : ""}` : "";
  }
}

type EditorMode = { kind: "new" } | { kind: "once" } | { kind: "edit"; id: string } | { kind: "runs" } | { kind: "reviews" };

type EditorDefaults = { repositories: Repository[]; repoName: (url?: string) => string; modelGroups: ModelGroup[]; defaultModel: string; defaultTemplate?: string; defaultWorkspaceRoot?: string; timezone: string };

// ScheduleEditor creates a schedule, edits one, or runs a task once.
function ScheduleEditor({ mode, schedule, initialRepo, initialBaseBranch, defaults, runs, pendingId, onSaved, onAction, onCancelTask }: {
  mode: "new" | "once" | "edit"; schedule?: Schedule; initialRepo?: string; initialBaseBranch?: string; defaults: EditorDefaults; runs: Task[]; pendingId: string | null;
  onSaved: (notice: string, created?: Schedule) => Promise<void>; onAction: (schedule: Schedule, action: "run" | "toggle" | "delete") => void; onCancelTask: (task: Task) => void;
}) {
  const { repositories, repoName, modelGroups, defaultModel, defaultTemplate, defaultWorkspaceRoot, timezone } = defaults;
  const initialWhen = schedule ? whenFromCron(schedule.cron) : { frequency: "weekdays" as Frequency, time: "08:00", weekday: 1, custom: "0 8 * * 1-5" };
  const [repo, setRepo] = useState(schedule?.task.repo || initialRepo || repositories[0]?.cloneUrl || "");
  const [prompt, setPrompt] = useState(schedule?.task.task || "");
  const [baseBranch, setBaseBranch] = useState(schedule?.task.baseBranch || initialBaseBranch || "");
  const savedAgent: RunAgent = schedule?.task.agent === "claude" ? "claude" : "opencode";
  const [agent, setAgent] = useState<RunAgent>(savedAgent);
  const [model, setModel] = useState(savedAgent === "opencode" && schedule?.task.model || defaultModel);
  const [claudeModel, setClaudeModel] = useState(savedAgent === "claude" ? schedule?.task.model || "" : "");
  const [validation, setValidation] = useState((schedule?.task.validationCommands || []).join("\n"));
  const [createPR, setCreatePR] = useState(schedule?.task.createPR ?? true);
  const [frequency, setFrequency] = useState<Frequency>(initialWhen.frequency);
  const [time, setTime] = useState(initialWhen.time);
  const [weekday, setWeekday] = useState(initialWhen.weekday);
  const [customCron, setCustomCron] = useState(initialWhen.custom);
  const [scheduleName, setScheduleName] = useState(schedule?.name || "");
  const [followUp, setFollowUp] = useState<keyof typeof followUpLabels>(schedule?.followUp || "follow-up");
  const [template, setTemplate] = useState<ScheduleTemplate | null>(null);
  // What was in the form before a template filled it, to go back to.
  const [beforeTemplate, setBeforeTemplate] = useState({ name: "", prompt: "" });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  function applyTemplate(next: ScheduleTemplate | null) {
    if (next?.key === template?.key) return;
    if (!template) setBeforeTemplate({ name: scheduleName, prompt });
    setTemplate(next);
    setScheduleName(next ? next.name : beforeTemplate.name);
    setPrompt(next ? next.task : beforeTemplate.prompt);
    if (!next) return;
    setFrequency("weekly"); setTime(next.time); setWeekday(next.weekday);
    setCreatePR(true); setFollowUp("follow-up");
  }

  useEffect(() => { if (!model && defaultModel) setModel(defaultModel); }, [defaultModel, model]);
  useEffect(() => { if (!repo && repositories[0]) setRepo(repositories[0].cloneUrl); }, [repo, repositories]);

  function taskRequest(): TaskRequest {
    return {
      repo: repo.trim(),
      task: prompt.trim(),
      baseBranch: baseBranch.trim(),
      agent,
      model: agent === "claude" ? claudeModel : model,
      // A saved template is kept while the agent stays the same. Claude Code
      // otherwise gets its own template from the server.
      template: agent === savedAgent && schedule?.task.template ? schedule.task.template : agent === "claude" ? undefined : defaultTemplate || "docker/sandbox-templates:opencode",
      workspaceRoot: schedule?.task.workspaceRoot ?? (defaultWorkspaceRoot || ""),
      validationCommands: validation.split("\n").map((line) => line.trim()).filter(Boolean),
      createPR,
      timeout: schedule?.task.timeout || template?.timeout || "30m"
    };
  }

  async function submit() {
    setBusy(true); setError("");
    try {
      if (mode === "once") {
        await apiRequest("/tasks", { method: "POST", body: JSON.stringify(taskRequest()) });
        setPrompt("");
        await onSaved("Task queued. It appears under Recent runs.");
      } else {
        const cron = cronFor(frequency, time, weekday, customCron);
        const body = JSON.stringify({ name: scheduleName.trim(), cron, timezone: schedule?.timezone || timezone, task: taskRequest(), followUp });
        if (schedule) {
          await apiRequest(`/schedules/${encodeURIComponent(schedule.id)}`, { method: "PUT", body });
          await onSaved(`Saved “${scheduleName.trim() || schedule.name}”.`);
        } else {
          const created = await apiRequest<Schedule>("/schedules", { method: "POST", body });
          await onSaved(`Schedule created: ${describeCron(cron)} (${timezone}).`, created);
        }
      }
    } catch (submitError) {
      setError(submitError instanceof Error ? submitError.message : String(submitError));
    } finally {
      setBusy(false);
    }
  }

  const canSubmit = !busy && repo.trim() !== "" && prompt.trim() !== "" && (mode === "once" || frequency !== "custom" || customCron.trim() !== "");
  const cron = cronFor(frequency, time, weekday, customCron);

  return <form className="task-composer schedule-editor" onSubmit={(event) => { event.preventDefault(); if (canSubmit) void submit(); }}>
    <div className="schedule-editor-head">
      <h2>{mode === "once" ? "Run a task once" : schedule ? schedule.name : "New schedule"}</h2>
      {schedule && <>
        <label className="task-checkbox schedule-enabled"><input type="checkbox" checked={schedule.enabled} disabled={pendingId !== null} onChange={() => onAction(schedule, "toggle")} /><span>{pendingId === `${schedule.id}:toggle` ? "Saving…" : "Enabled"}</span></label>
        <button type="button" disabled={pendingId !== null} onClick={() => onAction(schedule, "run")}>{pendingId === `${schedule.id}:run` ? "Starting…" : "Run now"}</button>
      </>}
    </div>
    {schedule && <small className="task-base-branch-help">{schedule.enabled ? `Next run ${relative(schedule.nextRunAt) || "soon"}` : "Paused"}{schedule.lastRunAt && relative(schedule.lastRunAt) ? ` · last run ${relative(schedule.lastRunAt)}` : ""}</small>}
    {schedule?.lastSkipped && <small className="task-base-branch-help">{schedule.lastSkipped}</small>}
    {schedule?.lastError && <p className="inline-error">{schedule.lastError}</p>}
    {mode === "new" && <fieldset className="schedule-template">
      <legend>Start from</legend>
      <div className="segmented" role="group" aria-label="Start from">
        <button type="button" aria-pressed={!template} className={template ? "" : "active"} onClick={() => applyTemplate(null)}>Your own task</button>
        {scheduleTemplates.map((item) => <button key={item.key} type="button" aria-pressed={template?.key === item.key} className={template?.key === item.key ? "active" : ""} onClick={() => applyTemplate(item)}>{item.label}</button>)}
      </div>
      {template && <small className="task-base-branch-help">{template.note}</small>}
    </fieldset>}
    {mode !== "once" && <>
      <label htmlFor="schedule-name">Name {schedule ? "" : "(optional)"}</label>
      <input id="schedule-name" value={scheduleName} onChange={(event) => setScheduleName(event.target.value)} placeholder="Defaults to the first line of the task" />
    </>}
    <label htmlFor="task-prompt">Instruction</label>
    <textarea id="task-prompt" value={prompt} onChange={(event) => setPrompt(event.target.value)} placeholder="Update dependencies, fix anything that breaks, and summarize the changes." />
    <label htmlFor="task-repo">Repository</label>
    <input id="task-repo" list="task-repository-options" value={repo} onChange={(event) => setRepo(event.target.value)} placeholder="ssh://git@git.example.com/owner/repo.git" />
    <datalist id="task-repository-options">{repositories.map((repository) => <option key={repository.cloneUrl} value={repository.cloneUrl}>{repository.fullName}</option>)}</datalist>
    <small className="task-base-branch-help">{repoName(repo) !== repo ? repoName(repo) : "Choose a connected repository or paste its clone URL."}</small>
    <div className="task-composer-grid thirds">
      <div>
        <label htmlFor="task-base-branch">Base branch</label>
        <input id="task-base-branch" value={baseBranch} onChange={(event) => setBaseBranch(event.target.value)} placeholder="Repository default" />
      </div>
      <div>
        <label htmlFor="task-agent">Agent</label>
        <select id="task-agent" value={agent} onChange={(event) => setAgent(event.target.value as RunAgent)}>
          {(Object.keys(runAgentLabels) as RunAgent[]).map((key) => <option key={key} value={key}>{runAgentLabels[key]}</option>)}
        </select>
      </div>
      <div>
        <label htmlFor="task-model">Model</label>
        {agent === "claude" ? <select id="task-model" value={claudeModel} onChange={(event) => setClaudeModel(event.target.value)}>
          {claudeModel && !claudeModels.some((option) => option.value === claudeModel) && <option value={claudeModel}>{claudeModel}</option>}
          {claudeModels.map((option) => <option key={option.value} value={option.value}>{option.label}</option>)}
        </select> : <select id="task-model" value={model} onChange={(event) => setModel(event.target.value)}>
          {model && !modelGroups.some((group) => group.options.some((option) => option.value === model)) && <option value={model}>{model}</option>}
          {modelGroups.map((group) => <optgroup key={group.providerId} label={group.providerName}>{group.options.map((option) => <option key={option.value} value={option.value}>{option.label}</option>)}</optgroup>)}
        </select>}
      </div>
    </div>
    {agent === "claude" && <small className="task-base-branch-help">Each run starts in a fresh sandbox, so Claude Code uses the Anthropic API key from Settings. A sign-in made with /login inside a workspace doesn't carry over.</small>}
    <label htmlFor="task-validation">Validation commands (optional, one per line)</label>
    <textarea id="task-validation" className="task-validation" value={validation} onChange={(event) => setValidation(event.target.value)} placeholder={"go test ./...\nnpm test"} />
    <small className="task-base-branch-help">Commands run in the repository after the agent finishes; publishing stops if one fails. Leave empty to skip.</small>
    <label className="task-checkbox"><input type="checkbox" checked={createPR} onChange={(event) => setCreatePR(event.target.checked)} /><span>Open a pull request when there are changes</span></label>
    {mode !== "once" && <fieldset className="schedule-when">
      <legend>When</legend>
      <div className="segmented" role="group" aria-label="Frequency">
        {(Object.keys(frequencyLabels) as Frequency[]).map((item) => <button key={item} type="button" aria-pressed={frequency === item} className={frequency === item ? "active" : ""} onClick={() => setFrequency(item)}>{frequencyLabels[item]}</button>)}
      </div>
      <div className="task-schedule-row">
        {frequency === "weekly" && <select aria-label="Day of the week" value={weekday} onChange={(event) => setWeekday(Number(event.target.value))}>{weekdays.map((day, index) => <option key={day} value={index}>{day}</option>)}</select>}
        {(frequency === "daily" || frequency === "weekdays" || frequency === "weekly") && <input aria-label="Time" type="time" value={time} onChange={(event) => setTime(event.target.value)} />}
        {frequency === "hourly" && <input aria-label="Minute past the hour" type="time" value={time} onChange={(event) => setTime(event.target.value)} title="Only the minutes are used" />}
        {frequency === "custom" && <input aria-label="Cron expression" value={customCron} onChange={(event) => setCustomCron(event.target.value)} placeholder="minute hour day month weekday" />}
      </div>
      <small className="task-base-branch-help">{describeCron(cron)}, {schedule?.timezone || timezone} time. A run is skipped while the previous one is still going.</small>
    </fieldset>}
    {mode !== "once" && createPR && <fieldset className="schedule-follow-up">
      <legend>If the last run’s pull request is still open</legend>
      {(Object.keys(followUpLabels) as (keyof typeof followUpLabels)[]).map((value) => <label key={value} className={`follow-up-option${followUp === value ? " selected" : ""}`}>
        <input type="radio" name="schedule-follow-up" checked={followUp === value} onChange={() => setFollowUp(value)} />
        <span><strong>{followUpLabels[value]}</strong><small>{followUpNotes[value]}</small></span>
      </label>)}
    </fieldset>}
    <div className="task-composer-footer">
      <span>{createPR ? "Validates, then opens a pull request when changes pass." : "Validates and pushes a branch; no pull request."}</span>
      {schedule && <button type="button" className="danger-text" disabled={pendingId !== null} onClick={() => onAction(schedule, "delete")}>{pendingId === `${schedule.id}:delete` ? "Deleting…" : "Delete"}</button>}
      <button type="submit" disabled={!canSubmit}>{busy ? "Working…" : mode === "once" ? "Run task" : schedule ? "Save changes" : "Create schedule"} <span>↗</span></button>
    </div>
    {error && <p className="inline-error" role="alert">{error}</p>}
    {schedule && <section className="schedule-history">
      <h3>Recent runs</h3>
      {runs.length === 0 ? <p className="task-base-branch-help">No runs yet.</p> : <RunList tasks={runs.slice(0, 5)} repoName={repoName} scheduleNames={new Map()} pendingId={pendingId} onCancel={onCancelTask} />}
    </section>}
  </form>;
}

function RunList({ tasks, repoName, scheduleNames, pendingId, onCancel }: { tasks: Task[]; repoName: (url?: string) => string; scheduleNames: Map<string, string>; pendingId: string | null; onCancel: (task: Task) => void }) {
  return <div className="task-list">
    {tasks.map((task) => {
      const active = task.status === "queued" || task.status === "running";
      return <article className="task-card" key={task.id}>
        <span className={`status-dot ${task.status}`} />
        <div className="task-card-copy">
          <strong className="task-title">{task.prompt ? task.prompt.split("\n")[0] : task.id}</strong>
          <small>{[task.repo ? repoName(task.repo) : "", runAgentLabels[task.agent as RunAgent] || "", relative(task.createdAt), duration(task) && (active ? `running ${duration(task)}` : `took ${duration(task)}`), task.scheduleId && scheduleNames.size > 0 ? `schedule: ${scheduleNames.get(task.scheduleId) || "deleted"}` : ""].filter(Boolean).join(" · ")}</small>
          {active && (task.message || task.phase) && <p className="task-progress-copy">{task.message || task.phase}</p>}
          {!active && resultLabel(task) && <p className="task-progress-copy">{resultLabel(task)}</p>}
          {task.error && <p className="inline-error">{task.error}</p>}
        </div>
        <div className="task-card-actions">
          <span className={`task-status ${task.status}`}>{task.status}</span>
          {task.pullRequestUrl && <a className="task-pr-link" href={task.pullRequestUrl} target="_blank" rel="noreferrer">Pull request ↗</a>}
          {active && <button type="button" className="danger" disabled={pendingId === `${task.id}:cancel` || task.phase === "cancelling"} onClick={() => onCancel(task)}>{pendingId === `${task.id}:cancel` || task.phase === "cancelling" ? "Cancelling…" : "Cancel"}</button>}
        </div>
      </article>;
    })}
  </div>;
}

// TasksView is the Schedules page: schedules on the left, the selected one's
// editor (or a new schedule, a one-off task, or all recent runs) on the right.
export function TasksView({ tasks, repositories, repoName, modelGroups, defaultModel, defaultTemplate, defaultWorkspaceRoot, initialRepo, initialBaseBranch, pageVisible, tasksLoaded, onTasksChanged }: {
  tasks: Task[];
  repositories: Repository[];
  repoName: (url?: string) => string;
  modelGroups: ModelGroup[];
  defaultModel: string;
  defaultTemplate?: string;
  defaultWorkspaceRoot?: string;
  initialRepo?: string;
  initialBaseBranch?: string;
  pageVisible: boolean;
  tasksLoaded: boolean;
  onTasksChanged: () => Promise<void> | void;
}) {
  const [schedules, setSchedules] = useState<Schedule[]>([]);
  const [schedulesLoaded, setSchedulesLoaded] = useState(false);
  const [mode, setMode] = useState<EditorMode>(() => new URLSearchParams(window.location.search).get("review") ? { kind: "reviews" } : initialRepo ? { kind: "once" } : { kind: "new" });
  const [pendingId, setPendingId] = useState<string | null>(null);
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const detailRef = useRef<HTMLDivElement>(null);
  const timezone = useMemo(() => Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC", []);

  async function loadSchedules() {
    try {
      const result = await apiRequest<{ schedules: Schedule[] }>("/schedules");
      setSchedules(result.schedules.sort((a, b) => a.name.localeCompare(b.name)));
    } catch (loadError) {
      setError(loadError instanceof Error ? loadError.message : String(loadError));
    } finally {
      setSchedulesLoaded(true);
    }
  }

  useEffect(() => {
    if (!pageVisible) return;
    void loadSchedules();
    const timer = window.setInterval(() => void loadSchedules(), 30000);
    return () => window.clearInterval(timer);
  }, [pageVisible]);

  // On phones the editor sits below the list; bring it into view when chosen.
  function choose(next: EditorMode) {
    setMode(next); setNotice(""); setError("");
    if (window.matchMedia("(max-width: 900px)").matches) window.setTimeout(() => detailRef.current?.scrollIntoView({ behavior: "smooth", block: "start" }), 0);
  }

  async function scheduleAction(schedule: Schedule, action: "run" | "toggle" | "delete") {
    setError(""); setNotice("");
    if (action === "delete" && !window.confirm(`Delete the schedule “${schedule.name}”? Past runs stay in the list.`)) return;
    setPendingId(`${schedule.id}:${action}`);
    try {
      if (action === "run") {
        const result = await apiRequest<{ skipped?: boolean; message?: string; followUpOf?: string }>(`/schedules/${encodeURIComponent(schedule.id)}/run`, { method: "POST" });
        setNotice(result?.skipped ? result.message || "Skipped." : result?.followUpOf ? `Started a follow-up of “${schedule.name}” on its open pull request.` : `Started “${schedule.name}”.`);
        await onTasksChanged();
      } else if (action === "toggle") {
        await apiRequest(`/schedules/${encodeURIComponent(schedule.id)}`, { method: "PUT", body: JSON.stringify({ enabled: !schedule.enabled }) });
      } else {
        await apiRequest(`/schedules/${encodeURIComponent(schedule.id)}`, { method: "DELETE" });
        setMode({ kind: "new" });
      }
      await loadSchedules();
    } catch (actionError) {
      setError(actionError instanceof Error ? actionError.message : String(actionError));
    } finally {
      setPendingId(null);
    }
  }

  async function cancelTask(task: Task) {
    setError("");
    setPendingId(`${task.id}:cancel`);
    try {
      await apiRequest(`/tasks/${encodeURIComponent(task.id)}/cancel`, { method: "POST" });
      await onTasksChanged();
    } catch (cancelError) {
      setError(cancelError instanceof Error ? cancelError.message : String(cancelError));
    } finally {
      setPendingId(null);
    }
  }

  const tasksById = useMemo(() => new Map(tasks.map((task) => [task.id, task])), [tasks]);
  const scheduleNames = useMemo(() => new Map(schedules.map((schedule) => [schedule.id, schedule.name])), [schedules]);
  const selected = mode.kind === "edit" ? schedules.find((schedule) => schedule.id === mode.id) : undefined;
  const activeRuns = tasks.filter((task) => task.status === "queued" || task.status === "running").length;
  const defaults: EditorDefaults = { repositories, repoName, modelGroups, defaultModel, defaultTemplate, defaultWorkspaceRoot, timezone };

  return (
    <section className="tasks-view schedules-page">
      <div className="schedules-header">
        <div><h1>Schedules</h1></div>
        <div className="schedules-header-actions">
          <button type="button" className={mode.kind === "once" ? "active" : ""} onClick={() => choose({ kind: "once" })}>Run a task once</button>
          <button type="button" className="primary" onClick={() => choose({ kind: "new" })}>＋ New schedule</button>
        </div>
      </div>
      {notice && <p className="task-notice" role="status">{notice}</p>}
      {error && <p className="inline-error" role="alert">{error}</p>}
      <div className="schedules-layout">
        <nav className="schedules-list" aria-label="Schedules">
          {schedules.map((schedule) => {
            const last = schedule.lastTaskId ? tasksById.get(schedule.lastTaskId) : undefined;
            const isSelected = mode.kind === "edit" && mode.id === schedule.id;
            return <button type="button" key={schedule.id} className={`schedule-item${isSelected ? " selected" : ""}${schedule.enabled ? "" : " paused"}`} aria-current={isSelected ? "true" : undefined} onClick={() => choose({ kind: "edit", id: schedule.id })}>
              <span className={`status-dot ${schedule.enabled ? "running" : ""}`} />
              <span className="schedule-item-copy">
                <strong>{schedule.name}</strong>
                <small>{repoName(schedule.task.repo)} · {describeCron(schedule.cron)}</small>
                <small>{schedule.enabled ? `Next ${relative(schedule.nextRunAt) || "soon"}` : "Paused"}{last ? ` · last ${last.status}` : ""}</small>
              </span>
            </button>;
          })}
          {schedules.length === 0 && (schedulesLoaded ? <div className="empty-card">No schedules yet.</div> : <div className="empty-card loading-card"><span className="loader small" /> Loading schedules…</div>)}
          <button type="button" className={`schedule-item runs-item${mode.kind === "runs" ? " selected" : ""}`} aria-current={mode.kind === "runs" ? "true" : undefined} onClick={() => choose({ kind: "runs" })}>
            <span className={`status-dot ${activeRuns > 0 ? "creating" : ""}`} />
            <span className="schedule-item-copy"><strong>Recent runs</strong><small>{tasks.length} total{activeRuns > 0 ? ` · ${activeRuns} running` : ""}</small></span>
          </button>
          <button type="button" className={`schedule-item runs-item${mode.kind === "reviews" ? " selected" : ""}`} aria-current={mode.kind === "reviews" ? "true" : undefined} onClick={() => choose({ kind: "reviews" })}>
            <span className="status-dot" />
            <span className="schedule-item-copy"><strong>Pull request reviews</strong><small>Review and fix new pull requests</small></span>
          </button>
        </nav>
        <div className="schedules-detail" ref={detailRef}>
          {mode.kind === "reviews" ? <PullRequestReviews repositories={repositories} repoName={repoName} pageVisible={pageVisible} /> : mode.kind === "runs" ? <>
            <div className="tasks-heading"><h2>Recent runs</h2><span>{tasks.length} total</span></div>
            {tasks.length === 0 ? (tasksLoaded ? <div className="empty-card">No automated tasks yet.</div> : <div className="empty-card loading-card"><span className="loader small" /> Loading runs…</div>)
              : <RunList tasks={tasks} repoName={repoName} scheduleNames={scheduleNames} pendingId={pendingId} onCancel={(task) => void cancelTask(task)} />}
          </> : mode.kind === "edit" && !selected ? (
            <div className="empty-card">{schedulesLoaded ? "This schedule no longer exists." : "Loading schedule…"}</div>
          ) : (
            <ScheduleEditor
              key={mode.kind === "edit" ? mode.id : mode.kind}
              mode={mode.kind}
              schedule={selected}
              initialRepo={initialRepo}
              initialBaseBranch={initialBaseBranch}
              defaults={defaults}
              runs={selected ? tasks.filter((task) => task.scheduleId === selected.id) : []}
              pendingId={pendingId}
              onAction={(schedule, action) => void scheduleAction(schedule, action)}
              onCancelTask={(task) => void cancelTask(task)}
              onSaved={async (text, created) => {
                setNotice(text);
                if (mode.kind === "once") await onTasksChanged();
                await loadSchedules();
                if (created) setMode({ kind: "edit", id: created.id });
              }}
            />
          )}
        </div>
      </div>
    </section>
  );
}
