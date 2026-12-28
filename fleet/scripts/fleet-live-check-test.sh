#!/usr/bin/env bash
# Tests fleet-live-check.sh against fake fleetctl, docker, claude, tmux and curl on PATH:
# all PASS, an unhealthy engine with the base URL still set, a stopped build host with and
# without wake, a lead with caveman on, a recreate pending, too little memory, and --json.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
# Temp dirs are left behind: set FLEET_TEST_TMP (or TMPDIR) to where that is fine.
t=$(mktemp -d "${FLEET_TEST_TMP:-${TMPDIR:-/tmp}}/fleet-live-check-test.XXXXXX")
mkdir "$t/bin"

cat >"$t/fleet.yaml" <<EOF
home: /home/op
state_dir: $t/state   # long enough for the hashed /tmp link dir, or not: both reach the fake
listen: 127.0.0.1:7878
slots: 2
hosts:
  mac:
    exec: [docker]
  runner-1:
    link: ssh
    code: mirror
    ssh:
      target: fleet@192.0.2.40
orchestrator:
  host: mac
  native: true
agents:
  agent-01: {host: runner-1, token_env: CLAUDE_TOKEN_AGENT_01, memory: 4g}
  agent-02:
    host: runner-1
    token_env: CLAUDE_TOKEN_AGENT_02
    container: fleet-agent-02
    slots: 3
build_hosts:
  build-1:
    exec: [docker, --context, build-1]
    wake: [fleet-gcp, start, build-1]
  build-2:
    exec:
      - docker
      - --context
      - build-2
EOF

cat >"$t/bin/fleetctl" <<'FAKE'
#!/usr/bin/env bash
echo "fleetctl $*" >>"$FAKE_LOG"
case $1 in
  status) echo '{"agents":[{"agent":"agent-01"}],"warnings":["leads run as fleetd'"'"'s user: set leads.user"]}' ;;
  ls) echo '{"agents":[{"agent":"agent-01","slot":1},{"agent":"agent-01:2","slot":2},{"agent":"agent-02","slot":1},{"agent":"agent-02:2","slot":2},{"agent":"agent-02:3","slot":3}]}' ;;
  up)
    echo "warning: something minor" >&2
    if [ "${FAKE_RECREATE:-}" = 1 ]; then echo "  runner-1: agent-01 will be RECREATED — image changed (karmax-fleet:2)"; else echo "  runner-1: nothing to recreate"; fi
    echo "dry run: nothing was recreated" ;;
  sessions) echo '{"sessions":[{"name":"main"},{"name":"lead-p1"}]}' ;;
  events)
    if [ "${FAKE_DOWN_EVENT:-}" = 1 ]; then echo '[{"agent":"agent-02","kind":"engine.down"},{"agent":"agent-01","kind":"session.start"}]'; else echo '[]'; fi ;;
  *) echo "unexpected: $*" >&2; exit 9 ;;
esac
FAKE

cat >"$t/bin/docker" <<'FAKE'
#!/usr/bin/env bash
echo "docker $*" >>"$FAKE_LOG"
host=local
case $1 in
  --context) host=$2; shift 2 ;;
  -H) host=runner; shift 2 ;;
esac
case $1 in
  version)
    case " ${FAKE_STOPPED:-} " in *" $host "*) echo "Cannot connect to the Docker daemon" >&2; exit 1 ;; esac
    echo 27.3.1 ;;
  inspect)
    mem=4294967296
    [ "$4" != agent-01 ] || mem=${FAKE_MEM_01:-$mem}
    echo "true $mem" ;;
  exec)
    ctr=$2; shift 2
    case $1 in
      fleetctl)
        if [ "${FAKE_ENGINE:-up}" = down ] && [ "$ctr" = agent-01 ]; then
          printf 'engine   down: engine at 127.0.0.1:8787 is not healthy (HTTP 503) (127.0.0.1:8787)\nversion  caveman v5.1.0\n'; exit 1
        fi
        printf 'engine   up (127.0.0.1:8787)\nversion  caveman v5.1.0\nhome     /work/.caveman\n' ;;
      stat) echo 700 ;;
      test) exit 0 ;;
      claude) shift; exec claude "$@" ;;
      sh)
        case "$4" in
          live-check-off) exit 1 ;;
          live-check-env)
            [ "$5" != main-3 ] || [ "$ctr" = fleet-agent-02 ] || exit 3
            printf 'HOME=/home/op\nANTHROPIC_BASE_URL=http://127.0.0.1:8787\n' | grep '^ANTHROPIC_BASE_URL=' ;;
          live-check-voice) printf '%s' "${FAKE_SLOT_VOICE:-}" ;;
          live-check-settings) echo '{"env":{"CAVEMAN_DEFAULT_MODE":"'"${FAKE_MODE:-megacave}"'","CLAUDE_CODE_OAUTH_TOKEN":"secret-oauth-value"}}' ;;
          *) echo "unexpected sh: $*" >&2; exit 9 ;;
        esac ;;
      *) echo "unexpected exec: $*" >&2; exit 9 ;;
    esac ;;
  *) echo "unexpected docker: $*" >&2; exit 9 ;;
