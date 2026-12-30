# Makes the chat's backup, as ~/.devpod/backup-<sum>.tar.gz, and says its sum and size.
# Each part goes through the mask before it is packed: a part that cannot be
# masked is no part of it, and without the mask there is no backup.
set -eu; set -o pipefail; umask 077
chat=$1 session=$2 most=$3
work=$HOME/work o=$HOME/.devpod/export kept=$HOME/.devpod/kept
p=$HOME/.claude/projects/${work//[^A-Za-z0-9]/-}
cd "$HOME"
rm -rf .devpod/export; mkdir "$o" "$o/session" "$o/git"
# masked FROM TO: 0 when nothing was masked, 3 when something was; it ends the script on any other.
masked() {
  local r=0
  devpod-link mask < "$1" > "$2" || r=$?
  [ $r = 0 ] || [ $r = 3 ] || { echo "the mask failed: $r" >&2; exit 9; }
  return $r
}
# clean FILE: a diff or a log has no value in it, also without the + or - or
# space at the start of each line, which breaks a value that is over lines, and
# without all the white space there: git log indents a message by four.
clean() {
  masked "$1" /dev/null && masked <(cut -c2- "$1") /dev/null &&
    masked <(cut -c2- "$1" | LC_ALL=C sed 's/^[[:space:]]*//') /dev/null
}
# asked COMMAND...: 0 when what it writes has no value in it, 3 when it has one,
# 4 when the command failed; without the mask it ends the script.
asked() {
  local s=(0 0)
  "$@" | devpod-link mask > /dev/null || s=("${PIPESTATUS[@]}")
  [ "${s[1]}" = 0 ] || [ "${s[1]}" = 3 ] || { echo "the mask failed: ${s[1]}" >&2; exit 9; }
  [ "${s[0]}" = 0 ] || return 4
  return "${s[1]}"
}
# The objects whose ids are in a file, whole: as they are, and without spaces and
# tabs, which break a value whose next line is indented.
objects() { git cat-file --batch --buffer < "$1"; }
unspaced() { objects "$1" | LC_ALL=C tr -d ' \t\v\f'; }
# carried BUNDLE: asked about all that is in a new bundle of this checkout: its
# header, which has the names of the refs, the objects, and their whole paths.
# A bundle is compressed, so the mask cannot be asked about the file itself.
carried() {
  LC_ALL=C sed -n '/^$/q;p' "$1" > "$o/header" || return 4
  asked cat "$o/header" || return
  LC_ALL=C sed -nE 's/^([0-9a-f]{40,64}) .*/\1/p' "$o/header" > "$o/tips"
  git rev-list --objects --stdin --not --remotes < "$o/tips" > "$o/objects" || return 4
  asked cat "$o/objects" || return
  cut -d' ' -f1 "$o/objects" > "$o/ids"
  asked objects "$o/ids" || return
  asked unspaced "$o/ids" || return
  asked paths "$o/tips"
}
paths() { git rev-list --stdin --not --remotes < "$1" | git diff-tree --stdin -r -m --root --no-renames --name-only -z; }
# changed DIFF: asked about a diff of $o/index to HEAD, and about each file in it
# as it was and as it is: a diff has a value over lines in pieces, or compressed.
changed() {
  asked cat "$1" || return
  GIT_INDEX_FILE=$o/index git diff-index --cached --raw --no-abbrev --no-renames HEAD > "$o/objects" || return 4
  asked cat "$o/objects" || return
  awk '{ sub(/^:/, "", $1); if ($1 != "160000" && $3 !~ /^0+$/) print $3; if ($2 != "160000" && $4 !~ /^0+$/) print $4 }' "$o/objects" > "$o/ids"
  asked objects "$o/ids" || return
  asked unspaced "$o/ids"
}
left='[]' git='[]' n=0
# What the last backup could not give is still said while its note is there.
if [ -e "$work/RESTORE.md" ] && [ -e "$kept/left.json" ]; then left=$(jq -c . "$kept/left.json"); fi
leave() { left=$(jq -c --arg p "$1" --arg w "$2" '. + [{path: $p, why: $w}]' <<< "$left"); }
[ -f "$p/$session.jsonl" ] || { echo "there is no such session" >&2; exit 1; }
masked "$p/$session.jsonl" "$o/session.jsonl" || [ $? = 3 ]
while IFS= read -r -d '' f; do # what its subagents wrote
  to=$o/session/${f#"$p"/}
  if ! asked printf %s "${f#"$p"/}"; then leave "the session" "a file beside it has a value in its name that was handed over"; continue; fi
  mkdir -p "${to%/*}"
  masked "$f" "$to" || [ $? = 3 ]
done < <(find "$p" -mindepth 2 -type f -size -20M -print0)

export GIT_OPTIONAL_LOCKS=0 GIT_TERMINAL_PROMPT=0
# What git shows the mask must be what the backup carries, whatever a checkout's
# own config says: no hooks, no fsmonitor, no replaced objects, no grafts, no
# pager, and no more in a pack than rev-list names. A textconv, an external
# diff, colours and a relative diff are turned off at the diff below; settings
# given here win over the checkout's.
export GIT_NO_REPLACE_OBJECTS=1 GIT_GRAFT_FILE=$o/none GIT_PAGER=cat PAGER=cat GIT_CONFIG_COUNT=4 \
  GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0=/dev/null \
  GIT_CONFIG_KEY_1=core.fsmonitor GIT_CONFIG_VALUE_1=false \
  GIT_CONFIG_KEY_2=pack.useSparse GIT_CONFIG_VALUE_2=false \
  GIT_CONFIG_KEY_3=diff.relative GIT_CONFIG_VALUE_3=false
plain=(--no-textconv --no-ext-diff --no-color --no-relative -U3) # git apply wants the lines around a change, whatever diff.context says
declare -A first # a repo's own folder → its first checkout: the others are worktrees of that one
while IFS= read -r -d '' g; do
  r=${g%/.git}; at=${r#"$work"}; at=${at#/}; at=${at:-.}
  n=$((n + 1))
  cd "$r"
  if ! repo=$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null); then leave "$at" "git cannot read it"; continue; fi
  head=$(git rev-parse -q --verify HEAD || :)
  url=$(git remote get-url origin 2>/dev/null || :)
  if [ -z "$head" ]; then leave "$at" "it has no commit"; continue; fi
  of=${first[$repo]:-}
  if [ -z "$of" ]; then
    first[$repo]=$at refs=(--branches HEAD '--glob=refs/devpod-stash/*') not=(--remotes)
    # Of its stashes git itself names the newest alone.
    i=0
    while IFS= read -r c; do i=$((i + 1)); git update-ref "refs/devpod-stash/$i" "$c"; done < <(git rev-list -g refs/stash -- 2>/dev/null)
  else refs=(HEAD) not=(--branches --remotes); fi # its branches are in the first one's
  if [ -n "$(git rev-list -n 1 "${refs[@]}" --not "${not[@]}")" ]; then
    if git bundle create -q "$o/bundle" "${refs[@]}" --not --remotes; then
      is=0; carried "$o/bundle" || is=$?
      case $is in
        0) mv "$o/bundle" "$o/git/$n.bundle" ;;
        3) leave "$at" "its unpushed commits have a value in them that was handed over" ;;
        *) leave "$at" "its unpushed commits could not be read" ;;
      esac
    else leave "$at" "its commits could not be bundled"; fi
  fi
  [ -n "$of" ] || git for-each-ref --format='delete %(refname)' refs/devpod-stash/ | git update-ref --stdin
  : > "$o/diff"
  cp "$(git rev-parse --git-path index)" "$o/index"
  if GIT_INDEX_FILE=$o/index git add -A . 2>/dev/null &&
    GIT_INDEX_FILE=$o/index git diff --cached --binary "${plain[@]}" HEAD > "$o/diff"; then
    if [ -s "$o/diff" ]; then
      is=0; changed "$o/diff" || is=$?
      case $is in
        0) cp "$o/diff" "$o/git/$n.diff" ;;
        3) leave "$at" "what is not committed has a value in it that was handed over" ;;
        *) leave "$at" "what is not committed could not be read" ;;
      esac
    fi
  else leave "$at" "what is not committed could not be read"; fi
  git=$(jq -c --arg n "$n" --arg p "$at" --arg u "$url" --arg h "$head" --arg b "$(git symbolic-ref -q --short HEAD || :)" --arg of "$of" \
    '. + [{n: $n, path: $p, url: $u, head: $h, branch: $b, of: $of}]' <<< "$git")
