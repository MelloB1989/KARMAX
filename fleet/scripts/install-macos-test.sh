#!/usr/bin/env bash
# Tests install-macos's docker compose step: fakes for uname, file, curl, shasum, plutil, dscl and
# launchctl stand in for macOS; HOME is a temp dir, so nothing real is touched.
# shellcheck disable=SC2016
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
mkdir -p "$t/bin" "$t/home/.local/bin" "$t/dist/macos"
fake() { printf '#!/bin/sh\n%s\n' "$2" >"$t/bin/$1"; chmod +x "$t/bin/$1"; }
fake uname 'case $1 in -s) echo Darwin ;; -m) echo "${FAKE_ARCH:-x86_64}" ;; esac'
fake file 'echo "Mach-O 64-bit executable ${FAKE_ARCH:-x86_64}"'
fake curl 'while [ $# -gt 0 ]; do case $1 in -o) out=$2; shift ;; http*) echo "$1" >>"$FAKE_LOG" ;; esac; shift; done; echo 5.8.0 >"$out"'
fake shasum 'echo "${FAKE_SHA:-5c41cd573c549dc66abb03c5b29d6d4dfaae206b2e79848d1c32482bb2a3b416}  $3"'
fake plutil 'exit 0'
fake dscl 'echo "UserShell: /bin/zsh"'
fake launchctl 'exit 0'
# the docker CLI finds a compose plugin only in the user's plugin directory
fake docker 'p=$HOME/.docker/cli-plugins/docker-compose; [ "$1 $2" = "compose version" ] && [ -f "$p" ] && cat "$p" || exit 1'
cp "$t/bin/docker" "$t/home/.local/bin/docker"
: >"$t/fleetd"; : >"$t/fleetctl"; : >"$t/dist/macos/dev.fleet.fleetd.plist"
export HOME=$t/home FAKE_LOG=$t/log PATH="$t/bin:$PATH"
fails=0
run() { "$here/install-macos" --fleetd "$t/fleetd" --fleetctl "$t/fleetctl" --plist "$t/dist/macos/dev.fleet.fleetd.plist" --no-docker --no-tmux --no-claude "$@" 2>&1; }
check() { # check DESC COND…
  local d=$1; shift
  if "$@"; then echo "ok   $d"; else echo "FAIL $d"; fails=$((fails + 1)); fi
}
plugin=$HOME/.docker/cli-plugins/docker-compose
newer() { [ "$(cat "$plugin")" = "$1" ]; }

out=$(run); rc=$?
check "installs when missing" test $rc = 0 -a -x "$plugin"
check "x86_64 asset" grep -q 'releases/download/v5.8.0/docker-compose-darwin-x86_64$' "$t/log"

: >"$t/log"; out=$(run)
check "current one is left alone" test ! -s "$t/log"
check "says so" grep -q 'present' <<<"$out"

echo 6.0.1 >"$plugin"; : >"$t/log"; run >/dev/null
check "a newer one is never overwritten" newer 6.0.1
check "and not downloaded" test ! -s "$t/log"

echo 2.20.0 >"$plugin"; run >/dev/null
check "an older one is replaced" newer 5.8.0

rm "$plugin"; out=$(run --no-compose)
check "--no-compose" test ! -e "$plugin"

out=$(FAKE_SHA=0000 run); rc=$?
check "a bad checksum fails" test $rc != 0
check "and installs nothing" test ! -e "$plugin"

out=$(FAKE_ARCH=arm64 run); : >/dev/null
check "arm64 asset" grep -q 'docker-compose-darwin-aarch64$' "$t/log"
check "aarch64 checksum is its own" grep -q 'SHA-256' <<<"$out"

if [ $fails = 0 ]; then echo "all passed"; else echo "$fails failed"; exit 1; fi
