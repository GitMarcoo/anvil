package server

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"
)

// slashCommand is a custom command or skill a Claude Code agent can run,
// for the chat's suggestions. Built-in commands are listed in the web app.
type slashCommand struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Source is "project" (the repository's .claude) or "user" (Claude Code's
	// own settings in the sandbox), and Kind "command" or "skill".
	Source string `json:"source"`
	Kind   string `json:"kind"`
}

// commandsListScript prints "source<TAB>kind<TAB>name<TAB>description" for each
// Markdown command under commands/ and each skill under skills/*/SKILL.md, in
// the project's .claude and in Claude Code's settings. The description is the
// front matter's description, or else the first line of text.
func commandsListScript(dir string) string {
	return `describe() { awk 'NR==1 && /^---/ { fm=1; next } fm && /^---/ { fm=0; next } ` +
		`fm && /^description:/ { sub(/^description:[ \t]*/, ""); gsub(/^["\047]|["\047]$/, ""); print; exit } ` +
		`fm && /^name:/ { n=$0 } !fm && NF { sub(/^#+[ \t]*/, ""); print; exit }' "$1" 2>/dev/null | head -c 300 | tr '\t\r\n' '   '; }
list() { source=$1; base=$2
  if [ -d "$base/commands" ]; then
    find "$base/commands" -type f -name '*.md' 2>/dev/null | head -n 200 | while IFS= read -r f; do
      name=$(basename "$f" .md); printf '%s\tcommand\t%s\t%s\n' "$source" "$name" "$(describe "$f")"
    done
  fi
  for f in "$base"/skills/*/SKILL.md; do
    [ -f "$f" ] || continue
    name=$(awk 'NR==1 && /^---/ { fm=1; next } fm && /^---/ { exit } fm && /^name:/ { sub(/^name:[ \t]*/, ""); gsub(/^["\047]|["\047]$/, ""); print; exit }' "$f" 2>/dev/null)
    [ -n "$name" ] || name=$(basename "$(dirname "$f")")
    printf '%s\tskill\t%s\t%s\n' "$source" "$name" "$(describe "$f")"
  done
}
list project ` + terminalShellQuote(dir+"/.claude") + `
list user "${CLAUDE_CONFIG_DIR:-$HOME/.claude}"
true`
}

// parseSlashCommands reads commandsListScript's output. A name a project and
// the user both define is listed once, as the project's.
func parseSlashCommands(output string) []slashCommand {
	commands := []slashCommand{}
	seen := map[string]bool{}
	for _, line := range strings.Split(output, "\n") {
		fields := strings.SplitN(line, "\t", 4)
		if len(fields) < 3 || (fields[0] != "project" && fields[0] != "user") || (fields[1] != "command" && fields[1] != "skill") {
			continue
		}
		name := strings.TrimSpace(fields[2])
		if name == "" || len(name) > 80 || seen[name] || strings.IndexFunc(name, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r) || r == '/'
		}) >= 0 {
			continue
		}
		seen[name] = true
		description := ""
		if len(fields) == 4 {
			description = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
				if unicode.IsControl(r) {
					return ' '
				}
				return r
			}, fields[3])), " ")
		}
		commands = append(commands, slashCommand{Name: name, Description: description, Source: fields[0], Kind: fields[1]})
		if len(commands) == 300 {
			break
		}
	}
	sort.SliceStable(commands, func(i, j int) bool { return commands[i].Name < commands[j].Name })
	return commands
}

// agentCommandsHandler lists the custom slash commands and skills of a
// Claude Code agent's sandbox.
func (s *Server) agentCommandsHandler(w http.ResponseWriter, r *http.Request) {
	target, status, message := s.chatTargetFor(r, r.URL.Query().Get("thread"))
	if target == nil {
		writeError(w, status, message)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	output, err := s.codexRunner()(ctx, "exec", sandboxNameFor(target.session), "--", "sh", "-lc", commandsListScript(target.dir))
	if err != nil {
		writeError(w, http.StatusBadGateway, "could not list the commands: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"commands": parseSlashCommands(string(output))})
}
