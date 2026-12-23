# Keeps the subagents Claude Code is running, for Anvil's Studio:
# subagents.sh FILE start|end|reset, with the hook's JSON on standard input.
# One line per subagent: its tool call id, a tab and its description. Like
# state.sh it stays silent and always succeeds.
file=$1
input=$(cat)
id=$(printf '%s' "$input" | sed -n 's/.*"tool_use_id"[[:space:]]*:[[:space:]]*"\([A-Za-z0-9_-]*\)".*/\1/p' | head -n 1)
case "$2" in
reset) : >"$file" 2>/dev/null ;;
start)
	[ -n "$id" ] || exit 0
	what=$(printf '%s' "$input" | sed -n 's/.*"description"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1 | cut -c1-80 | tr -d '\t')
	{ grep -v "^$id	" "$file" 2>/dev/null | tail -n 19; printf '%s\t%s\n' "$id" "$what"; } >"$file.$$" && mv -f "$file.$$" "$file"
	;;
end)
	[ -n "$id" ] || exit 0
	grep -v "^$id	" "$file" 2>/dev/null >"$file.$$"; mv -f "$file.$$" "$file"
	;;
esac
exit 0
