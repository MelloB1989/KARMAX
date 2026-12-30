# Lays out a backup (stdin) in a chat's new home. What needs the owner's access, a
# clone, is asked for as any command does; what cannot be put back is said in
# ~/work/RESTORE.md, with its files beside it, and is in the next backup again.
set -eu; set -o pipefail; umask 077
work=$HOME/work i=$HOME/.devpod/import kept=$HOME/.devpod/kept
p=$HOME/.claude/projects/${work//[^A-Za-z0-9]/-}
cd "$HOME"
rm -rf .devpod/import
mkdir -p "$i" "$p" "$kept" "$work"
cd "$i"
tar -xz --no-same-owner --no-same-permissions
find . ! -type f ! -type d -delete
session=$(jq -r .session manifest.json)
case $session in ''|*[!0-9a-f-]*) echo "its manifest has no session" >&2; exit 1 ;; esac
mv session.jsonl "$p/$session.jsonl"
cp -R session/. "$p/"
note=$work/RESTORE.md
say() { [ -e "$note" ] || printf '# What could not be put back from the backup\n\nRemove this file when you have read it, and the files in restore/ when their work is back: until then they go into each backup.\n\n' > "$note"; printf -- '- %s\n' "$*" >> "$note"; }
jq -c .left_out manifest.json > "$kept/left.json"
jq -r '.left_out[] | .path + ": " + .why' manifest.json | while IFS= read -r l; do say "$l"; done
export GIT_TERMINAL_PROMPT=0
jq -c '.git[]' manifest.json | while IFS= read -r g; do
  f() { jq -r ".$1 // \"\"" <<< "$g"; }
  n=$(f n) at=$(f path) url=$(f url) head=$(f head) branch=$(f branch) of=$(f of)
  case $n in ''|*[!0-9]*) continue ;; esac
  case /$at/$of/ in */../*) continue ;; esac
  to=$work/$at b=$i/git/$n.bundle x=$i/git/$n.diff
  keep() {
    if [ ! -e "$b" ] && [ ! -e "$x" ]; then say "$at (from ${url:-nowhere}, at $head${branch:+ on $branch}): $1. It had no work of its own."; return; fi
    mkdir -p "$work/restore"
    for y in "$b" "$x"; do [ ! -e "$y" ] || { cp "$y" "$kept/"; cp "$y" "$work/restore/"; }; done
    printf '%s\n' "$g" > "$kept/$n.entry"
    say "$at (from ${url:-nowhere}, at $head${branch:+ on $branch}): $1. Its unpushed commits and changes, if it had any, are restore/$n.bundle and restore/$n.diff."
  }
  [ ! -e "$to/.git" ] || { keep "there is another checkout"; continue; }
  if [ -n "$of" ]; then
    git -C "$work/$of" worktree prune 2>/dev/null || :
    git -C "$work/$of" worktree add -q --detach "$to" < /dev/null 2>/dev/null || { keep "it was a worktree of $of, which is not back"; continue; }
  else
    case $url in
      https://*|ssh://*|git@*) timeout 300 git clone -q --filter=blob:none -- "$url" "$to" < /dev/null || { keep "it could not be cloned"; continue; } ;;
      *) # all that it had is in its bundle
        [ -e "$b" ] && git bundle list-heads "$b" > /dev/null 2>&1 && git init -q "$to" || { keep "it has no remote to clone it from"; continue; } ;;
    esac
  fi
  cd "$to"
  if [ -e "$b" ]; then
    has=HEAD # it is not in there when it is a pushed commit
    git bundle list-heads "$b" HEAD | grep -q . || has=
    git fetch -q "$b" '+refs/heads/*:refs/devpod/*' '+refs/devpod-stash/*:refs/devpod-stash/*' $has || { keep "its commits could not be put back"; continue; }
    [ -n "$of" ] || {
      git checkout -q --detach FETCH_HEAD 2>/dev/null || git checkout -q --detach
      git for-each-ref --format='%(refname:lstrip=2)' refs/devpod/ | while IFS= read -r r; do git update-ref "refs/heads/$r" "refs/devpod/$r"; done
      git for-each-ref --sort=-version:refname --format='%(objectname) %(contents:subject)' refs/devpod-stash/ | while read -r c m; do git stash store -q -m "$m" "$c"; done
      git for-each-ref --format='delete %(refname)' refs/devpod-stash/ | git update-ref --stdin
    }
  fi
  git cat-file -e "$head^{commit}" 2>/dev/null || { keep "its commit $head is not there any more"; continue; }
  if [ -n "$branch" ]; then
    git show-ref -q --verify "refs/remotes/origin/$branch" && git branch -qf --track "$branch" "origin/$branch" 2>/dev/null || :
    git checkout -q -B "$branch" "$head"
  else git checkout -q --detach "$head"; fi
  [ ! -e "$x" ] || git apply --binary --whitespace=nowarn "$x" || { keep "its changes could not be put back"; continue; }
done
cd "$HOME"
rm -rf .devpod/import
