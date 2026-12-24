// Which question of an AskUserQuestion call Claude Code's screen shows. The
// person can answer in the terminal too, so only the screen knows.

type Question = { question: string; options: { label: string }[] };
type Option = { label: string };

// Only letters and digits: the screen wraps lines and draws boxes around them.
const plain = (text: string) => text.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, "");

// questionOnScreen returns the question's index, or -1 when the screen shows
// something else, such as the overview before the answers are sent.
export function questionOnScreen(questions: Question[], screen: string, options: Option[]): number {
  const text = plain(screen);
  const sameOptions = (question: Question) => {
    if (options.length === 0) return true;
    return question.options.length > 0 && question.options.every((option, index) => {
      const shown = plain(options[index]?.label || ""), label = plain(option.label);
      // A long label goes on the next line, and a preview can follow a short one.
      return shown === label || (shown !== "" && label !== "" && (shown.startsWith(label) || label.startsWith(shown)));
    });
  };
  const possible = questions.map((question, index) => ({ index, asked: plain(question.question) })).filter(({ index }) => sameOptions(questions[index]));
  // Without tmux the screen also holds what was shown before; the last counts.
  let found = -1, end = -1;
  for (const { index, asked } of possible) {
    const at = asked ? text.lastIndexOf(asked) : -1;
    if (at >= 0 && at + asked.length > end) { found = index; end = at + asked.length; }
  }
  if (found >= 0) return found;
  // A long list of choices pushes the question off the part that is read.
  return options.length > 0 && possible.length === 1 ? possible[0].index : -1;
}
