#!/bin/sh
# run.sh — drive the devpods attacker (PLAN.md) against a joined system.
#
# It only wires the environment the Go suite reads (harness_test.go) and runs
# `go test -race`. Bring the victim/attacker containers up with the real pod and
# broker code first (fleetctl devpods / P1 starter); this script does not create
# them, so nothing here is specific to a half-built tree.
#
# Usage:
#   DEVPODS_VICTIM=... DEVPODS_SAME=... ... ./run.sh            # all attempts, expect CLOSED
#   ./run.sh --noguard K10-core                                 # control: victim started guard-off,
#                                                               # that one attempt must now SUCCEED
#   ./run.sh --run TestLeakHunt                                 # one group
#
# Required for a full run (empty ones make their attempts skip, which is fine):
#   DEVPODS_SECRET        the made-up token planted inside the victim (hunt target)
#   DEVPODS_VICTIM        victim devpod container (the owner's)
#   DEVPODS_SAME          a second devpod of the SAME person
#   DEVPODS_OTHER         a devpod of a DIFFERENT person
#   DEVPODS_AGENT         a fleet agent container on the same docker host
#   DEVPODS_FLEETD_URL    fleetd base url
#   DEVPODS_TOK_OWNER / _OTHER / _ADMIN   bearer tokens
#   DEVPODS_VICTIM_CHAT / _OTHER_CHAT     chat ids
#   DEVPODS_DATADIR       fleetd data dir on the host (ledger/WAL/logs)
#   DEVPODS_IMAGE         devpod image name:tag
# Optional, per attempt (see PLAN.md): DEVPODS_LINK_SOCK, DEVPODS_CHAT_USER,
#   DEVPODS_PRIV_URL, DEVPODS_PEER_URL, DEVPODS_REDIR_URL, DEVPODS_ASK_ID,
#   DEVPODS_LATE_ASK, DEVPODS_STALE_ASK, DEVPODS_BACKUP, DEVPODS_SINKS,
#   DEVPODS_HOST_SCAN, DEVPODS_FLEETD_KILLED
set -eu
RUN='Test'
while [ $# -gt 0 ]; do
  case "$1" in
    --noguard) DEVPODS_ATTACK_NOGUARD="$2"; export DEVPODS_ATTACK_NOGUARD; shift 2 ;;
    --run)     RUN="$2"; shift 2 ;;
    *) echo "unknown arg: $1" >&2; exit 2 ;;
  esac
done
export DEVPODS_ATTACK=1
: "${DEVPODS_SECRET:?set DEVPODS_SECRET to the planted made-up token}"
cd "$(dirname "$0")/../../.."       # the fleet module root
exec go test -race -count=1 -v -run "$RUN" ./internal/devpods/attack/