esac
FAKE

cat >"$t/bin/claude" <<'FAKE'
#!/usr/bin/env bash
[ "$*" = "plugin list" ] || { echo "unexpected claude: $*" >&2; exit 9; }
printf 'Installed plugins:\n\n  ❯ fleet-lsp@fleet-tools\n    Status: ✔ enabled\n  ❯ caveman@fleet-tools\n    Status: ✔ enabled\n'
FAKE

cat >"$t/bin/tmux" <<'FAKE'
#!/usr/bin/env bash
[ "$*" = "-L fleet-desk list-panes -t =lead-p1: -F #{pane_pid}" ] || { echo "unexpected tmux: $*" >&2; exit 9; }
echo 4242
FAKE

cat >"$t/bin/curl" <<'FAKE'
#!/usr/bin/env bash
case "$*" in *http://127.0.0.1:7878/healthz*) echo '{"version":"1.4.0","uptime_s":60}' ;; *) exit 7 ;; esac
FAKE
chmod +x "$t/bin/"*

cat >"$t/bin/ps" <<'FAKE'
#!/usr/bin/env bash
# the pane's shell 4242 runs the lead's claude 4243; 5000 is someone else's claude
argv="claude --model opus"
case "$*" in
  "-A -o pid= -o ppid= -o comm=")
    printf ' 4242     1 -zsh\n 5000     1 claude\n'
    [ "${FAKE_NO_CLAUDE:-}" = 1 ] || printf ' 4243  4242 /home/op/.local/bin/claude\n' ;;
  "-ww -o command= -p 4243") echo "$argv" ;;
  "-E -ww -o command= -p 4243") echo "$argv ${FAKE_PS_ENV-HOME=/home/op TERM_PROGRAM=a b CAVEMAN_DEFAULT_MODE=off FLEET_TOKEN=}" ;;
  *) echo "unexpected ps: $*" >&2; exit 9 ;;
esac
FAKE
chmod +x "$t/bin/"*

# a fake /proc for the lead's claude, caveman off or on; the pane's shell has the wrong values
mkdir -p "$t/proc-ok/4242" "$t/proc-ok/4243" "$t/proc-on/4243" "$t/proc-mac"
printf 'ANTHROPIC_BASE_URL=http://192.0.2.1\0' >"$t/proc-ok/4242/environ"
printf 'HOME=/home/op\0CAVEMAN_DEFAULT_MODE=off\0FLEET_TOKEN=\0NOTE=export ANTHROPIC_BASE_URL=x\0' >"$t/proc-ok/4243/environ"
printf 'HOME=/home/op\0CAVEMAN_DEFAULT_MODE=megacave\0ANTHROPIC_BASE_URL=http://127.0.0.1:8787\0' >"$t/proc-on/4243/environ"

export PATH="$t/bin:$PATH" FAKE_LOG="$t/log" FLEET_CONFIG="$t/fleet.yaml" FLEET_LIVE_PROC="$t/proc-ok"
unset FLEETD_URL
fails=0
has() { grep -Fq -- "$3" <<<"$2" || { echo "FAIL $1: no '$3' in:"; printf '    %s\n' "${2//$'\n'/$'\n    '}"; fails=$((fails + 1)); return; }; echo "ok   $1: $3"; }
lacks() { ! grep -Fq -- "$3" <<<"$2" || { echo "FAIL $1: has '$3'"; fails=$((fails + 1)); return; }; echo "ok   $1: no $3"; }
rc_is() { [ "$2" = "$3" ] || { echo "FAIL $1: exit $2, want $3"; fails=$((fails + 1)); return; }; echo "ok   $1: exit $3"; }
lc() { "$here/fleet-live-check.sh" "$@" 2>&1; }

