package daemon

import "strconv"

// packScript tars a worktree on stdout: a git checkout's tracked and
// untracked files, ignored ones left out; otherwise all but .git and deps.
// Its args are the dir, how many roots follow, then the roots the dir must
// resolve inside (none: anywhere), each resolved in the container, /work
// standing for $FLEET_WORK. untar keeps back what the deny-list names.
const packScript = `cd -P -- "$1" || exit 1
here=$(pwd -P) n=$2
shift 2
if [ "$n" -gt 0 ]; then
  ok=
  while [ "$n" -gt 0 ]; do
    r=$1
    case $r in /work/*) r=${FLEET_WORK:-/work}${r#/work} ;; esac
    r=$(cd -P -- "$r" 2>/dev/null && pwd -P) && case "$here/" in "$r"/?*) ok=1 ;; esac
    shift; n=$((n-1))
  done
  [ -n "$ok" ] || { echo "$here is not inside one of the agent's worktrees" >&2; exit 1; }
fi
g() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.untrackedCache=false -c log.showSignature=false "$@"; }
if g rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  { g ls-files -z -c --; g ls-files -z -o --exclude-standard --; } | tar --null --ignore-failed-read --no-recursion -T - -cf -
else
  tar --exclude=.git --exclude=./node_modules --exclude=./.venv -cf - .
fi`

// packArgs is packScript's argv for a dir, run in an agent's container.
func packArgs(dir string, roots []string) []string {
	return append([]string{"sh", "-c", packScript, "sh", dir, strconv.Itoa(len(roots))}, roots...)
}

// headScript prints the git dir a worktree belongs to, and the commit it is on.
const headScript = `cd -P -- "$1" && git -c core.hooksPath=/dev/null -c core.fsmonitor=false rev-parse --path-format=absolute --git-common-dir HEAD`

// headArgs is headScript's argv for a dir, run in an agent's container.
func headArgs(dir string) []string { return []string{"sh", "-c", headScript, "sh", dir} }
