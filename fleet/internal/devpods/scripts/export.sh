# Makes the chat's backup, as ~/.devpod/backup-<sum>.tar.gz, and says its sum and size.
# Each part goes through the mask before it is packed: a part that cannot be
# masked is no part of it, and without the mask there is no backup.
set -eu; set -o pipefail; umask 077
chat=$1 session=$2 most=$3
o=/home/dev/.devpod/export
p=/home/dev/.claude/projects/-home-dev-work
rm -rf /home/dev/.devpod/export; mkdir "$o" "$o/session" "$o/git"
# masked FROM TO: 0 when nothing was masked, 3 when something was; it ends the script on any other.
masked() {
  local r=0
  devpod-link mask < "$1" > "$2" || r=$?
  [ $r = 0 ] || [ $r = 3 ] || { echo "the mask failed: $r" >&2; exit 9; }
  return $r
}
[ -f "$p/$session.jsonl" ] || { echo "there is no such session" >&2; exit 1; }
masked "$p/$session.jsonl" "$o/session.jsonl" || [ $? = 3 ]
while IFS= read -r -d '' f; do # what its subagents wrote
  to=$o/session/${f#"$p"/}
  mkdir -p "${to%/*}"
  masked "$f" "$to" || [ $? = 3 ]
done < <(find "$p" -mindepth 2 -type f -size -20M -print0)

left='[]' git='[]' n=0
leave() { left=$(jq -c --arg p "$1" --arg w "$2" '. + [{path: $p, why: $w}]' <<< "$left"); }
export GIT_OPTIONAL_LOCKS=0 GIT_TERMINAL_PROMPT=0
while IFS= read -r -d '' g; do
  r=${g%/.git}; at=${r#/home/dev/work}; at=${at#/}; at=${at:-.}
  n=$((n + 1))
  cd "$r"
  head=$(git rev-parse -q --verify HEAD || :)
  url=$(git remote get-url origin 2>/dev/null || :)
  if [ -z "$head" ]; then leave "$at" "it has no commit"; continue; fi
  if [ -n "$(git rev-list -n 1 --branches HEAD --not --remotes)" ]; then
    # A bundle is compressed, so the mask is asked about what is in it.
    if ! git log -p --binary --text --format=raw --branches HEAD --not --remotes > "$o/log"; then
      leave "$at" "its unpushed commits could not be read"
    elif masked "$o/log" /dev/null; then
      git bundle create -q "$o/git/$n.bundle" --branches HEAD --not --remotes || leave "$at" "its commits could not be bundled"
    else leave "$at" "its unpushed commits have a value in them that was handed over"; fi
  fi
  : > "$o/diff"; : > "$o/text"
  cp "$(git rev-parse --git-path index)" "$o/index"
  if GIT_INDEX_FILE=$o/index git add -A . 2>/dev/null &&
    GIT_INDEX_FILE=$o/index git diff --cached --binary HEAD > "$o/diff" && GIT_INDEX_FILE=$o/index git diff --cached --text HEAD > "$o/text"; then
    if [ -s "$o/diff" ]; then
      if masked "$o/text" /dev/null; then cp "$o/diff" "$o/git/$n.diff"
      else leave "$at" "what is not committed has a value in it that was handed over"; fi
    fi
  else leave "$at" "what is not committed could not be read"; fi
  git=$(jq -c --arg n "$n" --arg p "$at" --arg u "$url" --arg h "$head" --arg b "$(git symbolic-ref -q --short HEAD || :)" \
    '. + [{n: $n, path: $p, url: $u, head: $h, branch: $b}]' <<< "$git")
done < <(find /home/dev/work -maxdepth 4 -name .git -type d -prune -print0 | sort -z)
cd "$o"
pack() {
  jq -cn --arg c "$chat" --arg s "$session" --argjson g "$git" --argjson l "$left" '{v: 1, chat: $c, session: $s, git: $g, left_out: $l}' > manifest.raw
  masked manifest.raw manifest.json || [ $? = 3 ]
  tar -c --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -f - manifest.json session.jsonl session git | gzip -n > backup.part
}
pack
if [ "$(stat -c %s backup.part)" -gt "$most" ]; then # the chat itself is worth more than nothing
  rm -rf /home/dev/.devpod/export/git; mkdir git
  leave . "with the work of its checkouts it is too large"; git='[]'; pack
fi
size=$(stat -c %s backup.part)
[ "$size" -le "$most" ] || { echo "the session alone has $size bytes" >&2; exit 1; }
sum=$(sha256sum < backup.part)
sum=${sum%% *}
mv backup.part "/home/dev/.devpod/backup-$sum.tar.gz"
find /home/dev/.devpod -maxdepth 1 -name 'backup-*.tar.gz' ! -name "backup-$sum.tar.gz" -delete
rm -rf /home/dev/.devpod/export
echo "$sum $size"
