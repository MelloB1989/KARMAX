package daemon

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/archive"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A task's worktrees go when it ends for good (finalOutcomes), once its
// session is archived (the archive's worktrees.json is their record): the
// ones it reported in done --branch, and the ones made while it was open.
// Work found nowhere else is rescued first (agent.RescueScript) to a rescue
// ref; a worktree whose rescue cannot be pushed stays and is tried again
// every tick. A worktree under <code>/.worktrees goes here, on fleetd's
// machine; one under /work in the agent's container.

// wtLocks is one lock per agent and Fleet: its slots share their worktrees.
var wtLocks sync.Map // "<fleet>/<agent>" → *sync.Mutex

func (f *Fleet) wtLock(agentName string) *sync.Mutex {
	m, _ := wtLocks.LoadOrStore(fmt.Sprintf("%p/%s", f, agentName), &sync.Mutex{})
	return m.(*sync.Mutex)
}

// rescueHere runs agent.RescueScript on fleetd's machine.
var rescueHere = func(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", agent.RescueScript, "sh"}, args...)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%w: %s", err, clip(strings.TrimSpace(stderr.String()), 200))
	}
	return out, nil
}

// finalOutcomes are the ends a task's worktrees go at. Parked, stale,
// crashed, rotated and the rest come back to them.
var finalOutcomes = map[string]bool{"done": true, "cancelled": true, "merged": true, "failed": true, "failed-closed": true}

// isFinal reports whether a task is closed for good.
func isFinal(t *ledger.Task) bool { return t != nil && !t.Closed.IsZero() && finalOutcomes[t.Outcome] }

// cleanupPolicy is fleet.yaml's cleanup policy for a task's worktrees.
func (f *Fleet) cleanupPolicy() config.CleanupPolicy { return f.cfg.Cleanup.CleanupPolicy }

// taskEnded records the worktrees of the tasks a worker's archived session
// worked on, and removes them in the background. The session's other
// worktrees with nothing to lose go now, a few at a time, as they did before.
// rotate calls it after the archive; it never waits on a rescue. A session
// whose task did not end for good loses nothing.
func (f *Fleet) taskEnded(ctx context.Context, name string, b Box, task string, m *archive.Manifest, now time.Time) {
	if task == "" {
		return
	}
	if t, err := f.db.Task(task); err != nil || !isFinal(t) {
		return
	}
	on := f.cleanupPolicy().RemoveOnDone()
	rest := m.Worktrees
	if on {
		rest = f.recordTaskWorktrees(name, task, m, now)
	}
	a := f.worker(name).Agent
	if mu := f.wtLock(a); mu.TryLock() {
		f.removeSafe(context.WithoutCancel(ctx), b, rest)
		mu.Unlock()
	}
	if on {
		f.removeTaskWorktrees(ctx, a, now)
	}
}

// recordTaskWorktrees matches the session's worktrees to its closed tasks:
// the task's own, and any it closed or had superseded meanwhile. It returns
// the ones of none.
func (f *Fleet) recordTaskWorktrees(name, task string, m *archive.Manifest, now time.Time) []agent.Worktree {
	if len(m.Worktrees) == 0 {
		return nil
	}
	all, err := f.db.Tasks(false, name, 50)
	if err != nil {
		f.Log("ledger: tasks of %s: %v", name, err)
		return nil
	}
	var ended []ledger.Task
	for _, t := range all {
		if isFinal(&t) && (t.ID == task || !m.Started.IsZero() && !t.Closed.Before(m.Started)) {
			ended = append(ended, t)
		}
	}
	// A sibling's open task may own what was made while it was open; any
	// open task may name its branch.
	sibs := f.cfg.Siblings(name)
	var sib, open []ledger.Task
	for _, wn := range f.cfg.WorkerNames() {
		o, err := f.db.Tasks(true, wn, 0)
		if err != nil {
			f.Log("ledger: tasks of %s: %v", wn, err)
			return nil
		}
		open = append(open, o...)
		if slices.Contains(sibs, wn) {
			sib = append(sib, o...)
		}
	}
	var rest []agent.Worktree
	for _, w := range m.Worktrees {
		t, ok := taskOfWorktree(w, ended, sib, open, now)
		if !ok {
			rest = append(rest, w)
			continue
		}
		if _, err := f.db.AddTaskWorktree(ledger.TaskWorktree{Task: t, Agent: name, Path: w.Path, Branch: w.Branch,
			Created: unixTime(w.Created), Recorded: now}); err != nil {
			f.Log("ledger: worktree %s: %v", w.Path, err)
		}
	}
	return rest
}

