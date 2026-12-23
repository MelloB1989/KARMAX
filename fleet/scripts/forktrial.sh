#!/usr/bin/env bash
# forktrial.sh: merge a branch into a fork, in a scratch clone, and say what the fork would get.
#
#   fleet/scripts/forktrial.sh --fork <git dir or bundle> --base <commit> [--fork-ref <ref>] [--with <command>] [--procs <n>] [--scratch <dir>] <branch>
#
# It merges the branch as pushed to origin. The fork is only read.
#
#   --base      the upstream commit the fork last synced
#   --fork-ref  the fork's branch or commit (default HEAD; a bundle may have none)
#   --with      a command to run the build, vet and tests through, such as a
#               remote runner; it must see the scratch folder at the same path
#   --procs     go's -p (default 2)
#   --scratch   a new folder to work in, kept afterwards (default: a temporary
#               one, removed at the end)
#
# It lists text conflicts, new files, and what would be new there and on by
# default; then it builds, vets and tests each Go module of the merged tree.
#
# exit: 0 clean, 1 a conflict or a failure, 2 it could not run,
#       3 it merges and passes, but something is on by default or flaky
set -euo pipefail

usage() { sed -n '4s/^# *//p' "$0" >&2; exit 2; }
die() { echo "forktrial: $*" >&2; exit 2; }

fork='' base='' fork_ref=HEAD with='' procs=2 scratch='' branch=''
while [ $# -gt 0 ]; do
  case $1 in
    --fork | --base | --with | --procs | --scratch)
      [ $# -ge 2 ] || usage
      declare "${1#--}=$2"; shift 2 ;;
    --fork-ref) [ $# -ge 2 ] || usage; fork_ref=$2; shift 2 ;;
    -*) usage ;;
    *) [ -z "$branch" ] || usage; branch=$1; shift ;;
  esac
done
[ -n "$fork" ] && [ -n "$base" ] && [ -n "$branch" ] || usage
[ -e "$fork" ] || die "no fork at $fork"
[[ $procs =~ ^[1-9][0-9]*$ ]] || die "--procs takes a number"
fork=$(realpath "$fork")
self=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
read -ra runner <<<"$with"

root=$(git rev-parse --show-toplevel) || die "run it inside the repository"
if [ -n "$scratch" ]; then
  [ ! -e "$scratch" ] || die "$scratch exists: --scratch takes a new folder"
  mkdir -p "$scratch"
  scratch=$(realpath "$scratch")
else
  scratch=$(mktemp -d)
  trap 'rm -rf "$scratch"' EXIT
fi
case $scratch in *[!A-Za-z0-9/._-]*) die "the scratch path $scratch has characters a remote shell may split" ;; esac

# FETCH_HEAD stays alone: two runs in one repository would share it.
sha=$(git -C "$root" ls-remote origin "refs/heads/$branch" | cut -f1) || die "cannot read origin"
[ -n "$sha" ] || die "origin has no branch $branch"
git -C "$root" fetch -q --no-tags --no-write-fetch-head origin "refs/heads/$branch" || die "cannot fetch $branch"
git -C "$root" cat-file -e "$sha^{commit}" || die "$branch moved while it was fetched: run it again"

merged=$scratch/merged before=$scratch/fork
g() {
  git -C "$merged" -c core.hooksPath=/dev/null -c user.name=forktrial -c user.email=forktrial@example.com \
    -c commit.gpgSign=false -c core.quotePath=false "$@"
}
git clone -q --shared --no-checkout "$(realpath "$(git -C "$root" rev-parse --git-common-dir)")" "$merged" || die "the scratch clone failed"
g fetch -q --no-tags "$fork" "+$fork_ref:refs/forktrial/fork" || die "cannot read $fork_ref from the fork (--fork-ref names another)"
base=$(g rev-parse -q --verify --end-of-options "$base^{commit}") || die "the base commit is not in this repository or the fork"
g merge-base --is-ancestor "$base" "$sha" || die "the base is not an ancestor of $branch"

# The fork's history may share nothing with ours, so its tree becomes one commit
# on top of the commit it last synced.
ours=$(g commit-tree "refs/forktrial/fork^{tree}" -p "$base" -m "the fork's tree")
g checkout -q --detach "$ours" || die "cannot check out the fork's tree"
g worktree add -q --detach "$before" "$ours" || die "cannot check out the fork's tree"
g merge -q --no-ff --no-commit "$sha" >"$scratch/merge.log" 2>&1 || g rev-parse -q --verify MERGE_HEAD >/dev/null ||
  { cat "$scratch/merge.log" >&2; die "git merge did not start"; }

dropped=0
if g show "$ours:tools/upstream/dropped-paths" >"$scratch/dropped" 2>/dev/null; then
  while IFS= read -r p || [ -n "$p" ]; do
    p=${p%$'\r'}; p=${p#"${p%%[![:space:]]*}"}; p=${p%"${p##*[![:space:]]}"}
    case $p in '' | '#'*) continue ;; esac
    p=${p#/}
    case $p in '' | . | ./ | :*) die "the fork's dropped-paths has a line that would match everything" ;; esac
    g rm -rfq --ignore-unmatch -- "$p" >/dev/null 2>>"$scratch/merge.log" || die "cannot remove $p"
    dropped=$((dropped + 1))
  done <"$scratch/dropped"
