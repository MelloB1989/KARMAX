package daemon

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// snapState is the snapshots and diffs part's state.
type snapState struct {
	mu   sync.Mutex // held by a pass; a tick that finds it held skips
	wg   sync.WaitGroup
	last time.Time
	// in runs a script in a worker's container; nil is rshHost (tests replace it).
	in func(ctx context.Context, worker, script string, args ...string) ([]byte, error)
	// maxDiff caps a diff's text; 0 is gitdiff.DefaultMaxBytes.
	maxDiff int
	noted   sync.Map // what was logged once: a sandbox agent, a skipped task
}

// snapRefPrefix is where a task's snapshots live in its shared repo, one ref per snapshot.
const snapRefPrefix = "refs/fleet/snap/"

// snapTimeout bounds one worker's snapshot (the script's own timeout is 40s); snapPassTimeout a whole pass.
const (
	snapTimeout     = 50 * time.Second
	snapPassTimeout = 10 * time.Minute
)

// tickSnapshots starts a pass when one is due: a snapshot of each working task, then the closed tasks' old ones dropped.
func (f *Fleet) tickSnapshots(ctx context.Context, now time.Time) {
	c := f.cfg.Snapshots
	if !c.On() || now.Sub(f.snaps.last) < c.Every || !f.snaps.mu.TryLock() {
		return
	}
	started := f.goPass(&f.snaps.wg, func(ctx context.Context) {
		defer f.snaps.mu.Unlock()
		pctx, cancel := context.WithTimeout(ctx, snapPassTimeout)
		defer cancel()
		f.takeSnapshots(pctx, now)
		f.dropSnapshots(pctx, now)
	})
	if !started {
		f.snaps.mu.Unlock()
		return
	}
	f.snaps.last = now
}

// noteOnce logs a line the first time key is seen.
func (f *Fleet) noteOnce(key, format string, args ...any) {
	if _, seen := f.snaps.noted.LoadOrStore(key, true); !seen {
		f.Log(format, args...)
	}
}

// workTree reports whether repo's directory is in a git checkout, running no git; one that is not is logged when that changes.
func (f *Fleet) workTree(repo string) bool {
	code := filepath.Clean(f.cfg.Code)
	for p := filepath.Join(code, repo); p != code && p != filepath.Dir(p); p = filepath.Dir(p) {
		if _, err := os.Stat(filepath.Join(p, ".git")); err == nil {
			f.snaps.noted.Delete("worktree " + repo)
			return true
		}
	}
	f.noteOnce("worktree "+repo, "snapshots: %s is not a git work tree; skipped", repo)
	return false
}

// takeSnapshots snapshots the worktree of every open task that has a repo,
// on a worker whose container runs and answers.
func (f *Fleet) takeSnapshots(ctx context.Context, now time.Time) {
	tasks, err := f.db.Tasks(true, "", 0)
	if err != nil {
		f.Log("snapshots: %v", err)
		return
	}
	for _, t := range tasks {
		if t.Repo == "" || t.Agent == "" {
			continue
		}
		w, ok := f.cfg.Worker(t.Agent)
		switch {
		case !ok:
			continue
		case w.Sandbox:
			// its code is its own copy under /work/code, which fleetd cannot read, and what it prints is the guest's to fake
			f.noteOnce("sandbox "+w.Agent, "snapshots: %s is a sandbox agent; its worktrees are not snapshotted", w.Agent)
			continue
		case !validTaskRef(t.ID):
			f.noteOnce("id "+t.ID, "snapshots: task id %q is not a ref name; not snapshotted", t.ID)
			continue
		}
		st := f.State(t.Agent)
		if st.Phase == reconcile.Down || st.Phase == reconcile.CodeMissing || st.Phase == reconcile.Unreachable || !st.UnreachableSince.IsZero() {
			continue
		}
		if !f.workTree(t.Repo) {
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, snapTimeout)
		_, err := f.snapshot(sctx, t, now)
		cancel()
		if err != nil {
			f.Log("snapshot %s on %s: %v", t.ID, t.Agent, err)
		}
	}
}

