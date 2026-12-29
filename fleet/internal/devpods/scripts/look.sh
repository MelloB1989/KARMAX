cd /home/dev/.devpod/turns 2>/dev/null || { echo none; exit 0; }
t=$1
[ -e "$t.started" ] || { echo none; exit 0; }
if [ ! -e "$t.code" ]; then
  if ! flock -w "$3" "$t.lock" true; then echo running; exit 0; fi
  [ -e "$t.code" ] || { echo died; exit 0; }
fi
raw() {
  if grep -v '^{"type":"\(system\|assistant\|user\|stream_event\|rate_limit_event\)"' "$1.out" > "$1.end" 2>/dev/null; then
    tail -n 1 "$1.end" | head -c "$2"
  else head -c 2000 "$1.err"; fi
}
# Without its mask nothing of a turn leaves: a mask that fails is a failed look.
raw "$t" "$2" | devpod-link mask > "$t.masked"; r=$?
[ $r = 0 ] || [ $r = 3 ] || { echo "what the turn said could not be masked: $r" >&2; exit 1; }
echo "done $(cat "$t.code")"
cat "$t.masked"
