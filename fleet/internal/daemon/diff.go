package daemon

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/gitdiff"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// maxCommits caps the commits a diff lists.
const maxCommits = 200

var commitRe = regexp.MustCompile(`^[0-9a-fA-F]{4,64}$`)

// diffTask is what a diff of a task needs: its shared repo, base and branch refs there, and its snapshots.
type diffTask struct {
	dir, base, head string // head is "" when the task's branch is not known yet
	snaps           []ledger.Snapshot
}

// Diff is a task's change, run on fleetd's machine in <code>/<repo>: its
// branch against its base (<base>...<branch>), one snapshot, or one commit,
// with the branch's commits and the task's snapshots.
func (f *Fleet) Diff(ctx context.Context, q fleetapi.DiffQuery) (*fleetapi.TaskDiff, error) {
	switch {
	case q.Snapshot < 0:
		return nil, fmt.Errorf("%w: snapshot %d", ErrBadInput, q.Snapshot)
	case q.Snapshot > 0 && q.Commit != "":
		return nil, fmt.Errorf("%w: a snapshot or a commit, not both", ErrBadInput)
	case q.Commit != "" && !commitRe.MatchString(q.Commit):
		return nil, fmt.Errorf("%w: commit %q", ErrBadInput, q.Commit)
	}
	dt, err := f.diffTask(ctx, q.Task)
	if err != nil {
		return nil, err
	}
	opts := gitdiff.Options{MaxBytes: f.snaps.maxDiff}
	if q.Path != "" {
		opts.Paths = []string{q.Path}
	}
	var d *fleetapi.Diff
	switch {
	case q.Snapshot > 0:
		var ref string
		for _, s := range dt.snaps {
			if snapNumber(s.Ref) == q.Snapshot {
				ref = s.Ref
			}
		}
		if ref == "" {
			return nil, fmt.Errorf("%w: %s has no snapshot %d", ErrNoTask, q.Task, q.Snapshot)
		}
		d, err = gitdiff.Diff(ctx, dt.dir, ref+"^", ref, opts)
	case q.Commit != "":
		sha, gerr := gitOut(ctx, dt.dir, "rev-parse", "--verify", "-q", q.Commit+"^{commit}")
		if gerr != nil || !dt.holds(ctx, q.Task, strings.TrimSpace(sha)) {
			return nil, fmt.Errorf("%w: no commit %s in task %s", ErrNoTask, q.Commit, q.Task)
		}
		d, err = gitdiff.Diff(ctx, dt.dir, q.Commit+"^", q.Commit, opts)
	case dt.head != "":
		d, err = gitdiff.Diff(ctx, dt.dir, dt.base, dt.head, opts)
	default:
		d = &fleetapi.Diff{Base: dt.base}
	}
	if err != nil {
		return nil, err
	}
	if q.Stat {
		for i := range d.Files {
			d.Files[i].Hunks = nil
		}
	}
	out := &fleetapi.TaskDiff{Diff: *d}
	if dt.head != "" {
		if out.Commits, err = commits(ctx, dt.dir, dt.base, dt.head); err != nil {
			return nil, err
		}
	}
	for _, s := range dt.snaps {
		out.Snapshots = append(out.Snapshots, fleetapi.SnapshotInfo{N: snapNumber(s.Ref), Ref: s.Ref, Head: s.Head,
			Files: s.Files, Added: s.Added, Deleted: s.Deleted, At: s.At})
	}
	return out, nil
}

// Timeline is a task's branch from its merge-base, its commits and its snapshots, oldest first.
func (f *Fleet) Timeline(ctx context.Context, task string) (*fleetapi.Timeline, error) {
	dt, err := f.diffTask(ctx, task)
	if err != nil {
		return nil, err
	}
	if dt.head != "" {
		return gitdiff.Timeline(ctx, dt.dir, dt.base, dt.head, snapRefPrefix+task)
	}
	tl := &fleetapi.Timeline{}
	for _, s := range dt.snaps {
		tl.Items = append(tl.Items, fleetapi.TimelineItem{Kind: fleetapi.TimelineSnapshot, Ref: s.Ref, Short: short(s.Ref), Subject: fmt.Sprintf("snapshot %d of %s", snapNumber(s.Ref), task), At: s.At})
	}
	return tl, nil
}

