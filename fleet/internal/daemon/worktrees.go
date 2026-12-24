package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/archive"
	"github.com/MelloB1989/karmax/fleet/internal/cleanup"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// A task's worktrees go when it ends for good (finalOutcomes), once its
// session is archived (the archive's worktrees.json is their record): the
// ones it reported in done --branch, and the ones made while it was open.
// Work found nowhere else is rescued first (agent.RescueScript) to a rescue
// ref; a worktree whose rescue cannot be pushed stays and is tried again
// every tick. A worktree under <code>/.worktrees goes here, on fleetd's
// machine; one under /work in the agent's container. A task parked or
// rotated has its worktrees recorded too, open: known, never removed.

// wtLocks is one lock per agent and Fleet: its slots share their worktrees.
var wtLocks sync.Map // "<fleet>/<agent>" → *sync.Mutex

func (f *Fleet) wtLock(agentName string) *sync.Mutex {
	m, _ := wtLocks.LoadOrStore(fmt.Sprintf("%p/%s", f, agentName), &sync.Mutex{})
	return m.(*sync.Mutex)
}

// rescueHere runs agent.RescueHostScript on fleetd's machine, its git
// through safegit's gate.
var rescueHere = func(ctx context.Context, args ...string) ([]byte, error) {
	out, err := cleanup.RunHost(ctx, agent.RescueHostScript, args...)
	if err != nil && !ranOver(err) {
		return out, errors.New(clip(err.Error(), 300))
	}
	return out, err
}

// ranOver is whether err is a script's, or its git's, that ran past its limit.
func ranOver(err error) bool {
	return errors.As(err, new(*safegit.LimitError)) || errors.Is(err, context.DeadlineExceeded)
}

