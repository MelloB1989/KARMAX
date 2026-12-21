package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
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
}

// snapRefPrefix is where a task's snapshots live in its shared repo, one ref per snapshot.
const snapRefPrefix = "refs/fleet/snap/"

// snapTimeout bounds one worker's snapshot; snapPassTimeout a whole pass.
const (
	snapTimeout     = 45 * time.Second
	snapPassTimeout = 10 * time.Minute
)

// tickSnapshots starts a pass when one is due: a snapshot of each working task, then the closed tasks' old ones dropped.
func (f *Fleet) tickSnapshots(ctx context.Context, now time.Time) {
	c := f.cfg.Snapshots
	if !c.On() || now.Sub(f.snaps.last) < c.Every || !f.snaps.mu.TryLock() {
		return
	}
	f.snaps.last = now
	f.snaps.wg.Add(1)
	go func() {
		defer f.snaps.wg.Done()
		defer f.snaps.mu.Unlock()
		pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapPassTimeout)
		defer cancel()
		f.takeSnapshots(pctx, now)
		f.dropSnapshots(pctx, now)
	}()
}

// takeSnapshots snapshots the worktree of every open task that has a repo.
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
		if _, ok := f.cfg.Worker(t.Agent); !ok {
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
	name, slot := config.SplitWorker(t.Agent)
	repoDir := filepath.Join(f.cfg.Code, t.Repo)
	maxFile := f.cfg.Snapshots.MaxFileBytes
	if maxFile <= 0 {
		maxFile = 1 << 20
	}
	in := f.snaps.in
	if in == nil {
		in = f.rshHost
	}
	out, err := in(ctx, t.Agent, snapScript, t.ID, repoDir, strconv.FormatInt(maxFile, 10), name, agent.SlotDir(slot))
	if err != nil {
		return nil, err
	}
	line := strings.TrimSpace(string(out))
	if line == "" {
		return nil, nil
	}
	p := strings.Split(line, "\t")
	if len(p) != 7 || !strings.HasPrefix(p[0], snapRefPrefix+t.ID+"/") {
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

// dropSnapshots forgets the snapshots of closed tasks older than snapshots.keep, and deletes their refs.
func (f *Fleet) dropSnapshots(ctx context.Context, now time.Time) {
	tasks, err := f.db.SnapshotTasks()
	if err != nil {
		f.Log("snapshots: %v", err)
		return
	}
	for _, id := range tasks {
		t, err := f.db.Task(id)
		if err != nil || t.Closed.IsZero() {
			continue
		}
		snaps, err := f.db.Snapshots(id)
		if err != nil || len(snaps) == 0 {
			continue
		}
		refs, err := f.db.DropSnapshotsBefore(id, now.Add(-f.cfg.Snapshots.Keep))
		if err != nil {
			f.Log("drop snapshots of %s: %v", id, err)
			continue
		}
		dir := filepath.Join(f.cfg.Code, snaps[0].Repo)
		for _, ref := range refs {
			if !strings.HasPrefix(ref, snapRefPrefix) {
				continue
			}
			if _, err := f.git(ctx, dir, "update-ref", "-d", ref); err != nil {
				f.Log("delete %s: %v", ref, err)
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

// snapScript snapshots a task's worktree in its agent's container: $1 the
// task, $2 the shared repo, $3 the size past which a changed file is left
// out, $4 the agent, $5 the slot's directory. The worktree is the one of
// the agent's, on that repo, the slot's current session named last. Its
// changes, untracked files too, become a commit on HEAD (as git stash create
// would, without touching the index or the worktree) at
// refs/fleet/snap/<task>/<n>. It prints ref, commit, head, branch, files,
// added and deleted, tab-separated, or nothing when there is nothing new.
const snapScript = `set -u
W="${FLEET_WORK:-/work}/.fleet${5:+/$5}"
common=$(git -C "$2" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || exit 0
sid=$(cat "$W/current" 2>/dev/null)
tr=""
if [ -n "$sid" ]; then
  for t in "$HOME"/.claude/projects/*/"$sid".jsonl; do [ -f "$t" ] && tr=$t; done
fi
[ -n "$tr" ] || exit 0
best="" at=0
for d in "${FLEET_WORK:-/work}"/wt/*/ "$(dirname "$2")/.worktrees/$4"/*/; do
  d=${d%/}
  [ -e "$d/.git" ] || continue
  c=$(git -C "$d" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || continue
  [ "$c" = "$common" ] || continue
  n=$(grep -nF -e "$d/" -e "$d\"" -e "$d " -e "$d\\" -- "$tr" 2>/dev/null | tail -n 1 | cut -d: -f1)
  [ -n "$n" ] && [ "$n" -gt "$at" ] && { best=$d; at=$n; }
done
[ -n "$best" ] || exit 0
cd "$best" || exit 1
head=$(git rev-parse -q --verify 'HEAD^{commit}') || exit 0
branch=$(git rev-parse --abbrev-ref HEAD 2>/dev/null)
idx=$(mktemp) || exit 1
trap 'rm -f "$idx"' EXIT
cp "$(git rev-parse --path-format=absolute --git-path index)" "$idx" 2>/dev/null || rm -f "$idx"
export GIT_INDEX_FILE="$idx"
task=$1 maxb=$3
set --
while IFS= read -r f; do
  [ -f "$f" ] && [ "$(stat -c %s -- "$f")" -gt "$maxb" ] && set -- "$@" ":(exclude,literal)$f"
done <<EOF
$(git -c core.quotepath=false ls-files -m -o --exclude-standard)
EOF
git add -A -- . "$@" >/dev/null || exit 1
tree=$(git write-tree) || exit 1
[ "$tree" = "$(git rev-parse "$head^{tree}")" ] && exit 0
pre="refs/fleet/snap/$task"
last=$(git for-each-ref --format='%(refname:lstrip=4)' "$pre/" | sort -n | tail -n 1)
if [ -n "$last" ] && [ "$(git rev-parse "$pre/$last^{tree}" 2>/dev/null)" = "$tree" ]; then exit 0; fi
n=$(( ${last:-0} + 1 ))
sha=$(GIT_AUTHOR_NAME=fleet GIT_AUTHOR_EMAIL=fleet@example.invalid GIT_COMMITTER_NAME=fleet GIT_COMMITTER_EMAIL=fleet@example.invalid \
  git commit-tree --no-gpg-sign -p "$head" -m "snapshot $n of $task" "$tree") || exit 1
git update-ref -m "fleet snapshot" "$pre/$n" "$sha" "" || exit 1
st=$(git diff --numstat "$head" "$sha" | awk '{f++; if ($1 != "-") a += $1; if ($2 != "-") d += $2} END {printf "%d\t%d\t%d", f, a, d}')
printf '%s\t%s\t%s\t%s\t%s\n' "$pre/$n" "$sha" "$head" "$branch" "$st"
`
