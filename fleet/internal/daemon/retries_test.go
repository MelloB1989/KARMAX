package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// endCheck ends the merge's check job in a state, as the daemon does, and returns its id.
func (r *mergeRig) endCheck(t *testing.T, state, why, log string) string {
	t.Helper()
	id := r.merge(t).CIJob
	if err := r.f.db.UpdateJob(id, ledger.JobUpdate{State: &state, Error: &why, LogPath: &log, Ended: ptr(r.tick())}); err != nil {
		t.Fatalf("job %q: %v", id, err)
	}
	return id
}

func (r *mergeRig) taskCount(t *testing.T) int {
	t.Helper()
	ts, err := r.f.db.Tasks(false, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	return len(ts)
}

func TestACheckThatTestedNothingIsQueuedAgainAndNeverSentBack(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(t *testing.T, r *mergeRig) string{
		"lost": func(t *testing.T, r *mergeRig) string {
			return r.endCheck(t, ledger.JobLost, "its container is gone", "x.log")
		},
		"cancelled": func(t *testing.T, r *mergeRig) string { return r.endCheck(t, ledger.JobCancelled, "cancelled", "") },
		"a timeout before its command ran": func(t *testing.T, r *mergeRig) string {
			return r.endCheck(t, ledger.JobTimeout, "ran past its 1h timeout", "")
		},
		"no room within queue_timeout": func(t *testing.T, r *mergeRig) string {
			id := r.merge(t).CIJob
			r.now = r.now.Add(3 * time.Hour)
			open, err := r.f.db.Jobs(ledger.JobQuery{States: openJobStates, Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			r.f.expireQueued(open, r.now)
			return id
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r := newMergeRig(t, mergePlan)
			r.reported(t, "cart.go", "package cart\n")
			r.queue(t)
			tasks := r.taskCount(t)
			seen := map[string]bool{}
			for round := 1; round <= 3; round++ {
				id := end(t, r)
				if j, err := r.f.db.GetJob(id); err != nil || !j.Done() || seen[id] {
					t.Fatalf("round %d: %+v %v", round, j, err)
				}
				seen[id] = true
				r.f.tickMerges(ctx, r.tick())
				if m := r.merge(t); m.CI != ledger.GatePending || (m.CIJob == id) != (round == 3) {
					t.Fatalf("round %d: %+v", round, m)
				}
			}
			for range 4 {
				r.f.tickMerges(ctx, r.tick())
			}
			m := r.merge(t)
			if m.State != ledger.MergeWaiting || m.CI != ledger.GatePending || !seen[m.CIJob] || !strings.Contains(m.Error, "queued 3 times") {
				t.Fatalf("held: %+v", m)
			}
			if n := r.toldTimes("could not be checked"); n != 1 || !r.told("--queue") {
				t.Fatalf("the lead was told %d times: %v", n, r.desk.toldLead())
			}
			if pt := planTask(t, r.f, "cart"); pt.State != ledger.PlanQueued || r.taskCount(t) != tasks {
				t.Fatalf("the finished work: %+v, %d tasks, was %d", pt, r.taskCount(t), tasks)
			}
			// The lead queues it again: the rounds start over, and it can pass.
			if m = r.queue(t); m.CIJob == "" || seen[m.CIJob] || m.Error != "" {
				t.Fatalf("queued again: %+v", m)
			}
			end(t, r)
			r.f.tickMerges(ctx, r.tick())
			r.runChecks()
			r.f.tickMerges(ctx, r.tick())
			if m = r.merge(t); m.CI != ledger.GatePassed {
				t.Fatalf("in the end: %+v", m)
			}
		})
	}
}

func TestACheckThatRanIntoItsTimeoutIsTheChangesOwn(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n")
	r.queue(t)
	r.endCheck(t, ledger.JobTimeout, "ran past its 1h timeout", "/state/x.log")
	r.f.tickMerges(context.Background(), r.tick())
	if m := r.merge(t); m.CI != ledger.GateFailed || !strings.Contains(m.Error, "stopped by its timeout") {
		t.Fatalf("%+v", m)
	}
	if !r.told("stopped by its timeout") {
		t.Fatalf("the lead: %v", r.desk.toldLead())
	}
}

// A running merge whose check on the moved base never tests anything goes back to waiting: it must not hold up the repo.
func TestARunningMergeWhoseCheckTestsNothingWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n")
	r.queue(t)
	r.runChecks()
	r.review(t, "VERDICT: pass")
	r.f.tickMerges(ctx, r.tick())
	r.landElsewhere(t, "docs.md", "docs\n")
	if _, err := r.mergeNow(); err != nil {
		t.Fatal(err)
	}
	if m := r.merge(t); m.State != ledger.MergeRunning || m.CIJob == "" {
		t.Fatalf("%+v", m)
	}
	tasks := r.taskCount(t)
	for range 3 {
		r.endCheck(t, ledger.JobLost, "its container is gone", "")
		r.f.tickMerges(ctx, r.tick())
	}
	r.f.tickMerges(ctx, r.tick())
	if m := r.merge(t); m.State != ledger.MergeWaiting || m.CI != ledger.GatePending || !strings.Contains(m.Error, "container is gone") {
		t.Fatalf("%+v", m)
	}
	if n := r.toldTimes("could not be checked"); n != 1 || r.taskCount(t) != tasks {
		t.Fatalf("told %d times, %d tasks, was %d: %v", n, r.taskCount(t), tasks, r.desk.toldLead())
	}
	r.queue(t)
	r.runChecks()
	r.f.tickMerges(ctx, r.tick())
	if m := r.merge(t); m.State != ledger.MergeReady {
		t.Fatalf("queued again: %+v", m)
	}
}

func TestASecondKindOfTroubleIsToldAsWell(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _, _, _ := ruled(t, mergePlan, strings.Replace(testRules, "checks: [tests, report, job]", "checks: [tests]", 1))
	r.reported(t, "cart_test.go", "package cart\n")
	var broken atomic.Value
	broken.Store("--name-status")
	git := r.f.git
	r.f.git = func(ctx context.Context, dir string, args ...string) (string, error) {
		if b, _ := broken.Load().(string); slices.Contains(args, b) {
			return "", errors.New("trouble with " + b)
		}
		return git(ctx, dir, args...)
	}
	r.queue(t)
	r.waits(t, "trouble with --name-status")
	broken.Store("--detach") // the worktree of the checks
	for range 3 {
		r.f.tickMerges(ctx, r.tick())
	}
	if n := r.toldTimes("trouble with --detach"); n != 1 || r.toldTimes("could not be checked") != 2 {
		t.Fatalf("the second trouble was told %d times: %v", n, r.desk.toldLead())
	}
}

// A skill that installs on no agent: the lead hears of it after the third run, and the runs get rarer, not fewer than one
// in half an hour. Once it installs, the task goes on by itself.
func TestAPlanTaskThatReachesNoAgentIsToldAndTriedLessOften(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, _, d, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart, kind: backend}]}]`)
	homes := withSkills(t, f)
	withRules(t, f, testRules)
	for _, h := range homes {
		h.fail = errors.New("no space left on device")
	}
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	told := func() (out []string) {
		for _, s := range d.toldLead() {
			if strings.Contains(s, "could not be given to an agent") {
				out = append(out, s)
			}
		}
		return out
	}
	runs := func() []time.Time {
		ts, err := f.db.Tasks(false, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		var at []time.Time
		for _, ft := range ts {
			at = append(at, ft.Assigned)
		}
		slices.SortFunc(at, time.Time.Compare)
		return at
	}
	now := t0
	for ; now.Before(t0.Add(3 * time.Hour)); now = now.Add(30 * time.Second) {
		f.advance(ctx, "shop", now)
		if n := len(runs()); n < 3 && len(told()) != 0 {
			t.Fatalf("told after %d runs: %v", n, told())
		}
	}
	at := runs()
	if len(at) < 7 || len(at) > 11 {
		t.Fatalf("%d runs in 3 hours: %v", len(at), at)
	}
	for i := 3; i < len(at); i++ {
		if gap, was := at[i].Sub(at[i-1]), at[i-1].Sub(at[i-2]); gap < was || gap > maxUndelivered+briefGrace+time.Minute {
			t.Fatalf("run %d came %s after the one before, that one %s: %v", i+1, gap, was, at)
		}
	}
	if got := told(); len(got) != 1 || !strings.Contains(got[0], "write-tests") || !strings.Contains(got[0], "no space left") {
		t.Fatalf("the lead was told: %v", got)
	}
	if pt := planTask(t, f, "cart"); pt.State != ledger.PlanReady || !strings.Contains(pt.Note, "write-tests") || pt.Tries != 0 {
		t.Fatalf("%+v", pt)
	}
	for _, h := range homes {
		h.fail = nil
	}
	for end := now.Add(maxUndelivered + 5*time.Minute); now.Before(end); now = now.Add(30 * time.Second) {
		f.advance(ctx, "shop", now)
	}
	if pt := planTask(t, f, "cart"); pt.State != ledger.PlanWorking || pt.Undelivered != 0 || !pt.RetryAt.IsZero() || pt.Note != "" {
		t.Fatalf("once it installs: %+v", pt)
	}
	if n := len(told()); n != 1 {
		t.Fatalf("told %d times", n)
	}
}

func TestTheLeadsDispatchDoesNotWaitForTheNextTry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, _, _, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart, skills: [postgres]}]}]`)
	homes := withSkills(t, f)
	for _, h := range homes {
		h.fail = errors.New("no space left on device")
	}
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	now := t0
	for ; planTask(t, f, "cart").Undelivered < 4; now = now.Add(30 * time.Second) {
		if now.Sub(t0) > time.Hour {
			t.Fatalf("%+v", planTask(t, f, "cart"))
		}
		f.advance(ctx, "shop", now)
	}
	for _, h := range homes {
		h.fail = nil
	}
	if _, err := f.DispatchPlanTask(ctx, "shop", "cart", now); err != nil {
		t.Fatal(err)
	}
	if pt := planTask(t, f, "cart"); pt.State != ledger.PlanWorking || pt.Undelivered != 0 || !pt.RetryAt.IsZero() {
		t.Fatalf("%+v", pt)
	}
}