// removeSafe removes a few worktrees of no task that have nothing to lose,
// each within its own deadline; the rest go at the next rotation.
func (f *Fleet) removeSafe(ctx context.Context, b Box, wts []agent.Worktree) {
	tries := 0
	for _, w := range wts {
		if !w.Safe() {
			continue
		}
		if tries == removePerRotate {
			break
		}
		tries++
		rctx, cancel := context.WithTimeout(ctx, removeTimeout)
		err := b.RemoveWorktree(rctx, w)
		cancel()
		if err != nil {
			f.Log("remove worktree %s: %v", w.Path, err)
		}
	}
}

// taskOfWorktree is the ended task a worktree belongs to: the one that
// reported its branch, else the one open when it was made. Never one a
// sibling slot works in, one made while a sibling's open task was too, nor
// one whose branch an open task names.
func taskOfWorktree(w agent.Worktree, ended, sib, open []ledger.Task, now time.Time) (string, bool) {
	if w.UsedBySlot != 0 {
		return "", false
	}
	for _, o := range open {
		if o.Branch != "" && o.Branch == w.Branch {
			return "", false
		}
	}
	made := unixTime(w.Created)
	if w.Created != 0 {
		for _, s := range sib {
			if !made.Before(s.Assigned) {
				return "", false
			}
		}
	}
	for _, t := range ended {
		if t.Branch != "" && t.Branch == w.Branch {
			return t.ID, true
		}
	}
	if w.Created == 0 {
		return "", false
	}
	for _, t := range ended {
		end := t.Closed
		if end.IsZero() {
			end = now
		}
		if !made.Before(t.Assigned.Truncate(time.Second)) && !made.After(end) {
			return t.ID, true
		}
	}
	return "", false
}

func unixTime(s int64) time.Time {
	if s <= 0 {
		return time.Time{}
	}
	return time.Unix(s, 0).UTC()
}

// removeTaskWorktrees removes, in the background, an agent's recorded
// worktrees still there. One run per agent at a time; one running already
// is left to it.
func (f *Fleet) removeTaskWorktrees(ctx context.Context, agentName string, now time.Time) {
	var rows []ledger.TaskWorktree
	for _, w := range f.cfg.Workers() {
		if w.Agent != agentName {
			continue
		}
		r, err := f.db.PendingWorktrees(w.Name)
		if err != nil {
			f.Log("ledger: worktrees of %s: %v", w.Name, err)
			return
		}
		rows = append(rows, r...)
	}
	if len(rows) == 0 {
		return
	}
	mu := f.wtLock(agentName)
	if !mu.TryLock() {
		return
	}
	f.cleanWG.Add(1)
	go func() {
		defer f.cleanWG.Done()
		defer mu.Unlock()
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupOne)
		defer cancel()
		for _, r := range rows {
			f.removeTaskWorktree(cctx, r, now)
		}
	}()
}

// retryWorktrees tries again, every tick, the worktrees not yet removed.
func (f *Fleet) retryWorktrees(ctx context.Context, now time.Time) {
	if !f.cleanupPolicy().RemoveOnDone() {
		return
	}
	rows, err := f.db.PendingWorktrees("")
	if err != nil {
		f.Log("ledger: worktrees: %v", err)
		return
	}
	seen := map[string]bool{}
	for _, r := range rows {
		a := f.worker(r.Agent).Agent
		if a != "" && !seen[a] {
			seen[a] = true
			f.removeTaskWorktrees(ctx, a, now)
		}
	}
}

