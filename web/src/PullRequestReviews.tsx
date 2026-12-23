import { useCallback, useEffect, useState } from "react";
import { openFindings, PullRequestReview, statusLabels, type ReviewLoop } from "./PullRequestReview";

// Review loops on pull requests (internal/server/pr_review.go): a reviewer
// agent reviews each new pull request, an implementer fixes what it finds on
// the pull request's branch, for at most max_rounds, and Anvil keeps one
// comment on the pull request with the outcome.

type ReviewRepo = { id: string; repo: string; createdAt: string; hookId?: number; webhookError?: string; lastChecked?: string; checkError?: string };
type Repository = { cloneUrl: string; fullName: string };

const statusDots: Record<string, string> = { running: "creating", approved: "running", "open-findings": "failed", stopped: "failed", failed: "failed", interrupted: "" };

export const reviewConfigExample = `# .anvil/review.yml on the default branch; every setting is optional.
max_rounds: 3          # review → fix → review …, at most 10
on_push: true          # review again after new pushes, with max_rounds anew
fix_by: author         # the agent that made the pull request, or implementer
drafts: false          # also review draft pull requests
reviewer:
  agent: claude
  model: opus
implementer:
  agent: claude
  model: sonnet
fix: [blocking, major] # severities the implementer fixes; the rest are listed
focus: security and error handling
ignore: ["docs/**"]
validation: ["go test ./..."]  # run in the sandbox before a fix is pushed
timeout: 30m`;

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const response = await fetch(path, { ...init, headers: { "Content-Type": "application/json", ...init.headers } });
  const text = await response.text();
  if (!response.ok) {
    let message = text;
    try { message = (JSON.parse(text) as { error?: string }).error || text; } catch { /* plain text */ }
    throw new Error(message || `${response.status} ${response.statusText}`);
  }
  return (text ? JSON.parse(text) : undefined) as T;
}

function relative(value?: string) {
  if (!value) return "";
  const seconds = Math.round((Date.now() - new Date(value).getTime()) / 1000);
  if (seconds < 60) return "just now";
  if (seconds < 3600) return `${Math.round(seconds / 60)} min ago`;
  if (seconds < 86400) return `${Math.round(seconds / 3600)} h ago`;
  return `${Math.round(seconds / 86400)} d ago`;
}

const shownPulls = 10;

// groupByPull puts a pull request's reviews together, newest first; those
// that run or need a person go before the rest.
function groupByPull(loops: ReviewLoop[]) {
  const groups = new Map<string, ReviewLoop[]>();
  for (const loop of [...loops].sort((a, b) => b.createdAt.localeCompare(a.createdAt))) {
    const key = `${loop.repoId}#${loop.pullRequest}`;
    groups.set(key, [...(groups.get(key) || []), loop]);
  }
  const pulls = [...groups].map(([key, [latest, ...earlier]]) => ({ key, latest, earlier }));
  const rank = (loop: ReviewLoop) => loop.needsYou || loop.status === "running" ? 0 : 1;
  return pulls.sort((a, b) => rank(a.latest) - rank(b.latest));
}

