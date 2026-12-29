package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// wakeFleet is a fleet with project shop, its lead, and agent-03 at work on the lead's task T1.
func wakeFleet(t *testing.T) (*Fleet, *homeDesk, *outbox, ledger.Project) {
	t.Helper()
	f, _, d, repo := leadFleet(t, 0)
	out := &outbox{}
	f.notify = out
	f.waitEvery = 5 * time.Millisecond
	repo.set("c1", "plan.yaml", sampleFile(t, "plan.yaml"))
	if _, err := f.AddProject(t.Context(), fleetapi.ProjectAdd{ID: "wordcount", Repo: "wordcount", Plan: "plan.yaml"}, t0); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	p, err := f.db.Project("wordcount")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Run(t.Context(), RunRequest{Brief: "count", Agent: "agent-03", From: p.Lead, Task: "T1", Project: "wordcount"}, t0); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	return f, d, out, *p
}

func writes(t *testing.T, f *Fleet, to, kind, text string, at time.Time) {
	t.Helper()
	if err := f.TellKind(t.Context(), "agent-03", to, text, kind, at); err != nil {
		t.Fatal(err)
	}
}

func wakes(f *Fleet, at time.Time) {
	f.wakeLeads(at)
	f.Settle()
}

func leadInbox(t *testing.T, f *Fleet, lead string) (delivered []bool) {
	t.Helper()
	ms, err := f.db.TaskThread("T1")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.To == lead {
			delivered = append(delivered, m.Delivered)
		}
	}
	return delivered
}

func TestALeadIsToldInItsSessionOfWhatItsAgentsWrite(t *testing.T) {
	t.Parallel()
	f, d, _, p := wakeFleet(t)
	writes(t, f, p.Lead, ledger.KindProgress, "halfway", t0.Add(time.Minute))
	wakes(f, t0.Add(10*time.Minute))
	if l := d.toldLead(); len(l) != 0 {
		t.Fatalf("a progress note woke the lead: %q", l)
	}
	at := t0.Add(20 * time.Minute)
	writes(t, f, p.Lead, ledger.KindQuestion, "\nWhich order?\nThe spec has two.", at)
	writes(t, f, p.Lead, "", "branch pushed\ndone", at.Add(15*time.Second))
	if got := leadInbox(t, f, p.Lead); len(got) != 3 || got[0] || got[1] || got[2] {
		t.Fatalf("delivered before the session has them: %v", got)
	}
	wakes(f, at.Add(19*time.Second))
	if l := d.toldLead(); len(l) != 0 {
		t.Fatalf("told before the 20 s are over: %q", l)
	}
	wakes(f, at.Add(20*time.Second))
	l := d.toldLead()
	if len(l) != 1 {
		t.Fatalf("told %d times: %q", len(l), l)
	}
	for _, want := range []string{p.Lead + ": ", "agent-03, progress on task T1", "halfway", "question on task T1", "Which order?", "fleetctl answer T1", "report on task T1", "branch pushed", "fleetctl inbox --as " + p.Lead + " --after "} {
		if !strings.Contains(l[0], want) {
			t.Errorf("it lacks %q: %s", want, l[0])
		}
	}
	if strings.Contains(l[0], "The spec has two") {
		t.Errorf("more than the first line: %s", l[0])
	}
	if got := leadInbox(t, f, p.Lead); !got[0] || !got[1] || !got[2] {
		t.Errorf("not delivered though the session has them: %v", got)
	}
	wakes(f, at.Add(time.Hour))
	if l := d.toldLead(); len(l) != 1 {
		t.Errorf("told again: %q", l[1:])
	}
}

