package daemon

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/rules"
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
		"files that could not be compared": func(t *testing.T, r *mergeRig) string {
			id := r.merge(t).CIJob
			r.unsure(t, id, 0)
			return id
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

// unsure ends a job with an exit code, on files that nobody could compare with the head of the cart's branch.
func (r *mergeRig) unsure(t *testing.T, id string, exit int) {
	t.Helper()
	r.endOn(t, id, exit, nil)
}

func (r *mergeRig) endOn(t *testing.T, id string, exit int, clean *bool) {
	t.Helper()
	st := ledger.JobDone
	if exit != 0 {
		st = ledger.JobFailed
	}
	ft, err := r.f.db.Task(planTask(t, r.f, "cart").Task)
	if err != nil {
		t.Fatal(err)
	}
	head, why := gitIn(t, r.canon, "rev-parse", "fleet/"+ft.Agent+"/cart"), ""
	if clean == nil {
		why = "the host has 12 of the 14 files sent"
	}
	if err := r.f.db.UpdateJob(id, ledger.JobUpdate{State: &st, ExitCode: &exit, Commit: &head, Clean: clean, NotCompared: &why, LogPath: ptr("x.log")}); err != nil {
		t.Fatal(err)
	}
}

// again is the open job fleetd runs again for one of the report's; nil when there is none.
func (r *mergeRig) again(t *testing.T) *ledger.Job {
	t.Helper()
	js, err := r.f.db.Jobs(ledger.JobQuery{Agent: fleetdAgent, States: openJobStates})
	if err != nil || len(js) > 1 {
		t.Fatalf("%+v %v", js, err)
	}
	if len(js) == 0 || js[0].Kind == ledger.JobCheck {
		return nil
	}
	return &js[0]
}

func TestAReportsJobThatCouldNotBeComparedRunsAgainAndIsNeverSentBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	jobRules := strings.Replace(testRules, "checks: [tests, report, job]", "checks: [job]\n    commands: [\"go test ./...\"]", 1)
	for name, c := range map[string]struct {
		secrets []string
		end     func(t *testing.T, r *mergeRig, id string)
		runs    int    // of fleetd's own
		want    string // why it is held; "" goes on
	}{
		"the second run proves it":   {nil, func(t *testing.T, r *mergeRig, id string) { r.endOn(t, id, 0, ptr(true)) }, 1, ""},
		"it is never compared":       {nil, func(t *testing.T, r *mergeRig, id string) { r.unsure(t, id, 0) }, 2, "12 of the 14 files"},
		"the second run ends with 1": {nil, func(t *testing.T, r *mergeRig, id string) { r.endOn(t, id, 1, ptr(true)) }, 1, "did not end 0"},
		"it needs a secret to run":   {[]string{"KEY=openai"}, nil, 0, "run it once more on"},
		"its host is lost, every time": {nil, func(t *testing.T, r *mergeRig, id string) {
			if err := r.f.db.UpdateJob(id, ledger.JobUpdate{State: ptr(ledger.JobLost), Error: ptr("the host is gone")}); err != nil {
				t.Fatal(err)
			}
		}, 2, "the host is gone"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, agent, task, branch := ruled(t, mergePlan, jobRules)
			head := r.work(t, branch, "cart_test.go", "package cart\n")
			if err := r.f.db.AddJob(ledger.Job{ID: job1, Agent: agent, Task: task, Project: "shop", Kind: ledger.JobTest, Cmd: "go test ./...", Dir: "/work/wt/cart",
				State: ledger.JobQueued, Queued: r.now, Timeout: time.Hour, Secrets: c.secrets}); err != nil {
				t.Fatal(err)
			}
			r.unsure(t, job1, 0)
			if err := r.f.Tell(ctx, agent, "lead-shop", reportOf(branch, head, job1), r.tick()); err != nil {
				t.Fatalf("the report was sent back: %v", err)
			}
			if rs, err := r.f.db.TaskReports(task, 0); err != nil || len(rs) != 1 || !strings.Contains(rs[0].Text, "12 of the 14 files") {
				t.Fatalf("the report has no note of it: %+v %v", rs, err)
			}
			if err := r.f.Done(agent, task, "done", branch, "", r.tick()); err != nil {
				t.Fatal(err)
			}
			r.queue(t)
			tasks := r.taskCount(t)
			runs := 0
			for range 6 {
				if j := r.again(t); j != nil {
					if runs++; j.Cmd != "go test ./..." {
						t.Fatalf("%+v", j)
					}
					if m := r.merge(t); m.CI != ledger.GatePending {
						t.Fatalf("while it runs: %+v", m)
					}
					c.end(t, r, j.ID)
				}
				r.f.tickMerges(ctx, r.tick())
			}
			m := r.merge(t)
			if runs != c.runs || m.CI != ledger.GatePending || (m.CIJob != "") != (c.want == "") || !strings.Contains(m.Error, c.want) || c.want == "" && m.Error != "" {
				t.Fatalf("after %d runs: %+v", runs, m)
			}
			told := 1
			if c.want == "" {
				told = 0
			}
			if n := r.toldTimes("could not be checked"); n != told {
				t.Fatalf("the lead was told %d times: %v", n, r.desk.toldLead())
			}
			if pt := planTask(t, r.f, "cart"); pt.State != ledger.PlanQueued || r.taskCount(t) != tasks {
				t.Fatalf("the finished work: %+v", pt)
			}
			if c.want == "" || c.end == nil {
				return
			}
			if r.queue(t); r.again(t) == nil {
				t.Fatalf("queued again by its lead: %+v", r.merge(t))
			}
			r.endOn(t, r.again(t).ID, 0, ptr(true))
			r.f.tickMerges(ctx, r.tick())
			if m := r.merge(t); m.CIJob == "" || m.Error != "" {
				t.Fatalf("once it is proven: %+v", m)
			}
		})
	}
}

