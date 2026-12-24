import { useState } from "react";
import type { ReviewFinding, ReviewLoop } from "./PullRequestReview";

// What a review left for a person: its open findings, to pick from, and its
// questions, to answer. They go to the agent that made the pull request or
// straight to the fixer (internal/server/pr_review_followup.go).

export type FollowUpRequest = { action: "send" | "fix" | "done"; findings: string[]; answers: { question: string; answer: string }[]; remarks: string };

export function ReviewFollowUp({ loop, findings, workspaceName, onFollowUp, onOpenWorkspace, onOpenReview }: {
  loop: ReviewLoop; findings: ReviewFinding[];
  // workspaceName is undefined for a workspace that no longer exists.
  workspaceName: (id: string) => string | undefined;
  onFollowUp: (request: FollowUpRequest) => Promise<void>;
  onOpenWorkspace: (id: string, thread?: string) => void;
  onOpenReview: (id: string) => void;
}) {
  const [picked, setPicked] = useState(() => new Set(findings.filter((finding) => finding.severity !== "nit").map((finding) => finding.id)));
  const [answers, setAnswers] = useState<Record<string, string>>({});
  const [remarks, setRemarks] = useState("");
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  // Following up again after it was dealt with takes a click.
  const [again, setAgain] = useState(false);
  const questions = loop.questions || [];
  const done = loop.followUp;

  async function act(action: FollowUpRequest["action"]) {
    setBusy(action); setError("");
    try {
      await onFollowUp({
        action, remarks: remarks.trim(), findings: findings.filter((finding) => picked.has(finding.id)).map((finding) => finding.id),
        answers: questions.map((question) => ({ question, answer: (answers[question] || "").trim() })).filter((item) => item.answer),
      });
      setAgain(false);
    } catch (actionError) {
      setError(actionError instanceof Error ? actionError.message : String(actionError));
    } finally { setBusy(""); }
  }

  if (done && done.status !== "failed" && !again) {
    const name = done.session ? workspaceName(done.session) : undefined;
    const sent = done.created ? <>Started a new workspace on <code>{loop.headBranch}</code> with this.</> : <>Sent to <strong>{name || "the agent that made the pull request"}</strong>. Once it pushes its changes to the pull request, they are reviewed, unless <code>on_push</code> is off.</>;
    return <section className={`prr-left ${done.status === "sending" ? "busy" : "handled"}`} aria-live="polite">
      <div className="prr-left-done">
        <p>{done.status === "sending" ? <><span className="loader small" /> {done.session ? <>Sending to <strong>{name || "the agent"}</strong>. A sleeping workspace takes a minute to wake.</> : "Starting a new workspace…"}</>
          : done.status === "sent" ? <>✓ {sent}</>
          : done.status === "fixing" ? "✓ Handed to the fixer. The reviewer checks the result after it."
          : "✓ Marked as done."}</p>
        {done.session && name && <button type="button" onClick={() => onOpenWorkspace(done.session!, done.thread)}>Open workspace</button>}
        {done.review && <button type="button" onClick={() => onOpenReview(done.review!)}>Open that review</button>}
        {done.status !== "sending" && loop.latest && <button type="button" onClick={() => setAgain(true)}>Follow up again</button>}
      </div>
    </section>;
  }
  if (!loop.latest || loop.closed) return questions.length ? <section className="prr-left"><h3>Questions it left</h3><ul className="prr-left-plain">{questions.map((question) => <li key={question}>{question}</li>)}</ul></section> : null;

  const answered = questions.filter((question) => answers[question]?.trim()).length;
  const nothing = picked.size === 0 && answered === 0 && !remarks.trim();
  const agentName = loop.agent ? workspaceName(loop.agent.session) : undefined;
  return <section className="prr-left open" aria-labelledby="prr-left-title">
    <h3 id="prr-left-title">Left for you</h3>
    <p>{findings.length > 0 && "Tick what should be fixed. "}{questions.length > 0 && "Answer what you have an opinion on. "}Nothing happens until you press a button.</p>
    {findings.length > 0 && <ul className="prr-pick">{findings.map((finding) => <li key={finding.id}><label>
      <input type="checkbox" checked={picked.has(finding.id)} onChange={(event) => setPicked((current) => { const next = new Set(current); if (event.target.checked) next.add(finding.id); else next.delete(finding.id); return next; })} />
      <span><span className="prr-finding-head"><span className={`prr-sev ${finding.severity}`}>{finding.severity}</span>{finding.file && <code className="prr-where">{finding.file}{finding.line ? `:${finding.line}` : ""}</code>}</span>
        <span className="prr-pick-issue">{finding.issue}</span></span>
    </label></li>)}</ul>}
    {questions.map((question) => <label key={question} className="prr-answer"><span>{question}</span>
      <textarea rows={2} value={answers[question] || ""} placeholder="Your decision (optional)" onChange={(event) => setAnswers((current) => ({ ...current, [question]: event.target.value }))} /></label>)}
    <label className="prr-answer"><span>Anything else</span>
      <textarea rows={2} value={remarks} placeholder="Optional" onChange={(event) => setRemarks(event.target.value)} /></label>
    {(error || done?.status === "failed") && <p className="inline-error" role="alert">{error || `Not sent: ${done!.error}`}</p>}
    <div className="prr-left-actions">
      <button type="button" className="primary" disabled={!!busy || nothing || (loop.fromFork && !loop.agent)} onClick={() => void act("send")}>{busy === "send" ? "Sending…" : agentName ? `Send to ${agentName}` : "Send to a new workspace"}</button>
      <button type="button" disabled={!!busy || nothing || loop.fromFork} title={loop.fromFork ? "Anvil cannot push to a fork" : undefined} onClick={() => void act("fix")}>{busy === "fix" ? "Starting…" : "Fix these now"}</button>
      {done?.status === "failed" && done.session && agentName && <button type="button" onClick={() => onOpenWorkspace(done.session!, done.thread)}>Open workspace</button>}
      <button type="button" className="quiet" disabled={!!busy} onClick={() => void act("done")}>Nothing to do</button>
    </div>
    <small>{agentName ? <><strong>{agentName}</strong> made this pull request, so it knows the change.{loop.agent!.status !== "running" && " It is asleep; sending wakes it."}</> : <>The agent that made this pull request is gone, so a new one starts on <code>{loop.headBranch}</code>.</>} <strong>Fix these now</strong> uses the review's own fixer, and the reviewer checks the result.</small>
  </section>;
}