done < <(for t in d f; do find "$work" -maxdepth 4 -name .git -type $t -prune -print0 | sort -z; done)
# What could not be put back the last time goes along until its files in ~/work/restore are removed.
for e in "$kept"/*.entry; do
  k=${e##*/}; k=${k%.entry}
  [ -e "$e" ] && { [ -e "$work/restore/$k.bundle" ] || [ -e "$work/restore/$k.diff" ]; } || continue
  n=$((n + 1)); at=$(jq -r .path "$e")
  for x in bundle diff; do
    [ -e "$kept/$k.$x" ] || continue
    if clean "$kept/$k.$x"; then cp "$kept/$k.$x" "$o/git/$n.$x"
    else leave "$at" "its $x from the last backup has a value in it that was handed over"; fi
  done
  git=$(jq -c --arg n "$n" --slurpfile e "$e" '. + [$e[0] + {n: $n}]' <<< "$git")
done
cd "$o"
pack() {
  jq -cn --arg c "$chat" --arg s "$session" --argjson g "$git" --argjson l "$left" '{v: 1, chat: $c, session: $s, git: $g, left_out: $l}' > manifest.raw
  masked manifest.raw manifest.json || [ $? = 3 ]
  tar -c --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -f - manifest.json session.jsonl session git | gzip -n > backup.part
}
pack
if [ "$(stat -c %s backup.part)" -gt "$most" ]; then # the chat itself is worth more than nothing
  rm -rf ./git; mkdir git
  leave . "with the work of its checkouts it is too large"; git='[]'; pack
fi
size=$(stat -c %s backup.part)
[ "$size" -le "$most" ] || { echo "the session alone has $size bytes" >&2; exit 1; }
sum=$(sha256sum < backup.part)
sum=${sum%% *}
mv backup.part "$HOME/.devpod/backup-$sum.tar.gz"
cd "$HOME"
find .devpod -maxdepth 1 -name 'backup-*.tar.gz' ! -name "backup-$sum.tar.gz" -delete
rm -rf .devpod/export
echo "$sum $size"
