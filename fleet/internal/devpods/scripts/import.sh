# Lays out a backup (stdin) in a new devpod. What needs the owner's access, a
# clone, is asked for as any command does; what cannot be put back is said in
# ~/work/RESTORE.md, with its files beside it.
set -eu; set -o pipefail; umask 077
i=/home/dev/.devpod/import p=/home/dev/.claude/projects/-home-dev-work
rm -rf /home/dev/.devpod/import
mkdir -p "$i" "$p" /home/dev/work
cd "$i"
tar -xz --no-same-owner --no-same-permissions
find . ! -type f ! -type d -delete
session=$(jq -r .session manifest.json)
case $session in ''|*[!0-9a-f-]*) echo "its manifest has no session" >&2; exit 1 ;; esac
mv session.jsonl "$p/$session.jsonl"
cp -R session/. "$p/"
note=/home/dev/work/RESTORE.md
say() { [ -e "$note" ] || printf '# What could not be put back from the backup\n\n' > "$note"; printf -- '- %s\n' "$*" >> "$note"; }
jq -r '.left_out[] | .path + ": " + .why' manifest.json | while IFS= read -r l; do say "$l"; done
export GIT_TERMINAL_PROMPT=0
jq -c '.git[]' manifest.json | while IFS= read -r g; do
  f() { jq -r ".$1" <<< "$g"; }
  n=$(f n) at=$(f path) url=$(f url) head=$(f head) branch=$(f branch)
  case $n in ''|*[!0-9]*) continue ;; esac
  case /$at/ in */../*) continue ;; esac
  to=/home/dev/work/$at b=$i/git/$n.bundle x=$i/git/$n.diff
  keep() {
    mkdir -p /home/dev/work/restore
    for y in "$b" "$x"; do [ ! -e "$y" ] || cp "$y" /home/dev/work/restore/; done
    say "$at (from ${url:-nowhere}, at $head${branch:+ on $branch}): $1. Its unpushed commits and changes, if it had any, are restore/$n.bundle and restore/$n.diff."
  }
  case $url in https://*|ssh://*|git@*) ;; *) keep "it has no remote to clone it from"; continue ;; esac
  timeout 300 git clone -q --filter=blob:none -- "$url" "$to" < /dev/null || { keep "it could not be cloned"; continue; }
  cd "$to"
  if [ -e "$b" ]; then
    git fetch -q "$b" '+refs/heads/*:refs/devpod/*' HEAD || { keep "its commits could not be put back"; continue; }
    git checkout -q --detach
    git for-each-ref --format='%(refname:lstrip=2)' refs/devpod/ | while IFS= read -r r; do git update-ref "refs/heads/$r" "refs/devpod/$r"; done
  fi
  git cat-file -e "$head^{commit}" 2>/dev/null || { keep "its commit $head is not there any more"; continue; }
  if [ -n "$branch" ]; then
    git show-ref -q --verify "refs/remotes/origin/$branch" && git branch -qf --track "$branch" "origin/$branch" 2>/dev/null || :
    git checkout -q -B "$branch" "$head"
  else git checkout -q --detach "$head"; fi
  [ ! -e "$x" ] || git apply --binary --whitespace=nowarn "$x" || { keep "its changes could not be put back"; continue; }
done
cd /home/dev
rm -rf /home/dev/.devpod/import