// snapshot takes one snapshot of t's worktree; nil when there was nothing new to record.
func (f *Fleet) snapshot(ctx context.Context, t ledger.Task, now time.Time) (*ledger.Snapshot, error) {
	c := f.cfg.Snapshots
	name, slot := config.SplitWorker(t.Agent)
	repoDir := filepath.Join(f.cfg.Code, t.Repo)
	maxFile, maxUntracked, deny := c.MaxFileBytes, c.MaxUntracked, c.Deny
	if maxFile <= 0 {
		maxFile = 1 << 20
	}
	if maxUntracked <= 0 {
		maxUntracked = 5000
	}
	if deny == nil {
		deny = config.SnapshotDeny
	}
	var sibs []string
	for _, s := range f.cfg.Siblings(t.Agent) {
		_, k := config.SplitWorker(s)
		sibs = append(sibs, cmp.Or(agent.SlotDir(k), "."))
	}
	args := []string{snapScript, t.ID, repoDir, strconv.FormatInt(maxFile, 10), name, agent.SlotDir(slot),
		strconv.Itoa(maxUntracked), strings.Join(sibs, " ")}
	for _, p := range deny {
		args = append(args, denySpecs(p)...)
	}
	in := f.snaps.in
	if in == nil {
		in = f.rshHost
	}
	out, err := in(ctx, t.Agent, snapRun, args...)
	if err != nil {
		return nil, err
	}
	line := strings.TrimSpace(string(out))
	if line == "" {
		return nil, nil
	}
	if why, ok := strings.CutPrefix(line, "skip\t"); ok {
		f.noteOnce("skip "+t.ID, "snapshot %s on %s: skipped: %s", t.ID, t.Agent, clip(why, 200))
		return nil, nil
	}
	p := strings.Split(line, "\t")
	if len(p) != 7 || !strings.HasPrefix(p[0], snapRefPrefix+t.ID+"/") || !validRefName(p[0]) ||
		!shaRe.MatchString(p[1]) || !shaRe.MatchString(p[2]) || (p[3] != "" && !validRefName(p[3])) {
		return nil, fmt.Errorf("snapshot script said %q", clip(line, 200))
	}
	s := ledger.Snapshot{Task: t.ID, Agent: t.Agent, Repo: t.Repo, Ref: p[0], Head: p[2], Branch: p[3], Base: f.taskBase(t.ID), At: now}
	if p[3] == "HEAD" {
		s.Branch = "" // detached
	}
	s.Files, _ = strconv.Atoi(p[4])
	s.Added, _ = strconv.Atoi(p[5])
	s.Deleted, _ = strconv.Atoi(p[6])
	if s.ID, err = f.db.AddSnapshot(s); err != nil {
		return nil, err
	}
	return &s, nil
}

// denySpecs is a gitignore-style deny pattern as glob pathspecs: anywhere in
// the tree unless it starts with "/", and everything under a match.
func denySpecs(p string) []string {
	p = strings.TrimSpace(p)
	if p == "" || strings.ContainsAny(p, "\x00\n") || strings.HasPrefix(p, ":") {
		return nil
	}
	p = strings.TrimSuffix(p, "/")
	if rest, ok := strings.CutPrefix(p, "/"); ok {
		return []string{rest, rest + "/**"}
	}
	return []string{"**/" + p, "**/" + p + "/**"}
}

var shaRe = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// validTaskRef is a task id that is safe as a directory name and a ref component.
func validTaskRef(id string) bool {
	return inboxName.MatchString(id) && validRefName(id)
}