out=$(lc); rc=$?
rc_is pass "$rc" 0
has pass "$out" "PASS  fleetd                       answers; version 1.4.0"
has pass "$out" "WARN  fleetd warning               leads run as fleetd's user"
has pass "$out" "PASS  engine agent-01              up (127.0.0.1:8787), /work/.caveman 0700"
has pass "$out" "PASS  pane agent-01/main           ANTHROPIC_BASE_URL=http://127.0.0.1:8787"
has pass "$out" "PASS  pane agent-01/main-2         ANTHROPIC_BASE_URL=http://127.0.0.1:8787"
has pass "$out" "PASS  pane agent-02/main-3"
has pass "$out" "PASS  caveman agent-01             plugin, megacave skill, CAVEMAN_DEFAULT_MODE=megacave"
has pass "$out" "PASS  slots agent-01               2 of 2 in fleetctl ls"
has pass "$out" "PASS  slots agent-02               3 of 3 in fleetctl ls"
has pass "$out" "PASS  memory agent-01              4096 MiB for 2 slots"
has pass "$out" "PASS  plan runner-1                nothing to recreate"
has pass "$out" "PASS  build host build-1           answers; docker 27.3.1"
has pass "$out" "PASS  build host build-2           answers; docker 27.3.1"
has pass "$out" "PASS  lead lead-p1                 CAVEMAN_DEFAULT_MODE=off, no ANTHROPIC_BASE_URL"
has pass "$out" "PASS  engine.down events           none in the last 2h"
has pass "$out" "summary: 19 pass, 0 fail, 1 warn, 0 skip"
lacks pass "$out" "FAIL"
lacks pass "$out" "secret-oauth-value"
lacks pass "$out" "HOME=/home/op"
log=$(cat "$t/log")
has pass-args "$log" "docker -H unix://"
has pass-args "$log" "/docker.sock exec fleet-agent-02 fleetctl engine status --home /work/.caveman --listen 127.0.0.1:8787"
has pass-args "$log" "docker --context build-2 version"
has pass-args "$log" "fleetctl up --plan runner-1"
has pass-args "$log" "fleetctl events --since 2h --json"
lacks pass-args "$log" "fleetctl up --plan mac"
lacks pass-args "$log" "docker exec"

out=$(FAKE_ENGINE=down lc); rc=$?
rc_is engine-down "$rc" 1
has engine-down "$out" "FAIL  engine agent-01              down: engine at 127.0.0.1:8787 is not healthy (HTTP 503)"
has engine-down "$out" "FAIL  pane agent-01/main           ANTHROPIC_BASE_URL=http://127.0.0.1:8787 while the engine is down or off"
has engine-down "$out" "PASS  engine agent-02"

out=$(FAKE_STOPPED=build-1 lc); rc=$?
rc_is stopped-wake "$rc" 0
has stopped-wake "$out" "SKIP  build host build-1           stopped; fleetd wakes it with: fleet-gcp start build-1"

out=$(FAKE_STOPPED=build-2 lc); rc=$?
rc_is stopped-nowake "$rc" 1
has stopped-nowake "$out" "FAIL  build host build-2           does not answer and has no wake"

out=$(FLEET_LIVE_PROC="$t/proc-on" lc); rc=$?
rc_is lead-caveman "$rc" 1
has lead-caveman "$out" "FAIL  lead lead-p1                 CAVEMAN_DEFAULT_MODE=megacave, ANTHROPIC_BASE_URL=http://127.0.0.1:8787; want"

# leads.shared_user accepted: INFO, not WARN, whether or not fleetd still warns
{ cat "$t/fleet.yaml"; printf 'leads:\n  shared_user: accepted   # known\n'; } >"$t/fleet-ack.yaml"
out=$(FLEET_CONFIG="$t/fleet-ack.yaml" lc); rc=$?
rc_is shared-user "$rc" 0
has shared-user "$out" "INFO  leads user                   leads run as fleetd's user (accepted in fleet.yaml: leads.shared_user)"
has shared-user "$out" "summary: 19 pass, 0 fail, 0 warn, 0 skip"
lacks shared-user "$out" "WARN"

# macOS: no /proc, so ps -E, whose argv is not the environment
out=$(FLEET_LIVE_PROC="$t/proc-mac" lc); rc=$?
rc_is mac "$rc" 0
has mac "$out" "PASS  lead lead-p1                 CAVEMAN_DEFAULT_MODE=off, no ANTHROPIC_BASE_URL"