func TestAnotherJobThatCouldNotBeComparedIsToldAndACancelledMergeRunsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, agent, task, branch := ruled(t, mergePlan, strings.Replace(testRules, "checks: [tests, report, job]", "checks: [job]", 1))
	head := r.work(t, branch, "cart_test.go", "package cart\n")
	report := func(id string, secrets ...string) {
		t.Helper()
		if err := r.f.db.AddJob(ledger.Job{ID: id, Agent: agent, Task: task, Project: "shop", Kind: ledger.JobTest, Cmd: "go test ./...", Dir: "/work/wt/cart",
			State: ledger.JobQueued, Queued: r.now, Secrets: secrets}); err != nil {
			t.Fatal(err)
		}
		r.unsure(t, id, 0)
		if err := r.f.db.AddRelay(ledger.Relay{From: agent, To: "lead-shop", Task: task, Text: reportOf(branch, head, id), Kind: ledger.KindReport, At: r.tick(), Delivered: true}); err != nil {
			t.Fatal(err)
		}
	}
	report(job1, "KEY=openai")
	if err := r.f.Done(agent, task, "done", branch, "", r.tick()); err != nil {
		t.Fatal(err)
	}
	r.queue(t)
	report(job2, "KEY=openai")
	for range 3 {
		r.f.tickMerges(ctx, r.tick())
	}
	if n := r.toldTimes("could not be checked"); n != 2 || r.again(t) != nil {
		t.Fatalf("the lead was told %d times: %v", n, r.desk.toldLead())
	}
	report(job3)
	r.f.tickMerges(ctx, r.tick())
	j := r.again(t)
	if j == nil {
		t.Fatalf("not run again: %+v", r.merge(t))
	}
	if _, err := r.f.CancelMerge(ctx, "shop", "cart", "lead-shop", r.tick()); err != nil {
		t.Fatal(err)
	}
	if got, err := r.f.db.GetJob(j.ID); err != nil || got.State != ledger.JobCancelled {
		t.Fatalf("after the merge was cancelled: %+v %v", got, err)
	}
}

func TestABrowserRunThatCouldNotBeComparedIsNoFaultOfTheChange(t *testing.T) {
	t.Parallel()
	r, agent, task, branch := ruled(t, mergePlan, strings.Replace(testRules, "checks: [tests, report, job]", "checks: [browser]", 1))
	head := r.work(t, branch, "cart_test.go", "package cart\n")
	r.proofCmd(t, job1, agent, task, head, "npx playwright test --reporter=json", 0, `{"stats":{"expected":3,"unexpected":0}}`)
	c := change{head: head, task: task, project: "shop"}
	for _, unsure := range []bool{false, true} {
		if unsure {
			clearClean(t, r, job1)
		}
		bad, again, err := r.f.browserProof(c, rules.Set{{Name: "screen", Checks: []string{rules.CheckBrowser}}})
		if err != nil || len(bad) != 0 || (len(again) == 1) != unsure {
			t.Fatalf("unsure %v: bad %v, again %+v, %v", unsure, bad, again, err)
		}
	}
}

