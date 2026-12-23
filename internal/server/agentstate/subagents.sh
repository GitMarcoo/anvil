# Keeps the subagents Claude Code is running, for Anvil's Studio:
# subagents.sh DIR start|end|reset, with the hook's JSON on standard input.
# DIR has a file per subagent, named after its tool call id and holding its
# description, so parallel subagents' hooks never rewrite each other's. Like
# state.sh it stays silent and always succeeds.
dir=$1
input=$(cat)
id=$(printf '%s' "$input" | sed -n 's/.*"tool_use_id"[[:space:]]*:[[:space:]]*"\([A-Za-z0-9_-]*\)".*/\1/p' | head -n 1)
case "$2" in
reset) rm -rf "$dir" 2>/dev/null ;;
start)
	[ -n "$id" ] || exit 0
	what=$(printf '%s' "$input" | sed -n 's/.*"description"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1 | cut -c1-80)
	mkdir -p "$dir" 2>/dev/null && printf '%s' "$what" >"$dir/.$id.$$" 2>/dev/null && mv -f "$dir/.$id.$$" "$dir/$id" 2>/dev/null
	;;
end) [ -n "$id" ] && rm -f "$dir/$id" 2>/dev/null ;;
esac
exit 0
