package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// openShop is shop on a closeDesk with its lead seen in conversation sid, and nothing done yet.
func openShop(t *testing.T) (*Fleet, *closeDesk) {
	t.Helper()
	f, _, fd, _ := projectFleet(t, shopPlan)
	withSkills(t, f)
	d := &closeDesk{fakeDesk: fd, f: f, session: sid, transcript: doneTranscript, resumable: true}
	f.SetLeadDesk(d)
	if _, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	f.watchLead(context.Background(), "shop", t0)
	if p, _ := f.db.Project("shop"); p.LeadSession != sid {
		t.Fatalf("the lead's session is not in the ledger: %+v", p)
	}
	return f, d
}

// fail leaves the lead's record on the desk without its session, as when the desk could not bring it back after a
// reboot or its tmux server's death.
func (d *closeDesk) fail() { d.set(func() { d.dead = true }) }

// lose takes the lead off the desk, as when its pane ends while the desk runs on; no End was asked for.
func (d *closeDesk) lose() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ended = append(d.ended, "lead-shop")
}

func (d *closeDesk) set(change func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	change()
}

func (d *closeDesk) starts() int {
	d.fakeDesk.mu.Lock()
	defer d.fakeDesk.mu.Unlock()
	return len(d.created)
}

// leadAlerts counts the alerts that say text.
func leadAlerts(f *Fleet, text string) int {
	o := f.notify.(*outbox)
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0
	for _, a := range o.alerts {
		if strings.Contains(a, text) {
			n++
		}
	}
	return n
}

// watch is some looks at the lead, a minute apart.
func watch(f *Fleet, from time.Time, looks int) {
	for i := range looks {
		f.watchLead(context.Background(), "shop", from.Add(time.Duration(i)*time.Minute))
	}
	f.Settle()
}

