#!/usr/bin/env bash
# Release APK of the prebuilt example for one ABI ($ABI), debug-signed.
set -uo pipefail

mkdir -p "$OUT"
log="$OUT/gradle-$ABI.log"
cd "$EXAMPLE/android" || exit 1
echo "building $ABI (full log: $(basename "$log") in the artifact)"

if ! ./gradlew assembleRelease \
  "-PreactNativeArchitectures=$ABI" \
  '-Dorg.gradle.jvmargs=-Xmx6g -XX:MaxMetaspaceSize=1g' \
  --build-cache --parallel --console=plain \
  -x lintVitalAnalyzeRelease -x lintVitalReportRelease -x lintVitalRelease \
  >"$log" 2>&1; then
  {
    grep -E -A3 '(^e: |: error:|^error:|^ERROR:|error: resource)' "$log" | head -n 150
    sed -n '/\* What went wrong/,/\* Try:/p' "$log" | head -n 60
  } | sed -e "s|file://||g" -e "s|$GITHUB_WORKSPACE/||g" >"$OUT/errors.txt"
  [ -s "$OUT/errors.txt" ] || tail -n 80 "$log" >"$OUT/errors.txt"
  cat "$OUT/errors.txt"
  exit 1
fi
grep -E '^BUILD ' "$log"
cp app/build/outputs/apk/release/app-release.apk "$OUT/example-$ABI.apk"
ls -l "$OUT"
