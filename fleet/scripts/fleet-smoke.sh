#!/usr/bin/env bash
# End-to-end smoke test of a live fleetd, through fleetctl alone: reachability,
# build hosts, one trivial task (brief, wait, result, branch, diff, done), and
# optionally a project. Prints a PASS/FAIL table; exits 1 on any FAIL.
# It never deletes anything: the smoke branch stays, the command to drop it is printed.
set -euo pipefail

usage() {
  cat <<'EOF'
usage: fleet-smoke.sh --repo REPO [--agent A] [--model M] [--canonical PATH]
                      [--project PLAN] [--timeout 15m] [--url URL] [--dry-run]

  --repo REPO       the repo under fleetd's code root the task works in (required)
  --agent A         run the task on this agent (default: fleetd picks)
  --model M         model for the task (default: haiku if the agent allows it)
  --canonical PATH  the repo's canonical path or URL: after the report, git ls-remote checks the branch arrived there
  --project PLAN    plan file in the repo: also add a project from it and dispatch one item
  --timeout D       how long to wait for the task's report (default 15m)
  --url URL         fleetd's address (else FLEETD_URL, FLEET_TOKEN and the saved connect apply)
  --dry-run         print the fleetctl commands without running them
EOF
}

repo="" agent="" model="" canonical="" plan="" timeout="15m" dry=0
while [ $# -gt 0 ]; do
  case $1 in
    --repo) repo=${2:?--repo needs a value}; shift 2 ;;
    --agent) agent=${2:?--agent needs a value}; shift 2 ;;
    --model) model=${2:?--model needs a value}; shift 2 ;;
    --canonical) canonical=${2:?--canonical needs a value}; shift 2 ;;
    --project) plan=${2:?--project needs a value}; shift 2 ;;
    --timeout) timeout=${2:?--timeout needs a value}; shift 2 ;;
    --url) FLEETD_URL=${2:?--url needs a value}; export FLEETD_URL; shift 2 ;;
    --dry-run) dry=1; shift ;;
    -h | --help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done
[ -n "$repo" ] || { echo "--repo is required" >&2; usage >&2; exit 2; }
command -v jq >/dev/null || { echo "jq is required" >&2; exit 2; }
[ "$dry" = 1 ] || command -v fleetctl >/dev/null || { echo "fleetctl is not on PATH" >&2; exit 2; }

ts=$(date -u +%Y%m%d-%H%M%S)
branch=""
rows=() fails=0 task="" taskagent="" closed=""

row() { # row STEP STATUS DETAIL
  rows+=("$1|$2|$3")
  [ "$2" != FAIL ] || fails=$((fails + 1))
}

# fc runs fleetctl, or in a dry run only prints the command (to stderr, so captures stay empty).
fc() {
  if [ "$dry" = 1 ]; then
    echo "+ fleetctl $*" >&2
    return 0
  fi
  fleetctl "$@"
}

# step_skip_dry records SKIP for a step a dry run cannot do and returns 0 when it did.
step_skip_dry() {
  [ "$dry" = 1 ] || return 1
  row "$1" SKIP "dry run"
}

# 1. Reachability
ls_json=""
if step_skip_dry "reachability"; then
  fc ls --json
elif ls_json=$(fc ls --json 2>&1) && jq -e '.agents | type == "array"' <<<"$ls_json" >/dev/null 2>&1; then
  n=$(jq '.agents | length' <<<"$ls_json")
  if [ "$n" -eq 0 ]; then
    row "reachability" FAIL "fleetd answered but lists no agents"
  else
    row "reachability" PASS "fleetd answered; $n workers on $(jq -r '[.agents[].host] | unique | length' <<<"$ls_json") hosts"
  fi
  while IFS=$'\t' read -r name state host unreach; do
    if [ "$unreach" = true ] || [ "$state" = down ] || [ "$state" = disabled ] || [ "$state" = code_missing ]; then
      row "agent $name" FAIL "phase $state on $host${unreach:+ (unreachable: $unreach)}"
    else
      row "agent $name" PASS "phase $state on $host"
    fi
  done < <(jq -r '.agents[] | [.agent, .state, .host, (.unreachable // false)] | @tsv' <<<"$ls_json")
  while IFS=$'\t' read -r host up total; do
    if [ "$up" -eq 0 ]; then
      row "host $host" FAIL "none of its $total workers is up"
    else
      row "host $host" PASS "$up of $total workers up"
    fi
  done < <(jq -r '.agents | group_by(.host)[] | [.[0].host, ([.[] | select((.unreachable // false | not) and .state != "down" and .state != "code_missing")] | length), length] | @tsv' <<<"$ls_json")
else
  row "reachability" FAIL "fleetctl ls --json failed or is not fleetd's answer"
fi

# 2. Build hosts: fleetctl jobs is a stub on some builds; then there is nothing to ask
if step_skip_dry "build hosts"; then
  fc jobs --json