func projectNow(t *testing.T, f *Fleet) *ledger.Project {
	t.Helper()
	p, err := f.db.Project("shop")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func archiveNow(t *testing.T, f *Fleet) *ledger.LeadArchive {
	t.Helper()
	a, err := f.db.LeadArchiveOf("shop")
	if err != nil || a == nil {
		t.Fatalf("no archive: %v", err)
	}
	return a
}

// Study 1: the lead of a done project was ended by a person. Its conversation is archived all the same, and a reopen
// resumes it.
func TestALeadEndedBeforeTheCloseIsStillArchivedAndResumed(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	d.set(func() { d.session, d.transcript, d.resumable = sid, doneTranscript, true })
	ctx := context.Background()
	watch(f, t0, 1)
	if err := d.End(ctx, "lead-shop"); err != nil {
		t.Fatal(err)
	}
	watch(f, t0.Add(time.Minute), 3)
	if d.starts() != 1 {
		t.Fatal("a lead ended by a person came back")
	}
	if _, err := f.CloseProject(ctx, "shop", fleetapi.ProjectClose{Now: true}, t1); err != nil {
		t.Fatal(err)
	}
	a := archiveNow(t, f)
	if a.Session != sid || a.LastLine != "Done here." || a.Ended.IsZero() || readFile(t, filepath.Join(a.Kept, "transcript.jsonl")) != doneTranscript {
		t.Fatalf("%+v", a)
	}
	s, err := f.ReopenProject(ctx, "shop", t1.Add(time.Hour))
	f.Settle()
	if err != nil || s.Note != "conversation resumed" {
		t.Fatalf("%+v %v", s, err)
	}
}

// Study 2: an open project's lead ended by a person stays ended, the operator is told once, and one command brings it
// back in its conversation; while it runs, the command is refused.
func TestAnEndedLeadComesBackOnlyByTheOperator(t *testing.T) {
	t.Parallel()
	f, d := openShop(t)
	ctx := context.Background()
	if _, err := f.RestartLead(ctx, "shop", t0); !errors.Is(err, ErrConflict) || d.starts() != 1 {
		t.Fatalf("a second lead beside a running one: %v", err)
	}
	if err := d.End(ctx, "lead-shop"); err != nil {
		t.Fatal(err)
	}
	watch(f, t0.Add(time.Minute), 60)
	if n := leadAlerts(f, "--restart brings it back"); d.starts() != 1 || n != 1 {
		t.Fatalf("%d starts, %d alerts", d.starts(), n)
	}
	s, err := f.RestartLead(ctx, "shop", t1)
	f.Settle()
	if err != nil || s.Note != "conversation resumed" || s.Lead != "lead-shop" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, _, cmd := lastCreated(d); cmd != "claude --model opus --resume "+sid {
		t.Fatal(cmd)
	}
	// Ended again, it is told again.
	watch(f, t1, 1)
	_ = d.End(ctx, "lead-shop")
	watch(f, t1.Add(time.Minute), 3)
	if n := leadAlerts(f, "--restart brings it back"); d.starts() != 2 || n != 2 {
		t.Fatalf("%d starts, %d alerts", d.starts(), n)
	}
}

// A lead the desk could not bring back after a reboot or a dead server is resumed once; gone again, or not to be resumed, it is told once.
func TestAMissingLeadIsResumedOnceThenAlerted(t *testing.T) {
	t.Parallel()
	f, d := openShop(t)
	d.fail()
	watch(f, t0.Add(time.Minute), 3)
	if _, _, cmd := lastCreated(d); d.starts() != 2 || cmd != "claude --model opus --resume "+sid || leadAlerts(f, "resumed its conversation") != 1 {
		t.Fatalf("%d starts, %s", d.starts(), cmd)
	}
	d.fail()
	watch(f, t0.Add(time.Hour), 30)
	if n := leadAlerts(f, "gone again"); d.starts() != 2 || n != 1 {
		t.Fatalf("%d starts, %d alerts", d.starts(), n)
	}

	g, e := openShop(t)
	e.set(func() { e.resumable = false })
	e.fail()
	watch(g, t0.Add(time.Minute), 3)
	if n := leadAlerts(g, "cannot be resumed"); e.starts() != 1 || n != 1 {
		t.Fatalf("%d starts, %d alerts", e.starts(), n)
	}
	s, err := g.RestartLead(context.Background(), "shop", t1)
	g.Settle()
	if err != nil || !strings.HasPrefix(s.Note, "fresh lead") {
		t.Fatalf("%+v %v", s, err)
	}
}

// Another desk session that runs the lead's conversation refuses every way to a second lead on it.
func TestNeverTwoLeadsOnOneConversation(t *testing.T) {
	t.Parallel()
	f, d := openShop(t)
	d.fail()
	if _, err := d.fakeDesk.Create(context.Background(), fleetapi.DeskCreate{Name: "mine", Label: "mine"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.RestartLead(context.Background(), "shop", t1); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "mine") {
		t.Fatal(err)
	}
	watch(f, t1, 3)
	if n := leadAlerts(f, "desk session mine runs this lead's conversation"); d.starts() != 2 || n != 1 {
		t.Fatalf("%d starts, %d alerts", d.starts(), n)
	}

	g, e, _ := closedForReopen(t, true)
	if _, err := e.fakeDesk.Create(context.Background(), fleetapi.DeskCreate{Name: "mine"}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.ReopenProject(context.Background(), "shop", t1.Add(time.Hour)); !errors.Is(err, ErrConflict) || projectNow(t, g).State != ledger.ProjectClosed {
		t.Fatal(err)
	}
}

// Study 3: a reopen whose lead cannot start leaves an active project without one: restart brings it back.
func TestAReopenWithoutALeadIsMendedByARestart(t *testing.T) {
	t.Parallel()
	f, d, _ := closedForReopen(t, true)
	ctx := context.Background()
	d.set(func() { d.createErr = errors.New("no pty") })
	s, err := f.ReopenProject(ctx, "shop", t1.Add(time.Hour))
	if err != nil || !strings.HasPrefix(s.Note, "no lead") {
		t.Fatalf("%+v %v", s, err)
	}
	d.set(func() { d.createErr = nil })
	s, err = f.RestartLead(ctx, "shop", t1.Add(2*time.Hour))
	f.Settle()
	if err != nil || s.Note != "conversation resumed" {
		t.Fatalf("%+v %v", s, err)
	}
}

// Study 4: a lead whose label was changed is known by its conversation, kept and ended.
func TestARelabelledLeadIsStillTheLead(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	d.set(func() { d.session, d.transcript = sid, doneTranscript })
	watch(f, t0, 1)
	d.fakeDesk.mu.Lock()
	d.created[0].Label = "my shop"
	d.fakeDesk.mu.Unlock()
	if err := f.closeNow(context.Background(), *projectNow(t, f), t1); err != nil {
		t.Fatal(err)
	}
	if a := archiveNow(t, f); a.Session != sid || a.Ended.IsZero() || a.Error != "" || len(d.endedNames()) != 1 {
		t.Fatalf("%+v %v", a, d.endedNames())
	}
}

// Study 6: a lead whose conversation cannot be kept, or only in part, is not ended nor stamped, and told once; once it
// can be kept, the close is finished.
func TestALeadThatCannotBeKeptIsNotEnded(t *testing.T) {
	t.Parallel()
	for _, partial := range []bool{false, true} {
		f, d, _ := doneShop(t)
		d.set(func() {
			d.session = sid
			if partial {
				d.transcript, d.copyErr = doneTranscript, errors.New("no space left on device")
			}
		})
		ctx := context.Background()
		if err := f.closeNow(ctx, *projectNow(t, f), t1); err != nil {
			t.Fatal(err)
		}
		for i := range 40 { // longer than firstAlert remembers
			f.finishClose(ctx, *projectNow(t, f), t1.Add(time.Duration(i)*time.Minute))
		}
		a := archiveNow(t, f)
		if !a.Ended.IsZero() || len(d.endedNames()) != 0 || !strings.Contains(a.Error, "the transcript: ") || leadAlerts(f, "could not be kept") != 1 {
			t.Fatalf("%+v ended %q, %d alerts", a, d.endedNames(), leadAlerts(f, "could not be kept"))
		}
		if _, err := os.Stat(filepath.Join(a.Kept, "transcript.jsonl")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a part of a transcript is kept as one: %v", err)
		}
		if _, err := f.ReopenProject(ctx, "shop", t1.Add(time.Hour)); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "still closing") {
			t.Fatal(err)
		}
		d.set(func() { d.transcript, d.copyErr = doneTranscript, nil })
		f.finishClose(ctx, *projectNow(t, f), t1.Add(2*time.Hour))
		if a := archiveNow(t, f); a.Ended.IsZero() || a.Error != "" || a.LastLine != "Done here." || len(d.endedNames()) != 1 {
			t.Fatalf("%+v", a)
		}
	}
}

// Study 7: shipped settles what is in review and closes; open work, unfinished tasks and a busy lead refuse it.
func TestCloseWithAnOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	shipped := fleetapi.ProjectClose{Outcome: "shipped", Reason: " live since noon "}
	state := func(f *Fleet, id string, s string) {
		if err := f.db.UpdatePlanTask("shop", id, ledger.PlanTaskUpdate{State: ptr(s)}, t0); err != nil {
			t.Fatal(err)
		}
	}
	setup := func() (*Fleet, *closeDesk) {
		f, d, _ := doneShop(t)
		d.set(func() { d.session, d.transcript = sid, doneTranscript })
		if err := f.db.SetMilestoneState("shop", "m1", ledger.MilestoneActive, t0); err != nil {
			t.Fatal(err)
		}
		state(f, "cart", ledger.PlanReview)
		state(f, "checkout", ledger.PlanReview)
		return f, d
	}
	refused := func(f *Fleet, in fleetapi.ProjectClose, want error, text string) {
		t.Helper()
		if _, err := f.CloseProject(ctx, "shop", in, t1); !errors.Is(err, want) || !strings.Contains(err.Error(), text) {
			t.Fatalf("%+v: %v", in, err)
		}
		if projectNow(t, f).State != ledger.ProjectActive || planTask(t, f, "cart").State == ledger.PlanCancelled {
			t.Fatal("a refused close changed the project")
		}
	}

	f, d := setup()
	refused(f, fleetapi.ProjectClose{Outcome: "lost"}, ErrBadInput, "shipped or dropped")
	refused(f, fleetapi.ProjectClose{Reason: "why"}, ErrBadInput, "outcome")
	refused(f, fleetapi.ProjectClose{Outcome: "shipped", Merged: []string{"nope"}}, ErrBadInput, "nope")
	if err := f.db.OpenTask("T-open", "agent-03", "lead-shop", t0); err != nil {
		t.Fatal(err)
	}
	refused(f, shipped, ErrConflict, "1 task")
	refused(f, fleetapi.ProjectClose{Outcome: "dropped", Now: true}, ErrConflict, "1 task")
	if err := f.db.CloseTask("T-open", t0, "done", "", ""); err != nil {
		t.Fatal(err)
	}
	d.set(func() { d.busy = true })
	refused(f, shipped, ErrConflict, "in a turn")
	d.set(func() { d.busy = false })
	state(f, "checkout", ledger.PlanPlanned)
	refused(f, shipped, ErrConflict, "checkout is planned")
	state(f, "checkout", ledger.PlanReview)
	s, err := f.CloseProject(ctx, "shop", shipped, t1)
	if err != nil || s.State != "closed" || s.Outcome != "shipped" || s.CloseReason != "live since noon" || s.Milestones[0].State != ledger.MilestoneDone {
		t.Fatalf("%+v %v", s, err)
	}
	if planTask(t, f, "cart").State != ledger.PlanMerged || planTask(t, f, "checkout").State != ledger.PlanMerged || archiveNow(t, f).Ended.IsZero() || len(d.endedNames()) != 1 {
		t.Fatal("not settled, kept and ended")
	}

	// The caller names what was merged: the rest is cancelled.
	f, _ = setup()
	state(f, "checkout", ledger.PlanPlanned)
	if _, err := f.CloseProject(ctx, "shop", fleetapi.ProjectClose{Outcome: "shipped", Merged: []string{"cart"}}, t1); err != nil {
		t.Fatal(err)
	}
	if planTask(t, f, "cart").State != ledger.PlanMerged || planTask(t, f, "checkout").State != ledger.PlanCancelled {
		t.Fatal("not as named")
	}

	f, _ = setup()
	s, err = f.CloseProject(ctx, "shop", fleetapi.ProjectClose{Outcome: "dropped"}, t1)
	if err != nil || s.Outcome != "dropped" || s.Milestones[0].State != ledger.MilestoneCancelled || planTask(t, f, "cart").State != ledger.PlanCancelled {
		t.Fatalf("%+v %v", s, err)
	}
}

// Restarts and plans passes at the same time bring back one lead.
func TestRestartsAtOnceStartOneLead(t *testing.T) {
	t.Parallel()
	f, d := openShop(t)
	d.fail()
	var wg sync.WaitGroup
	var ok atomic.Int32
	for i := range 8 {
		wg.Go(func() {
			if i%2 == 0 {
				f.watchLead(context.Background(), "shop", t1)
			} else if _, err := f.RestartLead(context.Background(), "shop", t1); err == nil {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	f.Settle()
	if d.starts() != 2 || ok.Load() > 1 {
		t.Fatalf("%d starts, %d restarts went through", d.starts(), ok.Load())
	}
}

// The plans pass itself looks after the lead: nobody calls watchLead by hand.
func TestTheTickBringsAMissingLeadBack(t *testing.T) {
	t.Parallel()
	f, d := openShop(t)
	d.fail()
	f.tickPlans(context.Background(), t1)
	f.Settle()
	if d.starts() != 2 {
		t.Fatalf("%d starts", d.starts())
	}
}

// While an extension asks people about an ended lead, fleetd is silent; once it does not, fleetd tells the operator.
// A lead that was lost is resumed whatever the extension says.
func TestAnExtensionTakesOverTheQuestionOfAnEndedLead(t *testing.T) {
	t.Parallel()
	f, d := openShop(t)
	var asks atomic.Bool
	asks.Store(true)
	f.SetAsksOfLead(func(_ context.Context, project string) (bool, bool) {
		yes := project == "shop" && asks.Load()
		return yes, !yes
	})
	_ = d.End(context.Background(), "lead-shop")
	watch(f, t0.Add(time.Minute), 5)
	if n := leadAlerts(f, "has no lead"); n != 0 || d.starts() != 1 {
		t.Fatalf("%d alerts, %d starts", n, d.starts())
	}
	asks.Store(false)
	watch(f, t0.Add(2*time.Hour), 20)
	if n := leadAlerts(f, "has no lead"); n != 0 {
		t.Fatalf("%d alerts before it was asked for 20 minutes", n)
	}
	watch(f, t0.Add(2*time.Hour+leadAskAgain), 5)
	if n := leadAlerts(f, "has no lead"); n != 1 || d.starts() != 1 {
		t.Fatalf("%d alerts, %d starts", n, d.starts())
	}

	g, e := openShop(t)
	g.SetAsksOfLead(func(context.Context, string) (bool, bool) { return true, false })
	e.fail()
	watch(g, t0.Add(time.Minute), 1)
	if e.starts() != 2 {
		t.Fatal("a lost lead was not resumed")
	}
}

// A lead that comes back under another session name keeps its tasks: its old name's are filed under the new one.
func TestARestartedLeadKeepsItsTasksUnderItsNewName(t *testing.T) {
	t.Parallel()
	f, d := openShop(t)
	p := projectNow(t, f)
	p.Lead = "lead-shop-old"
	if err := f.db.PutProject(*p); err != nil {
		t.Fatal(err)
	}
	if err := f.db.OpenTask("T-1", "agent-03", "lead-shop-old", t0); err != nil {
		t.Fatal(err)
	}
	d.lose()
	s, err := f.RestartLead(context.Background(), "shop", t1)
	f.Settle()
	if err != nil || s.Lead != "lead-shop" {
		t.Fatalf("%+v %v", s, err)
	}
	if task, err := f.db.Task("T-1"); err != nil || task.Assigner != "lead-shop" {
		t.Fatalf("%+v %v", task, err)
	}
}

// What fleetd cannot see is not taken for gone, idle or lost.
func TestWhatTheDeskCannotSayChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, d := openShop(t)
	d.fail()
	d.set(func() { d.lookErr = errors.New("sudo timed out") })
	watch(f, t1, 3)
	if _, err := f.RestartLead(ctx, "shop", t1); !errors.Is(err, ErrConflict) || d.starts() != 1 || projectNow(t, f).LeadSession != sid {
		t.Fatalf("%v, %d starts", err, d.starts())
	}
	d.set(func() { d.lookErr = nil })
	watch(f, t1.Add(time.Minute), 1)
	if d.starts() != 2 {
		t.Fatal("not resumed once the desk could look")
	}

	g, e, _ := doneShop(t)
	e.set(func() { e.session, e.transcript, e.unseen = sid, doneTranscript, true })
	in := fleetapi.ProjectClose{Outcome: "shipped"}
	if _, err := g.CloseProject(ctx, "shop", in, t1); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	e.set(func() { e.unseen = false })
	// A fleetd without its desk leaves the close to one that has it.
	g.SetLeadDesk(nil)
	if _, err := g.CloseProject(ctx, "shop", in, t1); err != nil {
		t.Fatal(err)
	}
	if a, err := g.db.LeadArchiveOf("shop"); err != nil || a != nil && !a.Ended.IsZero() {
		t.Fatalf("stamped without a desk: %+v %v", a, err)
	}
	g.SetLeadDesk(e)
	g.finishClose(ctx, *projectNow(t, g), t1.Add(time.Minute))
	if a := archiveNow(t, g); a.Ended.IsZero() || a.LastLine != "Done here." || len(e.endedNames()) != 1 {
		t.Fatalf("%+v", a)
	}
}

// A lead that could not be kept and that the operator then ended finishes the close, as the alert says.
func TestEndingAnUnkeptLeadByHandFinishesTheClose(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	d.set(func() { d.session, d.transcript, d.copyErr = sid, doneTranscript, errors.New("over the limit") })
	ctx := context.Background()
	if err := f.closeNow(ctx, *projectNow(t, f), t1); err != nil {
		t.Fatal(err)
	}
	_ = d.End(ctx, "lead-shop")
	f.finishClose(ctx, *projectNow(t, f), t1.Add(time.Minute))
	if a := archiveNow(t, f); a.Ended.IsZero() || !strings.Contains(a.Error, "over the limit") {
		t.Fatalf("%+v", a)
	}
}

// A lead started anew gets the project's own brief and contacts from the ledger, as the first one did.
func TestALeadStartedAnewGetsTheStoredBrief(t *testing.T) {
	t.Parallel()
	f, _, fd, _ := projectFleet(t, shopPlan)
	withSkills(t, f)
	d := &closeDesk{fakeDesk: fd, f: f, session: sid}
	f.SetLeadDesk(d)
	if _, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop", Brief: "Sell three kinds of tea."}, t0); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	d.lose()
	s, err := f.RestartLead(context.Background(), "shop", t1)
	f.Settle()
	if err != nil || !strings.HasPrefix(s.Note, "fresh lead") {
		t.Fatalf("%+v %v", s, err)
	}
	fd.mu.Lock()
	defer fd.mu.Unlock()
	n := 0
	for _, m := range fd.told {
		if strings.HasPrefix(m, "lead-shop: You are lead-shop") && strings.Contains(m, "Sell three kinds of tea.") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("the brief was sent %d times: %q", n, fd.told)
	}
}

// A project another tool left done or cancelled is closed by an outcome, and only by one: its lead is kept first when
// there is one, its token goes, and with nothing to keep the result says so.
func TestAnOutcomeClosesWhatAnotherToolEnded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := fleetapi.ProjectClose{Outcome: "shipped", Merged: []string{"cart"}, Reason: "live"}
	for _, state := range []string{ledger.ProjectDone, ledger.ProjectCancelled} {
		for _, lead := range []string{"running", "gone", "none"} {
			f, d, _ := doneShop(t)
			d.set(func() { d.session, d.transcript = sid, doneTranscript })
			for _, id := range []string{"cart", "checkout"} {
				if err := f.db.UpdatePlanTask("shop", id, ledger.PlanTaskUpdate{State: ptr(ledger.PlanReview)}, t0); err != nil {
					t.Fatal(err)
				}
			}
			token := filepath.Join(f.leadsDir(), "shop.token")
			if _, err := os.Stat(token); err != nil {
				t.Fatal(err)
			}
			p := projectNow(t, f)
			p.State = state
			switch lead {
			case "gone":
				d.lose()
			case "none":
				d.lose()
				p.Lead = ""
			}
			if err := f.db.PutProject(*p); err != nil {
				t.Fatal(err)
			}
			for _, no := range []fleetapi.ProjectClose{{}, {Now: true}, {Reason: "live"}} {
				if _, err := f.CloseProject(ctx, "shop", no, t1); !errors.Is(err, ErrConflict) || projectNow(t, f).State != state {
					t.Fatalf("%s %+v: %v", state, no, err)
				}
			}
			if err := f.db.OpenTask("T-open", "agent-03", leadName("shop"), t0); err != nil {
				t.Fatal(err)
			}
			if _, err := f.CloseProject(ctx, "shop", in, t1); !errors.Is(err, ErrConflict) || projectNow(t, f).State != state {
				t.Fatalf("closed over an open task: %v", err)
			}
			if err := f.db.CloseTask("T-open", t0, "done", "", ""); err != nil {
				t.Fatal(err)
			}
			s, err := f.CloseProject(ctx, "shop", in, t1)
			if err != nil || s.State != ledger.ProjectClosed || s.Outcome != "shipped" || s.CloseReason != "live" {
				t.Fatalf("%s, lead %s: %+v %v", state, lead, s, err)
			}
			a := archiveNow(t, f)
			if kept := a.LastLine == "Done here." && s.Note == ""; kept != (lead == "running") || a.Ended.IsZero() {
				t.Fatalf("%s, lead %s: note %q, %+v", state, lead, s.Note, a)
			}
			if lead != "running" && !strings.HasPrefix(s.Note, "there was no conversation of its lead to keep: ") {
				t.Fatalf("%q", s.Note)
			}
			if planTask(t, f, "cart").State != ledger.PlanMerged || planTask(t, f, "checkout").State != ledger.PlanCancelled {
				t.Fatal("the plan is not settled as named")
			}
			if _, err := os.Stat(token); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the lead's token is still there: %v", err)
			}
			ended := len(d.endedNames())
			if _, err := f.CloseProject(ctx, "shop", fleetapi.ProjectClose{Outcome: "dropped"}, t1.Add(time.Hour)); !errors.Is(err, ErrConflict) {
				t.Fatal(err)
			}
			if p, b := projectNow(t, f), archiveNow(t, f); p.Outcome != "shipped" || !p.ClosedAt.Equal(t1) || *b != *a || len(d.endedNames()) != ended {
				t.Fatal("a second close changed something")
			}
		}
	}
}

// A lead whose pane ends while the desk runs on was ended by somebody: it stays ended, and is told once.
func TestALeadWhosePaneEndedStaysEnded(t *testing.T) {
	t.Parallel()
	f, d := openShop(t)
	d.lose()
	watch(f, t0.Add(time.Minute), 30)
	if n := leadAlerts(f, "was ended"); d.starts() != 1 || n != 1 {
		t.Fatalf("%d starts, %d alerts", d.starts(), n)
	}
	s, err := f.RestartLead(context.Background(), "shop", t1)
	f.Settle()
	if err != nil || s.Note != "conversation resumed" {
		t.Fatalf("%+v %v", s, err)
	}
}

// An extension's yes keeps fleetd silent for six hours, not for ever.
func TestAnExtensionsYesDoesNotHideAnEndedLeadForEver(t *testing.T) {
	t.Parallel()
	f, d := openShop(t)
	f.SetAsksOfLead(func(context.Context, string) (bool, bool) { return true, false })
	d.lose()
	watch(f, t0, 1)
	watch(f, t0.Add(leadAskedFor-time.Minute), 1)
	if n := leadAlerts(f, "has no lead"); n != 0 {
		t.Fatalf("%d alerts too early", n)
	}
	watch(f, t0.Add(leadAskedFor), 5)
	if n := leadAlerts(f, "has no lead"); n != 1 || d.starts() != 1 {
		t.Fatalf("%d alerts, %d starts", n, d.starts())
	}
}

// A session by the lead's name that is not known as the lead is told once, and again only after it was known.
func TestASessionNamedLikeTheLeadIsTold(t *testing.T) {
	t.Parallel()
	f, d := openShop(t)
	label := func(l string) {
		d.fakeDesk.mu.Lock()
		defer d.fakeDesk.mu.Unlock()
		d.created[0].Label = l
	}
	label("mine")
	d.set(func() { d.session = "1c2d3e4f-0000-4000-8000-000000000000" }) // as after a /clear
	watch(f, t0.Add(time.Minute), 5)
	if n := leadAlerts(f, "no lead that fleetd knows"); n != 1 || d.starts() != 1 {
		t.Fatalf("%d alerts, %d starts", n, d.starts())
	}
	label("lead shop")
	watch(f, t0.Add(time.Hour), 1)
	if p := projectNow(t, f); p.LeadSession != "1c2d3e4f-0000-4000-8000-000000000000" {
		t.Fatalf("%+v", p)
	}
}

// A close that cannot archive the lead at all, as on a full disk, tells the operator once and ends nothing.
func TestACloseThatCannotArchiveTellsOnce(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	d.set(func() { d.session, d.transcript = sid, doneTranscript })
	dir := filepath.Join(f.cfg.StateDir, "lead-archive")
	if err := os.WriteFile(dir, nil, 0o600); err != nil { // no directory can be made in it
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := f.closeNow(ctx, *projectNow(t, f), t1); err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		f.finishClose(ctx, *projectNow(t, f), t1.Add(time.Duration(i)*time.Minute))
	}
	if n := leadAlerts(f, "could not be archived"); n != 1 || len(d.endedNames()) != 0 {
		t.Fatalf("%d alerts, ended %q", n, d.endedNames())
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	f.finishClose(ctx, *projectNow(t, f), t1.Add(time.Hour))
	if a := archiveNow(t, f); a.Ended.IsZero() || a.LastLine != "Done here." {
		t.Fatalf("%+v", a)
	}
}

// A close right after a /clear keeps the conversation before it: whoever follows the alert loses nothing.
func TestACloseAfterAClearKeepsTheConversationBefore(t *testing.T) {
	t.Parallel()
	const cleared = "1c2d3e4f-0000-4000-8000-000000000000"
	for _, seen := range []bool{false, true} { // whether a pass saw the new session before the close
		f, d, _ := doneShop(t)
		ctx := context.Background()
		d.set(func() { d.session, d.transcripts = sid, map[string]string{sid: doneTranscript, cleared: ""} })
		watch(f, t0, 1)
		d.set(func() { d.session = cleared })
		if seen {
			watch(f, t0.Add(time.Minute), 1)
		}
		if err := f.closeNow(ctx, *projectNow(t, f), t1); err != nil {
			t.Fatal(err)
		}
		f.finishClose(ctx, *projectNow(t, f), t1.Add(time.Minute))
		if a := archiveNow(t, f); !a.Ended.IsZero() || len(d.endedNames()) != 0 || leadAlerts(f, "session "+sid+", is kept instead") != 1 {
			t.Fatalf("seen=%v: %+v", seen, a)
		}
		_ = d.End(ctx, "lead-shop")
		d.set(func() { d.session, d.resumable = sid, true })
		f.finishClose(ctx, *projectNow(t, f), t1.Add(2*time.Minute))
		if a := archiveNow(t, f); a.Ended.IsZero() || a.Session != sid || a.LastLine != "Done here." {
			t.Fatalf("seen=%v: %+v", seen, a)
		}
		s, err := f.ReopenProject(ctx, "shop", t1.Add(time.Hour))
		f.Settle()
		if err != nil || s.Note != "conversation resumed" {
			t.Fatalf("%+v %v", s, err)
		}
	}
}

// A task given after the close looked, while it asks the desk, still refuses it.
func TestWorkGivenDuringACloseRefusesIt(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	var once sync.Once
	d.set(func() {
		d.atList = func() {
			once.Do(func() {
				if err := f.db.OpenTask("T-late", "agent-03", leadName("shop"), t0); err != nil {
					t.Error(err)
				}
			})
		}
	})
	_, err := f.CloseProject(context.Background(), "shop", fleetapi.ProjectClose{Outcome: "dropped"}, t1)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "1 task") || projectNow(t, f).State != ledger.ProjectActive {
		t.Fatal(err)
	}
}

// A lead reopened after a dropped project hears what is still cancelled.
func TestAReopenedLeadHearsWhatStaysCancelled(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	d.set(func() { d.session, d.transcript, d.resumable = sid, doneTranscript, true })
	ctx := context.Background()
	if err := f.db.SetMilestoneState("shop", "m1", ledger.MilestoneActive, t0); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"cart", "checkout"} {
		if err := f.db.UpdatePlanTask("shop", id, ledger.PlanTaskUpdate{State: ptr(ledger.PlanReview)}, t0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.CloseProject(ctx, "shop", fleetapi.ProjectClose{Outcome: "dropped"}, t1); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ReopenProject(ctx, "shop", t1.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	d.fakeDesk.mu.Lock()
	defer d.fakeDesk.mu.Unlock()
	if !strings.Contains(strings.Join(d.told, "\n"), "Still cancelled: milestones m1; plan tasks cart, checkout.") {
		t.Fatalf("%q", d.told)
	}
}

// After an extension's no fleetd asks again for twenty minutes before its own alert; a yes in that time takes the
// question over, and an error or a hang is told at once.
func TestAnExtensionsNoIsAskedAgainBeforeTheAlert(t *testing.T) {
	t.Parallel()
	setup := func(answer func(calls int) (bool, bool)) (*Fleet, *int) {
		f, d := openShop(t)
		calls := new(int)
		f.SetAsksOfLead(func(context.Context, string) (bool, bool) { *calls++; return answer(*calls) })
		d.lose()
		return f, calls
	}
	alerts := func(f *Fleet, want int, when string) {
		t.Helper()
		if n := leadAlerts(f, "has no lead"); n != want {
			t.Fatalf("%s: %d alerts, not %d", when, n, want)
		}
	}

	f, calls := setup(func(int) (bool, bool) { return false, true }) // files nothing, as at night
	watch(f, t0, 20)
	alerts(f, 0, "in the first 20 minutes")
	if *calls != 20 {
		t.Fatalf("asked %d times", *calls)
	}
	watch(f, t0.Add(leadAskAgain), 5)
	alerts(f, 1, "after 20 minutes")

	f, _ = setup(func(n int) (bool, bool) { return n > 15, n <= 15 }) // filed after 15 minutes
	watch(f, t0, 60)
	alerts(f, 0, "with the question filed late")

	f, _ = setup(func(int) (bool, bool) { return false, false })
	watch(f, t0, 1)
	alerts(f, 1, "with an error")

	f, _ = setup(func(n int) (bool, bool) { return false, n == 1 }) // an error while it waits
	watch(f, t0, 1)
	alerts(f, 0, "after a no")
	watch(f, t0.Add(time.Minute), 1)
	alerts(f, 1, "with an error after a no")
}
