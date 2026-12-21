// Ready-made scheduled tasks for the New schedule form.
export type ScheduleTemplate = {
  key: string;
  label: string;
  note: string;
  name: string;
  task: string;
  timeout: string;
  time: string;
  weekday: number;
};

// A run without file changes ends without a pull request, so findings that are
// not fixed have to be written to the report. The report lives in .anvil/.
const auditTask = `Audit this repository for security vulnerabilities and bugs, and fix what you find.

1. Run the dependency and vulnerability scanners that fit this project, for example govulncheck ./... for Go or npm audit for JavaScript. If one cannot be installed or cannot reach its database, note that and continue.
2. Review the code. Start with what changed in the last week (git log), then the parts that handle sign-in, permissions, user input, files, shell commands, network requests and secrets. Look for missing ownership checks, injection, path traversal, server-side request forgery, secrets in code or logs, race conditions, unhandled errors and plain logic bugs.
3. Confirm each problem in the code before acting on it. Do not report or "fix" guesses.
4. Fix every confirmed problem with the smallest change that solves it, and add a test that fails without the fix. Do not refactor unrelated code, weaken checks or change or skip existing tests to make them pass.
5. If a fix needs a product decision, a breaking change or a major dependency upgrade, do not make it. Describe it in the report instead.
6. Run the project's tests and make sure they pass.
7. Write .anvil/security-report.md with today's date, the checks you ran or could not run, and for each problem: severity, file and line, what could go wrong, and whether it is fixed or needs a decision. Never put secrets or working exploits in it.
8. Write the pull request description so it can be reviewed without opening the report: a title such as "Fix 3 security problems found in the weekly audit", a ## Fixed section with one line per fix (severity, what could go wrong, the fix and its test), a ## Needs a decision section with one line per open problem, and ## Validation with the checks and tests you ran.

If you find no confirmed problems, do not change any files, including the report and the pull request description.`;

export const scheduleTemplates: ScheduleTemplate[] = [
  {
    key: "security-audit",
    label: "Security & bug audit",
    note: "Every Monday an agent checks the code and its dependencies, fixes confirmed problems with a test for each, and opens a pull request that lists each fix and each problem that needs your decision. The full report is in .anvil/security-report.md in the same pull request. No problems found means no pull request.",
    name: "Security & bug audit",
    task: auditTask,
    timeout: "1h",
    time: "06:00",
    weekday: 1
  }
];