else
  rc=0
  jobs_json=$(fc jobs --json 2>&1) || rc=$?
  if [ "$rc" -ne 0 ] || ! jq -e '.hosts | type == "array"' <<<"$jobs_json" >/dev/null 2>&1; then
    row "build hosts" SKIP "fleetctl jobs --json is not available here"
  elif [ "$(jq '.hosts | length' <<<"$jobs_json")" -eq 0 ]; then
    row "build hosts" SKIP "no build hosts configured"
  else
    queued=$(jq '[.jobs[]? | select(.state == "queued")] | length' <<<"$jobs_json")
    while IFS=$'\t' read -r name reach dis jobs; do
      if [ "$dis" = true ]; then
        row "build host $name" PASS "disabled (not asked); $jobs jobs, $queued queued in all"
      elif [ "$reach" = true ]; then
        row "build host $name" PASS "answers; $jobs jobs, $queued queued in all"
      else
        row "build host $name" FAIL "does not answer (waking? $queued queued)"
      fi
    done < <(jq -r '.hosts[] | [.name, .reachable, (.disabled // false), .jobs] | @tsv' <<<"$jobs_json")
  fi
fi

# 3. A trivial task
if [ -z "$model" ]; then
  if [ -n "$ls_json" ] && jq -e --arg a "$agent" '[.agents[] | select($a == "" or .agent == $a) | .models[]?] | any(test("haiku"))' <<<"$ls_json" >/dev/null 2>&1; then
    model=haiku
  fi
fi
brief="Smoke test, nothing else to do. In the repo $repo, on your own fleet branch fleet/<base agent>/smoke-$ts (the agent name without any :slot suffix; from the default branch), create SMOKE.md holding the one line 'fleet smoke $ts', commit it there, and report the branch name. Then stop."
runargs=(run --repo "$repo" --json)
[ -z "$agent" ] || runargs+=(--agent "$agent")
[ -z "$model" ] || runargs+=(--model "$model")
runargs+=("$brief")

if step_skip_dry "task"; then
  fc "${runargs[@]}"
  fc wait --task "<task>" --timeout "$timeout" --json
  fc "done" --task "<task>" --branch "<branch>"
  fc result "<task>" --json
else
  rc=0
  run_json=$(fc "${runargs[@]}" 2>&1) || rc=$?
  task=$(jq -r '.task // empty' <<<"$run_json" 2>/dev/null || true)
  if [ "$rc" -ne 0 ] || [ -z "$task" ]; then
    row "task run" FAIL "no task started (exit $rc): $(head -c 200 <<<"$run_json" | tr '\n' ' ')"
  else
    taskagent=$(jq -r '.agent' <<<"$run_json")
    branch=fleet/${taskagent%%:*}/smoke-$ts
    row "task run" PASS "task $task on $taskagent${model:+ (model $model)}"
    rc=0
    wait_json=$(fc wait --task "$task" --timeout "$timeout" --json 2>/dev/null) || rc=$?
    reason=$(jq -r '.reason // empty' <<<"$wait_json" 2>/dev/null || true)
    kind=$(jq -r '.message.kind // "report"' <<<"$wait_json" 2>/dev/null || echo report)
    if [ "$rc" -eq 4 ] || [ "$reason" = timeout ]; then
      row "task report" FAIL "no report in $timeout"
    elif [ "$rc" -eq 3 ] || [ "$reason" = phase ]; then
      row "task report" FAIL "agent is $(jq -r '.phase // "not working"' <<<"$wait_json" 2>/dev/null)"
    elif [ "$rc" -ne 0 ]; then
      row "task report" FAIL "wait failed (exit $rc)"
    elif [ "$kind" = question ]; then
      row "task report" FAIL "the agent asked a question instead of reporting"
    else
      row "task report" PASS "reported ($reason)"
      if [ -n "$canonical" ]; then
        if git ls-remote --exit-code --heads "$canonical" "$branch" >/dev/null 2>&1; then
          row "branch arrived" PASS "$branch exists on the canonical repo"
        else
          row "branch arrived" FAIL "$branch not found on the canonical repo"
        fi
      else
        row "branch arrived" SKIP "no --canonical"
      fi
      # done --branch records the branch, which result needs to list commits
      if fc "done" --task "$task" --branch "$branch" >/dev/null 2>&1; then
        closed=ok
      else
        closed=fail
      fi
      rc=0
      res_json=$(fc result "$task" --json 2>&1) || rc=$?
      if [ "$rc" -ne 0 ]; then
        row "task result" FAIL "fleetctl result failed"
      else
        ahead=$(jq -r '.ahead // 0' <<<"$res_json" 2>/dev/null || echo 0)
        if [ "$ahead" -gt 0 ]; then
          row "task result" PASS "state $(jq -r '.state' <<<"$res_json"), $ahead commit(s) ahead on $branch"
        else
          row "task result" FAIL "no commit ahead: $branch did not come back"
        fi
      fi
    fi
  fi
fi

# 4. The diff, and 7. snapshots: the timeline rides on diff --stat
if step_skip_dry "diff"; then
  [ -n "$task" ] || fc diff "<task>" --stat
elif [ -z "$task" ]; then
  row "diff" SKIP "no task"
  row "snapshots" SKIP "no task"
