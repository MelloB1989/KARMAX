#!/usr/bin/env bash
# Tests fleet-smoke.sh against a fake fleetctl on PATH: a pass, a down agent, a task timeout, and --dry-run.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
mkdir "$t/bin"
cat >"$t/bin/fleetctl" <<'FAKE'
#!/usr/bin/env bash
echo "$*" >>"$FAKE_LOG"
case $1 in
  ls)
    st=standby; [ "${FAKE_MODE:-}" = down ] && st=down
    printf '{"agents":[{"agent":"agent-01","host":"runner-1","state":"standby","models":["sonnet","haiku"]},{"agent":"agent-02","host":"runner-1","state":"%s","models":["sonnet"]}]}\n' "$st" ;;
  jobs) echo '{"hosts":[{"name":"build-1","reachable":true,"jobs":0}],"jobs":[]}' ;;
  run) echo "{\"task\":\"T1\",\"agent\":\"${FAKE_AGENT:-agent-01}\",\"why\":\"free\"}" ;;
  wait)
    if [ "${FAKE_MODE:-}" = timeout ]; then echo '{"reason":"timeout"}'; exit 4; fi
    echo '{"reason":"message","message":{"kind":"report","text":"pushed smoke"}}' ;;
  result)
    # like fleetd: commits are listed only once done --branch has recorded the branch
    if grep -q '^done .*--branch fleet/' "$FAKE_LOG"; then echo '{"state":"closed","ahead":1,"commits":["abc"]}'; else echo '{"state":"open","ahead":0}'; fi ;;
  diff) printf ' SMOKE.md  +1 -0  added\n 1 files, +1 -0\n\nsnapshots:\n  1  Jan 01 10:00  1 files  +1 -0\n' ;;
  done) echo ok ;;
  *) echo "unexpected: $*" >&2; exit 9 ;;
esac
FAKE
chmod +x "$t/bin/fleetctl"
# a canonical repo with the smoke branch, found by git ls-remote
git init -q "$t/canon"
git -C "$t/canon" -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m init
export PATH="$t/bin:$PATH" FAKE_LOG="$t/log" FLEET_TOKEN=secret-token-value
fails=0
has() { grep -Fq -- "$3" <<<"$2" || { echo "FAIL $1: no '$3' in:"; printf '    %s\n' "${2//$'\n'/$'\n    '}"; fails=$((fails + 1)); return; }; echo "ok   $1: $3"; }
lacks() { ! grep -Fq -- "$3" <<<"$2" || { echo "FAIL $1: has '$3'"; fails=$((fails + 1)); return; }; echo "ok   $1: no $3"; }
rc_is() { [ "$2" = "$3" ] || { echo "FAIL $1: exit $2, want $3"; fails=$((fails + 1)); return; }; echo "ok   $1: exit $3"; }

# a fake git answers ls-remote, so the test needs no real remote
cat >"$t/bin/git" <<'GIT'
#!/usr/bin/env bash
[ "$1" = ls-remote ] && exit "${FAKE_LSREMOTE:-0}"
exec /usr/bin/git "$@"
GIT
chmod +x "$t/bin/git"

out=$(FAKE_MODE=pass "$here/fleet-smoke.sh" --repo example-repo --canonical "$t/canon" 2>&1); rc=$?
rc_is pass "$rc" 0
has pass "$out" "SMOKE OK"
has pass "$out" "agent-01"
has pass "$out" "branch arrived"
has pass "$out" "1 commit(s) ahead on fleet/agent-01/smoke-"
has pass-args "$(cat "$t/log")" "diff T1 --stat"
has pass "$out" "build host build-1"
has pass "$out" "push origin --delete fleet/agent-01/smoke-"
lacks pass "$out" "FAIL"
lacks pass "$out" "secret-token-value"
has pass-args "$(cat "$t/log")" "run --repo example-repo --json --model haiku"
has pass-args "$(cat "$t/log")" "wait --task T1 --timeout 15m --json"
has pass-args "$(cat "$t/log")" "done --task T1 --branch fleet/agent-01/smoke-"

out=$(FAKE_MODE=pass FAKE_AGENT=agent-03:2 "$here/fleet-smoke.sh" --repo example-repo --canonical "$t/canon" 2>&1); rc=$?
rc_is slot "$rc" 0
has slot "$out" "ahead on fleet/agent-03/smoke-"
lacks slot "$out" "agent-03:2/"
has slot "$(cat "$t/log")" "fleet/agent-03/smoke-"
has slot "$(cat "$t/log")" "the agent name without any :slot suffix"

out=$(FAKE_MODE=down "$here/fleet-smoke.sh" --repo example-repo 2>&1); rc=$?
rc_is down "$rc" 1
has down "$out" "SMOKE FAILED"
has down "$out" "agent agent-02"
has down "$out" "phase down on runner-1"

out=$(FAKE_MODE="timeout" "$here/fleet-smoke.sh" --repo example-repo --timeout 1m 2>&1); rc=$?
rc_is timeout "$rc" 1
has timeout "$out" "no report in 1m"
has timeout "$out" "SMOKE FAILED"

out=$(FAKE_MODE=pass FAKE_LSREMOTE=2 "$here/fleet-smoke.sh" --repo example-repo --canonical "$t/canon" 2>&1); rc=$?
rc_is missing-branch "$rc" 1
has missing-branch "$out" "not found on the canonical repo"

: >"$t/log"
out=$("$here/fleet-smoke.sh" --repo example-repo --dry-run --project plan.yaml 2>&1); rc=$?
rc_is dry "$rc" 0
has dry "$out" "+ fleetctl run --repo example-repo"
has dry "$out" "+ fleetctl project add smoke-"
lacks dry "$out" "secret-token-value"
if [ -s "$t/log" ]; then echo "FAIL dry: fleetctl ran"; fails=$((fails + 1)); else echo "ok   dry: fleetctl never ran"; fi

out=$("$here/fleet-smoke.sh" 2>&1); rc=$?
rc_is norepo "$rc" 2
has norepo "$out" "--repo is required"

if [ "$fails" -ne 0 ]; then echo "$fails failed"; exit 1; fi
echo "all passed"
