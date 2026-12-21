package cleanup

// GitSafe starts every script that runs git on what agents wrote (this
// package's, and agent's worktree scripts). git, and wt, which runs git,
// read no hooks, fsmonitor, untracked cache or signature checks from a
// repository's config, and see every untracked file. It defines:
//
//   - snap D [SKIP]: the tree of everything in D git would commit, but the
//     paths in SKIP (one a line), from a temporary index that hides nothing:
//     no assume-unchanged, no skip-worktree.
//   - base D: HEAD's tree, or the empty tree. D holds changes not committed
//     whenever snap and base differ, whatever git status says.
//   - reftime F T: F's mtime set to T (unix seconds, a fraction allowed), on
//     GNU and BSD alike; it fails when it cannot.
const GitSafe = `export GIT_TERMINAL_PROMPT=0 GIT_CONFIG_COUNT=5 \
  GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0=/dev/null \
  GIT_CONFIG_KEY_1=core.fsmonitor GIT_CONFIG_VALUE_1=false \
  GIT_CONFIG_KEY_2=core.untrackedCache GIT_CONFIG_VALUE_2=false \
  GIT_CONFIG_KEY_3=log.showSignature GIT_CONFIG_VALUE_3=false \
  GIT_CONFIG_KEY_4=status.showUntrackedFiles GIT_CONFIG_VALUE_4=all
git() { command git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.untrackedCache=false -c log.showSignature=false -c status.showUntrackedFiles=all "$@"; }
snap() {
	_i=$(mktemp) || return 1
	cp "$(git -C "$1" rev-parse --path-format=absolute --git-path index)" "$_i" 2>/dev/null || rm -f "$_i"
	# update-index takes one of the two a pass.
	if git -C "$1" ls-files -z | GIT_INDEX_FILE=$_i git -C "$1" update-index -z --no-assume-unchanged --stdin >/dev/null 2>&1 &&
		git -C "$1" ls-files -z | GIT_INDEX_FILE=$_i git -C "$1" update-index -z --no-skip-worktree --stdin >/dev/null 2>&1 &&
		GIT_INDEX_FILE=$_i git -C "$1" add -A >/dev/null 2>&1; then :; else rm -f "$_i"; return 1; fi
	printf '%s\n' "$2" | while IFS= read -r _p; do
		[ -z "$_p" ] || GIT_INDEX_FILE=$_i git -C "$1" update-index --force-remove -- "$_p" >/dev/null 2>&1
	done
	GIT_INDEX_FILE=$_i git -C "$1" write-tree
	_r=$?
	rm -f "$_i"
	return $_r
}
base() { git -C "$1" rev-parse -q --verify 'HEAD^{tree}' 2>/dev/null || git hash-object -t tree /dev/null; }
reftime() {
	touch -d "@$2" "$1" 2>/dev/null && return 0
	_s=$(TZ=UTC0 date -d "@${2%%.*}" +%Y%m%d%H%M.%S 2>/dev/null || TZ=UTC0 date -r "${2%%.*}" +%Y%m%d%H%M.%S 2>/dev/null) || return 1
	TZ=UTC0 touch -t "$_s" "$1" 2>/dev/null
}
`
