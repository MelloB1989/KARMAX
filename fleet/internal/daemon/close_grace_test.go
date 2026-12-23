package daemon

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

func TestADoneProjectGetsAGraceAndItsLeadIsTold(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	f.closeCheck(context.Background(), "shop", t1)
	p, _ := f.db.Project("shop")
	told := d.toldLead()
	if p.State != ledger.ProjectActive || !p.CloseAt.Equal(t1.Add(30*time.Minute)) || !strings.Contains(told[len(told)-1], "closes it at 13:30 UTC (in 30m) unless more work is added") {
		t.Fatalf("%+v %q", p, told)
	}
	f.closeCheck(context.Background(), "shop", t1.Add(time.Minute))
	if len(d.toldLead()) != len(told) {
		t.Fatal("told twice")
	}
	f.closeCheck(context.Background(), "shop", t1.Add(30*time.Minute-time.Second))
	if p, _ := f.db.Project("shop"); p.State != ledger.ProjectActive {
		t.Fatal("closed before its time")
	}
	f.closeCheck(context.Background(), "shop", t1.Add(30*time.Minute))
	if p, _ := f.db.Project("shop"); p.State != ledger.ProjectClosed {
		t.Fatal("not closed at its time")
	}
}

func TestAPendingCloseIsReadFromTheLedger(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	if ok, err := f.db.ScheduleClose("shop", t1); !ok || err != nil {
		t.Fatal(ok, err)
	}
	f.closeCheck(context.Background(), "shop", t1)
	if p, _ := f.db.Project("shop"); p.State != ledger.ProjectClosed {
		t.Fatalf("%+v", p)
	}
	for _, l := range d.toldLead() {
		if strings.Contains(l, "closes it at") {
			t.Fatalf("armed again: %q", l)
		}
	}
}

func TestNewWorkCancelsAPendingClose(t *testing.T) {
	t.Parallel()
	for name, work := range map[string]func(f *Fleet, repo *fakeRepo){
		"a new milestone": func(f *Fleet, repo *fakeRepo) {
			repo.set("c2", ".fleet/plan.yaml", shopPlan+"  - id: m2\n    title: Receipts\n    tasks:\n      - {id: receipts, title: Receipts}\n")
			f.ImportPlan(context.Background(), "shop", t1)
		},
		"an open task": func(f *Fleet, _ *fakeRepo) { f.db.OpenTask("T9", "agent-03", "lead-shop", t1) },
		"a queued merge": func(f *Fleet, _ *fakeRepo) {
			f.db.AddMerge(ledger.Merge{Project: "shop", Task: "T9", Repo: "shop", Branch: "fleet/agent-03/x", Base: "main", State: ledger.MergeWaiting, At: t1})
		},
		"a pending approval": func(f *Fleet, _ *fakeRepo) {
			f.db.AddApproval(ledger.Approval{Agent: "lead-shop", Tool: "merge", Project: "shop", Kind: "merge", State: ledger.Pending, At: t1, Expires: t1.Add(72 * time.Hour)})
		},
		"a lead's question": func(f *Fleet, _ *fakeRepo) {
			f.db.AddRelay(ledger.Relay{From: "lead-shop", To: "operator", Kind: ledger.KindQuestion, Text: "ship it?", At: t1})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, d, repo := doneShop(t)
			f.closeCheck(context.Background(), "shop", t1)
			work(f, repo)
			f.closeCheck(context.Background(), "shop", t1.Add(time.Minute))
			p, _ := f.db.Project("shop")
			told := d.toldLead()
			if !p.CloseAt.IsZero() || p.State != ledger.ProjectActive || !strings.Contains(told[len(told)-1], "its close at 13:30 UTC is cancelled") {
				t.Fatalf("%+v %q", p, told)
			}
		})
	}
}

