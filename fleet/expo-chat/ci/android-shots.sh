#!/usr/bin/env bash
# Installs the APK on the running emulator and keeps pictures and a video.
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

apk="$OUT/example-$ABI.apk"
aapt=$(ls "$ANDROID_HOME"/build-tools/*/aapt2 | sort -V | tail -n1)
package=$("$aapt" dump packagename "$apk")

adb install -r "$apk" || fail "the app did not install"
# A slow emulator raises "isn't responding" dialogs of its own over the pictures.
adb shell settings put global hide_error_dialogs 1
adb shell settings put secure immersive_mode_confirmations confirmed
adb shell settings put global sysui_demo_allowed 1
adb shell am broadcast -a com.android.systemui.demo -e command clock -e hhmm 0941 >/dev/null
adb shell am broadcast -a com.android.systemui.demo -e command notifications -e visible false >/dev/null
adb logcat -c

stop() { adb shell am force-stop "$package"; }
play() {
  stop
  # The quotes are for the shell on the device: the URL holds an "&".
  adb shell "am start -a android.intent.action.VIEW -d '$(url "$1" "$2")' $package" >"$RUNNER_TEMP/am.log" 2>&1
  if grep -q '^Error' "$RUNNER_TEMP/am.log"; then
    cat "$RUNNER_TEMP/am.log"
    fail 'the deep link did not open the app: set "scheme": "expochat" in its app config'
  fi
}
shot() {
  adb exec-out screencap -p >"$shots/$1.png"
  if [ -z "$(adb shell pidof "$package")" ]; then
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

play all light
sleep 10

for look in light dark; do
  if [ "$look" = dark ]; then night=yes; else night=no; fi
  adb shell cmd uimode night "$night" >/dev/null
  for scene in $SCENES; do look_at "$scene" "$look" "$scene-$look"; done
done

adb shell cmd uimode night no >/dev/null
adb shell settings put system font_scale 2.0
for scene in $LARGE_SCENES; do look_at "$scene" light "large-$scene"; done
adb shell settings put system font_scale 1.0

stop
sleep 2
adb shell screenrecord --time-limit $((VIDEO + 2)) --bit-rate 6000000 /sdcard/script.mp4 &
recorder=$!
sleep 1
play all light
wait "$recorder"
adb pull /sdcard/script.mp4 "$OUT/script.mp4" >/dev/null && filmstrip "$OUT/script.mp4" "$OUT/filmstrip.png"

adb logcat -d >"$OUT/logcat.txt"
if [ "$failed" = 1 ]; then
  grep -E -A20 'FATAL EXCEPTION|Fatal signal' "$OUT/logcat.txt" | head -n 80 | tee -a "$OUT/errors.txt"
fi
ls -l "$shots" "$OUT"
exit "$failed"
