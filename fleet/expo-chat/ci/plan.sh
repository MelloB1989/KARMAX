#!/usr/bin/env bash
# Says which platforms to build: plan.sh <branch>. A branch ending in -ios or
# -android builds only that one; nothing is built before the example exists.
set -euo pipefail

branch=$1
ios=true
android=true
case "$branch" in
  *-ios) android=false ;;
  *-android) ios=false ;;
esac
if [ ! -f "${EXAMPLE:-fleet/expo-chat/example}/package.json" ]; then
  echo "no example app yet: nothing to build" >&2
  ios=false
  android=false
fi
echo "ios=$ios"
echo "android=$android"