// The anti-goal: a project still planning never closes.
func TestAProjectStillPlanningNeverCloses(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, shopPlan)
	if err := f.db.PutProject(ledger.Project{ID: "web", Repo: "web", PlanPath: ".fleet/plan.yaml", Base: "main", State: ledger.ProjectActive, Created: t0, Updated: t0}); err != nil {
		t.Fatal(err)
	}
	f.closeCheck(context.Background(), "web", t1)
	if p, _ := f.db.Project("web"); !p.CloseAt.IsZero() {
		t.Fatalf("%+v", p)
	}
	if err := f.db.ImportPlan("web", ledger.Plan{Milestones: []ledger.Milestone{{ID: "m1", Title: "Pages"}}}, t1); err != nil {
		t.Fatal(err)
	}
	f.closeCheck(context.Background(), "web", t1)
	p, _ := f.db.Project("web")
	if done, why := f.projectDone(*p, t1); !p.CloseAt.IsZero() || done || why != "milestone m1 is planned" {
		t.Fatalf("%+v %v %q", p, done, why)
	}
}

func TestAMilestoneWhoseLastTaskWasDroppedIsDone(t *testing.T) {
	t.Parallel()
	f, _, _ := doneShop(t)
	if err := f.db.UpdatePlanTask("shop", "checkout", ledger.PlanTaskUpdate{State: ptr(ledger.PlanCancelled)}, t0); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetMilestoneState("shop", "m1", ledger.MilestonePlanned, t0); err != nil {
		t.Fatal(err)
	}
	f.closeCheck(context.Background(), "shop", t1)
	ms, _ := f.db.Milestones("shop")
	p, _ := f.db.Project("shop")
	if ms[0].State != ledger.MilestoneDone || p.CloseAt.IsZero() {
		t.Fatalf("%+v %+v", ms, p)
	}
}

// Review Focus 4.
func TestABusyLeadDelaysTheClose(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	d.busy = true
	f.closeCheck(context.Background(), "shop", t1)
	f.closeCheck(context.Background(), "shop", t1.Add(30*time.Minute))
	if p, _ := f.db.Project("shop"); p.State != ledger.ProjectActive {
		t.Fatal("closed under a busy lead")
	}
	f.closeCheck(context.Background(), "shop", t1.Add(30*time.Minute+closeBusyWait))
	if p, _ := f.db.Project("shop"); p.State != ledger.ProjectClosed {
		t.Fatal("a busy lead kept it open for ever")
	}
}

func TestCloseByHand(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, _, _ := doneShop(t)
	if err := f.db.PutProject(ledger.Project{ID: "web", Repo: "web", PlanPath: ".fleet/plan.yaml", Base: "main", State: ledger.ProjectActive, Created: t0, Updated: t0}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.CloseProject(ctx, "web", fleetapi.ProjectClose{}, t1); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "is not done: no milestones yet") {
		t.Fatal(err)
	}
	s, err := f.CloseProject(ctx, "shop", fleetapi.ProjectClose{}, t1)
	if err != nil || s.State != "active" || !s.CloseAt.Equal(t1.Add(30*time.Minute)) {
		t.Fatalf("%+v %v", s, err)
	}
	s, err = f.CloseProject(ctx, "shop", fleetapi.ProjectClose{Now: true}, t1)
	if err != nil || s.State != "closed" || !s.ClosedAt.Equal(t1) || s.LeadState != "archived" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := f.CloseProject(ctx, "shop", fleetapi.ProjectClose{Now: true}, t1); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "is already closed") {
		t.Fatal(err)
	}
	if _, err := f.CloseProject(ctx, "nope", fleetapi.ProjectClose{}, t1); !errors.Is(err, ErrNoTask) {
		t.Fatal(err)
	}
}

