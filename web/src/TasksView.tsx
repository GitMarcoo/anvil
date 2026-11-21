import { useEffect, useMemo, useState } from "react";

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
  model?: string;
  scheduleId?: string;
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

const followUpLabels = { "follow-up": "Follow up on it", skip: "Skip runs while it's open", fresh: "Open a new one each time" } as const;

type ModelGroup = { providerId: string; providerName: string; options: { value: string; label: string }[] };
type Repository = { fullName: string; cloneUrl: string };
type Frequency = "now" | "hourly" | "daily" | "weekdays" | "weekly" | "custom";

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

// describeCron turns the presets above back into words; other expressions are shown as-is.
export function describeCron(cron: string) {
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
  const [repo, setRepo] = useState(initialRepo || "");
  const [prompt, setPrompt] = useState("");
  const [baseBranch, setBaseBranch] = useState(initialBaseBranch || "");
  const [model, setModel] = useState(defaultModel);
  const [validation, setValidation] = useState("");
  const [createPR, setCreatePR] = useState(true);
  const [frequency, setFrequency] = useState<Frequency>("now");
  const [time, setTime] = useState("08:00");
  const [weekday, setWeekday] = useState(1);
  const [customCron, setCustomCron] = useState("0 8 * * 1-5");
  const [scheduleName, setScheduleName] = useState("");
  const [followUp, setFollowUp] = useState<keyof typeof followUpLabels>("follow-up");
  const [schedules, setSchedules] = useState<Schedule[]>([]);
  const [schedulesLoaded, setSchedulesLoaded] = useState(false);
  const [pendingId, setPendingId] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const timezone = useMemo(() => Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC", []);

  useEffect(() => { if (!model && defaultModel) setModel(defaultModel); }, [defaultModel, model]);
  useEffect(() => { if (!repo && repositories[0]) setRepo(repositories[0].cloneUrl); }, [repo, repositories]);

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

  function taskRequest(): TaskRequest {
    return {
      repo: repo.trim(),
      task: prompt.trim(),
      baseBranch: baseBranch.trim(),
      model,
      template: defaultTemplate || "docker/sandbox-templates:opencode",
      workspaceRoot: defaultWorkspaceRoot || "",
      validationCommands: validation.split("\n").map((line) => line.trim()).filter(Boolean),
      createPR,
      timeout: "30m"
    };
  }

  async function submit() {
    setBusy(true); setError(""); setNotice("");
    try {
      if (frequency === "now") {
        await apiRequest("/tasks", { method: "POST", body: JSON.stringify(taskRequest()) });
        setNotice("Task queued. It appears under Recent runs.");
        await onTasksChanged();
      } else {
        const cron = cronFor(frequency, time, weekday, customCron);
        await apiRequest("/schedules", { method: "POST", body: JSON.stringify({ name: scheduleName.trim(), cron, timezone, task: taskRequest(), followUp }) });
        setNotice(`Schedule created: ${describeCron(cron)} (${timezone}).`);
        setScheduleName("");
        await loadSchedules();
      }
      setPrompt("");
    } catch (submitError) {
      setError(submitError instanceof Error ? submitError.message : String(submitError));
    } finally {
      setBusy(false);
    }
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
  const canSubmit = !busy && repo.trim() !== "" && prompt.trim() !== "" && (frequency !== "custom" || customCron.trim() !== "");

  return (
    <section className="tasks-view">
      <div className="page-intro">
        <p className="eyebrow">BACKGROUND RUNS</p>
        <h1>Let an agent handle a task.</h1>
        <p>Run a focused change in an isolated sandbox, validate it, and open a pull request, once or on a schedule.</p>
      </div>
      <div className="task-composer">
        <label htmlFor="task-repo">Repository</label>
        <input id="task-repo" list="task-repository-options" value={repo} onChange={(event) => setRepo(event.target.value)} placeholder="ssh://git@git.example.com/owner/repo.git" />
        <datalist id="task-repository-options">{repositories.map((repository) => <option key={repository.cloneUrl} value={repository.cloneUrl}>{repository.fullName}</option>)}</datalist>
        <small className="task-base-branch-help">{repoName(repo) !== repo ? repoName(repo) : "Choose a connected repository or paste its clone URL."}</small>
        <label htmlFor="task-prompt">What should the agent work on?</label>
        <textarea id="task-prompt" value={prompt} onChange={(event) => setPrompt(event.target.value)} placeholder="Update dependencies, fix anything that breaks, and summarize the changes." />
        <div className="task-composer-grid">
          <div>
            <label htmlFor="task-base-branch">Base branch</label>
            <input id="task-base-branch" value={baseBranch} onChange={(event) => setBaseBranch(event.target.value)} placeholder="Repository default" />
          </div>
          <div>
            <label htmlFor="task-model">Model</label>
            <select id="task-model" value={model} onChange={(event) => setModel(event.target.value)}>
              {model && !modelGroups.some((group) => group.options.some((option) => option.value === model)) && <option value={model}>{model}</option>}
              {modelGroups.map((group) => <optgroup key={group.providerId} label={group.providerName}>{group.options.map((option) => <option key={option.value} value={option.value}>{option.label}</option>)}</optgroup>)}
            </select>
          </div>
        </div>
        <label htmlFor="task-validation">Validation commands (optional, one per line)</label>
        <textarea id="task-validation" className="task-validation" value={validation} onChange={(event) => setValidation(event.target.value)} placeholder={"go test ./...\nnpm test"} />
        <small className="task-base-branch-help">Commands run in the repository after the agent finishes; publishing stops if one fails. Leave empty to skip.</small>
        <label className="task-checkbox"><input type="checkbox" checked={createPR} onChange={(event) => setCreatePR(event.target.checked)} /><span>Open a pull request when there are changes</span></label>
        <label htmlFor="task-frequency">When</label>
        <div className="task-schedule-row">
          <select id="task-frequency" value={frequency} onChange={(event) => setFrequency(event.target.value as Frequency)}>
            <option value="now">Run once, now</option>
            <option value="hourly">Every hour</option>
            <option value="daily">Every day</option>
            <option value="weekdays">Every weekday</option>
            <option value="weekly">Every week</option>
            <option value="custom">Custom cron</option>
          </select>
          {frequency === "weekly" && <select aria-label="Day of the week" value={weekday} onChange={(event) => setWeekday(Number(event.target.value))}>{weekdays.map((day, index) => <option key={day} value={index}>{day}</option>)}</select>}
          {(frequency === "daily" || frequency === "weekdays" || frequency === "weekly") && <input aria-label="Time" type="time" value={time} onChange={(event) => setTime(event.target.value)} />}
          {frequency === "hourly" && <input aria-label="Minute past the hour" type="time" value={time} onChange={(event) => setTime(event.target.value)} title="Only the minutes are used" />}
          {frequency === "custom" && <input aria-label="Cron expression" value={customCron} onChange={(event) => setCustomCron(event.target.value)} placeholder="minute hour day month weekday" />}
        </div>
        {frequency !== "now" && <>
          <small className="task-base-branch-help">{describeCron(cronFor(frequency, time, weekday, customCron))}, {timezone} time. A run is skipped while the previous one is still going.</small>
          <label htmlFor="schedule-name">Schedule name (optional)</label>
          <input id="schedule-name" value={scheduleName} onChange={(event) => setScheduleName(event.target.value)} placeholder="Defaults to the first line of the task" />
          {createPR && <>
            <label htmlFor="schedule-follow-up">If the last run’s pull request is still open</label>
            <select id="schedule-follow-up" value={followUp} onChange={(event) => setFollowUp(event.target.value as keyof typeof followUpLabels)}>
              {Object.entries(followUpLabels).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
            </select>
            <small className="task-base-branch-help">{followUp === "follow-up" ? "The next run continues that branch: the agent first reads the review comments and CI results, fixes what was wrong, and pushes to the same pull request." : followUp === "skip" ? "Nothing runs until the pull request is merged or closed." : "Every run opens its own pull request."}</small>
          </>}
        </>}
        <div className="task-composer-footer">
          <span>{createPR ? "Validates, then opens a pull request when changes pass." : "Validates and pushes a branch; no pull request."}</span>
          <button type="button" disabled={!canSubmit} onClick={() => void submit()}>{busy ? "Working…" : frequency === "now" ? "Run task" : "Create schedule"} <span>↗</span></button>
        </div>
        {notice && <p className="task-notice" role="status">{notice}</p>}
        {error && <p className="inline-error" role="alert">{error}</p>}
      </div>

      <div className="tasks-heading"><h2>Schedules</h2><span>{schedules.length} total</span></div>
      <div className="task-list">
        {schedules.map((schedule) => {
          const last = schedule.lastTaskId ? tasksById.get(schedule.lastTaskId) : undefined;
          return <article className={`task-card schedule-card${schedule.enabled ? "" : " paused"}`} key={schedule.id}>
            <span className={`status-dot ${schedule.enabled ? "running" : ""}`} />
            <div className="task-card-copy">
              <strong className="task-title">{schedule.name}</strong>
              <small>{repoName(schedule.task.repo)} · {describeCron(schedule.cron)}{schedule.timezone ? ` (${schedule.timezone})` : ""}</small>
              <small>{schedule.enabled ? `Next run ${relative(schedule.nextRunAt) || "soon"}` : "Paused"}{schedule.lastRunAt && relative(schedule.lastRunAt) ? ` · last run ${relative(schedule.lastRunAt)}${last ? `, ${last.status}` : ""}` : ""}{last?.pullRequestUrl ? <> · <a href={last.pullRequestUrl} target="_blank" rel="noreferrer">pull request ↗</a></> : null}</small>
              <small>{followUpLabels[schedule.followUp || "follow-up"]} while a pull request is open</small>
              {schedule.lastSkipped && <small>{schedule.lastSkipped}</small>}
              {schedule.lastError && <p className="inline-error">{schedule.lastError}</p>}
            </div>
            <div className="task-card-actions">
              <button type="button" disabled={pendingId !== null} onClick={() => void scheduleAction(schedule, "run")}>{pendingId === `${schedule.id}:run` ? "Starting…" : "Run now"}</button>
              <button type="button" disabled={pendingId !== null} onClick={() => void scheduleAction(schedule, "toggle")}>{pendingId === `${schedule.id}:toggle` ? "Saving…" : schedule.enabled ? "Pause" : "Resume"}</button>
              <button type="button" className="danger" disabled={pendingId !== null} onClick={() => void scheduleAction(schedule, "delete")}>{pendingId === `${schedule.id}:delete` ? "Deleting…" : "Delete"}</button>
            </div>
          </article>;
        })}
        {schedules.length === 0 && (schedulesLoaded ? <div className="empty-card">No schedules yet. Pick a frequency under “When” to create one.</div> : <div className="empty-card loading-card"><span className="loader small" /> Loading schedules…</div>)}
      </div>

      <div className="tasks-heading"><h2>Recent runs</h2><span>{tasks.length} total</span></div>
      <div className="task-list">
        {tasks.map((task) => {
          const active = task.status === "queued" || task.status === "running";
          return <article className="task-card" key={task.id}>
            <span className={`status-dot ${task.status}`} />
            <div className="task-card-copy">
              <strong className="task-title">{task.prompt ? task.prompt.split("\n")[0] : task.id}</strong>
              <small>{[task.repo ? repoName(task.repo) : "", relative(task.createdAt), duration(task) && (active ? `running ${duration(task)}` : `took ${duration(task)}`), task.scheduleId ? `schedule: ${scheduleNames.get(task.scheduleId) || "deleted"}` : ""].filter(Boolean).join(" · ")}</small>
              {active && (task.message || task.phase) && <p className="task-progress-copy">{task.message || task.phase}</p>}
              {!active && resultLabel(task) && <p className="task-progress-copy">{resultLabel(task)}</p>}
              {task.error && <p className="inline-error">{task.error}</p>}
            </div>
            <div className="task-card-actions">
              <span className={`task-status ${task.status}`}>{task.status}</span>
              {task.pullRequestUrl && <a className="task-pr-link" href={task.pullRequestUrl} target="_blank" rel="noreferrer">Pull request ↗</a>}
              {active && <button type="button" className="danger" disabled={pendingId === `${task.id}:cancel` || task.phase === "cancelling"} onClick={() => void cancelTask(task)}>{pendingId === `${task.id}:cancel` || task.phase === "cancelling" ? "Cancelling…" : "Cancel"}</button>}
            </div>
          </article>;
        })}
        {tasks.length === 0 && (tasksLoaded ? <div className="empty-card">No automated tasks yet.</div> : <div className="empty-card loading-card"><span className="loader small" /> Loading runs…</div>)}
      </div>
    </section>
  );
}