// removeTaskWorktree rescues and removes one worktree, and records it.
func (f *Fleet) removeTaskWorktree(ctx context.Context, r ledger.TaskWorktree, now time.Time) {
	res, err := f.rescueAndRemove(ctx, r.Agent, r.Path, r.Task, r.Recorded, func() string { return f.stillOurs(r.Task, r.Branch) })
	if err != nil {
		f.Log("rescue worktree %s: %v", r.Path, err)
		return
	}
	detail := map[string]string{"task": r.Task, "path": r.Path, "branch": r.Branch, "why": res.Why}
	if res.Ref != "" {
		detail["ref"] = res.Ref
	}
	switch res.Result {
	case agent.RescueRemoved, agent.RescueGone, agent.RescueRescued:
		if err := f.db.WorktreeRemoved(r.Task, r.Path, res.Ref, res.Why, now); err != nil {
			f.Log("ledger: worktree %s: %v", r.Path, err)
		}
		if res.Result == agent.RescueRescued {
			f.event(r.Agent, "fleet.worktree.rescued", "", detail)
		}
		if res.Result != agent.RescueGone {
			f.event(r.Agent, "fleet.worktree.removed", "", detail)
		}
	case agent.RescueUsed:
		why := res.Why
		if res.Ref != "" {
			why += "; its work is rescued to " + res.Ref + " too"
		}
		if err := f.db.WorktreeLeave(r.Task, r.Path, why); err != nil {
			f.Log("ledger: worktree %s: %v", r.Path, err)
		}
	case agent.RescuePendingReview:
		if err := f.db.WorktreeReview(r.Task, r.Path, res.Ref, res.Why); err != nil {
			f.Log("ledger: worktree %s: %v", r.Path, err)
		}
		f.event(r.Agent, "fleet.worktree.rescue_review", "", detail)
		f.alert(ctx, r.Agent, fmt.Sprintf("Task %s's worktree %s was rescued to %s but is kept: %s. Look at what was left out, then remove it.",
			r.Task, r.Path, res.Ref, res.Why))
	default: // pending, failed: kept, and tried again
		if err := f.db.WorktreePending(r.Task, r.Path, res.Why, now); err != nil {
			f.Log("ledger: worktree %s: %v", r.Path, err)
		}
		if r.State != ledger.WorktreeRescuePending {
			f.event(r.Agent, "fleet.worktree.rescue_pending", "", detail)
		}
		since := r.PendingSince
		if since.IsZero() {
			since = now
		}
		if now.Sub(since) >= f.cleanupPolicy().FailedRescueFor() {
			if first, err := f.db.WorktreeTold(r.Task, r.Path); err == nil && first {
				f.alert(ctx, r.Agent, fmt.Sprintf("Task %s's worktree %s holds work found nowhere else and could not be rescued for %s (%s); it is kept and tried again.",
					r.Task, r.Path, Dur(now.Sub(since)), res.Why))
			}
		}
	}
}

// rescueAndRemove rescues a worktree, then removes it unless keep, asked
// again right before, says why not, a session names it, or anything in it
// changed since the rescue's marker.
func (f *Fleet) rescueAndRemove(ctx context.Context, worker, path, task string, since time.Time, keep func() string) (agent.Rescue, error) {
	if why := keep(); why != "" {
		return agent.Rescue{Result: agent.RescueUsed, Why: why}, nil
	}
	res, err := f.rescue(ctx, worker, path, task, "rescue", since, "", false)
	if err != nil || res.Result != agent.RescueReady {
		return res, err
	}
	used := keep()
	if used == "" {
		used = f.sessionUsing(ctx, worker, path)
	}
	if used != "" {
		return agent.Rescue{Result: agent.RescueUsed, Ref: res.Ref, Why: used}, nil
	}
	d, err := f.rescue(ctx, worker, path, task, "drop", since, res.Mark, res.Ref != "")
	if err != nil {
		return agent.Rescue{}, err
	}
	switch {
	case d.Result != agent.RescueRemoved:
		d.Ref = res.Ref
		return d, nil
	case res.Ref != "":
		return agent.Rescue{Result: agent.RescueRescued, Ref: res.Ref, Why: res.Why}, nil
	}
	return agent.Rescue{Result: agent.RescueRemoved, Why: res.Why}, nil
}

