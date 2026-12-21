# Records what an agent is doing for Anvil: state.sh FILE STATE [REASON].
# Claude Code runs this from its hooks, where output or a failure would reach
# the conversation, so it stays silent and always succeeds.
file=$1
shift
state="$*"
current=$(cat "$file" 2>/dev/null)
# The file's time is when the state began, so continued work leaves it alone.
[ "$state" = working ] && [ "$current" = working ] && exit 0
# A question also raises a permission notice a few seconds later.
[ "$state" = "waiting permission" ] && [ "$current" = "waiting question" ] && exit 0
{ printf '%s\n' "$state" >"$file.$$" && mv -f "$file.$$" "$file"; } 2>/dev/null
exit 0
