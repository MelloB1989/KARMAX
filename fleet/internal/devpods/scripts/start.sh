set -eu; umask 077
t=$1 new=$2 prev=$3 model=$4 tools=$5 secs=$6 size=$7 want=$8 effort=$9
work=$HOME/work
if [ -n "$prev" ] && [ ! -e "$HOME/.claude/projects/${work//[^A-Za-z0-9]/-}/$prev.jsonl" ]; then exit 44; fi
[ "$(cat "$HOME/.devpod/profile.sum" 2>/dev/null)" = "$want" ] || exit 43
cd "$HOME"/.devpod/turns
cat > prompt.part
[ "$(wc -c < prompt.part)" -eq "$size" ] || { echo "the prompt came in part" >&2; exit 1; }
[ ! -e "$t.started" ] || exit 0
mv prompt.part "$t.in"
devpod-link login get > /dev/null || exit 45
set -- -p --output-format stream-json --verbose --include-partial-messages --tools "$tools" --permission-mode bypassPermissions \
  --disallowedTools AskUserQuestion,EnterPlanMode --setting-sources project --strict-mcp-config --mcp-config '{"mcpServers":{"fleet":{"command":"devpod-link","args":["mcp"]}}}' \
  --session-id "$new" --append-system-prompt-file "$HOME/.devpod/brief.md"
[ ! -d /opt/devpod/lsp ] || set -- "$@" --plugin-dir /opt/devpod/lsp
[ -z "$model" ] || set -- "$@" --model "$model"
[ -z "$effort" ] || set -- "$@" --effort "$effort"
[ -z "$prev" ] || set -- "$@" --resume "$prev" --fork-session
exec 9> "$t.lock"; flock 9
echo 'echo 900 2>/dev/null > /proc/self/oom_score_adj' > "$HOME/.devpod/bashenv"
: > "$t.out"
: > "$t.started"
T=$t S=$secs setsid bash -c '
  cd "$HOME"/.devpod/turns
  echo $$ > "$T.pid"
  devpod-link login get | (
    exec 3<&0 < "$T.in" > "$HOME/.devpod/turns/$T.out" 2> "$HOME/.devpod/turns/$T.err" 9>&-
    cd "$HOME"/work
    # When memory ends, a command goes first (bashenv), then Claude Code, and never devpod-link.
    echo 300 > /proc/self/oom_score_adj
    export BASH_ENV=$HOME/.devpod/bashenv
    CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR=3 exec timeout -k 10 "$S" claude "$@"
  )
  echo $? > "$T.code.part"; mv "$T.code.part" "$T.code"
' bash "$@" < /dev/null > /dev/null 2>&1 &
