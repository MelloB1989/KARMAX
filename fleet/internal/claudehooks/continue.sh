#!/bin/sh
# Claude Code's StopFailure hook, run with asyncRewake: it waits, then exit 2 wakes the idle session with what is on stderr.
# usage: continue.sh ["<error types>"] [<command given the event on stdin when it gives up>]
types=${1:-server_error overloaded rate_limit unknown}
gaveup=$2
in=$(cat)
field() { printf '%s\n' "$in" | grep -o "\"$1\" *: *\"[^\"]*\"" | head -n 1 | sed 's/^[^:]*: *"//; s/"$//'; }

# A subagent's failure goes back to the session that started it.
[ -z "$(field agent_id)" ] || exit 0
error=$(field error)
case " $types " in *" ${error:-none} "*) ;; *) exit 0 ;; esac
# Claude Code continues by itself once a usage limit resets, unless the person pressed Esc.
if [ "$error" = rate_limit ]; then
	case "${in#*\"last_assistant_message\"}" in "$in") ;; *"· resets "*|*'\u00b7 resets '*) exit 0 ;; esac
fi
session=$(field session_id)
case "$session" in ""|*[!A-Za-z0-9_-]*) exit 0 ;; esac
log=$(field transcript_path)
prompt=$(field prompt_id)
case "$prompt" in *[!A-Za-z0-9_-]*) prompt= ;; esac

claude=${CLAUDE_CONFIG_DIR:-$HOME/.claude}
dir=$claude/fleet/continue
mkdir -p "$dir" 2>/dev/null || exit 0
find "$dir" -type f -mtime +7 -exec rm -f {} + 2>/dev/null

# last is the session's newest message: its prompt's id, or how many there are when Claude Code writes no ids.
last() {
	id=$(grep '"type" *: *"user"' "$log" 2>/dev/null | grep -o '"promptId" *: *"[^"]*"' | tail -n 1 | sed 's/^[^:]*: *"//; s/"$//')
	[ -n "$id" ] || id=$(grep -c '"type" *: *"user"' "$log" 2>/dev/null)
	echo "${id:-0}"
}
# here says a running Claude Code still has this session open: after a /clear it has another.
here() { grep -qs "\"sessionId\" *: *\"$session\"" "$claude"/sessions/*.json; }

# The user's settings and the desk's may both run this hook: the first to claim the failure has it.
before=$(last)
(set -C; : >"$dir/$session.${prompt:-$before}") 2>/dev/null || exit 0

here && was=1 || was=
count=$dir/$session
[ -n "$(find "$count" -mmin +20 2>/dev/null)" ] && : >"$count"
echo >>"$count"
n=$(($(wc -l <"$count")))
if [ "$n" -gt 100 ]; then
	[ "$n" -eq 101 ] && [ -n "$gaveup" ] &&
		printf '{"hook_event_name":"ContinueGaveUp","session_id":"%s"}\n' "$session" | "$gaveup"
	exit 0
fi

# shellcheck disable=SC2086
set -- ${FLEET_CONTINUE_DELAYS:-30 60 120 240 300}
while [ "$n" -gt 1 ] && [ $# -gt 1 ]; do shift; n=$((n - 1)); done
sleep "$1"

[ -n "$was" ] && ! here && exit 0
now=$(last)
[ "$now" = "$before" ] || [ "$now" = "$prompt" ] || exit 0
echo "The last turn ended on a temporary API error, not because the work was done. Continue from where you stopped." >&2
exit 2
