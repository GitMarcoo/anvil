import { useEffect, useState } from "react";
import { ReviewFollowUp, type FollowUpRequest } from "./ReviewFollowUp";
import { RunConversation } from "./RunConversation";
import { SmithingMark } from "./SmithingMark";

// PullRequestReview is one review loop's page: each round's review and fix,
// every finding with what became of it, and the agents' sessions, which open
// beside the page (?view=reviews&review=<id>&run=<task id>).

export type ReviewFinding = { id: string; file?: string; line?: number; severity: string; issue: string; suggestion?: string };
export type ReviewRound = {
  // chosen: a person picked the findings from an earlier review.
  number: number; chosen?: boolean; reviewTask?: string; summary?: string; findings: ReviewFinding[];
  fixTask?: string; fixCommit?: string; fixSummary?: string; fixed?: string[]; skipped?: { id: string; reason: string }[];
  // author: the findings went to the agent that made the pull request; with
  // error, it gave no answer and the fixer took over.
  author?: { session: string; thread?: string; error?: string }; answers?: { question: string; answer: string }[]; settled?: string[];
};
export type ReviewLoop = {
  id: string; repoId: string; repo: string; pullRequest: number; pullRequestUrl: string; title?: string; headBranch: string; baseBranch?: string; headSha?: string;
  status: string; outcome?: string; note?: string; maxRounds: number; rounds: ReviewRound[]; questions?: string[]; createdAt: string; updatedAt: string;
  runningTask?: string; runningStep?: "review" | "fix" | "author"; fromFork?: boolean; closed?: boolean; closedAs?: "merged" | "closed";
  followUp?: { action: string; status: "sending" | "sent" | "fixing" | "done" | "failed"; error?: string; session?: string; thread?: string; created?: boolean; review?: string; at: string };
  // latest is the pull request's newest review, needsYou one that left
  // something nobody dealt with, and agent who made the pull request.
  latest?: boolean; needsYou?: boolean; agent?: { session: string; thread?: string; status: string };
};

export const statusLabels: Record<string, string> = {
  running: "Reviewing", approved: "Approved", "open-findings": "Findings left", stopped: "Stopped", failed: "Failed", interrupted: "Interrupted",
};
const severities = ["blocking", "major", "minor", "nit"];

// commitURL links a commit on the pull request's git host.
function commitURL(pullRequestUrl: string, sha: string) {
  const repo = pullRequestUrl.replace(/\/(-\/merge_requests|pulls?)\/\d+\/?$/, "");
  if (repo === pullRequestUrl) return "";
  return `${repo}${pullRequestUrl.includes("/-/merge_requests/") ? "/-" : ""}/commit/${sha}`;
}