func TestWhatALeadsWaitHandsOverIsNotToldAgainAndTheNextWakesIt(t *testing.T) {
	t.Parallel()
	f, d, _, p := wakeFleet(t)
	got := make(chan WaitResult, 1)
	go func() {
		r, _ := f.WaitNew(LeadWaits(t.Context(), p.ID), "", "T1", p.Lead)
		got <- r
	}()
	at := t0.Add(time.Minute)
	writes(t, f, p.Lead, ledger.KindQuestion, "which?", at)
	if r := <-got; r.Reason != "message" || r.Message.Text != "which?" {
		t.Fatalf("the wait got %+v", r)
	}
	wakes(f, at.Add(time.Minute))
	if l := d.toldLead(); len(l) != 0 {
		t.Fatalf("told of what its wait had: %q", l)
	}
	if got := leadInbox(t, f, p.Lead); len(got) != 1 || !got[0] {
		t.Errorf("delivered: %v", got)
	}
	// No wait is open now.
	writes(t, f, p.Lead, "", "finished", at.Add(2*time.Minute))
	wakes(f, at.Add(3*time.Minute))
	if l := d.toldLead(); len(l) != 1 || !strings.Contains(l[0], "finished") || strings.Contains(l[0], "which?") {
		t.Fatalf("told %q", l)
	}
	// A wait of somebody else takes nothing from the lead.
	writes(t, f, p.Lead, "", "once more", at.Add(4*time.Minute))
	if r, err := f.WaitNew(t.Context(), "", "T1", "review-1"); err != nil || r.Reason != "message" {
		t.Fatal(r, err)
	}
	wakes(f, at.Add(5*time.Minute))
	if l := d.toldLead(); len(l) != 2 {
		t.Fatalf("told %q", l)
	}
}

func TestAWaitDoesNotHandOverWhatIsOnItsWayToTheSession(t *testing.T) {
	t.Parallel()
	f, _, _, p := wakeFleet(t)
	writes(t, f, p.Lead, "", "one", t0.Add(time.Minute))
	ms, err := f.db.UntoldLeads()
	if err != nil || len(ms) != 1 {
		t.Fatal(ms, err)
	}
	if ok, err := f.db.SendingLeadMail(ms[0].ID, t0); err != nil || !ok {
		t.Fatal(ok, err)
	}
	got := make(chan WaitResult, 1)
	go func() {
		r, _ := f.WaitNew(LeadWaits(t.Context(), p.ID), "", "T1", p.Lead)
		got <- r
	}()
	time.Sleep(50 * time.Millisecond) // several looks of the wait
	if err := f.db.LeadHas([]int64{ms[0].ID}, t0); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	writes(t, f, p.Lead, "", "two", t0.Add(2*time.Minute))
	if r := <-got; r.Message == nil || r.Message.Text != "two" {
		t.Fatalf("the wait got %+v", r)
	}
}

func TestALeadThatIsAwayIsToldWhenItIsBackAndTheOperatorOnce(t *testing.T) {
	t.Parallel()
	f, d, out, p := wakeFleet(t)
	d.mu.Lock()
	d.refuse = 1 << 20
	d.mu.Unlock()
	at := t0.Add(time.Minute)
	writes(t, f, p.Lead, "", "finished", at)
	alerts := func() (n int) {
		out.mu.Lock()
		defer out.mu.Unlock()
		for _, a := range out.alerts {
			if strings.Contains(a, "has not had word from its agents") {
				n++
			}
		}
		return n
	}
	for m := time.Minute; m < 15*time.Minute; m += time.Minute {
		wakes(f, at.Add(m))
	}
	if n := alerts(); n != 0 {
		t.Fatalf("%d alerts before 15 minutes", n)
	}
	wakes(f, at.Add(15*time.Minute))
	writes(t, f, p.Lead, "", "still finished", at.Add(16*time.Minute))
	wakes(f, at.Add(40*time.Minute))
	if n := alerts(); n != 1 {
		t.Fatalf("%d alerts", n)
	}
	if got := leadInbox(t, f, p.Lead); len(got) != 2 || got[0] || got[1] {
		t.Fatalf("delivered: %v", got)
	}

	// fleetd starts again, and the lead is back.
	d.mu.Lock()
	d.refuse = 0
	d.mu.Unlock()
	g, err := New(f.cfg, f.db, f.box, f.push, out)
	if err != nil {
		t.Fatal(err)
	}
	g.SetLeadDesk(d)
	wakes(g, at.Add(41*time.Minute))
	wakes(g, at.Add(42*time.Minute))
	if l := d.toldLead(); len(l) != 1 || !strings.Contains(l[0], ": finished") || !strings.Contains(l[0], "still finished") || strings.Contains(l[0], "you may have it already") {
		t.Fatalf("told %q", l)
	}
	if n := alerts(); n != 1 {
		t.Errorf("%d alerts", n)
	}
	h, err := New(f.cfg, f.db, f.box, f.push, out)
	if err != nil {
		t.Fatal(err)
	}
	h.SetLeadDesk(d)
	wakes(h, at.Add(2*time.Hour))
	if l := d.toldLead(); len(l) != 1 {
		t.Errorf("told again after a restart: %q", l[1:])
	}
}

