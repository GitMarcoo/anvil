// Claude Code's built-in slash commands, for the chat's suggestions. Custom
// commands and skills come from the sandbox (GET /sessions/{id}/agent/commands).
// "menu" marks commands that open a menu in Claude's terminal, which the chat
// shows as a prompt when it can read the choices.

export type SlashCommand = {
  name: string;
  description?: string;
  source: "built-in" | "project" | "user";
  kind?: "command" | "skill";
  menu?: boolean;
  // Takes text after the name, such as /compact <instructions>.
  takesArgument?: boolean;
};

export const builtInCommands: SlashCommand[] = [
  { name: "add-dir", description: "Add another working directory", source: "built-in", takesArgument: true },
  { name: "agents", description: "Manage subagents", source: "built-in", menu: true },
  { name: "clear", description: "Start a new conversation (the old one stays in /resume)", source: "built-in" },
  { name: "compact", description: "Summarize the conversation to free up context, optionally with instructions", source: "built-in", takesArgument: true },
  { name: "config", description: "Open Claude Code's settings", source: "built-in", menu: true },
  { name: "context", description: "Show how full the context window is", source: "built-in" },
  { name: "cost", description: "Show this session's token use and cost", source: "built-in" },
  { name: "doctor", description: "Check Claude Code's installation", source: "built-in" },
  { name: "export", description: "Export the conversation to a file or the clipboard", source: "built-in", menu: true },
  { name: "help", description: "List commands", source: "built-in" },
  { name: "hooks", description: "Manage hooks", source: "built-in", menu: true },
  { name: "init", description: "Write a CLAUDE.md for this repository", source: "built-in" },
  { name: "mcp", description: "Manage MCP servers and their sign-in", source: "built-in", menu: true },
  { name: "memory", description: "Edit CLAUDE.md memory files", source: "built-in", menu: true },
  { name: "model", description: "Choose the model, or name one: /model opus", source: "built-in", menu: true, takesArgument: true },
  { name: "output-style", description: "Choose how Claude answers", source: "built-in", menu: true },
  { name: "permissions", description: "See and change which tools are allowed", source: "built-in", menu: true },
  { name: "plugin", description: "Manage plugins", source: "built-in", menu: true },
  { name: "pr-comments", description: "Show the comments on a pull request", source: "built-in", takesArgument: true },
  { name: "release-notes", description: "Show what changed in Claude Code", source: "built-in" },
  { name: "resume", description: "Go back to an earlier conversation", source: "built-in", menu: true },
  { name: "review", description: "Review a pull request", source: "built-in", takesArgument: true },
  { name: "rewind", description: "Go back to an earlier point in the conversation", source: "built-in", menu: true },
  { name: "security-review", description: "Review the branch's changes for security problems", source: "built-in" },
  { name: "status", description: "Show version, model, account and connections", source: "built-in", menu: true },
  { name: "todos", description: "Show the current to-do list", source: "built-in" },
  { name: "usage", description: "Show plan usage and limits", source: "built-in", menu: true },
];

// matchingCommands returns the commands for what is typed so far ("/" and the
// start of a name): the exact name first, then names starting with it, then
// names containing it.
export function matchingCommands(commands: SlashCommand[], typed: string): SlashCommand[] {
  const query = typed.replace(/^\//, "").toLowerCase();
  const exact = (command: SlashCommand) => Number(command.name.toLowerCase() === query);
  const starts = commands.filter((command) => command.name.toLowerCase().startsWith(query)).sort((a, b) => exact(b) - exact(a));
  const contains = commands.filter((command) => !command.name.toLowerCase().startsWith(query) && (command.name.toLowerCase().includes(query) || (query.length > 2 && (command.description || "").toLowerCase().includes(query))));
  return [...starts, ...contains].slice(0, 50);
}

// slashQuery is the command being typed: the draft while it is "/" and a name
// with nothing after it yet.
export function slashQuery(draft: string): string | null {
  return /^\/[\w:.-]*$/.test(draft) ? draft : null;
}

// mergeCommands lists custom commands first (they shadow a built-in of the
// same name, as in Claude Code), then the built-ins.
export function mergeCommands(custom: SlashCommand[]): SlashCommand[] {
  const names = new Set(custom.map((command) => command.name));
  return [...custom, ...builtInCommands.filter((command) => !names.has(command.name))];
}
