#!/bin/sh
# Hook (Stop, UserPromptSubmit, SessionEnd): keeps an agent's own turns in its voice, 文言.
# At Stop it measures the turn's last message, code left out: more English
# words than Chinese characters leaves a mark, and the next prompt's hook adds
# one line that says so. A slot has one mark, which names its session, so none
# pile up; the session's end removes it. It never blocks a stop and starts no turn. Only where
# the megacave voice is on: not for leads, the orchestrator or a sandbox.
[ "${CAVEMAN_DEFAULT_MODE:-}" = megacave ] && [ -n "${FLEET_AGENT:-}" ] && [ -z "${FLEET_SANDBOX:-}" ] || exit 0
in=$(cat)
sid=$(printf '%s' "$in" | jq -r '.session_id // ""' 2>/dev/null)
case $sid in '' | *[!A-Za-z0-9_-]*) exit 0 ;; esac
c="${CLAUDE_CONFIG_DIR:-$HOME/.claude}"
# A session whose voice was switched (/caveman, "normal mode") is left alone.
m=$(cat "$c/.caveman-sessions/$sid.mode" 2>/dev/null)
case $m in '' | megacave) ;; *) exit 0 ;; esac
mark="$c/fleet"
[ "${FLEET_SLOT:-1}" -gt 1 ] 2>/dev/null && mark="$mark/slot-$FLEET_SLOT"
mark="$mark/voice"
case $(printf '%s' "$in" | jq -r '.hook_event_name // ""' 2>/dev/null) in
Stop)
  english=$(printf '%s' "$in" | jq -r '(.last_assistant_message // "")
    | gsub("```.*?(```|$)"; " "; "m") | gsub("`[^`\n]*`"; " ") | gsub("https?://\\S+"; " ")
    | ([scan("\\p{Han}")] | length) as $han | ([scan("[A-Za-z]{2,}")] | length) as $words
    | $words >= 4 and $words > $han' 2>/dev/null)
  if [ "$english" = true ]; then
    mkdir -p "${mark%/*}" && printf '%s' "$sid" > "$mark"
  else
    rm -f "$mark"
  fi 2>/dev/null
  ;;
SessionEnd) [ "$(cat "$mark" 2>/dev/null)" != "$sid" ] || rm -f "$mark" ;;
UserPromptSubmit)
  was=$(cat "$mark" 2>/dev/null) || exit 0
  rm -f "$mark"
  [ "$was" = "$sid" ] || exit 0
  echo '上輪末語為英文，違例。Your last turn ended in English. Terminal text, the last message included, is 文言, one or two lines; English is only for fleetctl messages, files, commits and PRs.'
  ;;
esac
exit 0