func TestAClosedProjectIsListedWithWhenAndItsLeadsLastLine(t *testing.T) {
	t.Parallel()
	f, _, _ := closedDoneShop(t)
	ps, err := f.ProjectList(false)
	if err != nil || len(ps) != 1 {
		t.Fatalf("%+v %v", ps, err)
	}
	if s := ps[0]; s.ID != "shop" || s.State != "closed" || !s.ClosedAt.Equal(t1) || s.LastLine != "Done here." || s.LeadState != "archived" {
		t.Fatalf("%+v", s)
	}
}

func TestTheLeadSkillSaysWhenAProjectCloses(t *testing.T) {
	for _, want := range []string{"## When the project is done", "closes 30 minutes after its last milestone is done", "Adding a milestone keeps it open", "fleetctl project reopen"} {
		if !bytes.Contains(leadSkill, []byte(want)) {
			t.Errorf("the fleet-lead skill lacks %q", want)
		}
	}
}

// The lead's token acts as lead-<id> (asLead) even when its desk session is lead-<id>-2: its open task still counts.
func TestALeadsTasksCountUnderEitherName(t *testing.T) {
	t.Parallel()
	f, _, _ := doneShop(t)
	p, _ := f.db.Project("shop")
	p.Lead = "lead-shop-2"
	if err := f.db.PutProject(*p); err != nil {
		t.Fatal(err)
	}
	if err := f.db.OpenTask("T9", "agent-03", "lead-shop", t1); err != nil {
		t.Fatal(err)
	}
	f.closeCheck(context.Background(), "shop", t1)
	if p, _ := f.db.Project("shop"); !p.CloseAt.IsZero() {
		t.Fatalf("armed under the lead's open task: %+v", p)
	}
}

// Review: while plan.yaml fails to import, the ledger's plan may be stale: no arming, no closing.
func TestAProjectWhosePlanFailsToImportNeitherArmsNorCloses(t *testing.T) {
	t.Parallel()
	f, _, _ := doneShop(t)
	f.proj.mu.Lock()
	f.proj.importErr = map[string]string{"shop": "plan.yaml: line 3: bad indent"}
	f.proj.mu.Unlock()
	f.closeCheck(context.Background(), "shop", t1)
	if p, _ := f.db.Project("shop"); !p.CloseAt.IsZero() {
		t.Fatalf("armed on a stale plan: %+v", p)
	}
	if ok, err := f.db.ScheduleClose("shop", t1); !ok || err != nil {
		t.Fatal(ok, err)
	}
	f.closeCheck(context.Background(), "shop", t1.Add(time.Minute))
	if p, _ := f.db.Project("shop"); p.State != ledger.ProjectActive {
		t.Fatalf("closed on a stale plan: %+v", p)
	}
}

// Review 10a: with projects.auto_close false fleetd arms and closes nothing; project close --now still works.
func TestAutoCloseOffLeavesClosingToTheOperator(t *testing.T) {
	t.Parallel()
	f, _, _ := doneShop(t)
	off := false
	f.cfg.Projects.AutoClose = &off
	f.closeCheck(context.Background(), "shop", t1)
	if p, _ := f.db.Project("shop"); !p.CloseAt.IsZero() {
		t.Fatalf("armed with auto_close off: %+v", p)
	}
	if _, err := f.CloseProject(context.Background(), "shop", fleetapi.ProjectClose{}, t1); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "auto_close is off") {
		t.Fatal(err)
	}
	if s, err := f.CloseProject(context.Background(), "shop", fleetapi.ProjectClose{Now: true}, t1); err != nil || s.State != "closed" {
		t.Fatalf("%+v %v", s, err)
	}
}

