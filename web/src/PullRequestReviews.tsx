import { useEffect, useState } from "react";

// Review loops on pull requests (internal/server/pr_review.go): a reviewer
// agent reviews each new pull request, an implementer fixes what it finds on
// the pull request's branch, for at most max_rounds, and Anvil keeps one
// comment on the pull request with the outcome.

type ReviewRepo = { id: string; repo: string; createdAt: string };
type ReviewFinding = { id: string; file?: string; line?: number; severity: string; issue: string };
type ReviewRound = { number: number; findings: ReviewFinding[]; fixCommit?: string; fixed?: string[]; skipped?: { id: string; reason: string }[] };
type ReviewLoop = {
  id: string; repoId: string; repo: string; pullRequest: number; pullRequestUrl: string; title?: string; headBranch: string;
  status: string; outcome?: string; note?: string; maxRounds: number; rounds: ReviewRound[]; questions?: string[]; createdAt: string; updatedAt: string;
};
type Repository = { cloneUrl: string; fullName: string };

const statusLabels: Record<string, string> = {
  running: "Reviewing", approved: "Approved", "open-findings": "Findings left", stopped: "Stopped", failed: "Failed", interrupted: "Interrupted",
};
const statusDots: Record<string, string> = { running: "creating", approved: "running", "open-findings": "failed", stopped: "failed", failed: "failed", interrupted: "" };

export const reviewConfigExample = `# .anvil/review.yml on the default branch; every setting is optional.
max_rounds: 3          # review → fix → review …, at most 10
on_push: false         # also review new pushes, not only new pull requests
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

export function PullRequestReviews({ repositories, repoName, pageVisible }: { repositories: Repository[]; repoName: (url?: string) => string; pageVisible: boolean }) {
  const [repos, setRepos] = useState<ReviewRepo[]>([]);
  const [loops, setLoops] = useState<ReviewLoop[]>([]);
  const [webhookReady, setWebhookReady] = useState(true);
  const [loaded, setLoaded] = useState(false);
  const [repo, setRepo] = useState("");
  const [numbers, setNumbers] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  async function load() {
    try {
      const [repoList, loopList] = await Promise.all([
        request<{ repos: ReviewRepo[]; webhookReady: boolean }>("/pr-reviews/repos"),
        request<{ reviews: ReviewLoop[] }>("/pr-reviews"),
      ]);
      setRepos(repoList.repos || []);
      setWebhookReady(repoList.webhookReady);
      setLoops(loopList.reviews || []);
      setLoaded(true);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    }
  }

  const running = loops.some((loop) => loop.status === "running");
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

  return (
    <div className="pr-reviews">
      <div className="tasks-heading"><h2>Pull request reviews</h2><span>{repos.length} {repos.length === 1 ? "repository" : "repositories"}</span></div>
      <p className="task-base-branch-help">When a pull request is opened, a reviewer agent reviews it. If it finds something to fix, an implementer agent fixes it on the pull request's branch and the reviewer looks again, for at most the configured rounds. Anvil keeps one comment on the pull request with each round, what is left and what needs a person. It never merges.</p>
      {!webhookReady && <p className="inline-error" role="alert">Set <code>ANVIL_PUBLIC_URL</code> to the address your git host can reach Anvil at; the webhook sends pull request events there.</p>}
      {notice && <p className="task-notice" role="status">{notice}</p>}
      {error && <p className="inline-error" role="alert">{error}</p>}

      <form className="pr-review-add" onSubmit={(event) => {
        event.preventDefault();
        const url = repo.trim();
        if (!url) return;
        void act("add", async () => {
          await request("/pr-reviews/repos", { method: "POST", body: JSON.stringify({ repo: url }) });
          setRepo("");
          return `Pull requests in ${repoName(url)} will be reviewed. Anvil added a webhook to the repository.`;
        });
      }}>
        <label htmlFor="pr-review-repo">Review the pull requests of</label>
        <div className="pr-review-add-row">
          <input id="pr-review-repo" list="pr-review-repository-options" value={repo} onChange={(event) => setRepo(event.target.value)} placeholder="https://gitlab.example.com/group/repo.git" />
          <datalist id="pr-review-repository-options">{repositories.map((repository) => <option key={repository.cloneUrl} value={repository.cloneUrl}>{repository.fullName}</option>)}</datalist>
          <button type="submit" className="primary" disabled={!repo.trim() || busy === "add"}>{busy === "add" ? "Setting up…" : "Set up reviews"}</button>
        </div>
        <small className="task-base-branch-help">Forgejo, Gitea, GitLab or GitHub repositories, through your connection under Settings → Keys & connections. To add the webhook, the connection needs admin rights on the repository (Maintainer on GitLab) and an API scope: <code>api</code> on GitLab, <code>repo</code> and <code>admin:repo_hook</code> for a classic GitHub token.</small>
      </form>

      {repos.length > 0 && <ul className="pr-review-repos">
        {repos.map((item) => (
          <li key={item.id}>
            <strong>{repoName(item.repo)}</strong>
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

      <div className="tasks-heading"><h2>Recent reviews</h2><span>{loops.length}</span></div>
      {!loaded ? <div className="empty-card loading-card"><span className="loader small" /> Loading reviews…</div>
        : loops.length === 0 ? <div className="empty-card">No reviews yet. They start when a pull request is opened in a repository above, or with Review now.</div>
        : <div className="task-list pr-review-loops">
          {loops.map((loop) => {
            const last = loop.rounds[loop.rounds.length - 1];
            const fixes = loop.rounds.filter((round) => round.fixCommit).length;
            return (
              <article key={loop.id} className="task-card">
                <span className={`status-dot ${statusDots[loop.status] ?? ""}`} />
                <div className="task-card-copy">
                  <strong className="task-title">#{loop.pullRequest} {loop.title || loop.headBranch}</strong>
                  <small>{[repoName(loop.repo), `round ${last?.number || 1} of ${loop.maxRounds}`, fixes ? `${fixes} fix${fixes === 1 ? "" : "es"} pushed` : "", relative(loop.updatedAt || loop.createdAt)].filter(Boolean).join(" · ")}</small>
                  {loop.outcome && <p className="task-progress-copy">{loop.outcome}</p>}
                  {loop.status !== "running" && last && last.findings.length > 0 && <p className="task-progress-copy">{last.findings.length} open: {last.findings.slice(0, 3).map((finding) => `${finding.severity} ${finding.issue}`).join("; ")}{last.findings.length > 3 ? "…" : ""}</p>}
                  {!!loop.questions?.length && <p className="task-progress-copy">Needs a person: {loop.questions.join("; ")}</p>}
                </div>
                <div className="task-card-actions">
                  <span className={`task-status ${loop.status === "approved" ? "completed" : loop.status === "running" ? "running" : "failed"}`}>{statusLabels[loop.status] || loop.status}</span>
                  <a className="task-pr-link" href={loop.pullRequestUrl} target="_blank" rel="noreferrer">Pull request ↗</a>
                </div>
              </article>
            );
          })}
        </div>}

      <details className="pr-review-config">
        <summary>Settings for a repository</summary>
        <p className="task-base-branch-help">Put a <code>.anvil/review.yml</code> on the repository's default branch. Anvil reads it from the base branch, never from the pull request, so a pull request cannot change how it is reviewed. Without it: 3 rounds, Claude Code for both agents, fixing blocking and major findings.</p>
        <pre>{reviewConfigExample}</pre>
      </details>
    </div>
  );
}