func clearClean(t *testing.T, r *mergeRig, id string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(r.f.cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE jobs SET clean=NULL WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
}

// shippedAs ends the open check with 0 on files that were not all the commit's, with those held back for their names.
func (r *mergeRig) shippedAs(t *testing.T, held ...string) string {
	t.Helper()
	m := r.merge(t)
	if err := r.f.db.UpdateJob(m.CIJob, ledger.JobUpdate{State: ptr(ledger.JobDone), ExitCode: ptr(0), Commit: ptr(m.Checked), Clean: ptr(false), Held: held, LogPath: ptr("x.log")}); err != nil {
		t.Fatal(err)
	}
	return m.CIJob
}

func TestACheckThatPassedWithoutATestOfTheCommitHoldsTheMerge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n")
	r.queue(t)
	tasks := r.taskCount(t)
	id := r.shippedAs(t, ".env", "web/.env.test.ts")
	for range 4 {
		r.f.tickMerges(ctx, r.tick())
	}
	m := r.merge(t)
	if m.State != ledger.MergeWaiting || m.CI != ledger.GatePending || m.CIJob != id || !strings.Contains(m.Error, "without the test web/.env.test.ts") {
		t.Fatalf("%+v", m)
	}
	if n := r.toldTimes("web/.env.test.ts"); n != 1 || r.taskCount(t) != tasks || planTask(t, r.f, "cart").State != ledger.PlanQueued {
		t.Fatalf("told %d times, %d tasks, was %d: %v", n, r.taskCount(t), tasks, r.desk.toldLead())
	}
	if m = r.queue(t); m.CIJob == id || m.CIJob == "" || m.Error != "" {
		t.Fatalf("queued again: %+v", m)
	}
	r.runChecks()
	r.f.tickMerges(ctx, r.tick())
	if m = r.merge(t); m.CI != ledger.GatePassed || m.Note != "" {
		t.Fatalf("with the test: %+v", m)
	}
}

func TestACheckWithoutMoreFilesThanAreNamedHoldsTheMerge(t *testing.T) {
	t.Parallel()
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n")
	r.queue(t)
	var held []string
	for i := range ledger.MaxHeld + 1 {
		held = append(held, "k"+strconv.Itoa(i)+".pem")
	}
	r.shippedAs(t, held...)
	for range 4 {
		r.f.tickMerges(context.Background(), r.tick())
	}
	if m := r.merge(t); m.State != ledger.MergeWaiting || m.CI != ledger.GatePending || !strings.Contains(m.Error, "too many to name") || r.toldTimes("too many to name") != 1 {
		t.Fatalf("%+v: %v", m, r.desk.toldLead())
	}
}

func TestACheckThatRanOnOtherFilesIsNotedAndPasses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newMergeRig(t, mergePlan)
	r.reported(t, "cart.go", "package cart\n")
	r.queue(t)
	r.shippedAs(t, "deploy.pem")
	for range 3 {
		r.f.tickMerges(ctx, r.tick())
	}
	m := r.merge(t)
	if m.CI != ledger.GatePassed || strings.Count(m.Note, "not all those of "+shortSHA(m.Head)) != 1 || !strings.Contains(m.Note, "deploy.pem") {
		t.Fatalf("%+v", m)
	}
	r.review(t, "VERDICT: pass")
	r.f.tickMerges(ctx, r.tick())
	if m = r.merge(t); m.State != ledger.MergeReady || r.toldTimes("could not be checked") != 0 {
		t.Fatalf("%+v: %v", m, r.desk.toldLead())
	}
	// On a moved base the check of a running merge is looked at in the same way.
	r.landElsewhere(t, "docs.md", "docs\n")
	if _, err := r.mergeNow(); err != nil {
		t.Fatal(err)
	}
	if m = r.merge(t); m.State != ledger.MergeRunning {
		t.Fatalf("%+v", m)
	}
	r.shippedAs(t, "cart_test.go")
	r.f.tickMerges(ctx, r.tick())
	if m = r.merge(t); m.State != ledger.MergeWaiting || m.CI != ledger.GatePending || !strings.Contains(m.Error, "without the test cart_test.go") {
		t.Fatalf("%+v", m)
	}
}

// The same through the real packing and the real comparison of a merge's worktree.
func TestAMergeWhoseTestTheHostHoldsBackWaits(t *testing.T) {
	t.Parallel()
	for file, state := range map[string]string{".env.test.ts": ledger.GatePending, "node_modules/x/x.test.js": ledger.GatePassed, "env.test.ts": ledger.GatePassed} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			r := newMergeRig(t, mergePlan)
			hosts, _ := r.f.sched.hosts.(*fakeHosts)
			r.f.sched.hosts = &realShip{hosts, r, t}
			r.reported(t, file, "test('x', () => {})\n")
			r.queue(t)
			r.runChecks()
			r.f.tickMerges(context.Background(), r.tick())
			m := r.merge(t)
			if j, err := r.f.db.GetJob(m.CIJob); err != nil || j.State != ledger.JobDone || j.Clean == nil || *j.Clean != (file == "env.test.ts") {
				t.Fatalf("the check: %+v %v", j, err)
			}
			if m.CI != state || (state == ledger.GatePending) != strings.Contains(m.Error, "without the test "+file) || (m.Note != "") != (file == "node_modules/x/x.test.js") {
				t.Fatalf("%+v", m)
			}
		})
	}
}