function duration(from?: string, to?: string) {
  if (!from || !to) return "";
  const seconds = Math.max(0, Math.round((new Date(to).getTime() - new Date(from).getTime()) / 1000));
  if (seconds < 60) return `${seconds}s`;
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m ${seconds % 60}s`;
  return `${Math.floor(seconds / 3600)}h ${Math.floor((seconds % 3600) / 60)}m`;
}

// openFindings are the last round's findings that were neither fixed nor settled.
export function openFindings(loop: ReviewLoop) {
  const last = loop.rounds[loop.rounds.length - 1];
  return last && loop.status !== "running" ? last.findings.filter((finding) => !last.fixed?.includes(finding.id) && !last.settled?.includes(finding.id)) : [];
}

function findingState(round: ReviewRound, finding: ReviewFinding, isLast: boolean, running: boolean) {
  if (round.fixed?.includes(finding.id)) return { kind: "fixed", label: "Fixed" };
  const skip = round.skipped?.find((item) => item.id === finding.id);
  if (skip) return { kind: "skipped", label: round.author && !round.author.error ? "Left as is" : "Not fixed", reason: skip.reason };
  if (isLast && running) return { kind: "pending", label: round.fixTask || round.author ? "Fixing" : "Open" };
  return { kind: isLast ? "open" : "listed", label: isLast ? "Open" : "Listed" };
}

export function PullRequestReview({ loop, repoName, run, onRun, onBack, onReviewAgain, ...followUp }: {
  loop: ReviewLoop; repoName: (url?: string) => string; run: string; onRun: (task: string) => void; onBack: () => void;
  // onReviewAgain is unset when the repository no longer gets reviews.
  onReviewAgain?: () => Promise<void>;
  workspaceName: (id: string) => string | undefined; onFollowUp: (request: FollowUpRequest) => Promise<void>;
  onOpenWorkspace: (id: string, thread?: string) => void; onOpenReview: (id: string) => void;
}) {
  const running = loop.status === "running";
  const left = openFindings(loop);
  const [againBusy, setAgainBusy] = useState(false);
  const [againError, setAgainError] = useState("");
  const last = loop.rounds[loop.rounds.length - 1];
  const found = loop.rounds.reduce((sum, round) => sum + round.findings.length, 0);
  const fixed = loop.rounds.reduce((sum, round) => sum + (round.fixed?.length || 0), 0);
  const pushed = loop.rounds.filter((round) => round.fixCommit).length;
  const open = left.length;
  // The agent working now: a review opens the next round, a fix belongs to
  // the last one.
  const liveTask = running ? loop.runningTask : undefined;
  const liveReview = running && (loop.runningStep === "review" || (!loop.runningStep && loop.rounds.length === 0));
  const liveFix = running && loop.runningStep === "fix";
  const nextRound = loop.rounds.length + 1;
  // A fix cut short by a restart is only known as the loop's last run.
  const cutShortFix = loop.status === "interrupted" && loop.runningStep === "fix" && last && !last.fixTask ? loop.runningTask : undefined;
  const pendingFix = liveFix ? liveTask : cutShortFix;
  const sessions = [...loop.rounds.flatMap((round, index) => {
    const fixTask = round.fixTask || (index === loop.rounds.length - 1 ? pendingFix : undefined);
    return [
      round.reviewTask ? { task: round.reviewTask, title: `Round ${round.number} · Reviewer` } : null,
      fixTask ? { task: fixTask, title: `Round ${round.number} · Fixer` } : null,
    ];
  }), liveReview && liveTask ? { task: liveTask, title: `Round ${nextRound} · Reviewer` } : null].filter((item): item is { task: string; title: string } => !!item);
  const session = sessions.find((item) => item.task === run);

  useEffect(() => {
    if (!run) return;
    const close = (event: KeyboardEvent) => { if (event.key === "Escape") onRun(""); };
    window.addEventListener("keydown", close);
    return () => window.removeEventListener("keydown", close);
  }, [run, onRun]);

  const tone = loop.status === "approved" ? "ok" : running ? "live" : loop.status === "interrupted" ? "muted" : "warn";
  const sessionButton = (task: string | undefined, label: string) => task
    ? <button type="button" className={`prr-session-button${run === task ? " active" : ""}`} onClick={() => onRun(run === task ? "" : task)}><span aria-hidden="true">✳</span>{label}</button>
    : null;

  return (
    <div className="prr">
      <button type="button" className="prr-back" onClick={onBack}>← All reviews</button>

      <header className={`prr-hero ${tone}`}>
        <div className="prr-hero-top">
          <span className={`prr-pill ${tone}`}>{running ? <SmithingMark working /> : <i />}{statusLabels[loop.status] || loop.status}</span>
          <span className="prr-repo">{repoName(loop.repo)}</span>
        </div>
        <h2><span className="prr-number">#{loop.pullRequest}</span> {loop.title || loop.headBranch}</h2>
        <div className="prr-branches"><code>{loop.headBranch}</code><span aria-hidden="true">→</span><code>{loop.baseBranch || "main"}</code></div>
        {loop.outcome && <p className="prr-outcome">{loop.outcome}</p>}
        {loop.note && <p className="prr-note">{loop.note}</p>}
        <div className="prr-hero-actions">
          <a className="prr-link" href={loop.pullRequestUrl} target="_blank" rel="noreferrer">Open pull request ↗</a>
          {!running && loop.latest && !loop.closed && onReviewAgain && <button type="button" className="prr-again" disabled={againBusy} onClick={async () => {
            setAgainBusy(true); setAgainError("");
            try { await onReviewAgain(); } catch (err) { setAgainError(err instanceof Error ? err.message : String(err)); } finally { setAgainBusy(false); }
          }}>{againBusy ? "Starting…" : "Review again"}</button>}
          {againError && <span className="prr-again-error" role="alert">{againError}</span>}
        </div>
      </header>

      <div className="prr-stats">
        <div><strong>{last?.number || 0}<small>/{loop.maxRounds}</small></strong><span>rounds</span></div>
        <div><strong>{found}</strong><span>findings</span></div>
        <div className="ok"><strong>{fixed}</strong><span>fixed</span></div>
        <div><strong>{pushed}</strong><span>{pushed === 1 ? "commit" : "commits"} pushed</span></div>
        <div className={open ? "warn" : ""}><strong>{running ? "…" : open}</strong><span>open</span></div>
        <div><strong>{duration(loop.createdAt, running ? new Date().toISOString() : loop.updatedAt) || "–"}</strong><span>{running ? "so far" : "took"}</span></div>
      </div>

      {!running && (left.length > 0 || !!loop.questions?.length || !!loop.followUp) && <ReviewFollowUp key={loop.id} loop={loop} findings={left} {...followUp} />}
      {running && !!loop.questions?.length && <section className="prr-left"><h3>Questions so far</h3><ul className="prr-left-plain">{loop.questions.map((question) => <li key={question}>{question}</li>)}</ul></section>}

      <ol className="prr-timeline">
        {loop.rounds.map((round, index) => {
          const isLast = index === loop.rounds.length - 1;
          const fixing = isLast && liveFix;
          const cutShort = isLast && !!cutShortFix;
          const fixTask = round.fixTask || (isLast ? pendingFix : undefined);
          const sorted = [...round.findings].sort((a, b) => severities.indexOf(a.severity) - severities.indexOf(b.severity));
          return (
            <li key={round.number} className={`prr-round${fixing ? " live" : ""}`}>
              <span className="prr-node">{round.number}</span>
              <div className="prr-step">
                <div className="prr-step-head">
                  <strong>Round {round.number} · {round.chosen ? "Picked by you" : "Review"}</strong>
                  <span className={`prr-verdict ${round.findings.length ? "warn" : "ok"}`}>{round.findings.length ? `${round.findings.length} finding${round.findings.length === 1 ? "" : "s"}` : "No findings"}</span>
                  {sessionButton(round.reviewTask, "Reviewer session")}
                </div>
                {round.summary && <p className="prr-summary">{round.summary}</p>}
                {sorted.length > 0 && <ul className="prr-findings">
                  {sorted.map((finding) => {
                    const state = findingState(round, finding, isLast, running);
                    return (
                      <li key={finding.id} className={`prr-finding ${state.kind}`}>
                        <div className="prr-finding-head">
                          <span className={`prr-sev ${finding.severity}`}>{finding.severity}</span>
                          {finding.file && <code className="prr-where">{finding.file}{finding.line ? `:${finding.line}` : ""}</code>}
                          <span className={`prr-state ${state.kind}`}>{state.kind === "fixed" ? "✓ " : ""}{state.label}</span>
                        </div>
                        <p>{finding.issue}</p>
                        {state.reason && <p className="prr-skip"><strong>Why:</strong> {state.reason}</p>}
                        {finding.suggestion && <details><summary>Suggestion</summary><p>{finding.suggestion}</p></details>}
                      </li>
                    );
                  })}
                </ul>}
              </div>
              {round.author && <div className="prr-step prr-fix">
                <div className="prr-step-head">
                  <strong>{followUp.workspaceName(round.author.session) || "The agent that made it"}</strong>
                  {isLast && running && loop.runningStep === "author" ? <span className="prr-working"><SmithingMark working /> Answering the review…</span>
                    : round.author.error ? <span className="prr-verdict muted">No answer; the fixer takes over</span>
                      : round.fixCommit ? <a className="prr-commit" href={commitURL(loop.pullRequestUrl, round.fixCommit) || loop.pullRequestUrl} target="_blank" rel="noreferrer"><code>{round.fixCommit.slice(0, 8)}</code> pushed ↗</a>
                        : <span className="prr-verdict muted">{loop.status === "interrupted" && isLast ? "Interrupted" : "Answered, nothing pushed"}</span>}
                  {followUp.workspaceName(round.author.session) && <button type="button" className="prr-session-button" onClick={() => followUp.onOpenWorkspace(round.author!.session, round.author!.thread)}>Open chat</button>}
                </div>
                {round.author.error && <p className="prr-summary">{round.author.error}</p>}
                {!fixTask && round.fixSummary && <p className="prr-summary">{round.fixSummary}</p>}
                {round.answers?.map((item) => <p key={item.question} className="prr-summary"><strong>{item.question}</strong> {item.answer}</p>)}
              </div>}
              {fixTask && <div className="prr-step prr-fix">
                <div className="prr-step-head">
                  <strong>Fix</strong>
                  {fixing ? <span className="prr-working"><SmithingMark working /> Fixing…</span>
                    : round.fixCommit ? <a className="prr-commit" href={commitURL(loop.pullRequestUrl, round.fixCommit) || loop.pullRequestUrl} target="_blank" rel="noreferrer"><code>{round.fixCommit.slice(0, 8)}</code> pushed ↗</a>
                      : <span className="prr-verdict muted">{cutShort ? "Interrupted" : "Nothing pushed"}</span>}
                  {sessionButton(fixTask, fixing ? "Watch live" : "Fixer session")}
                </div>
                {round.fixSummary && <p className="prr-summary">{round.fixSummary}</p>}
              </div>}
            </li>
          );
        })}
        {liveReview && <li className="prr-round live"><span className="prr-node">{nextRound}</span><div className="prr-step"><div className="prr-step-head">
          <strong>Round {nextRound} · Review</strong>
          <span className="prr-working"><SmithingMark working /> {nextRound > 1 ? "Checking the fix…" : "Reviewing…"}</span>
          {sessionButton(liveTask, "Watch live")}
        </div></div></li>}
        {!running && <li className={`prr-round end ${tone}`}><span className="prr-node">{loop.status === "approved" ? "✓" : "■"}</span><div className="prr-step"><strong>{statusLabels[loop.status] || loop.status}</strong><span className="prr-end-note">Anvil reviews and fixes; it never merges.</span></div></li>}
      </ol>

      {run && <>
        <div className="prr-drawer-backdrop" onClick={() => onRun("")} />
        <aside className="prr-drawer" aria-label="Agent session">
          <RunConversation key={run} taskId={run} title={session?.title || "Agent session"} subtitle={repoName(loop.repo)} onClose={() => onRun("")} />
        </aside>
      </>}
    </div>
  );
}
