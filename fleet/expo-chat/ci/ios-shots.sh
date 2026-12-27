#!/usr/bin/env bash
# Installs the app on an iPhone simulator and keeps pictures and a video.
set -uo pipefail
. "$MODULE/ci/lib.sh"

shots="$OUT/shots"
mkdir -p "$shots"
failed=0

fail() {
  echo "::error::$1"
  echo "$1" >>"$OUT/errors.txt"
  exit 1
}

# The newest runtime the SDK can drive, and a current iPhone on it.
udid=$(xcrun simctl list devices available -j | python3 -c '
import json, re, sys
sdk = tuple(int(x) for x in sys.argv[1].split("."))[:2]
best = []
for runtime, devices in json.load(sys.stdin)["devices"].items():
    m = re.search(r"SimRuntime\.iOS-(\d+)-(\d+)", runtime)
    if not m:
        continue
    version = (int(m.group(1)), int(m.group(2)))
    if version[0] < 26 or version > sdk:
        continue
    for d in devices:
        if d["name"].startswith("iPhone"):
            rank = ["iPhone 17 Pro", "iPhone 17"]
            pref = len(rank) - rank.index(d["name"]) if d["name"] in rank else 0
            best.append((version, pref, d["name"], d["udid"]))
if best:
    b = max(best)
    print(b[3])
    print("simulator: %s, iOS %d.%d" % (b[2], *b[0]), file=sys.stderr)
' "$(xcrun --sdk iphonesimulator --show-sdk-version)")
[ -n "$udid" ] || fail "no iOS 26 iPhone simulator on this image"

xcrun simctl boot "$udid" || fail "the simulator did not boot"
xcrun simctl bootstatus "$udid" -b >/dev/null || fail "the simulator did not finish booting"

bundle=$(/usr/libexec/PlistBuddy -c 'Print CFBundleIdentifier' "$APP/Info.plist")
/usr/libexec/PlistBuddy -c 'Print CFBundleURLTypes' "$APP/Info.plist" 2>/dev/null | grep -q expochat ||
  fail 'the example has no URL scheme: set "scheme": "expochat" in its app config'

xcrun simctl install "$udid" "$APP" || fail "the app did not install"
# Without this the first openurl asks "Open in ...?" over the app.
xcrun simctl spawn "$udid" defaults write com.apple.launchservices.schemeapproval \
  "com.apple.CoreSimulator.CoreSimulatorBridge-->expochat" -string "$bundle"
xcrun simctl status_bar "$udid" override --time '9:41' --batteryState charged --batteryLevel 100

alive() { xcrun simctl spawn "$udid" launchctl list | grep -q "UIKitApplication:$bundle\["; }
stop() { xcrun simctl terminate "$udid" "$bundle" >/dev/null 2>&1; }
play() {
  stop
  xcrun simctl openurl "$udid" "$(url "$1" "$2")"
}
shot() {
  xcrun simctl io "$udid" screenshot "$shots/$1.png" >/dev/null 2>&1 || echo "no picture $1"
  if ! alive; then
    echo "::error::the app was not running for picture $1 (crash?)"
    echo "the app was not running for picture $1" >>"$OUT/errors.txt"
    failed=1
  fi
}
look_at() { # <scene> <look> <picture>
  play "$1" "$2"
  if [ "$1" = stream ]; then
    sleep 3
    shot "$3-mid"
    sleep $((SETTLE > 3 ? SETTLE - 3 : 0))
  else
    sleep "$SETTLE"
  fi
  shot "$3"
}

# The first launch on a new simulator is slow; do not photograph it.
play all light
sleep 10

for look in light dark; do
  xcrun simctl ui "$udid" appearance "$look"
  for scene in $SCENES; do look_at "$scene" "$look" "$scene-$look"; done
done

xcrun simctl ui "$udid" appearance light
xcrun simctl ui "$udid" content_size accessibility-large
for scene in $LARGE_SCENES; do look_at "$scene" light "large-$scene"; done
xcrun simctl ui "$udid" content_size large

stop
sleep 2
# Job control, or the background recorder inherits an ignored SIGINT and the
# video is never closed.
set -m
xcrun simctl io "$udid" recordVideo --codec=h264 --force "$OUT/script.mp4" 2>"$RUNNER_TEMP/record.log" &
recorder=$!
for _ in $(seq 1 30); do
  grep -q 'Recording started' "$RUNNER_TEMP/record.log" && break
  sleep 1
done
play all light
sleep "$VIDEO"
kill -INT "$recorder"
wait "$recorder"
set +m
[ -s "$OUT/script.mp4" ] && filmstrip "$OUT/script.mp4" "$OUT/filmstrip.png"

# What a crash left behind.
find "$HOME/Library/Logs/DiagnosticReports" -name '*.ips' -mmin -30 -exec cp {} "$OUT/" \; 2>/dev/null
if [ "$failed" = 1 ]; then
  xcrun simctl spawn "$udid" log show --last 10m --style compact \
    --predicate "process == \"$(basename "$APP" .app)\" AND (messageType == error OR messageType == fault)" \
    >"$OUT/device.log" 2>/dev/null
  grep -i -E 'fatal|exception|terminat' "$OUT/device.log" | tail -n 40 >>"$OUT/errors.txt"
fi
ls -l "$shots" "$OUT"
exit "$failed"