// diffTask finds a task's repo, base and branch: the branch it closed on, or the newest its snapshots saw.
func (f *Fleet) diffTask(ctx context.Context, id string) (*diffTask, error) {
	if id == "" {
		return nil, fmt.Errorf("%w: no task", ErrBadInput)
	}
	t, err := f.db.Task(id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w %s", ErrNoTask, id)
	}
	if err != nil {
		return nil, err
	}
	if t.Repo == "" {
		return nil, fmt.Errorf("%w: task %s has no repo", ErrBadInput, id)
	}
	dt := &diffTask{dir: filepath.Join(f.cfg.Code, t.Repo)}
	if dt.snaps, err = f.db.Snapshots(id); err != nil {
		return nil, err
	}
	base := f.taskBase(id)
	dt.base = firstRef(ctx, dt.dir, "origin/"+base, base)
	if dt.base == "" {
		return nil, fmt.Errorf("%w: no branch %s in %s", ErrNoTask, base, t.Repo)
	}
	branch := t.Branch
	for i := len(dt.snaps) - 1; branch == "" && i >= 0; i-- {
		branch = dt.snaps[i].Branch
	}
	if branch != "" {
		dt.head = firstRef(ctx, dt.dir, branch, "origin/"+branch)
	}
	return dt, nil
}

// holds reports whether commit is the task's: on its branch past its base, or one of its snapshots.
func (dt *diffTask) holds(ctx context.Context, task, commit string) bool {
	if out, err := gitOut(ctx, dt.dir, "for-each-ref", "--format=%(objectname)", snapRefPrefix+task+"/"); err == nil &&
		slices.Contains(strings.Fields(out), commit) {
		return true
	}
	if dt.head == "" {
		return false
	}
	if _, err := gitOut(ctx, dt.dir, "merge-base", "--is-ancestor", commit, dt.head); err != nil {
		return false
	}
	out, err := gitOut(ctx, dt.dir, "rev-list", "-n", "1", commit, "^"+dt.base, "--")
	return err == nil && strings.TrimSpace(out) == commit
}

// firstRef is the first of refs that names a commit in dir, "" when none does.
func firstRef(ctx context.Context, dir string, refs ...string) string {
	for _, r := range refs {
		if strings.HasPrefix(r, "-") {
			continue
		}
		if _, err := gitOut(ctx, dir, "rev-parse", "--verify", "-q", "--end-of-options", r+"^{commit}"); err == nil {
			return r
		}
	}
	return ""
}

// commits are the commits from base to head, oldest first, with their numstat totals.
func commits(ctx context.Context, dir, base, head string) ([]fleetapi.Commit, error) {
	out, err := gitOut(ctx, dir, "log", "--reverse", "-n", strconv.Itoa(maxCommits), "--no-color", "--numstat",
		"--format=%x01%H%x00%h%x00%an%x00%ct%x00%s", "--end-of-options", base+".."+head, "--")
	if err != nil {
		return nil, err
	}
	var cs []fleetapi.Commit
	for _, rec := range strings.Split(out, "\x01")[1:] {
		hdr, stat, _ := strings.Cut(rec, "\n")
		p := strings.SplitN(hdr, "\x00", 5)
		if len(p) != 5 {
			continue
		}
		sec, _ := strconv.ParseInt(p[3], 10, 64)
		c := fleetapi.Commit{Hash: p[0], Short: p[1], Author: p[2], At: time.Unix(sec, 0).UTC(), Subject: p[4]}
		for l := range strings.SplitSeq(stat, "\n") {
			n := strings.SplitN(l, "\t", 3)
			if len(n) != 3 {
				continue
			}
			c.Files++
			a, _ := strconv.Atoi(n[0])
			d, _ := strconv.Atoi(n[1])
			c.Added, c.Deleted = c.Added+a, c.Deleted+d
		}
		cs = append(cs, c)
	}
	return cs, nil
}

// snapNumber is n of refs/fleet/snap/<task>/<n>, 0 when ref is not one.
func snapNumber(ref string) int {
	n, err := strconv.Atoi(ref[strings.LastIndexByte(ref, '/')+1:])
	if err != nil || !strings.HasPrefix(ref, snapRefPrefix) {
		return 0
	}
	return n
}

// short is a ref's last element.
func short(ref string) string { return ref[strings.LastIndexByte(ref, '/')+1:] }

// gitOut is git's standard output in dir, git's first line of stderr in its error.
func gitOut(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitdiff.DefaultTimeout)
	defer cancel()
	var out, errb bytes.Buffer
	cmd, err := safegit.Command(ctx, dir, nil, append([]string{"-c", "core.quotepath=false"}, args...)...)
	if err != nil {
		return "", err
	}
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg, _, _ := strings.Cut(strings.TrimSpace(errb.String()), "\n")
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, msg)
	}
	return out.String(), nil
}