// tellOver says in the log and the event list that the work on a place (an
// agent, a worktree) ran past its limit and was stopped, if that is what err
// is. It is tried again every tick, so it is said once in alertEvery.
func (f *Fleet) tellOver(worker, place string, err error) bool {
	if !ranOver(err) {
		return false
	}
	why := clip(err.Error(), 300)
	if f.firstAlert("stopped "+place, time.Now()) {
		f.Log("cleanup of %s: %s", place, why)
		f.event(worker, "fleet.cleanup.stopped", "", map[string]string{"place": place, "why": why})
	}
	return true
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
// worktrees no task may want go too, a few at a time, by the same rescue
// script (step safe: only one with nothing to rescue or review). rotate
// calls it after the archive; it never waits on a rescue. A session whose
// task did not end for good loses nothing.
func (f *Fleet) taskEnded(ctx context.Context, name, task string, m *archive.Manifest, now time.Time) {
	if task == "" {
		return
	}
	t, err := f.db.Task(task)
	if err != nil || t == nil {
		return
	}
	on := f.cleanupPolicy().RemoveOnDone()
	if !isFinal(t) {
		if on {
			f.recordTaskWorktrees(name, task, m, now, false)
		}
		return
	}
	rest := m.Worktrees
	if on {
		rest = f.recordTaskWorktrees(name, task, m, now, true)
	}
	f.removeTaskWorktrees(ctx, f.worker(name).Agent, now, name, f.noTasks(name, rest, now))
}

// recordTaskWorktrees matches the session's worktrees to its closed tasks:
// the task's own, and any it closed or had superseded meanwhile; not final,
// to the task alone, its rows open. It returns the ones of none.
func (f *Fleet) recordTaskWorktrees(name, task string, m *archive.Manifest, now time.Time, final bool) []agent.Worktree {
	all, err := f.db.Tasks(false, name, 50)
	if err != nil {
		f.Log("ledger: tasks of %s: %v", name, err)
		return nil
	}
	var ended []ledger.Task
	var ids []string
	for _, t := range all {
		if final && isFinal(&t) && (t.ID == task || !m.Started.IsZero() && !t.Closed.Before(m.Started)) || !final && t.ID == task {
			ended = append(ended, t)
			ids = append(ids, t.ID)
		}
	}
	state := ledger.WorktreeOpen
	if final {
		state = ""
		for _, id := range ids {
			if err := f.db.TaskWorktreesEnded(id); err != nil {
				f.Log("ledger: worktrees of %s: %v", id, err)
			}
		}
	}
	if len(m.Worktrees) == 0 {
		return nil
	}
	// A sibling's open task may own what was made while it was open; any
	// other open task may name its branch.
	sibs := f.cfg.Siblings(name)
	var sib []ledger.Task
	for _, wn := range sibs {
		o, err := f.db.Tasks(true, wn, 0)
		if err != nil {
			f.Log("ledger: tasks of %s: %v", wn, err)
			return nil
		}
		sib = append(sib, o...)
	}
	open, err := f.openBranches(ids...)
	if err != nil {
		f.Log("ledger: open tasks' branches: %v", err)
		return nil
	}
	var rest []agent.Worktree
	for _, w := range m.Worktrees {
		t, ok := taskOfWorktree(w, ended, sib, open, now)
		if !ok {
			rest = append(rest, w)
			continue
		}
		if _, err := f.db.AddTaskWorktree(ledger.TaskWorktree{Task: t, Agent: name, Path: w.Path, Branch: w.Branch,
			Created: unixTime(w.Created), Recorded: now, State: state}); err != nil {
			f.Log("ledger: worktree %s: %v", w.Path, err)
		}
	}
	return rest
}

// openBranches maps each branch an open task names to the task, but
// except's: the one it reported at a close (a reopened task's), and every
// one its snapshots were taken on.
func (f *Fleet) openBranches(except ...string) (map[string]string, error) {
	out := map[string]string{}
	for _, wn := range f.cfg.WorkerNames() {
		open, err := f.db.Tasks(true, wn, 0)
		if err != nil {
			return nil, err
		}
		for _, o := range open {
			if slices.Contains(except, o.ID) {
				continue
			}
			if o.Branch != "" {
				out[o.Branch] = o.ID
			}
			snaps, err := f.db.Snapshots(o.ID)
			if err != nil {
				return nil, err
			}
			for _, s := range snaps {
				if s.Branch != "" {
					out[s.Branch] = o.ID
				}
			}
		}
	}
	return out, nil
}

// noTasks is the worktrees of wts no task may still want: not one a slot
// works in, a ledger row names, or an open task names the branch of, nor one
// a task of the agent's slots not ended for good (open, parked) reported or
// was open when it was made. One made at a time unknown, while there is such
// a task, is wanted.
func (f *Fleet) noTasks(name string, wts []agent.Worktree, now time.Time) []agent.Worktree {
	if len(wts) == 0 {
		return nil
	}
	open, err := f.openBranches()
	if err != nil {
		f.Log("ledger: open tasks' branches: %v", err)
		return nil
	}
	var held []ledger.Task
	for _, wn := range append([]string{name}, f.cfg.Siblings(name)...) {
		ts, err := f.db.Tasks(false, wn, 200)
		if err != nil {
			f.Log("ledger: tasks of %s: %v", wn, err)
			return nil
		}
		for _, t := range ts {
			if isFinal(&t) {
				continue
			}
			held = append(held, t)
			snaps, err := f.db.Snapshots(t.ID)
			if err != nil {
				f.Log("ledger: snapshots of %s: %v", t.ID, err)
				return nil
			}
			for _, s := range snaps {
				if s.Branch != "" {
					open[s.Branch] = t.ID
				}
			}
		}
	}
	var out []agent.Worktree
	for _, w := range wts {
		if !w.Safe() || w.Branch != "" && open[w.Branch] != "" || w.Created == 0 && len(held) > 0 {
			continue
		}
		if r, err := f.db.WorktreeAt(w.Path); err != nil || r != nil {
			continue
		}
		made := unixTime(w.Created)
		if slices.ContainsFunc(held, func(t ledger.Task) bool {
			return t.Branch != "" && t.Branch == w.Branch ||
				!made.Before(t.Assigned.Truncate(time.Second)) && (t.Closed.IsZero() || !made.After(t.Closed))
		}) {
			continue
		}
		out = append(out, w)
	}
	return out
}

// removeSafe removes a few of a worker's worktrees of no task that have
// nothing to lose, each within its own deadline; the rest go at the next
// rotation. Each goes through rescueAndRemove, as a task's do, but rescues
// nothing: a ledger row made meanwhile or an open task on its branch keeps
// it too.
func (f *Fleet) removeSafe(ctx context.Context, worker string, wts []agent.Worktree) {
	for i, w := range wts {
		if i == removePerRotate {
			break
		}
		keep := func() string {
			if r, err := f.db.WorktreeAt(w.Path); err != nil || r != nil {
				return "a task's worktree"
			}
			if w.Branch == "" {
				return ""
			}
			open, err := f.openBranches()
			if err != nil {
				return "ledger: " + err.Error()
			}
			if o, ok := open[w.Branch]; ok {
				return fmt.Sprintf("open task %s names its branch %s", o, w.Branch)
			}
			return ""
		}
		rctx, cancel := context.WithTimeout(ctx, removeTimeout)
		r := ledger.TaskWorktree{Task: f.backlogKey(worker, w.Path), Agent: worker, Path: w.Path, Branch: w.Branch}
		res, err := f.rescueAndRemove(rctx, r, "safe", time.Time{}, keep)
		cancel()
		switch {
		case ranOver(err): // rescue has said so
		case err != nil:
			f.Log("remove worktree %s: %v", w.Path, err)
		case res.Result == agent.RescueRemoved:
			f.event(worker, "fleet.worktree.removed", "", map[string]string{"path": w.Path, "branch": w.Branch, "why": "no task's: " + res.Why})
		}
	}
}

// taskOfWorktree is the ended task a worktree belongs to: the one that
// reported its branch, else the one open when it was made. Never one a
// sibling slot works in, one made while a sibling's open task was too, nor
// one whose branch an open task names (open: openBranches).
func taskOfWorktree(w agent.Worktree, ended, sib []ledger.Task, open map[string]string, now time.Time) (string, bool) {
	if w.UsedBySlot != 0 {
		return "", false
	}
	if _, ok := open[w.Branch]; ok && w.Branch != "" {
		return "", false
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
// worktrees still there, then a few of worker's of no task (removeSafe).
// One run per agent at a time; one running already is left to it.
func (f *Fleet) removeTaskWorktrees(ctx context.Context, agentName string, now time.Time, worker string, rest []agent.Worktree) {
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
	if len(rows) == 0 && len(rest) == 0 {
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
		f.removeSafe(cctx, worker, rest)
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
			f.removeTaskWorktrees(ctx, a, now, "", nil)
		}
	}
}

// removeTaskWorktree rescues and removes one worktree, and records it.
func (f *Fleet) removeTaskWorktree(ctx context.Context, r ledger.TaskWorktree, now time.Time) {
	res, err := f.rescueAndRemove(ctx, r, "rescue", r.Recorded, func() string { return f.stillOurs(r.Task, r.Branch) })
	if err != nil {
		if !ranOver(err) && !errors.Is(err, errStillCleaning) { // rescue has said those
			f.Log("rescue worktree %s: %v", r.Path, err)
		}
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
		if err := f.db.WorktreeReview(r.Task, r.Path, res.Ref, res.Why, res.Key()); err != nil {
			f.Log("ledger: worktree %s: %v", r.Path, err)
		}
		f.event(r.Agent, "fleet.worktree.rescue_review", "", detail)
		what := "was rescued to " + res.Ref
		if res.Ref == "" {
			what = "has nothing to rescue"
		}
		f.alert(ctx, r.Agent, fmt.Sprintf("Task %s's worktree %s %s but is kept: %s. Look at what was left out, then: fleetctl cleanup release %s --drop",
			r.Task, r.Path, what, res.Why, r.Task))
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

// rescueAndRemove rescues a worktree (step rescue, or release), then removes
// it unless keep, asked again right before, says why not, a session names it
// or its branch, or anything in it changed since the rescue's marker. A
// rescue that finds it as its last left it (r.RescueKey) pushes nothing, and
// that last ref stands for it. The ref is in the ledger and the event list
// before the removal, which may be cut off.
func (f *Fleet) rescueAndRemove(ctx context.Context, r ledger.TaskWorktree, step string, since time.Time, keep func() string) (agent.Rescue, error) {
	if why := keep(); why != "" {
		return agent.Rescue{Result: agent.RescueUsed, Why: why}, nil
	}
	res, err := f.rescue(ctx, r.Agent, r.Path, r.Task, step, since, "", false, r.RescueKey, r.RescuedRef)
	if err != nil || res.Result != agent.RescueReady {
		return res, err
	}
	ref := res.Ref
	if ref != "" {
		if r.RescuedRef != "" && r.RescuedRef != ref { // a removal cut off leaves less to rescue the second time
			res.Why += "; an earlier rescue is " + r.RescuedRef
		}
		if err := f.db.WorktreeRescued(r.Task, r.Path, ref, res.Key()); err != nil {
			return agent.Rescue{}, fmt.Errorf("kept, rescued to %s, which the ledger cannot record: %w", ref, err)
		}
		f.event(firstNonEmpty(r.Agent, f.codeAgent(r.Path)), "fleet.worktree.rescued", "",
			map[string]string{"task": r.Task, "path": r.Path, "branch": r.Branch, "ref": ref, "why": res.Why})
	}
	if ref == "" && r.RescuedRef != "" && r.RescueKey != "" && res.Key() == r.RescueKey {
		ref = r.RescuedRef
	}
	used := keep()
	if used == "" {
		used = f.sessionUsing(ctx, r.Agent, r.Path, r.Branch)
	}
	if used != "" {
		return agent.Rescue{Result: agent.RescueUsed, Ref: ref, Why: used}, nil
	}
	d, err := f.rescue(ctx, r.Agent, r.Path, r.Task, "drop", since, res.Mark, ref != "", "", "")
	if err != nil {
		return agent.Rescue{}, err
	}
	switch {
	case d.Result != agent.RescueRemoved:
		d.Ref = ref
		return d, nil
	case ref != "":
		return agent.Rescue{Result: agent.RescueRescued, Ref: ref, Why: res.Why}, nil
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
	open, err := f.openBranches(task)
	if err != nil {
		return "ledger: " + err.Error()
	}
	if o, ok := open[branch]; ok {
		return fmt.Sprintf("open task %s names its branch %s", o, branch)
	}
	return ""
}

// sessionUsing says which slot's current session names a worktree or its
// branch, in its agent's container; "" is none. An answer it cannot get is
// a use.
func (f *Fleet) sessionUsing(ctx context.Context, worker, path, branch string) string {
	if worker == "" {
		worker = f.codeAgent(path)
	}
	if worker == "" {
		return ""
	}
	out, err := f.cleanIn(ctx, worker, agent.SessionUsingScript, path, branch)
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
// have changed after since; last is the key of its last rescue, lastRef
// that rescue's ref.
func (f *Fleet) rescue(ctx context.Context, worker, path, task, step string, since time.Time, mark string, force bool, last, lastRef string) (agent.Rescue, error) {
	s := "0"
	if !since.IsZero() {
		s = strconv.FormatInt(since.Unix(), 10)
	}
	fo := "0"
	if force {
		fo = "1"
	}
	if err := safegit.CheckRef("refs/fleet/rescue/"+task+"/0-0", false); err != nil {
		return agent.Rescue{}, fmt.Errorf("task %q makes no rescue ref: %w", task, err)
	}
	p := f.cleanupPolicy()
	args := []string{path, task, step, p.RescueRemote, s, strconv.FormatInt(p.MaxRescueFile(), 10), mark, fo, last, lastRef}
	var out []byte
	var err error
	if f.underCode(path) {
		out, err = f.rescueHere(ctx, args...)
	} else {
		out, err = f.cleanIn(ctx, worker, agent.RescueScript, args...)
	}
	if err != nil {
		f.tellOver(worker, path, err)
		if errors.Is(err, errStillCleaning) && f.firstAlert("still cleaning "+worker, time.Now()) {
			f.Log("rescue worktree %s: %v", path, err)
		}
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
// removed, as a task's are when it ends. One no task's row names is never
// forced: it stays, and is said. One kept for review is rescued again only
// when it changed, and stays. A dry run says which would be. The scheduled
// pass never does: it leaves them kept, and says so.
func (f *Fleet) rescueKept(ctx context.Context, worker string, items []fleetapi.CleanupItem, cut time.Time, dry, scheduled bool, now time.Time) []fleetapi.CleanupItem {
	if !f.cleanupPolicy().RemoveOnDone() || scheduled {
		return items
	}
	ctx, cancel := context.WithTimeout(ctx, cleanupOne) // the pass has others to look at
	defer cancel()
	for i, it := range items {
		m := keptWork.FindStringSubmatch(it.Why)
		if it.Action != fleetapi.CleanupKept || m == nil || m[2] != it.Path || !f.isWorktreeDir(it.Path) {
			continue
		}
		row, err := f.db.WorktreeAt(it.Path)
		if err != nil {
			items[i].Why = it.Why + "; ledger: " + clip(err.Error(), 200)
			continue
		}
		if row == nil {
			items[i].Why = it.Why + "; no task's: kept, never forced (fleetctl cleanup release " + it.Path + " --drop rescues it, then removes it)"
			continue
		}
		if row.Agent == "" {
			row.Agent = worker
		}
		keep := func() string { return f.stillOurs(row.Task, row.Branch) }
		if why := keep(); why != "" {
			items[i].Why = it.Why + "; " + why
			continue
		}
		if row.State == ledger.WorktreePendingReview {
			items[i].Why = it.Why + "; " + f.reviewAgain(ctx, *row, cut, dry)
			continue
		}
		var res agent.Rescue
		if dry {
			res, err = f.rescue(ctx, row.Agent, it.Path, row.Task, "dry", cut, "", false, "", "")
		} else {
			res, err = f.rescueAndRemove(ctx, *row, "rescue", cut, keep)
		}
		if err != nil {
			items[i].Why = it.Why + "; rescue: " + clip(err.Error(), 200)
			continue
		}
		detail := map[string]string{"task": row.Task, "path": it.Path, "ref": res.Ref, "why": res.Why}
		switch res.Result {
		case agent.RescueWouldRescue:
			items[i].Action, items[i].Why = fleetapi.CleanupWould, fmt.Sprintf("would rescue %s to %s, then remove", res.Why, res.Ref)
		case agent.RescueWouldRemove:
			items[i].Action, items[i].Why = fleetapi.CleanupWould, "would remove: "+res.Why
		case agent.RescueRescued, agent.RescueRemoved:
			items[i].Action, items[i].Why = fleetapi.CleanupDeleted, fmt.Sprintf("rescued %s to %s, then removed", res.Why, res.Ref)
			_ = f.db.WorktreeRemoved(row.Task, row.Path, res.Ref, res.Why, now)
			f.event(worker, "fleet.worktree.removed", "", detail)
		case agent.RescuePending, agent.RescuePendingReview:
			items[i].Why = it.Why + "; rescue " + res.Result + ": " + res.Why
			if res.Result == agent.RescuePendingReview {
				_ = f.db.WorktreeReview(row.Task, row.Path, res.Ref, res.Why, res.Key())
			}
			f.event(worker, "fleet.worktree.rescue_pending", "", detail)
		default:
			items[i].Why = it.Why + "; " + res.Why
		}
	}
	return items
}

// reviewAgain rescues a worktree kept for review again, if it changed since
// its last rescue, and says so; it stays either way, until released.
func (f *Fleet) reviewAgain(ctx context.Context, r ledger.TaskWorktree, cut time.Time, dry bool) string {
	held := "kept for review (fleetctl cleanup release " + r.Task + " --drop removes it): " + r.Why
	if dry {
		return held
	}
	res, err := f.rescue(ctx, r.Agent, r.Path, r.Task, "rescue", cut, "", false, r.RescueKey, r.RescuedRef)
	if err != nil {
		return held + "; rescue: " + clip(err.Error(), 200)
	}
	switch res.Result {
	case agent.RescuePendingReview, agent.RescueReady:
		if res.Ref == "" {
			return held
		}
		_ = f.db.WorktreeReview(r.Task, r.Path, res.Ref, firstNonEmpty(r.Why, res.Why), res.Key())
		f.event(r.Agent, "fleet.worktree.rescued", "", map[string]string{"task": r.Task, "path": r.Path, "ref": res.Ref, "why": res.Why})
		return held + "; changed since, rescued again to " + res.Ref
	}
	return held + "; rescue " + res.Result + ": " + res.Why
}

// heldGoneScript prints "gone" when there is no worktree at $1.
const heldGoneScript = `[ -e "$1/.git" ] || echo gone`

// closeGone closes the rows still open whose worktree is gone: open, left
// or for review, which nothing else retries.
func (f *Fleet) closeGone(ctx context.Context, now time.Time) {
	rows, err := f.db.HeldWorktrees()
	if err != nil {
		f.Log("ledger: worktrees: %v", err)
		return
	}
	for _, r := range rows {
		var gone bool
		if f.underCode(r.Path) {
			_, err := os.Stat(filepath.Join(r.Path, ".git"))
			gone = errors.Is(err, fs.ErrNotExist)
		} else if out, err := f.cleanIn(ctx, r.Agent, heldGoneScript, r.Path); err == nil {
			gone = strings.TrimSpace(string(out)) == "gone"
		}
		if gone {
			if err := f.db.WorktreeRemoved(r.Task, r.Path, "", "its worktree is gone", now); err != nil {
				f.Log("ledger: worktree %s: %v", r.Path, err)
			}
		}
	}
}

// ReleaseWorktrees is fleetctl cleanup release: the worktrees still
// recorded of a task, or one by its path, are no task's any more. Each
// stays where it is; with drop it is rescued a last time instead, what a
// review held back too (but secrets and big files, which are never pushed),
// then removed. A path no row names under the shared code can be dropped
// too; under /work, only one a row names.
func (f *Fleet) ReleaseWorktrees(ctx context.Context, target string, drop bool, now time.Time) ([]fleetapi.WorktreeRelease, error) {
	// Fleetd's, not the caller's: a drop runs to its end.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupOne)
	defer cancel()
	var rows []ledger.TaskWorktree
	norow := false
	if strings.HasPrefix(target, "/") {
		r, err := f.db.WorktreeAt(target)
		if err != nil {
			return nil, err
		}
		switch {
		case r != nil:
			rows = append(rows, *r)
		case drop && f.underCode(target) && f.isWorktreeDir(target):
			norow = true
			rows = append(rows, ledger.TaskWorktree{Task: f.backlogKey("", target), Path: target})
		}
	} else {
		r, err := f.db.OpenTaskWorktrees(target)
		if err != nil {
			return nil, err
		}
		rows = r
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%w: no worktree of %s is recorded", ErrNoTask, target)
	}
	out := []fleetapi.WorktreeRelease{}
	for _, r := range rows {
		rel := fleetapi.WorktreeRelease{Task: r.Task, Path: r.Path, Result: "released", Why: "left where it is, no task's"}
		if !drop {
			if err := f.db.WorktreeReleased(r.Task, r.Path, rel.Why, now); err != nil {
				return out, err
			}
			out = append(out, rel)
			continue
		}
		keep := func() string { return f.stillOurs(r.Task, r.Branch) }
		if norow {
			keep = func() string { return "" }
		}
		mu := f.wtLock(firstNonEmpty(f.worker(r.Agent).Agent, f.codeAgent(r.Path)))
		mu.Lock()
		res, err := f.rescueAndRemove(ctx, r, "release", time.Time{}, keep)
		mu.Unlock()
		if err != nil {
			rel.Result, rel.Why = agent.RescueFailed, clip(err.Error(), 200)
			out = append(out, rel)
			continue
		}
		rel.Result, rel.Ref, rel.Why = res.Result, res.Ref, res.Why
		switch res.Result {
		case agent.RescueRemoved, agent.RescueRescued, agent.RescueGone:
			if !norow {
				if err := f.db.WorktreeRemoved(r.Task, r.Path, res.Ref, "released: "+res.Why, now); err != nil {
					f.Log("ledger: worktree %s: %v", r.Path, err)
				}
			}
			if res.Result != agent.RescueGone {
				f.event(firstNonEmpty(r.Agent, f.codeAgent(r.Path)), "fleet.worktree.removed", "",
					map[string]string{"task": r.Task, "path": r.Path, "ref": res.Ref, "why": "released: " + res.Why})
			}
		}
		out = append(out, rel)
	}
	return out, nil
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