else
  rc=0
  stat=$(fc diff "$task" --stat 2>&1) || rc=$?
  if [ "$rc" -ne 0 ]; then
    row "diff" FAIL "fleetctl diff failed"
    row "snapshots" FAIL "timeline route did not answer"
  else
    if grep -q 'SMOKE\.md' <<<"$stat"; then
      row "diff" PASS "SMOKE.md is in the task's diff"
    else
      row "diff" FAIL "SMOKE.md is not in the task's diff"
    fi
    snaps=$(grep -c '^  [0-9][0-9]*  ' <<<"$(sed -n '/^snapshots:/,$p' <<<"$stat")" || true)
    row "snapshots" PASS "timeline answers; $snaps snapshot(s)"
  fi
fi

# 5. Close, and look for the cleanup field
if step_skip_dry "close"; then
  [ -n "$task" ] || fc "done" --task "<task>"
elif [ -z "$task" ]; then
  row "close" SKIP "no task"
elif [ "$closed" = ok ] || { [ -z "$closed" ] && fc "done" --task "$task" >/dev/null 2>&1; }; then
  row "close" PASS "task $task closed"
  after=$(fc result "$task" --json 2>/dev/null || true)
  if jq -e '.worktrees | type == "array"' <<<"$after" >/dev/null 2>&1; then
    left=1
    for _ in $(seq 1 24); do
      left=$(fc result "$task" --json 2>/dev/null | jq '.worktrees | length' 2>/dev/null || echo 1)
      [ "$left" -gt 0 ] || break
      sleep 5
    done
    if [ "$left" -eq 0 ]; then
      row "cleanup" PASS "the task's worktree was removed"
    else
      row "cleanup" FAIL "$left worktree(s) left after 2 minutes"
    fi
  else
    row "cleanup" SKIP "result --json has no worktrees field"
  fi
else
  row "close" FAIL "fleetctl done failed"
fi

# 6. Optional project
if [ -z "$plan" ]; then
  row "project" SKIP "no --project"
elif [ "$dry" = 1 ]; then
  fc project add "smoke-$ts" --repo "$repo" --plan "$plan"
  fc project import "smoke-$ts"
  fc project show "smoke-$ts" --json
  fc project dispatch "smoke-$ts" "<plan-task>"
  fc threads --project "smoke-$ts" --json
  row "project" SKIP "dry run"
else
  pid=smoke-$ts
  if ! fc project add "$pid" --repo "$repo" --plan "$plan" >/dev/null 2>&1; then
    row "project add" FAIL "fleetctl project add failed"
  else
    row "project add" PASS "$pid"
    if fc project import "$pid" >/dev/null 2>&1; then row "project import" PASS "plan read"; else row "project import" FAIL "import failed"; fi
    show=$(fc project show "$pid" --json 2>/dev/null || true)
    item=$(jq -r '[.tasks[]? | select(.state == "ready" or .state == "planned")][0].id // empty' <<<"$show" 2>/dev/null || true)
    if [ -z "$item" ]; then
      row "project show" FAIL "no plan task to dispatch"
    else
      row "project show" PASS "$(jq '.tasks | length' <<<"$show") plan tasks"
      if fc project dispatch "$pid" "$item" >/dev/null 2>&1; then
        ptask=$(fc project show "$pid" --json 2>/dev/null | jq -r --arg i "$item" '.tasks[] | select(.id == $i) | .task // empty' 2>/dev/null || true)
        if [ -z "$ptask" ]; then
          row "project dispatch" FAIL "$item has no task after dispatch"
        else
          row "project dispatch" PASS "$item -> task $ptask"
          rc=0
          fc wait --task "$ptask" --timeout "$timeout" --json >/dev/null 2>&1 || rc=$?
          if [ "$rc" -eq 0 ]; then row "project report" PASS "item reported"; else row "project report" FAIL "no report (exit $rc)"; fi
          if fc threads --project "$pid" --json >/dev/null 2>&1; then row "project threads" PASS "route answers"; else row "project threads" FAIL "route failed"; fi
          if fc diff "$ptask" --stat >/dev/null 2>&1; then row "project timeline" PASS "route answers"; else row "project timeline" FAIL "route failed"; fi
          if fc "done" --task "$ptask" >/dev/null 2>&1; then row "project close" PASS "item task closed (the project itself stays: no close command)"; else row "project close" FAIL "done failed"; fi
        fi
      else
        row "project dispatch" FAIL "dispatch of $item failed"
      fi
    fi
  fi
fi

# The table
echo
printf '%-20s %-5s %s\n' STEP RESULT DETAIL
for r in "${rows[@]}"; do
  IFS='|' read -r s st d <<<"$r"
  printf '%-20s %-5s %s\n' "$s" "$st" "$d"
done
echo
if [ -n "$task" ] && [ -n "$branch" ]; then
  echo "left in place: branch $branch (task $task). Delete it yourself when done:"
  echo "  git -C <canonical repo> push origin --delete $branch"
fi
if [ "$fails" -gt 0 ]; then
  echo "SMOKE FAILED: $fails check(s)"
  exit 1
fi
echo "SMOKE OK"