fi

# list <title> <file>: a counted section
list() {
  echo; echo "== $1: $(wc -l <"$2")"
  sed 's/^/  /' "$2"
}

g diff --name-only --diff-filter=U | sort -u >"$scratch/conflicts"
g add -A
g diff --cached --name-only --no-renames --diff-filter=A "$ours" >"$scratch/new-files"
echo "$branch @ ${sha:0:12} into the fork's tree, synced at ${base:0:12}; $dropped dropped paths removed again"
list "text conflicts" "$scratch/conflicts"
list "new files" "$scratch/new-files"

(cd "$self" && go build -o "$scratch/scan" ./internal/worktest/scan) || die "cannot build the scanner"
"$scratch/scan" "$before" "$merged" >"$scratch/added" || die "the scanner failed"
look=0
section() { # <kind> <title> <1: worth stopping for>
  awk -F'\t' -v k="$1" '$1 == k { print $2 "  (" $3 ")" }' "$scratch/added" >"$scratch/section"
  list "$2" "$scratch/section"
  if [ "$3" = 1 ] && [ -s "$scratch/section" ]; then look=1; fi
}
section recipe "new recipes" 1
section loop "new loops" 1
section nil-on "new settings where nil means on" 1
section env-on "new switches that are on when unset" 1
section env-check "new switches compared with both on and off words, check their default" 1
section migration "new or changed schema statements" 0
section env "other new environment variables" 0
section unread "Go files that could not be read, so were not checked" 0

echo
if [ -s "$scratch/conflicts" ]; then
  echo "build, vet and tests: not run, because of the conflicts"
  echo "RESULT: conflicts"
  exit 1
fi
g commit -q --allow-empty -m "trial merge" || die "cannot commit the merge"

# Tests get a home of their own, so none finds a real install's files.
mkdir "$scratch/home"
cat >"$scratch/step.sh" <<'STEP'
# step.sh <module folder> <home> <go arguments…>
cd "$1" || exit 125
GOCACHE=$(go env GOCACHE) GOMODCACHE=$(go env GOMODCACHE) GOPATH=$(go env GOPATH) || exit 125
export GOCACHE GOMODCACHE GOPATH HOME="$2"
shift 2
exec go "$@"
STEP
step() { "${runner[@]}" sh "$scratch/step.sh" "$1" "$scratch/home" "${@:2}" </dev/null; } # <module folder> <go arguments…>

failed=0 flaky=0
while IFS= read -r mod; do
  dir=$(dirname "$mod")
  case $dir in *[!A-Za-z0-9/._-]*) die "the module path $dir has characters a remote shell may split" ;; esac
  for what in build vet; do
    rc=0; step "$merged/$dir" "$what" "-p=$procs" ./... >"$scratch/log" 2>&1 || rc=$?
    if [ "$rc" = 0 ]; then echo "$dir: $what ok"; continue; fi
    failed=1
    echo "$dir: $what FAILED"; sed 's/^/  /' "$scratch/log"
    if [ -e "$before/$mod" ] && ! step "$before/$dir" "$what" "-p=$procs" ./... >/dev/null 2>&1; then
      echo "  (it fails in the fork without the merge too)"
    fi
  done
  rc=0; step "$merged/$dir" test -race "-p=$procs" ./... >"$scratch/log" 2>&1 || rc=$?
  if [ "$rc" = 0 ]; then echo "$dir: tests ok, $(grep -c '^ok' "$scratch/log" || true) packages"; continue; fi
  grep -v -e '^ok' -e '\[no test files\]$' "$scratch/log" | sed 's/^/  /' || true
  mapfile -t bad < <(awk -F'[\t ]' '$1 == "FAIL" && $2 != "" { print $2 }' "$scratch/log" | sort -u)
  if [ ${#bad[@]} = 0 ]; then
    failed=1; echo "$dir: tests FAILED (exit $rc)"; continue
  fi
  for pkg in "${bad[@]}"; do
    if step "$merged/$dir" test -race -count=1 "-p=$procs" "$pkg" >/dev/null 2>&1; then
      flaky=1; echo "$dir: tests FLAKY in $pkg: failed, then passed alone"
    elif [ -e "$before/$mod" ] && step "$before/$dir" test -race -count=1 "-p=$procs" "$pkg" >/dev/null 2>&1; then
      failed=1; echo "$dir: tests FAILED in $pkg: the merge breaks it"
    else
      failed=1; echo "$dir: tests FAILED in $pkg: it fails or is missing in the fork without the merge too"
    fi
  done
done < <(g ls-files -- go.mod '*/go.mod' | grep -v -E '(^|/)(testdata|vendor|node_modules|third_party)/')

if [ "$failed" = 1 ]; then echo "RESULT: failed"; exit 1; fi
if [ "$look" = 1 ] || [ "$flaky" = 1 ]; then echo "RESULT: merges and passes, but look at the new defaults or flaky tests above"; exit 3; fi
echo "RESULT: clean"