// validRefName follows git check-ref-format for a name without a leading "refs/" requirement.
func validRefName(s string) bool {
	if s == "" || s == "@" || strings.HasSuffix(s, ".") || strings.HasSuffix(s, "/") ||
		strings.Contains(s, "..") || strings.Contains(s, "@{") || strings.Contains(s, "//") ||
		strings.ContainsAny(s, " ~^:?*[\\\x7f") {
		return false
	}
	for _, r := range s {
		if r < 0x20 {
			return false
		}
	}
	for _, c := range strings.Split(s, "/") {
		if strings.HasPrefix(c, ".") || strings.HasSuffix(c, ".lock") {
			return false
		}
	}
	return true
}

// dropSnapshots deletes the refs of closed tasks' snapshots older than
// snapshots.keep, and any of their refs the ledger does not know, then
// forgets those snapshots. The refs are listed from the repo, so one left
// behind by an earlier pass is deleted too.
func (f *Fleet) dropSnapshots(ctx context.Context, now time.Time) {
	tasks, err := f.db.SnapshotTasks()
	if err != nil {
		f.Log("snapshots: %v", err)
		return
	}
	cut := now.Add(-f.cfg.Snapshots.Keep)
	for _, id := range tasks {
		t, err := f.db.Task(id)
		if err != nil || t.Closed.IsZero() {
			continue
		}
		snaps, err := f.db.Snapshots(id)
		if err != nil || len(snaps) == 0 {
			continue
		}
		keep := map[string]bool{}
		for _, s := range snaps {
			if !s.At.Before(cut) {
				keep[s.Ref] = true
			}
		}
		if !f.workTree(snaps[0].Repo) {
			continue
		}
		dir := filepath.Join(f.cfg.Code, snaps[0].Repo)
		out, err := f.git(ctx, dir, "for-each-ref", "--format=%(refname)", snapRefPrefix+id+"/")
		if err != nil {
			f.Log("snapshot refs of %s: %v", id, err)
			continue
		}
		ok := true
		for _, ref := range strings.Fields(out) {
			if keep[ref] || !strings.HasPrefix(ref, snapRefPrefix+id+"/") {
				continue
			}
			if _, err := f.git(ctx, dir, "update-ref", "-d", "--end-of-options", ref); err != nil {
				f.Log("delete %s: %v", ref, err)
				ok = false
			}
		}
		if !ok {
			continue // the next pass tries again, with the ledger's rows still there
		}
		if _, err := f.db.DropSnapshotsBefore(id, cut); err != nil {
			f.Log("drop snapshots of %s: %v", id, err)
		}
	}
	f.sweepSnapRefs(ctx, tasks, cut)
}

// sweepSnapRefs deletes the snapshot refs of tasks closed before cut that have no ledger rows (an add that failed after its ref,
// a ledger restored from before), in every repo a task worked in.
func (f *Fleet) sweepSnapRefs(ctx context.Context, withRows []string, cut time.Time) {
	repos, err := f.db.TaskRepos()
	if err != nil {
		f.Log("snapshots: %v", err)
		return
	}
	closed := map[string]bool{}
	for _, repo := range repos {
		if ctx.Err() != nil {
			return
		}
		if filepath.IsAbs(repo) || slices.Contains(strings.Split(filepath.ToSlash(repo), "/"), "..") {
			continue
		}
		if !f.workTree(repo) {
			continue
		}
		dir := filepath.Join(f.cfg.Code, repo)
		out, err := f.git(ctx, dir, "for-each-ref", "--format=%(refname)", snapRefPrefix)
		if err != nil {
			f.Log("snapshot refs in %s: %v", repo, err)
			continue
		}
		for _, ref := range strings.Fields(out) {
			id, _, ok := strings.Cut(strings.TrimPrefix(ref, snapRefPrefix), "/")
			if !ok || !strings.HasPrefix(ref, snapRefPrefix) || !validRefName(ref) || slices.Contains(withRows, id) {
				continue
			}
			gone, seen := closed[id]
			if !seen {
				t, err := f.db.Task(id)
				gone = err == nil && t != nil && !t.Closed.IsZero() && t.Closed.Before(cut)
				closed[id] = gone
			}
			if !gone {
				continue // open, closed within snapshots.keep, or not this fleet's
			}
			if _, err := f.git(ctx, dir, "update-ref", "-d", "--end-of-options", ref); err != nil {
				f.Log("delete %s in %s: %v", ref, repo, err)
			}
		}
	}
}