out=$(FLEET_LIVE_PROC="$t/proc-mac" FAKE_PS_ENV="CAVEMAN_DEFAULT_MODE=off ANTHROPIC_BASE_URL=" lc); rc=$?
rc_is mac-base-url "$rc" 1
has mac-base-url "$out" "FAIL  lead lead-p1                 CAVEMAN_DEFAULT_MODE=off, ANTHROPIC_BASE_URL=; want"

out=$(FLEET_LIVE_PROC="$t/proc-mac" FAKE_PS_ENV="CAVEMAN_DEFAULT_MODE=offline" lc); rc=$?
rc_is mac-exact "$rc" 1
has mac-exact "$out" "FAIL  lead lead-p1                 CAVEMAN_DEFAULT_MODE=offline; want"

# the voice in fleet.yaml: for the fleet, for one agent, and while it is being switched
sed 's/^home:/voice: english  # for all\nhome:/' "$t/fleet.yaml" >"$t/english.yaml"
sed 's/memory: 4g}/memory: 4g, voice: english}/' "$t/fleet.yaml" >"$t/one.yaml"
out=$(FLEET_CONFIG="$t/english.yaml" FAKE_MODE=caveman lc); rc=$?
rc_is english "$rc" 0
has english "$out" "PASS  caveman agent-01             plugin, caveman skill, CAVEMAN_DEFAULT_MODE=caveman (voice: english)"
has english "$out" "PASS  caveman agent-02             plugin, caveman skill, CAVEMAN_DEFAULT_MODE=caveman (voice: english)"
out=$(FLEET_CONFIG="$t/one.yaml" lc); rc=$?
rc_is english-waits "$rc" 0
has english-waits "$out" "WARN  caveman agent-01             CAVEMAN_DEFAULT_MODE=megacave, want caveman (voice: english): its next new session switches it"
has english-waits "$out" "PASS  caveman agent-02             plugin, megacave skill, CAVEMAN_DEFAULT_MODE=megacave"
out=$(FAKE_MODE=caveman FAKE_SLOT_VOICE=english lc); rc=$?
rc_is way-back "$rc" 0
has way-back "$out" "WARN  caveman agent-01             CAVEMAN_DEFAULT_MODE=caveman, want megacave (voice: megacave): its next new session switches it"
out=$(FAKE_MODE=off lc); rc=$?
rc_is mode-off "$rc" 1
has mode-off "$out" "FAIL  caveman agent-01             settings env CAVEMAN_DEFAULT_MODE=off, want megacave"

out=$(FAKE_NO_CLAUDE=1 lc); rc=$?
rc_is no-claude "$rc" 0
has no-claude "$out" "WARN  lead lead-p1                 no claude process under its pane"

out=$(FAKE_RECREATE=1 lc); rc=$?
rc_is recreate "$rc" 1
has recreate "$out" "FAIL  plan runner-1                runner-1: agent-01 will be RECREATED — image changed"

out=$(FAKE_MEM_01=2147483648 lc); rc=$?
rc_is memory "$rc" 0
has memory "$out" "WARN  memory agent-01              2048 MiB is under 2 slots × 1.25 GiB (2560 MiB)"
has memory "$out" "summary: 18 pass, 0 fail, 2 warn, 0 skip"

out=$(FAKE_DOWN_EVENT=1 lc --since 6h); rc=$?
rc_is events "$rc" 1
has events "$out" "FAIL  engine.down events           in the last 6h: agent-02"

: >"$t/log"
out=$(lc --host build-1); rc=$?
rc_is only-host "$rc" 0
has only-host "$out" "build host build-1"
lacks only-host "$out" "build host build-2"
lacks only-host "$out" "engine agent-01"
lacks only-host "$(cat "$t/log")" "up --plan"

out=$(FAKE_RECREATE=1 "$here/fleet-live-check.sh" --json 2>&1); rc=$?
rc_is json "$rc" 1
has json "$(jq -r '"\(.fail) fail, \(.pass) pass"' <<<"$out")" "1 fail, 18 pass"
has json "$(jq -r '.checks[] | select(.status == "FAIL") | .check' <<<"$out")" "plan runner-1"

printf 'desk: {enabled: false}\n' >>"$t/fleet.yaml"
out=$(lc); rc=$?
rc_is desk-off "$rc" 0
has desk-off "$out" "SKIP  leads                        the desk is off (desk.enabled: false)"

out=$(lc --since soon); rc=$?
rc_is bad-since "$rc" 2

if [ "$fails" -ne 0 ]; then echo "$fails failed"; exit 1; fi
echo "all passed"
