cd /home/dev/.devpod/turns 2>/dev/null || exit 0
[ -e "$1.pid" ] && [ ! -e "$1.code" ] || exit 0
s=$(cat "$1.pid")
pkill -INT -s "$s" -x claude
for _ in 1 2 3 4 5 6 7 8 9 10; do [ -e "$1.code" ] && exit 0; sleep 0.3; done
pkill -KILL -s "$s"
exit 0
