package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/mirror"
	"github.com/MelloB1989/karmax/fleet/internal/panics"
)

// backWant is what a task may have left on its host for canonical.
type backWant struct {
	worker, task string
	// repos are the repos the task could have changed, each with those of its
	// branches canonical is not known to have.
	repos map[string][]string
	// lost are branches reported in no repo fleetd knows of: every repo is asked for them.
	lost  []string
	tries int
	errs  map[string]error // repo ("" for lost) → why the last try failed
}

func (w *backWant) empty() bool { return len(w.repos) == 0 && len(w.lost) == 0 }

func (w *backWant) add(repo string, branches ...string) {
	if w.repos == nil {
		w.repos = map[string][]string{}
	}
	have := w.repos[repo]
	for _, b := range branches {
		if !contains(have, b) {
			have = append(have, b)
		}
	}
	w.repos[repo] = have
}

// syncBack takes what a task's agent left on its host into canonical before
// its report or done goes on: only the repos the task could have changed. It
// waits at most backTimeout; the sync goes on behind it, and one that fails is
// tried again by the next ticks (settleBacks). It returns notes for the report.
func (f *Fleet) syncBack(ctx context.Context, worker, task string, reported ...string) []string {
	s := f.mirrorOf(worker)
	if s == nil {
		f.noteCheckouts(ctx, worker) // merges.go
		return nil
	}
	up := f.linkUp(s.Host)
	w := f.touched(ctx, s, worker, task, reported, up)
	if w.empty() {
		return nil
	}
	if !up {
		f.syncedAll(s.Host, "back", failAll(sortedKeys(w.repos), errLinkDown))
		f.settleBacks(ctx, s, []*backWant{w}, nil, errLinkDown)
		return []string{fmt.Sprintf("the link to %s is down: branches pushed there are not in canonical yet.", s.Host)}
	}
	repos := sortedKeys(w.repos)
	if len(w.lost) > 0 {
		for _, r := range f.repos(s.Host) {
			if !contains(repos, r) {
				repos = append(repos, r)
			}
		}
	}
	what := w.what()
	done := make(chan []string, 1)
	go func() {
		var notes []string
		if err := panics.Caught("the sync back from "+s.Host, f.Log, func() error {
			bctx := cmpCtx(f.links.ctx)
			outs, err := s.SyncBack(bctx, syncTimeout, repos)
			if err != nil {
				outs = failAll(repos, err)
			}
			f.syncedAll(s.Host, "back", outs)
			notes = f.settleBacks(bctx, s, []*backWant{w}, outs, err)
			return nil
		}); err != nil {
			notes = []string{fmt.Sprintf("the sync of %s from %s failed: %v", what, s.Host, err)}
		}
		done <- notes
	}()
	t := time.NewTimer(backTimeout)
	defer t.Stop()
	select {
	case notes := <-done:
		return notes
	case <-ctx.Done():
	case <-t.C:
	}
	return []string{fmt.Sprintf("the sync of %s from %s is still running: what was pushed there is not in canonical yet.", what, s.Host)}
}

// touched is what a task could have changed on its host: its repo, those
// where the host's last sync left a branch of its agent's untaken, those its
// agent has a worktree in, and those of the branches it reported.
func (f *Fleet) touched(ctx context.Context, s *mirror.Syncer, worker, task string, reported []string, up bool) *backWant {
	w := &backWant{worker: worker, task: task}
	var t ledger.Task
	if task != "" {
		if got, err := f.db.Task(task); err == nil && got != nil {
			t = *got
		}
	}
	known := f.repos(s.Host)
	if syncable(t.Repo) {
		w.add(t.Repo)
		if !contains(known, t.Repo) {
			known = append(known, t.Repo)
		}
	}
	in := map[string][]string{} // branch → the repos the host had it in
	untaken := map[string]bool{}
	for _, r := range known {
		theirs, canon := s.Seen(ctx, r)
		for _, ref := range sortedKeys(theirs) {
			if !branchOf(ref, worker) {
				continue
			}
			b := strings.TrimPrefix(ref, "refs/heads/")
			in[b] = append(in[b], r)
			f.links.mu.Lock()
			left := f.links.skipped[s.Host+" "+r+" "+ref] != ""
			f.links.mu.Unlock()
			if canon[ref] != theirs[ref] && !left {
				untaken[r+" "+b] = true
				w.add(r, b)
			}
		}
	}
	reported = slices.Clone(reported)
	if t.Branch != "" {
		reported = append(reported, t.Branch)
	}
	var wts []agent.Worktree
	if up {
		wctx, cancel := context.WithTimeout(ctx, backTimeout/2)
		var err error
		if wts, err = f.box(worker).Worktrees(wctx); err != nil {
			f.Log("sync back %s: worktrees: %v", worker, err)
		}
		cancel()
	}
	for _, wt := range wts {
		b := strings.TrimPrefix(wt.Branch, "refs/heads/")
		if !branchOf("refs/heads/"+b, worker) || wt.UsedBySlot != 0 {
			continue
		}
		if wt.Created > 0 && wt.Created < t.Assigned.Unix() && wt.Unpushed == 0 && !contains(reported, b) {
			continue // an earlier task's
		}
		repos := in[b]
		if r := worktreeRepo(wt.Path, known); r != "" {
			repos = []string{r}
		} else if len(repos) == 0 && syncable(t.Repo) {
			repos = []string{t.Repo}
		}
		if len(repos) == 0 {
			w.lose(b)
		}
		for _, r := range repos {
			if wt.Unpushed != 0 || !contains(in[b], r) || untaken[r+" "+b] {
				w.add(r, b)
			} else {
				w.add(r)
			}
			if !contains(in[b], r) {
				in[b] = append(in[b], r)
			}
		}
	}
	for _, b := range reported {
		if !branchOf("refs/heads/"+b, worker) {
			continue
		}
		switch {
		case len(in[b]) > 0:
			for _, r := range in[b] {
				w.add(r, b)
			}
		case syncable(t.Repo):
			w.add(t.Repo, b)
		default:
			w.lose(b)
		}
	}
	return w
}