// Review 10b: a close long past when this fleetd first looks (an outage, a redeploy) gets a fresh grace.
func TestACloseLongOverdueAtStartGetsAFreshGrace(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	if ok, err := f.db.ScheduleClose("shop", t0); !ok || err != nil {
		t.Fatal(ok, err)
	}
	t2 := t1.Add(2 * time.Hour)
	f.closeCheck(context.Background(), "shop", t2)
	p, _ := f.db.Project("shop")
	told := d.toldLead()
	if p.State != ledger.ProjectActive || !p.CloseAt.Equal(t2.Add(30*time.Minute)) || !strings.Contains(told[len(told)-1], "while fleetd was away") {
		t.Fatalf("%+v %q", p, told)
	}
	f.closeCheck(context.Background(), "shop", t2.Add(30*time.Minute))
	if p, _ := f.db.Project("shop"); p.State != ledger.ProjectClosed {
		t.Fatalf("the fresh grace did not close it: %+v", p)
	}
}

// Review 10c: an old unanswered lead question tells the operator once, and close --now closes over it.
func TestAnOldQuestionAloneTellsTheOperatorOnce(t *testing.T) {
	t.Parallel()
	f, _, _ := doneShop(t)
	if err := f.db.AddRelay(ledger.Relay{From: "lead-shop", To: "operator", Kind: ledger.KindQuestion, Text: "ship it?", At: t1}); err != nil {
		t.Fatal(err)
	}
	f.closeCheck(context.Background(), "shop", t1.Add(10*time.Minute))
	o := f.notify.(*outbox)
	alerts := func() []string {
		o.mu.Lock()
		defer o.mu.Unlock()
		return slices.Clone(o.alerts)
	}
	if len(alerts()) != 0 {
		t.Fatalf("told within the grace: %q", alerts())
	}
	f.closeCheck(context.Background(), "shop", t1.Add(31*time.Minute))
	f.closeCheck(context.Background(), "shop", t1.Add(40*time.Minute))
	if a := alerts(); len(a) != 1 || !strings.Contains(a[0], "done except for its lead's unanswered question") {
		t.Fatalf("%q", a)
	}
	if _, err := f.CloseProject(context.Background(), "shop", fleetapi.ProjectClose{}, t1.Add(41*time.Minute)); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if s, err := f.CloseProject(context.Background(), "shop", fleetapi.ProjectClose{Now: true}, t1.Add(41*time.Minute)); err != nil || s.State != "closed" {
		t.Fatalf("%+v %v", s, err)
	}
}

// Review N2: a fetch that failed once and works again, with the plan's commit unchanged, no longer blocks the close.
func TestATransientImportFailureClearsOnTheNextGoodFetch(t *testing.T) {
	t.Parallel()
	f, _, _ := doneShop(t)
	p, _ := f.db.Project("shop")
	f.importFailed(context.Background(), *p, errors.New("fetch: connection reset"), t1)
	if err := f.importPlan(context.Background(), *p, false, t1); err != nil {
		t.Fatal(err)
	}
	f.closeCheck(context.Background(), "shop", t1)
	if p, _ := f.db.Project("shop"); p.CloseAt.IsZero() {
		t.Fatalf("still blocked by a cleared failure: %+v", p)
	}
}

// Review N3: when the first look after an outage meets a stale plan, the fresh grace still comes on the next good look.
func TestAnOverdueCloseFirstSeenWithAStalePlanStillGetsAFreshGrace(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	if ok, err := f.db.ScheduleClose("shop", t0); !ok || err != nil {
		t.Fatal(ok, err)
	}
	f.proj.mu.Lock()
	f.proj.importErr = map[string]string{"shop": "fetch: connection reset"}
	f.proj.mu.Unlock()
	t2 := t1.Add(2 * time.Hour)
	f.closeCheck(context.Background(), "shop", t2)
	f.proj.mu.Lock()
	delete(f.proj.importErr, "shop")
	f.proj.mu.Unlock()
	f.closeCheck(context.Background(), "shop", t2.Add(time.Minute))
	p, _ := f.db.Project("shop")
	told := d.toldLead()
	if p.State != ledger.ProjectActive || !strings.Contains(told[len(told)-1], "while fleetd was away") {
		t.Fatalf("closed an overdue project with no fresh grace: %+v %q", p, told)
	}
}