// stillOurs says why a task's worktree must stay: its task is not closed
// for good (any more), or another open task names its branch. "" is none.
func (f *Fleet) stillOurs(task, branch string) string {
	t, err := f.db.Task(task)
	if err != nil {
		return "ledger: " + err.Error()
	}
	if !isFinal(t) {
		return fmt.Sprintf("task %s is open or not ended for good (%s)", task, firstNonEmpty(t.Outcome, "open"))
	}
	if branch == "" {
		return ""
	}
	for _, wn := range f.cfg.WorkerNames() {
		open, err := f.db.Tasks(true, wn, 0)
		if err != nil {
			return "ledger: " + err.Error()
		}
		for _, o := range open {
			if o.ID != task && o.Branch == branch {
				return fmt.Sprintf("open task %s names its branch %s", o.ID, branch)
			}
		}
	}
	return ""
}

// sessionUsing says which slot's current session names a worktree, in its
// agent's container; "" is none. An answer it cannot get is a use.
func (f *Fleet) sessionUsing(ctx context.Context, worker, path string) string {
	if worker == "" {
		worker = f.codeAgent(path)
	}
	if worker == "" {
		return ""
	}
	out, err := f.cleanIn(ctx, worker, agent.SessionUsingScript, path)
	if err != nil {
		return "could not ask " + worker + "'s sessions: " + clip(err.Error(), 200)
	}
	if k := strings.TrimSpace(string(out)); k != "" {
		return fmt.Sprintf("slot %s's session works in it", k)
	}
	return ""
}

// codeAgent is the agent a worktree under the shared code is of:
// <code>/.worktrees/<agent>/<name>.
func (f *Fleet) codeAgent(path string) string {
	if !f.underCode(path) {
		return ""
	}
	rel, _ := filepath.Rel(filepath.Join(f.cfg.Code, ".worktrees"), path)
	a, _, _ := strings.Cut(rel, "/")
	if _, ok := f.cfg.Agents[a]; !ok {
		return ""
	}
	return a
}

// rescue runs one step of agent.RescueScript for a worktree: here when it is
// under the shared code, else in the worker's container. Nothing in it may
// have changed after since.
func (f *Fleet) rescue(ctx context.Context, worker, path, task, step string, since time.Time, mark string, force bool) (agent.Rescue, error) {
	s := "0"
	if !since.IsZero() {
		s = strconv.FormatInt(since.Unix(), 10)
	}
	fo := "0"
	if force {
		fo = "1"
	}
	p := f.cleanupPolicy()
	args := []string{path, task, step, p.RescueRemote, s, strconv.FormatInt(p.MaxRescueFile(), 10), mark, fo}
	var out []byte
	var err error
	if f.underCode(path) {
		out, err = rescueHere(ctx, args...)
	} else {
		out, err = f.cleanIn(ctx, worker, agent.RescueScript, args...)
	}
	if err != nil {
		return agent.Rescue{}, err
	}
	return agent.ParseRescue(out)
}

func (f *Fleet) underCode(path string) bool {
	return f.cfg.Code != "" && strings.HasPrefix(path, filepath.Join(f.cfg.Code, ".worktrees")+"/")
}

// keptWork is the cleanup script's why for a checkout it kept for its
// work: "<what> in <dir>".
var keptWork = regexp.MustCompile(`^(uncommitted changes|\d+ commits? no remote has) in (.+)$`)