func (w *backWant) lose(b string) {
	if !contains(w.lost, b) {
		w.lost = append(w.lost, b)
	}
}

// worktreeRepo is the repo a worktree named <repo>.<agent>-<topic> is of, "" when its name does not say.
func worktreeRepo(path string, repos []string) string {
	best := ""
	for _, r := range repos {
		if strings.HasPrefix(filepath.Base(path), r+".") && len(r) > len(best) {
			best = r
		}
	}
	return best
}

var fleetBranch = regexp.MustCompile(`\bfleet/[A-Za-z0-9._-]+/[A-Za-z0-9._/-]*[A-Za-z0-9_-]`)

// branchesIn are the worker's own branches a report names.
func branchesIn(text, worker string) []string {
	var out []string
	for _, b := range fleetBranch.FindAllString(text, -1) {
		if branchOf("refs/heads/"+b, worker) && !contains(out, b) {
			out = append(out, b)
		}
	}
	return out
}

// backsOf takes the wants waiting for a host off the list: settleBacks puts back what is still to come.
func (f *Fleet) backsOf(host string) []*backWant {
	f.links.mu.Lock()
	defer f.links.mu.Unlock()
	var out []*backWant
	for _, k := range sortedKeys(f.links.backs) {
		if w := f.links.backs[k]; f.worker(w.worker).Host == host {
			out = append(out, w)
			delete(f.links.backs, k)
		}
	}
	return out
}

// settleBacks records what a round brought back of each want. What failed waits
// for the next tick, and after backTries is reported. It returns the notes for
// the agents' reports.
func (f *Fleet) settleBacks(ctx context.Context, s *mirror.Syncer, wants []*backWant, outs map[string]mirror.Outcome, err error) []string {
	var notes []string
	for _, w := range wants {
		w.errs = map[string]error{}
		if err == nil {
			w.lost = slices.DeleteFunc(w.lost, func(b string) bool {
				for r, o := range outs {
					if o.Err == nil && s.Tip(ctx, r, b) != "" {
						w.add(r, b)
						return true
					}
				}
				return false
			})
		}
		for _, r := range sortedKeys(w.repos) {
			o, ok := outs[r]
			switch {
			case err != nil:
				w.errs[r] = err
			case !ok:
				w.errs[r] = errors.New("not synced yet")
			case o.Err != nil:
				w.errs[r] = o.Err
			default:
				notes = append(notes, f.tookBack(ctx, s, w.worker, r, o)...)
				delete(w.repos, r)
			}
		}
		if len(w.lost) > 0 {
			if w.errs[""] = err; err == nil {
				for _, r := range sortedKeys(outs) {
					if outs[r].Err != nil {
						w.errs[""] = outs[r].Err
						break
					}
				}
			}
			if w.errs[""] == nil {
				w.lost = nil // every repo answered: the host has no such branch
			}
		}
		if w.empty() {
			continue
		}
		if w.tries++; w.tries >= backTries {
			f.gaveUp(ctx, s, w)
			continue
		}
		f.links.mu.Lock()
		k := w.worker + " " + w.task
		if old := f.links.backs[k]; old != nil {
			for r, bs := range old.repos {
				w.add(r, bs...)
				if w.errs[r] == nil {
					w.errs[r] = old.errs[r]
				}
			}
			for _, b := range old.lost {
				w.lose(b)
			}
			if w.errs[""] == nil && old.errs[""] != nil {
				w.errs[""] = old.errs[""]
			}
			w.tries = max(w.tries, old.tries)
		}
		f.links.backs[k] = w
		f.links.mu.Unlock()
	}
	return notes
}

