package cleanup

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// HostGit is sgit on fleetd's machine: git through safegit's gate, by the
// program's own helper (HostEnv names it).
const HostGit = `export GIT_TERMINAL_PROMPT=0
sgit() { "$FLEET_SAFEGIT" ` + safegit.HelperArg + ` "$@"; }
`

// RunHost runs a script that starts with HostGit on this machine, in a
// temporary directory of its own: its mktemp files, and the only place the
// helper takes a GIT_INDEX_FILE from (safegit.TempEnv). Its git asks this
// process for each command (safegit.HelperEnv). wt is not run there: its git
// would not go through the gate. Where the gate runs git in its sandbox, the
// box cannot see that index and a snapshot fails: the worktree is kept.
func RunHost(ctx context.Context, script string, args ...string) ([]byte, error) {
	tmp, err := os.MkdirTemp("", "fleet-git-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	senv, stop, err := safegit.HelperEnv(ctx)
	if err != nil {
		return nil, err
	}
	defer stop()
	cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", script, "sh"}, args...)...)
	cmd.Env = append(append(os.Environ(), "FLEET_SAFEGIT="+safegit.HelperArgv()[0], "FLEET_NO_WT=1", "TMPDIR="+tmp, safegit.TempEnv+"="+tmp), senv...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// GitHelpers follows ContainerGit or HostGit in every script that looks at
// what agents wrote. It defines:
//
//   - snap D [SKIP]: the tree of everything in D git would commit, but the
//     paths in the file SKIP (NUL-separated), from a temporary index that
//     hides nothing: no assume-unchanged, no skip-worktree. It fails when git would not
//     use the temporary index (a gate that drops GIT_INDEX_FILE).
//   - base D: HEAD's tree, or the empty tree. D holds changes not committed
//     whenever snap and base differ, whatever git status says.
//   - reftime F T: F's mtime set to T (unix seconds, a fraction allowed), on
//     GNU and BSD alike; it fails when it cannot.
const GitHelpers = `snap() {
	_i=$(mktemp) || return 1
	cp "$(sgit -C "$1" rev-parse --path-format=absolute --git-path index)" "$_i" 2>/dev/null || rm -f "$_i"
	if [ "$(GIT_INDEX_FILE=$_i sgit -C "$1" rev-parse --git-path index 2>/dev/null)" != "$_i" ]; then rm -f "$_i"; return 1; fi
	# add first resolves a conflict's stages, which update-index refuses to
	# mark; update-index takes one of the two a pass.
	GIT_INDEX_FILE=$_i sgit -C "$1" add -A >/dev/null 2>&1
	if sgit -C "$1" ls-files -z | GIT_INDEX_FILE=$_i sgit -C "$1" update-index -z --no-assume-unchanged --stdin >/dev/null 2>&1 &&
		sgit -C "$1" ls-files -z | GIT_INDEX_FILE=$_i sgit -C "$1" update-index -z --no-skip-worktree --stdin >/dev/null 2>&1 &&
		GIT_INDEX_FILE=$_i sgit -C "$1" add -A >/dev/null 2>&1; then :; else rm -f "$_i"; return 1; fi
	if [ -s "$2" ] && ! GIT_INDEX_FILE=$_i sgit -C "$1" update-index -z --force-remove --stdin <"$2" >/dev/null 2>&1; then rm -f "$_i"; return 1; fi
	GIT_INDEX_FILE=$_i sgit -C "$1" write-tree
	_r=$?
	rm -f "$_i"
	return $_r
}
base() { sgit -C "$1" rev-parse -q --verify 'HEAD^{tree}' 2>/dev/null || sgit -C "$1" hash-object -t tree /dev/null; }
reftime() {
	touch -d "@$2" "$1" 2>/dev/null && return 0
	_s=$(TZ=UTC0 date -d "@${2%%.*}" +%Y%m%d%H%M.%S 2>/dev/null || TZ=UTC0 date -r "${2%%.*}" +%Y%m%d%H%M.%S 2>/dev/null) || return 1
	TZ=UTC0 touch -t "$_s" "$1" 2>/dev/null
}
`