// rescueKept is fleetctl cleanup's backlog sweep: a stale worktree of a
// closed task the cleanup script kept for its work is rescued, then
// removed, as a task's are when it ends. A dry run says which would be. The
// scheduled pass never does: it leaves them kept, and says so.
func (f *Fleet) rescueKept(ctx context.Context, worker string, items []fleetapi.CleanupItem, cut time.Time, dry, scheduled bool, now time.Time) []fleetapi.CleanupItem {
	if !f.cleanupPolicy().RemoveOnDone() || scheduled {
		return items
	}
	for i, it := range items {
		m := keptWork.FindStringSubmatch(it.Why)
		if it.Action != fleetapi.CleanupKept || m == nil || m[2] != it.Path || !f.isWorktreeDir(it.Path) {
			continue
		}
		task := f.backlogKey(worker, it.Path)
		keep := func() string { return "" }
		row, err := f.db.WorktreeAt(it.Path)
		if err == nil && row != nil {
			task = row.Task
			keep = func() string { return f.stillOurs(row.Task, row.Branch) }
			if why := keep(); why != "" {
				items[i].Why = it.Why + "; " + why
				continue
			}
		}
		var res agent.Rescue
		if dry {
			res, err = f.rescue(ctx, worker, it.Path, task, "dry", cut, "", false)
		} else {
			res, err = f.rescueAndRemove(ctx, worker, it.Path, task, cut, keep)
		}
		if err != nil {
			items[i].Why = it.Why + "; rescue: " + clip(err.Error(), 200)
			continue
		}
		switch res.Result {
		case agent.RescueWouldRescue:
			items[i].Action, items[i].Why = fleetapi.CleanupWould, fmt.Sprintf("would rescue %s to %s, then remove", res.Why, res.Ref)
		case agent.RescueWouldRemove:
			items[i].Action, items[i].Why = fleetapi.CleanupWould, "would remove: "+res.Why
		case agent.RescueRescued, agent.RescueRemoved:
			items[i].Action, items[i].Why = fleetapi.CleanupDeleted, fmt.Sprintf("rescued %s to %s, then removed", res.Why, res.Ref)
			if row != nil {
				_ = f.db.WorktreeRemoved(row.Task, row.Path, res.Ref, res.Why, now)
			}
			f.event(worker, "fleet.worktree.rescued", "", map[string]string{"task": task, "path": it.Path, "ref": res.Ref, "why": res.Why})
			f.event(worker, "fleet.worktree.removed", "", map[string]string{"task": task, "path": it.Path, "why": res.Why})
		case agent.RescuePending, agent.RescuePendingReview:
			items[i].Why = it.Why + "; rescue " + res.Result + ": " + res.Why
			if res.Result == agent.RescuePendingReview && row != nil {
				_ = f.db.WorktreeReview(row.Task, row.Path, res.Ref, res.Why)
			}
			f.event(worker, "fleet.worktree.rescue_pending", "", map[string]string{"task": task, "path": it.Path, "ref": res.Ref, "why": res.Why})
		default:
			items[i].Why = it.Why + "; " + res.Why
		}
	}
	return items
}

// backlogKey is a worktree of no task's rescue key: backlog/<agent>/<name>.
func (f *Fleet) backlogKey(worker, path string) string {
	a := f.codeAgent(path)
	if a == "" {
		a, _ = config.SplitWorker(worker)
	}
	return "backlog/" + refSafe(a) + "/" + refSafe(filepath.Base(path))
}

// isWorktreeDir reports whether a path is where agents' worktrees go, one
// directory deep: /work/wt/<name>, or <code>/.worktrees/<agent>/<name>.
func (f *Fleet) isWorktreeDir(path string) bool {
	if f.underCode(path) {
		rel, _ := filepath.Rel(filepath.Join(f.cfg.Code, ".worktrees"), path)
		return strings.Count(rel, "/") == 1
	}
	return filepath.Base(filepath.Dir(path)) == "wt" && strings.HasPrefix(path, "/")
}

var refUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func refSafe(s string) string {
	s = strings.Trim(refUnsafe.ReplaceAllString(s, "-"), ".-")
	if s == "" {
		return "x"
	}
	return s
}