// tookBack records what a sync back of repo brought for worker, and returns its notes for the report.
func (f *Fleet) tookBack(ctx context.Context, s *mirror.Syncer, worker, repo string, o mirror.Outcome) []string {
	notes := slices.Clone(o.Notes)
	f.recordBranches(ctx, s.Host, repo, worker, o.Updated)
	ups := o.Updated
	if o.Shared { // others asked for this round too: only its own branches are its authorship
		ups = slices.DeleteFunc(slices.Clone(ups), func(u mirror.Update) bool { return !branchOf(u.Ref, worker) })
	}
	f.noteSynced(worker, repo, ups) // merges.go
	f.links.mu.Lock()
	defer f.links.mu.Unlock()
	for k := range f.links.skipped {
		if strings.HasPrefix(k, s.Host+" "+repo+" ") {
			delete(f.links.skipped, k)
		}
	}
	for _, sk := range o.Skipped {
		f.links.skipped[s.Host+" "+repo+" "+sk.Ref] = sk.Why
		if !strings.HasPrefix(sk.Ref, "refs/heads/fleet/") {
			continue
		}
		if branchOf(sk.Ref, worker) {
			notes = append(notes, fmt.Sprintf("%s on %s is not in canonical: %s", strings.TrimPrefix(sk.Ref, "refs/heads/"), s.Host, sk.Why))
		} else if strings.HasPrefix(branchAgent(sk.Ref), identity.Base(worker)) {
			notes = append(notes, fmt.Sprintf("%s on %s was ignored: %s", strings.TrimPrefix(sk.Ref, "refs/heads/"), s.Host, branchRule(worker)))
		}
	}
	return notes
}

// what names a want's repos, and the branches in none fleetd knows.
func (w *backWant) what() string {
	return strings.Join(append(sortedKeys(w.repos), w.lost...), ", ")
}

// gaveUp reports, once per task and in its thread, what backTries syncs could
// not bring back, and alerts you when a branch is among it.
func (f *Fleet) gaveUp(ctx context.Context, s *mirror.Syncer, w *backWant) {
	by := map[string][]string{}
	for r := range w.repos {
		why := oneLine(clip(w.errs[r].Error(), 200))
		by[why] = append(by[why], r)
	}
	if len(w.lost) > 0 {
		why := oneLine(clip(w.errs[""].Error(), 200))
		by[why] = append(by[why], w.lost...)
	}
	var whys []string
	for _, why := range sortedKeys(by) {
		sort.Strings(by[why])
		whys = append(whys, strings.Join(by[why], ", ")+": "+why)
	}
	text := fmt.Sprintf("could not bring %s's work back from %s in %d tries (%s). It stays on %s, and every later sync tries again.",
		w.worker, s.Host, w.tries, strings.Join(whys, "; "), s.Host)
	branches := slices.Clone(w.lost)
	for _, r := range sortedKeys(w.repos) {
		for _, b := range w.repos[r] {
			branches = append(branches, r+" "+b)
		}
	}
	f.links.mu.Lock()
	told := w.task != "" && f.links.told[w.task]
	if w.task != "" {
		f.links.told[w.task] = true
	}
	f.links.mu.Unlock()
	now := time.Now()
	if len(branches) > 0 {
		if a := fmt.Sprintf("WARNING: task %s: branch work is not in canonical: %s. %s", w.task, strings.Join(branches, ", "), text); f.firstAlert(a, now) {
			f.alert(ctx, w.worker, a)
		}
	}
	if told {
		return
	}
	f.Log("sync back %s: task %s: %s", w.worker, w.task, text)
	t, err := f.db.Task(w.task)
	if w.task == "" || err != nil || t == nil || t.Assigner == "" || t.Assigner == fleetdAgent {
		return
	}
	if err := f.deliverMsg(ctx, fleetdAgent, t.Assigner, own(syncNotePrefix+oneLine(text)), w.task, ledger.KindProgress, now, true); err != nil {
		f.Log("sync back %s: tell %s: %v", w.worker, t.Assigner, err)
	}
}