export function PullRequestReviews({ repositories, repoName, pageVisible, workspaceName, onOpenWorkspace, onChanged }: {
  repositories: Repository[]; repoName: (url?: string) => string; pageVisible: boolean;
  workspaceName: (id: string) => string | undefined; onOpenWorkspace: (id: string, thread?: string) => void;
  // onChanged is called with how many reviews need a person.
  onChanged: (needsYou: number) => void;
}) {
  const [repos, setRepos] = useState<ReviewRepo[]>([]);
  const [loops, setLoops] = useState<ReviewLoop[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [repo, setRepo] = useState("");
  const [numbers, setNumbers] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [expandedPull, setExpandedPull] = useState("");
  const [showAll, setShowAll] = useState(false);
  const [tab, setTab] = useState<"open" | "closed">("open");
  // ?review= opens a review's page and &run= one of its agents' sessions;
  // links in the pull request comment use them.
  const [selected, setSelected] = useState(() => new URLSearchParams(window.location.search).get("review") || "");
  const [run, setRun] = useState(() => new URLSearchParams(window.location.search).get("run") || "");
  const open = useCallback((review: string, task = "") => {
    setSelected(review); setRun(task);
    const params = new URLSearchParams(window.location.search);
    if (review) { params.set("view", "reviews"); params.set("review", review); } else params.delete("review");
    if (task) params.set("run", task); else params.delete("run");
    const query = params.toString();
    window.history.replaceState(window.history.state, "", `${window.location.pathname}${query ? `?${query}` : ""}`);
    if (review && !task) window.scrollTo({ top: 0 });
  }, []);
  const onRun = useCallback((task: string) => open(selected, task), [open, selected]);

  async function load() {
    try {
      const [repoList, loopList] = await Promise.all([
        request<{ repos: ReviewRepo[] }>("/pr-reviews/repos"),
        request<{ reviews: ReviewLoop[] }>("/pr-reviews"),
      ]);
      setRepos(repoList.repos || []);
      setLoops(loopList.reviews || []);
      onChanged((loopList.reviews || []).filter((loop) => loop.needsYou).length);
      setLoaded(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  const running = loops.some((loop) => loop.status === "running" || loop.followUp?.status === "sending");
  useEffect(() => {
    if (!pageVisible) return;
    void load();
    const timer = window.setInterval(() => void load(), running ? 5000 : 20000);
    return () => window.clearInterval(timer);
  }, [pageVisible, running]);

  async function act(key: string, action: () => Promise<string>) {
    setBusy(key);
    setError("");
    setNotice("");
    try {
      setNotice(await action());
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy("");
    }
  }

  const current = loops.find((loop) => loop.id === selected);
  if (selected && current) return <PullRequestReview loop={current} repoName={repoName} run={run} onRun={onRun} onBack={() => open("")}
    workspaceName={workspaceName} onOpenWorkspace={onOpenWorkspace} onOpenReview={open}
    onReviewAgain={repos.some((item) => item.id === current.repoId) ? async () => {
      const started = await request<ReviewLoop>("/pr-reviews", { method: "POST", body: JSON.stringify({ repoId: current.repoId, pullRequest: current.pullRequest }) });
      await load();
      open(started.id);
    } : undefined}
    onFollowUp={async (body) => {
      const updated = await request<ReviewLoop>(`/pr-reviews/${encodeURIComponent(current.id)}/follow-up`, { method: "POST", body: JSON.stringify(body) });
      await load();
      if (updated.followUp?.review) open(updated.followUp.review);
    }} />;
  if (selected && !loaded) return <div className="empty-card loading-card"><span className="loader small" /> Loading the review…</div>;

  const allPulls = groupByPull(loops);
  // A review still running keeps its pull request with the open ones.
  const isClosed = (loop: ReviewLoop) => !!loop.closed && loop.status !== "running";
  const closedPulls = allPulls.filter((pull) => isClosed(pull.latest)), openPulls = allPulls.filter((pull) => !isClosed(pull.latest));
  const pulls = tab === "closed" ? closedPulls : openPulls;
  // reviewRow is two short lines; the review's page has the rest.
  function reviewRow(loop: ReviewLoop, isEarlier: boolean, more?: React.ReactNode) {
    const last = loop.rounds[loop.rounds.length - 1], left = openFindings(loop).length, questions = loop.questions?.length || 0;
    const fixes = loop.rounds.filter((round) => round.fixCommit).length;
    const facts = [
      // "Needs you" takes the place of the status, so say here what went wrong.
      loop.needsYou && loop.status !== "approved" && (statusLabels[loop.status] || loop.status),
      loop.status === "running" && `round ${last?.number || 1} of ${loop.maxRounds}`,
      fixes > 0 && `${fixes} fix${fixes === 1 ? "" : "es"} pushed`,
      left > 0 && `${left} open`,
      questions > 0 && `${questions} question${questions === 1 ? "" : "s"}`,
      relative(loop.updatedAt || loop.createdAt),
      // Last, as it is what may be cut off; a repository Anvil has no name for is shown by its address.
      !isEarlier && repoName(loop.repo).replace(/^https?:\/\/[^/]+\/|\.git$/g, ""),
    ].filter(Boolean).join(" · ");
    // The button covers the card (styles.css), so all of it opens the review.
    return <article key={loop.id} className={`task-card pr-review-card ${isEarlier ? "earlier" : ""}`} title={loop.outcome || undefined}>
      <span className={`status-dot ${statusDots[loop.status] ?? ""}`} />
      <div className="task-card-copy">
        {isEarlier ? <small><button type="button" className="pr-review-link" aria-label={`Open the earlier review of #${loop.pullRequest}: ${facts}`} onClick={() => open(loop.id)}>{facts}</button></small>
          : <><strong className="task-title"><button type="button" className="pr-review-link" onClick={() => open(loop.id)}>#{loop.pullRequest} {loop.title || loop.headBranch}</button></strong><small>{facts}</small></>}
      </div>
      <div className="task-card-actions">
        {more}
        {loop.needsYou ? <span className="pr-review-needs-you">Needs you</span>
          : isClosed(loop) ? <span className={`task-status ${loop.closedAs || "closed"}`}>{loop.closedAs === "merged" ? "Merged" : "Closed"}</span>
          : <span className={`task-status ${loop.status === "approved" ? "completed" : loop.status === "running" ? "running" : "failed"}`}>{statusLabels[loop.status] || loop.status}</span>}
      </div>
    </article>;
  }

  return (
    <div className="pr-reviews">
      {selected && <p className="inline-error" role="alert">That review is no longer listed. <button type="button" className="link-button" onClick={() => open("")}>Show all reviews</button></p>}
      <div className="tasks-heading"><h2>Repositories</h2><span>{repos.length} {repos.length === 1 ? "repository" : "repositories"}</span></div>
      <p className="task-base-branch-help">When a pull request is opened in a repository below, a reviewer agent reviews it. The agent that made the pull request gets the findings, and fixes them or says why not; a separate implementer does it when that agent can't. Then a new reviewer looks again, for at most the configured rounds. Anvil keeps one comment on the pull request with each round, what is left and what needs a person. It never merges.</p>
      {notice && <p className="task-notice" role="status">{notice}</p>}
      {error && <p className="inline-error" role="alert">{error}</p>}

      <form className="pr-review-add" onSubmit={(event) => {
        event.preventDefault();
        const url = repo.trim();
        if (!url) return;
        void act("add", async () => {
          const added = await request<ReviewRepo>("/pr-reviews/repos", { method: "POST", body: JSON.stringify({ repo: url }) });
          setRepo("");
          return `New pull requests in ${repoName(url)} will be reviewed. ${added.hookId ? "Anvil added a webhook, so reviews start right away." : "Anvil checks for them every minute."} Pull requests open now are left alone: use Review now for those.`;
        });
      }}>
        <label htmlFor="pr-review-repo">Review the pull requests of</label>
        <div className="pr-review-add-row">
          <input id="pr-review-repo" list="pr-review-repository-options" value={repo} onChange={(event) => setRepo(event.target.value)} placeholder="https://gitlab.example.com/group/repo.git" />
          <datalist id="pr-review-repository-options">{repositories.map((repository) => <option key={repository.cloneUrl} value={repository.cloneUrl}>{repository.fullName}</option>)}</datalist>
          <button type="submit" className="primary" disabled={!repo.trim() || busy === "add"}>{busy === "add" ? "Setting up…" : "Set up reviews"}</button>
        </div>
        <small className="task-base-branch-help">Forgejo, Gitea, GitLab or GitHub repositories, through your connection under Settings → Keys & connections. Anvil checks each repository for new pull requests every minute. It also adds a webhook, so reviews start right away, when <code>ANVIL_PUBLIC_URL</code> is set, the git host can reach it, and the connection has admin rights on the repository (Maintainer on GitLab; <code>admin:repo_hook</code> for a classic GitHub token). GitLab needs the <code>api</code> scope, GitHub <code>repo</code>.</small>
      </form>

      {repos.length > 0 && <ul className="pr-review-repos">
        {repos.map((item) => (
          <li key={item.id}>
            <div className="pr-review-repo-copy">
              <strong>{repoName(item.repo)}</strong>
              <small className={item.checkError ? "error" : ""} title={item.webhookError || undefined}>
                {item.checkError ? `Can't list pull requests: ${item.checkError}` : item.lastChecked ? `Checked ${relative(item.lastChecked)}` : "Not checked yet"}
                {" · "}{item.hookId ? "webhook on" : "no webhook, checked every minute"}
              </small>
            </div>
            <form onSubmit={(event) => {
              event.preventDefault();
              const number = Number(numbers[item.id]);
              if (!number) return;
              void act(`review:${item.id}`, async () => {
                await request("/pr-reviews", { method: "POST", body: JSON.stringify({ repoId: item.id, pullRequest: number }) });
                return `Reviewing pull request #${number}.`;
              });
            }}>
              <input aria-label={`Pull request number in ${repoName(item.repo)}`} inputMode="numeric" placeholder="PR #" value={numbers[item.id] || ""} onChange={(event) => setNumbers({ ...numbers, [item.id]: event.target.value.replace(/\D/g, "") })} />
              <button type="submit" disabled={!numbers[item.id] || busy === `review:${item.id}`}>Review now</button>
            </form>
            <button type="button" className="danger" disabled={busy === `remove:${item.id}`} onClick={() => {
              if (!window.confirm(`Stop reviewing pull requests in ${repoName(item.repo)}? Anvil removes its webhook; earlier reviews stay listed.`)) return;
              void act(`remove:${item.id}`, async () => {
                await request(`/pr-reviews/repos/${encodeURIComponent(item.id)}`, { method: "DELETE" });
                return `Stopped reviewing ${repoName(item.repo)}.`;
              });
            }}>Remove</button>
          </li>
        ))}
      </ul>}

      <div className="tasks-heading"><h2>Reviews</h2>
        <div className="notes-tabs pr-review-tabs" role="tablist">
          {([["open", "Open", openPulls.length], ["closed", "Merged & closed", closedPulls.length]] as const).map(([key, label, count]) => <button key={key} type="button" role="tab" aria-selected={tab === key} className={tab === key ? "active" : ""} onClick={() => { setTab(key); setShowAll(false); setExpandedPull(""); }}>{label} <span>{count}</span></button>)}
        </div></div>
      {!loaded ? <div className="empty-card loading-card"><span className="loader small" /> Loading reviews…</div>
        : loops.length === 0 ? <div className="empty-card">No reviews yet. They start when a pull request is opened in a repository above, or with Review now.</div>
        : pulls.length === 0 ? <div className="empty-card">{tab === "open" ? "No open pull requests with a review. Merged and closed ones are in the other tab." : "No merged or closed pull requests yet."}</div>
        : <div className="task-list pr-review-loops">
          {(showAll ? pulls : pulls.slice(0, shownPulls)).map(({ key, latest, earlier }) => {
            const expanded = expandedPull === key;
            return <div key={key} className="pr-review-pull">
              {reviewRow(latest, false, earlier.length > 0 && <button type="button" className="pr-review-earlier" aria-expanded={expanded} onClick={() => setExpandedPull(expanded ? "" : key)}>{expanded ? "Hide" : `${earlier.length} earlier`}</button>)}
              {expanded && earlier.map((loop) => reviewRow(loop, true))}
            </div>;
          })}
          {pulls.length > shownPulls && <button type="button" className="pr-review-more" onClick={() => setShowAll(!showAll)}>{showAll ? "Show fewer" : `Show all ${pulls.length}`}</button>}
        </div>}

      <details className="pr-review-config">
        <summary>Settings for a repository</summary>
        <p className="task-base-branch-help">Put a <code>.anvil/review.yml</code> on the repository's default branch. Anvil reads it from the base branch, never from the pull request, so a pull request cannot change how it is reviewed. Without it: 3 rounds, Claude Code for both agents, findings go to the agent that made the pull request.</p>
        <pre>{reviewConfigExample}</pre>
      </details>
    </div>
  );
}
