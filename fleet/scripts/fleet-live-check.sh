#!/usr/bin/env bash
# Live check of a deployed fleet, run on fleetd's host as the operator: fleetd,
# each agent's engine, slot panes, caveman, slots and memory, pending
# recreates, build hosts, leads and engine.down events. Read-only: it changes
# nothing and starts nothing. One PASS/FAIL/WARN/SKIP/INFO line per check, then a
# summary; exits 1 on any FAIL. Works on macOS bash 3.2 and Linux bash 5.
set -uo pipefail

usage() {
  cat <<'EOF'
usage: fleet-live-check.sh [--host H] [--since 2h] [--json]

  --host H    check only this runner host (and skip the build hosts not named H)
  --since D   how far back to look for engine.down events (default 2h)
  --json      print the checks as one JSON object instead of lines

It reads fleet.yaml ($FLEET_CONFIG, else ~/.karmax/fleet/fleet.yaml) for each
host's docker exec (an ssh-linked host: its link's docker socket), the agents'
containers and slots, the build hosts and their wake, and the desk.
EOF
}

only="" since="2h" asjson=0
while [ $# -gt 0 ]; do
  case $1 in
    --host) only=${2:?--host needs a value}; shift 2 ;;
    --since) since=${2:?--since needs a value}; shift 2 ;;
    --json) asjson=1; shift ;;
    -h | --help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done
case $since in *[0-9][smhd] | *[0-9]) ;; *) echo "--since $since: want a duration like 30m or 2h" >&2; exit 2 ;; esac
command -v jq >/dev/null || { echo "jq is required" >&2; exit 2; }
command -v fleetctl >/dev/null || { echo "fleetctl is not on PATH" >&2; exit 2; }
cfg=${FLEET_CONFIG:-$HOME/.karmax/fleet/fleet.yaml}
[ -r "$cfg" ] || { echo "no fleet.yaml at $cfg (set FLEET_CONFIG); run this on fleetd's host" >&2; exit 2; }

engine_url=http://127.0.0.1:8787
skills=/opt/fleet/plugins/fleet-tools/caveman/skills
slot_mib=1280 # 1.25 GiB a slot
proc=${FLEET_LIVE_PROC:-/proc}

rows="" npass=0 nfail=0 nwarn=0 nskip=0
row() { # row STATUS CHECK DETAIL
  rows=$rows$(printf '%s\t%s\t%s' "$1" "$2" "$3")$'\n'
  case $1 in PASS) npass=$((npass + 1)) ;; FAIL) nfail=$((nfail + 1)) ;; WARN) nwarn=$((nwarn + 1)) ;; SKIP) nskip=$((nskip + 1)) ;; esac
  [ "$asjson" = 1 ] || printf '%-4s  %-28s %s\n' "$1" "$2" "$3"
}

# --- fleet.yaml: just the keys this script needs, block style at the top level ---

