#!/usr/bin/env bash
# Release build of the prebuilt example for the simulator, unsigned.
set -uo pipefail

mkdir -p "$OUT"
log="$OUT/xcodebuild.log"
cd "$EXAMPLE/ios" || exit 1
workspace=$(ls -d ./*.xcworkspace | head -n1)
scheme=$(basename "$workspace" .xcworkspace)
echo "building scheme $scheme (full log: xcodebuild.log in the artifact)"

if ! xcodebuild \
  -workspace "$workspace" -scheme "$scheme" -configuration Release \
  -sdk iphonesimulator -destination 'generic/platform=iOS Simulator' \
  -derivedDataPath "$RUNNER_TEMP/derived" \
  ARCHS=arm64 ONLY_ACTIVE_ARCH=NO \
  CODE_SIGNING_ALLOWED=NO COMPILER_INDEX_STORE_ENABLE=NO \
  >"$log" 2>&1; then
  {
    grep -E -A3 '(: (fatal )?error:|^error:|^ld: |Undefined symbols|clang: error)' "$log" | head -n 150
    sed -n '/The following build commands failed/,$p' "$log" | head -n 30
  } | sed "s|$GITHUB_WORKSPACE/||g" >"$OUT/errors.txt"
  [ -s "$OUT/errors.txt" ] || tail -n 80 "$log" >"$OUT/errors.txt"
  cat "$OUT/errors.txt"
  exit 1
fi
tail -n 3 "$log"

app=$(ls -d "$RUNNER_TEMP"/derived/Build/Products/Release-iphonesimulator/*.app | head -n1)
echo "APP=$app" >>"$GITHUB_ENV"
