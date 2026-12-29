cd /home/dev/.devpod/turns && [ -e "$1.started" ] || exit 1
t=$1
# It ends with the turn, or with its stdin: fleetd cannot end a process in here.
exec 3<&0
cat <&3 > /dev/null & gone=$!
exec 4< <(exec tail -n +1 -s 0.1 -f "$t.out"); out=$!
devpod-link mask --stream-json <&4 & mask=$!
exec 4<&-
flock "$t.lock" sh -c 'sleep 0.5; kill "$1"' sh "$out" > /dev/null 2>&1 & over=$!
wait -n "$gone" "$mask"
kill "$out" "$over" "$gone" 2>/dev/null
wait "$mask"
exit 0