# yblock SECTION [CHILD] prints what is under a top-level key, or under one of
# its children, with the text after "KEY:" on its own first line. Comments go.
yblock() {
  awk -v s="$1" -v c="${2:-}" '
    { sub(/[ \t]+#.*$/, ""); if ($0 ~ /^[ \t]*(#.*)?$/) next
      match($0, /^ */); i = RLENGTH; l = substr($0, i + 1) }
    !on { if (i == 0 && index(l, s ":") == 1) { on = 1; if (c == "") print substr(l, length(s) + 2) } next }
    i == 0 { exit }
    c == "" { print l; next }
    ci == "" { ci = i }
    i == ci { if (in_c) exit; if (index(l, c ":") == 1) { in_c = 1; print substr(l, length(c) + 2) } next }
    in_c && i > ci { print l }
  ' "$cfg"
}

# ychildren SECTION prints the names of a top-level key's children.
ychildren() {
  awk -v s="$1" '
    { sub(/[ \t]+#.*$/, ""); if ($0 ~ /^[ \t]*(#.*)?$/) next
      match($0, /^ */); i = RLENGTH; l = substr($0, i + 1) }
    !on { if (i == 0 && index(l, s ":") == 1) on = 1; next }
    i == 0 { exit }
    ci == "" { ci = i }
    i == ci { k = l; sub(/:.*/, "", k); gsub(/["'\'']/, "", k); print k }
  ' "$cfg"
}

# yfield KEY TEXT prints KEY's scalar value in TEXT, flow ({k: v, …}) or block.
yfield() {
  printf '%s\n' "$2" | sed -nE "s/^(.*[{,][[:space:]]*|[[:space:]]*)$1:[[:space:]]*([^,}]*).*/\2/p" | head -n1 |
    sed -E 's/[[:space:]]+$//; s/^"(.*)"$/\1/; s/^'\''(.*)'\''$/\1/'
}

# ylist KEY TEXT prints KEY's list items in TEXT, one a line: [a, b] or "- a" lines.
ylist() {
  printf '%s\n' "$2" | awk -v k="$1" '
    function emit(v) { gsub(/^[ \t"'\'']+|[ \t"'\'']+$/, "", v); if (v != "") print v }
    on && /^[ \t]*- / { v = $0; sub(/^[ \t]*- /, "", v); emit(v); next }
    on { exit }
    { p = index($0, k ":"); if (p == 0 || (p > 1 && substr($0, p - 1, 1) !~ /[{, \t]/)) next
      r = substr($0, p + length(k) + 1)
      if (r ~ /^[ \t]*\[/) { sub(/^[ \t]*\[/, "", r); sub(/\].*/, "", r); n = split(r, a, ","); for (j = 1; j <= n; j++) emit(a[j]); exit }
      if (r ~ /^[ \t]*$/) on = 1 }
  '
}

# top KEY prints a top-level scalar.
top() { yblock "$1" | head -n1 | sed -E 's/^[[:space:]]+//; s/[[:space:]]+$//; s/^"(.*)"$/\1/; s/^'\''(.*)'\''$/\1/'; }
home=$(top home)
[ -n "$home" ] || home=$HOME
expand() { case $1 in \~) echo "$home" ;; \~/*) echo "$home/${1#\~/}" ;; *) echo "$1" ;; esac; }
statedir=$(expand "$(top state_dir)")
[ -n "$statedir" ] || statedir=$home/.karmax/fleet
defvoice=$(top voice); defvoice=${defvoice:-megacave}
defslots=$(top slots)
[ -n "$defslots" ] || defslots=2

sha12() { if command -v sha256sum >/dev/null; then sha256sum; else shasum -a 256; fi | cut -c1-12; }

# dk_for SECTION NAME sets DK to the docker argv that reaches a host, as fleetd does.
DK=()
dk_for() {
  local b ex=() line d
  b=$(yblock "$1" "$2")
  while IFS= read -r line; do ex+=("$line"); done < <(ylist exec "$b")
  if [ ${#ex[@]} -eq 0 ] && [ "$(yfield link "$b")" = ssh ]; then
    d=$statedir/links/$2
    [ $((${#d} + 12)) -le 83 ] || d=/tmp/fleetd-$(printf %s "$d" | sha12)
    ex=(docker -H "unix://$d/docker.sock")
  fi
  DK=(${ex[@]+"${ex[@]}"})
  [ ${#DK[@]} -gt 0 ]
}

# --- a. fleetd ---
url=${FLEETD_URL:-http://$(top listen)}
[ "$url" != http:// ] || url=http://127.0.0.1:7878
if st=$(fleetctl status --json 2>&1) && jq -e '.agents | type == "array"' <<<"$st" >/dev/null 2>&1; then
  ver=unknown
  if command -v curl >/dev/null; then
    ver=$(curl -fsS --max-time 5 "$url/healthz" 2>/dev/null | jq -r '.version // "unknown"' 2>/dev/null) || ver=unknown
    [ -n "$ver" ] || ver=unknown
  fi
  row PASS "fleetd" "answers; version $ver, $(jq '.agents | length' <<<"$st") workers"
  shared=$(yfield shared_user "$(yblock leads)")
  [ "$shared" != accepted ] || row INFO "leads user" "leads run as fleetd's user (accepted in fleet.yaml: leads.shared_user)"
  while IFS= read -r w; do
    case $shared:$w in accepted:"leads run as fleetd's user"*) continue ;; esac
    [ -z "$w" ] || row WARN "fleetd warning" "$w"
  done < <(jq -r '.warnings[]?' <<<"$st")
else
  row FAIL "fleetd" "fleetctl status --json failed: $(head -c 200 <<<"$st" | tr '\n' ' ')"
fi
ls_json=$(fleetctl ls --json 2>/dev/null) || ls_json='{"agents":[]}'

# --- b–e. every agent container on every runner host ---
agents=$(ychildren agents)
hosts=""
for a in $agents; do
  ab=$(yblock agents "$a")
  h=$(yfield host "$ab")
  [ -z "$only" ] || [ "$h" = "$only" ] || continue
  case " $hosts " in *" $h "*) ;; *) hosts="$hosts $h" ;; esac
  ctr=$(yfield container "$ab"); [ -n "$ctr" ] || ctr=$a
  slots=$(yfield slots "$ab")
  if [ -z "$slots" ]; then
    if [ "$(yfield sandbox "$ab")" = true ]; then slots=1; else slots=$defslots; fi
  fi
  if ! dk_for hosts "$h"; then
    row FAIL "agent $a" "host $h has no exec in fleet.yaml"
    continue
  fi
  insp=$("${DK[@]}" inspect -f '{{.State.Running}} {{.HostConfig.Memory}}' "$ctr" 2>/dev/null) || insp=""
  if [ "${insp%% *}" != true ]; then
    row FAIL "agent $a" "container $ctr on $h is not running"
    continue
  fi
  mem=${insp##* }

  # b. the engine
  off=0
  "${DK[@]}" exec "$ctr" sh -c '[ "${FLEET_ENGINE:-on}" = off ] || [ -e /work/.engine-off ]' live-check-off >/dev/null 2>&1 && off=1
  healthy=0
  if [ "$off" = 1 ]; then
    row SKIP "engine $a" "turned off (FLEET_ENGINE=off or /work/.engine-off)"
  else
    es=$("${DK[@]}" exec "$ctr" fleetctl engine status --home /work/.caveman --listen 127.0.0.1:8787 2>&1) && healthy=1
    mode=$("${DK[@]}" exec "$ctr" stat -c %a /work/.caveman 2>/dev/null) || mode=missing
    line=$(grep -m1 '^engine' <<<"$es" | sed 's/^engine *//')
    if [ "$healthy" = 1 ] && [ "$mode" = 700 ]; then
      row PASS "engine $a" "$line, /work/.caveman 0700"
    elif [ "$healthy" = 1 ]; then
      row FAIL "engine $a" "$line, but /work/.caveman is mode $mode, want 0700"
    else
      row FAIL "engine $a" "${line:-$(head -c 200 <<<"$es" | tr '\n' ' ')}"
    fi
  fi

  # c. each slot pane's ANTHROPIC_BASE_URL, only that variable
  k=1
  while [ "$k" -le "$slots" ]; do
    pane=main; [ "$k" = 1 ] || pane=main-$k
    k=$((k + 1))
    got=$("${DK[@]}" exec "$ctr" sh -c 'p=$(tmux list-panes -t "=$1:" -F "#{pane_pid}" 2>/dev/null | head -n1); [ -n "$p" ] || exit 3; tr "\0" "\n" <"/proc/$p/environ" | grep "^ANTHROPIC_BASE_URL=" || true' live-check-env "$pane" 2>/dev/null)
    rc=$?
    if [ "$rc" = 3 ]; then
      row FAIL "pane $a/$pane" "no tmux session $pane"
      continue
    elif [ "$rc" != 0 ]; then
      row FAIL "pane $a/$pane" "could not read its environment (exit $rc)"
      continue
    fi
    got=$(head -n1 <<<"$got")
    if [ "$healthy" = 1 ]; then
      if [ "$got" = "ANTHROPIC_BASE_URL=$engine_url" ]; then
        row PASS "pane $a/$pane" "$got"
      else
        row FAIL "pane $a/$pane" "${got:-ANTHROPIC_BASE_URL unset}, want ANTHROPIC_BASE_URL=$engine_url"
      fi
    elif [ -z "$got" ]; then
      row PASS "pane $a/$pane" "ANTHROPIC_BASE_URL unset (engine down or off)"
    else
      row FAIL "pane $a/$pane" "$got while the engine is down or off: restart the pane"
    fi
  done

  # d. caveman
  miss=""
  grep -q 'caveman@fleet-tools' < <("${DK[@]}" exec "$ctr" claude plugin list 2>/dev/null) || miss="$miss plugin caveman@fleet-tools not installed;"
  cm=$("${DK[@]}" exec "$ctr" sh -c 'cat "$HOME/.claude/settings.json"' live-check-settings 2>/dev/null | jq -r '.env.CAVEMAN_DEFAULT_MODE // empty' 2>/dev/null)
  voice=$(yfield voice "$ab"); voice=${voice:-$defvoice}
  want=megacave other=caveman note=""
  [ "$voice" != english ] || { want=caveman; other=megacave; note=" (voice: english)"; }
  "${DK[@]}" exec "$ctr" test -f "$skills/$want/SKILL.md" >/dev/null 2>&1 || miss="$miss no $skills/$want/SKILL.md;"
  waits=""
  if [ "$cm" = "$other" ]; then
    # Being switched: fleetd sets the mode when a slot next starts a new session.
    [ "$want" = megacave ] || waits=1
    [ "$want" = caveman ] || ! "${DK[@]}" exec "$ctr" sh -c 'cat /work/.fleet/voice /work/.fleet/slot-*/voice' live-check-voice 2>/dev/null | grep -qx english || waits=1
  fi
  [ "$cm" = "$want" ] || [ -n "$waits" ] || miss="$miss settings env CAVEMAN_DEFAULT_MODE=${cm:-unset}, want $want$note;"
  if [ -n "$miss" ]; then
    row FAIL "caveman $a" "$(sed 's/^ //; s/;$//' <<<"$miss")"
  elif [ -n "$waits" ]; then
    row WARN "caveman $a" "CAVEMAN_DEFAULT_MODE=$cm, want $want (voice: $voice): its next new session switches it"
  else
    row PASS "caveman $a" "plugin, $want skill, CAVEMAN_DEFAULT_MODE=$want$note"
  fi

  # e. slots, and the memory they need
  n=$(jq --arg a "$a" '[.agents[]? | select(.agent == $a or (.agent | startswith($a + ":")))] | length' <<<"$ls_json")
  if [ "$n" = "$slots" ]; then
    row PASS "slots $a" "$n of $slots in fleetctl ls"
  else
    row FAIL "slots $a" "$n in fleetctl ls, $slots configured"
  fi
  if [ -z "$mem" ] || [ "$mem" = 0 ]; then
    row WARN "memory $a" "no limit; $slots slots want $((slots * slot_mib)) MiB"
  elif [ $((mem / 1048576)) -lt $((slots * slot_mib)) ]; then
    row WARN "memory $a" "$((mem / 1048576)) MiB is under $slots slots × 1.25 GiB ($((slots * slot_mib)) MiB)"
  else
    row PASS "memory $a" "$((mem / 1048576)) MiB for $slots slots"
  fi
done

# --- f. nothing to recreate on any runner host ---
for h in $hosts; do
  if ! plan=$(fleetctl up --plan "$h" 2>&1); then
    row FAIL "plan $h" "fleetctl up --plan failed: $(grep -v '^warning:' <<<"$plan" | head -n2 | tr '\n' ' ')"
  elif rec=$(grep -E 'will be (RECREATED|created)' <<<"$plan" | sed 's/^ *//' | head -n3 | tr '\n' ';'); then
    row FAIL "plan $h" "${rec%;}"
  else
    row PASS "plan $h" "nothing to recreate"
  fi
done

# --- g. build hosts ---
nb=0
for b in $(ychildren build_hosts); do
  [ -z "$only" ] || [ "$b" = "$only" ] || continue
  nb=$((nb + 1))
  bb=$(yblock build_hosts "$b")
  if [ "$(yfield disabled "$bb")" = true ]; then
    row SKIP "build host $b" "disabled"
    continue
  fi
  if ! dk_for build_hosts "$b"; then
    row FAIL "build host $b" "no exec in fleet.yaml"
    continue
  fi
  if v=$("${DK[@]}" version --format '{{.Server.Version}}' 2>/dev/null) && [ -n "$v" ]; then
    row PASS "build host $b" "answers; docker $v"
  elif [ -n "$(ylist wake "$bb")" ]; then
    row SKIP "build host $b" "stopped; fleetd wakes it with: $(ylist wake "$bb" | tr '\n' ' ' | sed 's/ $//')"
  else
    row FAIL "build host $b" "does not answer and has no wake"
  fi
done
[ "$nb" -gt 0 ] || [ -n "$only" ] || row SKIP "build hosts" "none configured"

# --- h. leads: caveman off, no engine base URL ---
claude_pid() { # claude_pid PANE_PID prints the nearest claude process at or under it
  ps -A -o pid= -o ppid= -o comm= 2>/dev/null | awk -v root="$1" '
    { p = $1; par[p] = $2; $1 = $2 = ""; sub(/^ +/, ""); sub(/.*\//, ""); if ($0 == "claude") c[p] = 1 }
    END { for (p in c) { q = p; for (d = 0; q != root && (q in par) && d < 64; d++) q = par[q]
            if (q == root && (best == "" || d < bd)) { best = p; bd = d } }
          if (best != "") print best }'
}
ps_env() { # ps_env PS_E_LINE ARGV prints the environment ps -E appended to the argv, one variable a line
  case $1 in "$2 "*) ;; *) return 1 ;; esac
  awk '{ for (i = 1; i <= NF; i++)
           if ($i ~ /^[A-Za-z_][A-Za-z0-9_]*=/) { if (e != "") print e; e = $i } else if (e != "") e = e " " $i }
       END { if (e != "") print e }' <<<"${1#"$2"}"
}
as_lead() { # as_lead CMD... runs as leads.user, whose environment only they may read
  if [ -n "$luser" ]; then sudo -n -u "$luser" -H -- /bin/sh -c "$*" 2>/dev/null; else /bin/sh -c "$*" 2>/dev/null; fi
}
proc_env() { # proc_env PID prints the process's environment, one variable a line
  local f=$proc/$1/environ line argv
  if [ -e "$f" ]; then
    if [ -r "$f" ]; then tr '\0' '\n' <"$f"; else as_lead "cat '$f'" | tr '\0' '\n'; fi
  else
    argv=$(as_lead "ps -ww -o command= -p $1") && line=$(as_lead "ps -E -ww -o command= -p $1") && ps_env "$line" "$argv"
  fi
}
luser=$(yfield user "$(yblock leads)")
db=$(yblock desk)
sock=$(yfield socket "$db"); [ -n "$sock" ] || sock=fleet-desk
if [ "$(yfield enabled "$db")" = false ]; then
  row SKIP "leads" "the desk is off (desk.enabled: false)"
elif ! sj=$(fleetctl sessions --json 2>&1); then
  if grep -q 'desk is off' <<<"$sj"; then
    row SKIP "leads" "the desk is off"
  else
    row FAIL "leads" "fleetctl sessions --json failed: $(head -c 200 <<<"$sj" | tr '\n' ' ')"
  fi
else
  leads=$(jq -r '.sessions[]? | select(.name | startswith("lead-")) | .name' <<<"$sj")
  if [ -z "$leads" ]; then
    row SKIP "leads" "no lead sessions"
  fi
  for l in $leads; do
    pid=$(tmux -L "$sock" list-panes -t "=$l:" -F '#{pane_pid}' 2>/dev/null | head -n1)
    if [ -z "$pid" ]; then
      row SKIP "lead $l" "no pane (not running)"
      continue
    fi
    cpid=$(claude_pid "$pid")
    if [ -z "$cpid" ]; then
      row WARN "lead $l" "no claude process under its pane"
      continue
    fi
    if ! envs=$(proc_env "$cpid") || [ -z "$envs" ]; then
      row FAIL "lead $l" "could not read the environment of claude (pid $cpid)"
      continue
    fi
    cm=$(grep -m1 '^CAVEMAN_DEFAULT_MODE=' <<<"$envs")
    bu=$(grep -m1 '^ANTHROPIC_BASE_URL=' <<<"$envs")
    if [ "$cm" = CAVEMAN_DEFAULT_MODE=off ] && [ -z "$bu" ]; then
      row PASS "lead $l" "CAVEMAN_DEFAULT_MODE=off, no ANTHROPIC_BASE_URL"
    else
      row FAIL "lead $l" "${cm:-CAVEMAN_DEFAULT_MODE unset}${bu:+, $bu}; want CAVEMAN_DEFAULT_MODE=off and no ANTHROPIC_BASE_URL"
    fi
  done
fi

# --- i. engine.down events ---
if ev=$(fleetctl events --since "$since" --json 2>&1) && jq -e 'type == "array" or . == null' <<<"$ev" >/dev/null 2>&1; then
  down=$(jq -r '[.[]? | select(.kind == "engine.down") | .agent] | unique | join(" ")' <<<"$ev")
  if [ -z "$down" ]; then
    row PASS "engine.down events" "none in the last $since"
  else
    row FAIL "engine.down events" "in the last $since: $down"
  fi
else
  row FAIL "engine.down events" "fleetctl events failed: $(head -c 200 <<<"$ev" | tr '\n' ' ')"
fi

if [ "$asjson" = 1 ]; then
  printf '%s' "$rows" | jq -Rn --argjson p "$npass" --argjson f "$nfail" --argjson w "$nwarn" --argjson s "$nskip" \
    '{checks: [inputs | split("\t") | {status: .[0], check: .[1], detail: .[2]}], pass: $p, fail: $f, warn: $w, skip: $s}'
else
  echo "summary: $npass pass, $nfail fail, $nwarn warn, $nskip skip"
fi
[ "$nfail" -eq 0 ]
