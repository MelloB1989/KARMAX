cd /home/dev/.devpod/turns 2>/dev/null || exit 0
[ -e "$1.pid" ] && [ ! -e "$1.code" ] || exit 0
s=$(cat "$1.pid")
ended() { for _ in 1 2 3 4 5 6 7 8 9 10; do [ ! -e "$1.code" ] || exit 0; sleep 0.3; done; }
# First so that Claude Code writes its session; then all of the turn but the shell that says how it ended.
pkill -INT -s "$s" -x claude
ended "$1"
for p in $(pgrep -s "$s"); do [ "$p" = "$s" ] || kill -KILL "$p"; done
ended "$1"
pkill -KILL -s "$s"
exit 0