// taskBase is the branch a task's work is measured against: its project's base, or main.
func (f *Fleet) taskBase(task string) string {
	if pt, err := f.db.PlanTaskOf(task); err == nil && pt != nil {
		if p, err := f.db.Project(pt.Project); err == nil && p.Base != "" {
			return p.Base
		}
	}
	return "main"
}

// snapRun runs the script ($1) under timeout in the container, so a stuck git dies there and not only fleetd's wait.
const snapRun = `s=$1; shift; exec timeout -k 5 40 sh -c "$s" sh "$@"`

// snapScript snapshots a task's worktree in its agent's container: $1 the
// task, $2 the shared repo, $3 the size past which a changed file is left
// out, $4 the agent, $5 the slot's directory, $6 the most untracked files,
// $7 the sibling slots' directories ("." for slot 1's), then the deny-list
// as glob pathspecs. The worktree is the one of the agent's, on that repo,
// that the slot's session's last cwd is in, else the one it named last; one
// a sibling slot is on is never picked. Its changes, untracked files too but
// neither big nor denied ones, become a commit on HEAD (as git stash create
// would, without touching the index or the worktree) at
// refs/fleet/snap/<task>/<n>. Denied and big paths already staged are put
// back to HEAD's in the temp index. Git runs without hooks, fsmonitor or
// filters. It prints ref, commit, head, branch, files, added and deleted,
// tab-separated; "skip", a tab and why; or nothing when there is nothing new.
const snapScript = `set -u
task=$1 repo=$2 maxb=$3 agent=$4 slot=$5 maxu=$6 sibs=$7
shift 7
F="${FLEET_WORK:-/work}/.fleet"
common=$(git -C "$repo" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || exit 0
transcript() {
  sid=$(cat "$F${1:+/$1}/current" 2>/dev/null) || return 0
  [ -n "$sid" ] || return 0
  for t in "$HOME"/.claude/projects/*/"$sid".jsonl; do [ -f "$t" ] && echo "$t"; done | tail -n 1
}
cands=""
for d in "${FLEET_WORK:-/work}"/wt/*/ "$(dirname "$repo")/.worktrees/$agent"/*/; do
  d=${d%/}
  [ -e "$d/.git" ] || continue
  c=$(git -C "$d" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || continue
  [ "$c" = "$common" ] && cands="$cands$d
"
done
pick() {
  cwd=$(tac -- "$1" | grep -m 1 -o '"cwd":"[^"]*"' | sed 's/^"cwd":"//; s/"$//')
  best="" at=0
  while IFS= read -r d; do
    [ -n "$d" ] || continue
    case "
$2" in *"
$d
"*) continue ;; esac
    case "$cwd/" in "$d"/*) echo "$d"; return ;; esac
    n=$(grep -nF -e "$d/" -e "$d\"" -e "$d " -e "$d\\" -- "$1" 2>/dev/null | tail -n 1 | cut -d: -f1)
    [ -n "$n" ] && [ "$n" -gt "$at" ] && { best=$d; at=$n; }
  done <<EOF
$cands
EOF
  echo "$best"
}
tr=$(transcript "$slot")
[ -n "$tr" ] || exit 0
used=""
for s in $sibs; do
  [ "$s" = . ] && s=""
  st=$(transcript "$s")
  [ -n "$st" ] && used="$used$(pick "$st" "")
"
done
best=$(pick "$tr" "$used")
[ -n "$best" ] || exit 0
cd "$best" || exit 1
set -f
nof=""
for k in $(git config --name-only --get-regexp '^filter\.'); do nof="$nof -c $k="; done
g() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.quotepath=false $nof "$@"; }
head=$(g rev-parse -q --verify 'HEAD^{commit}') || exit 0
branch=$(g rev-parse --abbrev-ref HEAD 2>/dev/null)
tmp=$(mktemp -d) || exit 1
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' INT TERM
cp "$(g rev-parse --path-format=absolute --git-path index)" "$tmp/index" 2>/dev/null
export GIT_INDEX_FILE="$tmp/index"
g ls-files -z -t -m -o --exclude-standard >"$tmp/ls" || exit 1
u=$(grep -zc '^? ' "$tmp/ls")
if [ "$u" -gt "$maxu" ]; then printf 'skip\t%s untracked files, more than %s\n' "$u" "$maxu"; exit 0; fi
{
  printf '.\0'
  for p; do printf ':(exclude,glob,icase)%s\0' "$p"; done
  sed -z 's|^..|./|' "$tmp/ls" | xargs -0 -r sh -c 'exec find "$@" -maxdepth 0 -type f -size +'"$maxb"'c -print0 2>/dev/null' sh |
    sed -z 's|^\./|:(exclude,literal)|'
} >"$tmp/add"
g add -A --pathspec-from-file="$tmp/add" --pathspec-file-nul >/dev/null 2>&1 || { printf 'skip\tgit add failed (a nested repo with no commit?)\n'; exit 0; }
g diff --cached -z --name-only --no-renames "$head" >"$tmp/names" || exit 1
GIT_LITERAL_PATHSPECS=1 xargs -0 -r -a "$tmp/names" git -c core.fsmonitor=false ls-files -s -z -- >"$tmp/staged" || exit 1
awk 'BEGIN { RS = "\0"; ORS = "\n" } { t = index($0, "\t"); if (t == 0 || index(substr($0, t + 1), "\n")) bad = 1; else { split(substr($0, 1, t - 1), h, " "); if (h[1] != "160000") print h[2] " " substr($0, t + 1) } } END { exit bad }' "$tmp/staged" >"$tmp/shas" || { printf 'skip\ta changed path contains a newline\n'; exit 0; }
g cat-file --batch-check='%(objectsize) %(rest)' <"$tmp/shas" >"$tmp/sizes" || exit 1
{
  for p; do printf ':(glob,icase)%s\0' "$p"; done
  awk -v m="$maxb" 'BEGIN { ORS = "\0" } $1 + 0 > m + 0 { sub(/^[^ ]* /, ""); print ":(literal)" $0 }' "$tmp/sizes"
} >"$tmp/out"
if [ -s "$tmp/out" ]; then g reset -q "$head" --pathspec-from-file="$tmp/out" --pathspec-file-nul >/dev/null || exit 1; fi
tree=$(g write-tree) || exit 1
[ "$tree" = "$(g rev-parse "$head^{tree}")" ] && exit 0
pre="refs/fleet/snap/$task"
last=0
for ref in $(g for-each-ref --format='%(refname)' "$pre/"); do
  n=${ref##*/}
  case $n in '' | *[!0-9]*) continue ;; esac
  [ "$n" -gt "$last" ] && last=$n
done
if [ "$last" -gt 0 ] && [ "$(g rev-parse "$pre/$last^{tree}" 2>/dev/null)" = "$tree" ]; then exit 0; fi
n=$((last + 1))
sha=$(GIT_AUTHOR_NAME=fleet GIT_AUTHOR_EMAIL=fleet@example.invalid GIT_COMMITTER_NAME=fleet GIT_COMMITTER_EMAIL=fleet@example.invalid \
  g commit-tree --no-gpg-sign -p "$head" -m "snapshot $n of $task" "$tree") || exit 1
g update-ref -m "fleet snapshot" "$pre/$n" "$sha" "" || exit 1
st=$(g diff --no-ext-diff --no-textconv --numstat "$head" "$sha" | awk '{f++; if ($1 != "-") a += $1; if ($2 != "-") d += $2} END {printf "%d\t%d\t%d", f, a, d}')
printf '%s\t%s\t%s\t%s\t%s\n' "$pre/$n" "$sha" "$head" "$branch" "$st"
`
