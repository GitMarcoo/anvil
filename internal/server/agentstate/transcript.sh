# Records where Claude Code writes the conversation, for Anvil's chat view:
# transcript.sh FILE, with the hook's JSON on standard input. Like state.sh it
# stays silent and always succeeds.
path=$(sed -n 's/.*"transcript_path"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)
[ -n "$path" ] && { printf '%s\n' "$path" >"$1.$$" && mv -f "$1.$$" "$1"; } 2>/dev/null
exit 0