func TestWhatAStoppedFleetdWasTellingIsToldWithAWordOnIt(t *testing.T) {
	t.Parallel()
	f, d, _, p := wakeFleet(t)
	writes(t, f, p.Lead, "", "finished", t0.Add(time.Minute))
	ms, _ := f.db.UntoldLeads()
	if _, err := f.db.SendingLeadMail(ms[0].ID, t0); err != nil {
		t.Fatal(err)
	}
	wakes(f, t0.Add(2*time.Minute))
	if l := d.toldLead(); len(l) != 1 || !strings.Contains(l[0], "you may have it already") {
		t.Fatalf("told %q", l)
	}
}

func TestALeadIsToldOfItsProjectsWorkWhoeverTheReportGoesTo(t *testing.T) {
	t.Parallel()
	f, d, _, _ := wakeFleet(t)
	writes(t, f, ledger.Operator, "", "for the operator", t0.Add(time.Minute))
	if err := f.assign("agent-05", "T2", "review-1", t0); err != nil { // of no project
		t.Fatal(err)
	}
	if err := f.TellKind(t.Context(), "agent-05", "review-1", "not yours", "", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := f.db.CloseTask("T2", t0.Add(time.Minute), "done", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := f.assign("agent-05", "T3", fleetdAgent, t0.Add(time.Minute)); err != nil { // a review
		t.Fatal(err)
	}
	if err := f.db.SetTaskPlan("T3", "wordcount", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := f.TellKind(t.Context(), "agent-05", fleetdAgent, "VERDICT: ok", "", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	wakes(f, t0.Add(2*time.Minute))
	l := d.toldLead()
	if len(l) != 1 || !strings.Contains(l[0], "agent-03, report on task T1") || !strings.Contains(l[0], "(written to operator)") || strings.Contains(l[0], "for the operator") || strings.Contains(l[0], "not yours") || strings.Contains(l[0], "VERDICT") {
		t.Fatalf("told %q", l)
	}
}

func TestALeadIsToldOfABlockAndNothingOnceItsProjectIsClosed(t *testing.T) {
	t.Parallel()
	f, d, _, p := wakeFleet(t)
	f.tellLeadOfBlock(&ledger.PlanTask{Project: p.ID, ID: "top", Task: "T1"}, "count", fleetapi.BlockRequest{From: "agent-03", Reason: "I need Count()\nsoon"}, t0)
	wakes(f, t0.Add(time.Minute))
	if l := d.toldLead(); len(l) != 1 || !strings.Contains(l[0], "agent-03, blocked on task T1") || !strings.Contains(l[0], "plan task top waits on count: I need Count()") {
		t.Fatalf("told %q", l)
	}
	writes(t, f, p.Lead, "", "late", t0.Add(2*time.Minute))
	p.State = ledger.ProjectClosed
	if err := f.db.PutProject(p); err != nil {
		t.Fatal(err)
	}
	wakes(f, t0.Add(3*time.Minute))
	if ms, err := f.db.UntoldLeads(); err != nil || len(ms) != 0 || len(d.toldLead()) != 1 {
		t.Fatalf("left %v %v, told %q", ms, err, d.toldLead())
	}
}

func TestAWaitWhoseCallerIsGoneLeavesTheMessageToTheSession(t *testing.T) {
	t.Parallel()
	f, d, _, p := wakeFleet(t)
	writes(t, f, p.Lead, "", "finished", t0.Add(time.Minute))
	ctx, cancel := context.WithCancel(LeadWaits(t.Context(), p.ID))
	cancel()
	if r, err := f.WaitNew(ctx, "", "T1", p.Lead); err != nil || r.Reason != "timeout" {
		t.Fatal(r, err)
	}
	wakes(f, t0.Add(2*time.Minute))
	if l := d.toldLead(); len(l) != 1 {
		t.Fatalf("told %q", l)
	}
}
