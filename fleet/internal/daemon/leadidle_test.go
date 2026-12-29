package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// idleDesk is a desk whose lead has a status, and ended its last turn at a time.
type idleDesk struct {
	*homeDesk
	status string
	shells bool
	ended  time.Time
}

func (d *idleDesk) List(ctx context.Context, n int) (fleetapi.DeskList, error) {
	l, err := d.homeDesk.List(ctx, n)
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range l.Sessions {
		s := &l.Sessions[i]
		s.Label, s.Status, s.Busy = "lead wordcount", d.status, d.status == fleetapi.StatusWorking
		s.Shells = d.shells
		s.Note = &fleetapi.DeskNote{Kind: fleetapi.NoteDone, At: d.ended}
	}
	return l, err
}

func (d *idleDesk) is(status string, ended time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status, d.ended = status, ended
}

// idleFleet is wakeFleet whose lead ended its turn at t0; fleetd gives the plan's tasks itself.
func idleFleet(t *testing.T) (*Fleet, *idleDesk, *outbox, ledger.Project) {
	t.Helper()
	f, hd, out, p := wakeFleet(t)
	f.cfg.Projects.AutoDispatch = ptr(true)
	d := &idleDesk{homeDesk: hd, status: fleetapi.StatusIdle, ended: t0}
	f.SetLeadDesk(d)
	return f, d, out, p
}

func after(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }

// nudges is what the lead is told of what waits, looking every minute from the one to the other.
func nudges(t *testing.T, f *Fleet, d *idleDesk, p ledger.Project, from, to int) (at []int, texts []string) {
	t.Helper()
	count := func() []string {
		var l []string
		for _, s := range d.toldLead() {
			if strings.Contains(s, "your session has been idle for") {
				l = append(l, s)
			}
		}
		return l
	}
	for m := from; m <= to; m++ {
		n := len(count())
		f.nudgeLead(t.Context(), p, after(m))
		for _, s := range count()[n:] {
			at, texts = append(at, m), append(texts, s)
		}
	}
	return at, texts
}

func TestAnIdleLeadIsToldThreeTimesAndThenTheOperatorOnce(t *testing.T) {
	t.Parallel()
	f, d, out, p := idleFleet(t)
	writes(t, f, p.Lead, "", "branch pushed\ndone", after(1))
	wakes(f, after(2))
	at, texts := nudges(t, f, d, p, 2, 60)
	if !slices.Equal(at, []int{12, 42}) { // 10 minutes after the wake-up told it, and 30 later
		t.Fatalf("told at %v: %q", at, texts)
	}
	for _, want := range []string{"task T1 is reported by agent-03", "since ", "fleetctl diff T1", "--queue", "fleetctl followup T1"} {
		if !strings.Contains(texts[0], want) {
			t.Errorf("no %q in %q", want, texts[0])
		}
	}
	if strings.Contains(texts[0], "branch pushed") {
		t.Errorf("an agent's words in %q", texts[0])
	}
	// fleetd restarts in between.
	g, err := New(f.cfg, f.db, f.box, f.push, f.notify)
	if err != nil {
		t.Fatal(err)
	}
	g.SetLeadDesk(d)
	alerts := len(alertsOf(g))
	if at, _ := nudges(t, g, d, p, 61, 191); !slices.Equal(at, []int{162}) || len(alertsOf(g)) != alerts {
		t.Fatalf("after the restart at %v, alerts %q", at, out.alerts)
	}
	if at, _ := nudges(t, g, d, p, 192, 2000); len(at) != 0 {
		t.Errorf("told again at %v", at)
	}
	if a := alertsOf(g)[alerts:]; len(a) != 1 || !strings.Contains(a[0], "wordcount") || !strings.Contains(a[0], "task T1") {
		t.Errorf("the operator was told %q", a)
	}
	// Something new breaks the silence.
	writes(t, g, p.Lead, ledger.KindQuestion, "a or b?", after(2001))
	wakes(g, after(2002))
	at, texts = nudges(t, g, d, p, 2002, 2020)
	if !slices.Equal(at, []int{2012}) || !strings.Contains(texts[0], "a question of agent-03 on task T1") || !strings.Contains(texts[0], "fleetctl answer T1") || strings.Contains(texts[0], "is reported") {
		t.Errorf("told at %v: %q", at, texts)
	}
}

func TestALeadThatWorksOrWaitsIsNotTold(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]func(t *testing.T, f *Fleet, d *idleDesk, p *ledger.Project){
		"works":            func(_ *testing.T, _ *Fleet, d *idleDesk, _ *ledger.Project) { d.is(fleetapi.StatusWorking, t0) },
		"runs a build":     func(_ *testing.T, _ *Fleet, d *idleDesk, _ *ledger.Project) { d.is(fleetapi.StatusBackground, t0) },
		"asks at its desk": func(_ *testing.T, _ *Fleet, d *idleDesk, _ *ledger.Project) { d.is(fleetapi.StatusWaiting, t0) },
		"just ended a turn": func(_ *testing.T, _ *Fleet, d *idleDesk, _ *ledger.Project) {
			d.is(fleetapi.StatusIdle, after(95))
		},
		"paused": func(_ *testing.T, _ *Fleet, _ *idleDesk, p *ledger.Project) { p.State = ledger.ProjectPaused },
		"asked the operator about it": func(t *testing.T, f *Fleet, _ *idleDesk, p *ledger.Project) {
			if err := f.db.AddRelay(ledger.Relay{From: p.Lead, To: ledger.Operator, Task: "T1", Kind: ledger.KindQuestion, Text: "ship?", At: after(3), Delivered: true}); err != nil {
				t.Fatal(err)
			}
		},
		"CI runs": func(t *testing.T, f *Fleet, _ *idleDesk, p *ledger.Project) {
			id, err := f.db.AddMerge(ledger.Merge{Project: p.ID, Task: "T9", Repo: "wordcount", Branch: "b", Base: "main", At: after(3)})
			if err == nil {
				err = f.db.UpdateMerge(id, ledger.MergeUpdate{CIJob: ptr("j1")}, after(3))
			}
			if err != nil {
				t.Fatal(err)
			}
		},
		"queued the branch": func(t *testing.T, f *Fleet, _ *idleDesk, p *ledger.Project) {
			if _, err := f.db.AddMerge(ledger.Merge{Project: p.ID, Task: "T1", Repo: "wordcount", Branch: "b", Base: "main", At: after(3)}); err != nil {
				t.Fatal(err)
			}
		},
		"followed up": func(t *testing.T, f *Fleet, _ *idleDesk, p *ledger.Project) {
			if err := f.db.AddRelay(ledger.Relay{From: p.Lead, To: "agent-03", Task: "T1", Text: "also -race", At: after(3), Delivered: true}); err != nil {
				t.Fatal(err)
			}
		},
		"closed it": func(t *testing.T, f *Fleet, _ *idleDesk, _ *ledger.Project) {
			if err := f.db.CloseTask("T1", after(3), "done", "", ""); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, d, _, p := idleFleet(t)
			writes(t, f, p.Lead, "", "finished", after(1))
			wakes(f, after(2))
			c(t, f, d, &p)
			if at, texts := nudges(t, f, d, p, 3, 100); len(at) != 0 {
				t.Errorf("told at %v: %q", at, texts)
			}
		})
	}
}

func TestWhatALeadDealtWithIsOutAndTheRestKeepsItsRounds(t *testing.T) {
	t.Parallel()
	f, d, _, p := idleFleet(t)
	if err := f.assign("agent-05", "T2", p.Lead, t0); err != nil {
		t.Fatal(err)
	}
	writes(t, f, p.Lead, "", "finished", after(1))
	if err := f.TellKind(t.Context(), "agent-05", p.Lead, "which?", ledger.KindQuestion, after(2)); err != nil {
		t.Fatal(err)
	}
	wakes(f, after(3))
	at, texts := nudges(t, f, d, p, 3, 20)
	if len(at) != 1 || strings.Index(texts[0], "task T1") > strings.Index(texts[0], "task T2") || strings.Count(texts[0], "\n- ") != 2 {
		t.Fatalf("told at %v: %q", at, texts)
	}
	if err := f.db.AddRelay(ledger.Relay{From: p.Lead, To: "agent-05", Task: "T2", Kind: ledger.KindAnswer, Text: "a", At: after(21), Delivered: true}); err != nil {
		t.Fatal(err)
	}
	d.is(fleetapi.StatusIdle, after(21))
	at, texts = nudges(t, f, d, p, 21, 60)
	if !slices.Equal(at, []int{43}) || strings.Contains(texts[0], "T2") {
		t.Errorf("told at %v: %q", at, texts)
	}
}

func TestALeadIsToldOfAReadyPlanTaskOnlyWhileAnAgentIsFree(t *testing.T) {
	t.Parallel()
	f, d, _, p := idleFleet(t)
	f.cfg.Projects.AutoDispatch = ptr(false)
	f.advance(t.Context(), p.ID, t0)
	for _, n := range f.cfg.WorkerNames() {
		set(f, n, func(s *reconcile.State) { s.Phase = reconcile.Working })
	}
	if at, texts := nudges(t, f, d, p, 1, 60); len(at) != 0 {
		t.Fatalf("told at %v with no agent free: %q", at, texts)
	}
	set(f, "agent-05", func(s *reconcile.State) { s.Phase = reconcile.Standby })
	at, texts := nudges(t, f, d, p, 61, 80)
	if !slices.Equal(at, []int{61}) || !strings.Contains(texts[0], "is ready and given to nobody") || !strings.Contains(texts[0], "fleetctl project dispatch wordcount ") {
		t.Errorf("told at %v: %q", at, texts)
	}
	f.cfg.Projects.AutoDispatch = ptr(true)
	if err := f.db.ForgetLeadNudges(p.ID, ""); err != nil {
		t.Fatal(err)
	}
	if at, texts := nudges(t, f, d, p, 200, 220); len(at) != 0 {
		t.Errorf("told at %v of what fleetd gives by itself: %q", at, texts)
	}
}

func TestALeadIsToldOfADoneProjectFleetdDoesNotClose(t *testing.T) {
	t.Parallel()
	f, d, _, p := idleFleet(t)
	if err := f.db.CloseTask("T1", after(1), "done", "", ""); err != nil {
		t.Fatal(err)
	}
	ts, err := f.db.PlanTasks(p.ID, "")
	if err != nil || len(ts) == 0 {
		t.Fatal(ts, err)
	}
	for _, pt := range ts {
		if err := f.db.UpdatePlanTask(p.ID, pt.ID, ledger.PlanTaskUpdate{State: ptr(ledger.PlanMerged)}, after(1)); err != nil {
			t.Fatal(err)
		}
	}
	f.settleMilestones(p.ID, after(1))
	if at, texts := nudges(t, f, d, p, 2, 30); len(at) != 0 {
		t.Fatalf("told at %v of what fleetd closes by itself: %q", at, texts)
	}
	f.cfg.Projects.AutoClose = ptr(false)
	at, texts := nudges(t, f, d, p, 31, 50)
	if !slices.Equal(at, []int{31}) || !strings.Contains(texts[0], "fleetctl project close wordcount --now") {
		t.Errorf("told at %v: %q", at, texts)
	}
}

func TestANudgeThatDoesNotGetThroughIsTriedAgain(t *testing.T) {
	t.Parallel()
	f, d, _, p := idleFleet(t)
	writes(t, f, p.Lead, "", "finished", after(1))
	wakes(f, after(2))
	d.mu.Lock()
	d.refuse = 2
	d.mu.Unlock()
	if at, _ := nudges(t, f, d, p, 2, 30); len(at) != 1 || at[0] <= 12 {
		t.Errorf("told at %v, want once, later than 12", at)
	}
}

// The plans pass is what looks, and a lead gets no reminder of the standing pass beside it.
func TestThePlansPassNudgesAndStandingDoesNot(t *testing.T) {
	t.Parallel()
	f, d, _, p := idleFleet(t)
	writes(t, f, p.Lead, ledger.KindQuestion, "a or b?", after(1))
	wakes(f, after(2))
	f.tickPlans(t.Context(), after(15))
	f.Settle()
	told := strings.Join(d.toldLead(), "\n")
	if strings.Count(told, "your session has been idle for") != 1 {
		t.Fatalf("told %q", told)
	}
	n := len(d.toldLead())
	st := f.State("agent-03")
	s := f.standingOf("agent-03", st, after(500))
	if s == nil {
		t.Fatal("no standing")
	}
	f.remind(t.Context(), "agent-03", s, s.at, time.Hour, after(500))
	if l := d.toldLead(); len(l) != n {
		t.Errorf("reminded too: %q", l[n:])
	}
}

// busyFor has agent-03 in a turn, with no new message, or out of it.
func busyFor(f *Fleet, on bool) {
	set(f, "agent-03", func(s *reconcile.State) {
		if s.Phase = reconcile.Standby; on {
			s.Phase = reconcile.Working
		}
	})
}

// Whatever happens around a report, the lead is told of it 3 times and the operator once, until it does something.
func TestATurnOfTheAgentsOrAnotherWordDoesNotBeginTheRoundsAnew(t *testing.T) {
	t.Parallel()
	for name, around := range map[string]func(t *testing.T, f *Fleet, p ledger.Project, m int){
		"a turn an hour": func(_ *testing.T, f *Fleet, _ ledger.Project, m int) { busyFor(f, m%60 < 5) },
		"another report an hour": func(t *testing.T, f *Fleet, p ledger.Project, m int) {
			if m%60 == 0 {
				writes(t, f, p.Lead, "", "still finished", after(m))
				wakes(f, after(m))
			}
		},
		"a progress note": func(t *testing.T, f *Fleet, p ledger.Project, m int) {
			if m%60 == 0 {
				writes(t, f, p.Lead, ledger.KindProgress, "tidying", after(m))
			}
		},
		"a peer's word": func(t *testing.T, f *Fleet, _ ledger.Project, m int) {
			if m%60 == 0 {
				if err := f.db.AddRelay(ledger.Relay{From: "agent-05", To: "agent-03", Task: "T1", Text: "hi", At: after(m), Delivered: true}); err != nil {
					t.Fatal(err)
				}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, d, _, p := idleFleet(t)
			writes(t, f, p.Lead, "", "finished", after(1))
			wakes(f, after(2))
			var at []int
			alerts := len(alertsOf(f))
			for m := 3; m <= 12*60; m++ {
				around(t, f, p, m)
				l, _ := nudges(t, f, d, p, m, m)
				at = append(at, l...)
			}
			if len(at) != 3 {
				t.Errorf("the lead was told %d times, at %v", len(at), at)
			}
			if l := alertsOf(f)[alerts:]; len(l) != 1 || !strings.Contains(l[0], "task T1") {
				t.Errorf("the operator was told %q", l)
			}
			busyFor(f, false)
			// A follow-up is an act: the report after it is another thing.
			if err := f.db.AddRelay(ledger.Relay{From: p.Lead, To: "agent-03", Task: "T1", Text: "more", At: after(800), Delivered: true}); err != nil {
				t.Fatal(err)
			}
			writes(t, f, p.Lead, "", "more is done", after(801))
			wakes(f, after(802))
			if at, _ := nudges(t, f, d, p, 802, 830); len(at) != 1 {
				t.Errorf("after a follow-up and a new report told at %v", at)
			}
		})
	}
}

func TestAFailedMergeQueuedAgainIsAnAct(t *testing.T) {
	t.Parallel()
	f, _, _, p := idleFleet(t)
	n := ledger.LeadNudge{Told: 4, At: t0}
	if err := f.db.SetLeadNudges(p.ID, map[string]ledger.LeadNudge{"report:T1:1:1": n, "report:T10:1:1": n}); err != nil {
		t.Fatal(err)
	}
	id, err := f.db.AddMerge(ledger.Merge{Project: p.ID, Task: "T1", Repo: "wordcount", Branch: "b", Base: "main", At: t0})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.requeue(t.Context(), &p, &ledger.Merge{ID: id, Project: p.ID, Task: "T1", State: ledger.MergeFailed, Review: ledger.GatePassed, CI: ledger.GatePassed}, t0); err != nil {
		t.Fatal(err)
	}
	if l, err := f.db.LeadNudges(p.ID); err != nil || len(l) != 1 || l["report:T10:1:1"].Told != 4 {
		t.Errorf("%v, %v", l, err)
	}
}

// A lead that left a command running waits for it, for 2 hours at most.
func TestALeadWhoseCommandRunsWaitsTwoHoursAtMost(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]string{"a shell": fleetapi.StatusIdle, "a turn's work": fleetapi.StatusBackground} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, d, _, p := idleFleet(t)
			writes(t, f, p.Lead, "", "finished", after(1))
			wakes(f, after(2))
			d.is(status, t0)
			d.shells = status == fleetapi.StatusIdle
			at, texts := nudges(t, f, d, p, 3, 160)
			if !slices.Equal(at, []int{120, 150}) {
				t.Fatalf("told at %v, want at 120 and 150", at)
			}
			if !strings.Contains(texts[0], "Your background command still runs since your turn ended at 8 Oct 12:00 UTC") || strings.Contains(texts[1], "background command") {
				t.Errorf("want its command named once: %q", texts)
			}
		})
	}
	f, d, _, p := idleFleet(t)
	writes(t, f, p.Lead, "", "finished", after(1))
	wakes(f, after(2))
	d.shells = true
	at, _ := nudges(t, f, d, p, 3, 60)
	d.shells = false
	if l, _ := nudges(t, f, d, p, 61, 70); len(at) != 0 || !slices.Equal(l, []int{61}) {
		t.Errorf("told at %v while it ran and at %v after it", at, l)
	}
}

// The next task of the same agent is no act on the one before.
func TestTheNextTaskIsNoActOnTheOneBefore(t *testing.T) {
	t.Parallel()
	f, _, _, p := idleFleet(t)
	writes(t, f, p.Lead, "", "finished", after(1))
	for _, task := range []string{"T2", ""} {
		if err := f.db.AddRelay(ledger.Relay{From: p.Lead, To: "agent-03", Task: task, Text: "next", At: after(30), Delivered: true}); err != nil {
			t.Fatal(err)
		}
		if err := f.db.CloseTask("T1", after(20), "done", "", ""); err != nil {
			t.Fatal(err)
		}
		tk, err := f.db.Task("T1")
		if err != nil {
			t.Fatal(err)
		}
		if i, err := f.taskForLead(p, tk, nil, after(60)); err != nil || i == nil || i.key != "report:T1:"+strings.Split(i.key, ":")[2]+":0" {
			t.Errorf("after a word about %q: %+v, %v", task, i, err)
		}
	}
}

// A question of the lead to a person counts for 4 waking hours, and for what waits for the answer.
func TestAnOldQuestionToAPersonDoesNotSilenceTheRest(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		task  string // the question's
		asked int
		want  []int
	}{
		"about this task":             {"T1", 3, []int{243, 273}}, // 4 hours later
		"about another task":          {"T2", 3, []int{12, 42, 162}},
		"about nothing in particular": {"", 3, []int{12, 42, 162}}, // it holds up nothing but itself
		"from before the report":      {"", 0, []int{12, 42, 162}},
		"about this task, 3 days old": {"T1", -3 * 24 * 60, []int{12, 42, 162}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, d, _, p := idleFleet(t)
			if err := f.db.AddRelay(ledger.Relay{From: p.Lead, To: ledger.Operator, Task: c.task, Kind: ledger.KindQuestion, Text: "ship?", At: after(c.asked), Delivered: true}); err != nil {
				t.Fatal(err)
			}
			writes(t, f, p.Lead, "", "finished", after(1))
			wakes(f, after(2))
			if at, texts := nudges(t, f, d, p, 2, 300); !slices.Equal(at, c.want) {
				t.Errorf("told at %v, want %v: %q", at, c.want, texts)
			}
		})
	}
}

// The lead is told at any hour, a person from 8 in the morning.
func TestTheOperatorHearsOfAnIdleLeadInTheMorning(t *testing.T) {
	t.Parallel()
	f, d, _, p := idleFleet(t)
	writes(t, f, p.Lead, "", "finished", after(7*60))
	wakes(f, after(7*60+1))
	alerts := len(alertsOf(f))
	if at, _ := nudges(t, f, d, p, 7*60+1, 20*60-1); len(at) != 3 { // from 19:00 to 7:59
		t.Errorf("the lead was told at %v", at)
	}
	if l := alertsOf(f)[alerts:]; len(l) != 0 {
		t.Fatalf("a person was told at night: %q", l)
	}
	nudges(t, f, d, p, 20*60, 21*60)
	if l := alertsOf(f)[alerts:]; len(l) != 1 || !strings.Contains(l[0], "task T1") {
		t.Errorf("in the morning told %q", l)
	}
}

func TestATaskOutsideThePlanIsOutOnceTheLeadReadItBack(t *testing.T) {
	t.Parallel()
	f, d, _, p := idleFleet(t)
	writes(t, f, p.Lead, "", "finished", after(1))
	wakes(f, after(2))
	if at, texts := nudges(t, f, d, p, 2, 20); len(at) != 1 || !strings.Contains(texts[0], "fleetctl result T1") {
		t.Fatalf("told at %v: %q", at, texts)
	}
	r, err := f.Result("T1")
	if err != nil {
		t.Fatal(err)
	}
	f.LeadRead(p.ID, "T1", r.Reports)
	if at, texts := nudges(t, f, d, p, 21, 400); len(at) != 0 {
		t.Errorf("told at %v: %q", at, texts)
	}
}

// remind_leads is the switch, not close_reported_after.
func TestTheReminderHasItsOwnSwitch(t *testing.T) {
	t.Parallel()
	f, d, _, p := idleFleet(t)
	var never config.OffDuration
	f.cfg.Tasks.CloseReportedAfter = &never
	writes(t, f, p.Lead, "", "finished", after(1))
	wakes(f, after(2))
	if at, _ := nudges(t, f, d, p, 2, 20); len(at) != 1 {
		t.Errorf("told at %v with closing off", at)
	}
	f.cfg.Tasks.RemindLeads = ptr(false)
	if at, _ := nudges(t, f, d, p, 21, 100); len(at) != 0 {
		t.Errorf("told at %v though switched off", at)
	}
}

// The one notice to the operator is kept until it is out, and the lead is not told again meanwhile.
func TestTheNoticeOfAnIdleLeadIsKeptUntilItIsOut(t *testing.T) {
	t.Parallel()
	f, d, _, p := idleFleet(t)
	writes(t, f, p.Lead, "", "finished", after(1))
	wakes(f, after(2))
	tries := 0
	out := &deafNotify{outbox: &outbox{}, down: true, during: func() { tries++ }}
	f.notify = out
	if at, _ := nudges(t, f, d, p, 2, 211); len(at) != 3 { // the operator is due at 192
		t.Fatalf("the lead was told at %v", at)
	}
	if tries != 3 || len(out.alerts) != 0 {
		t.Fatalf("%d tries by 211, want 3 in 15 minutes and then a pause; told %q", tries, out.alerts)
	}
	g, err := New(f.cfg, f.db, f.box, f.push, out)
	if err != nil {
		t.Fatal(err)
	}
	g.SetLeadDesk(d)
	out.down = false
	if at, _ := nudges(t, g, d, p, 212, 400); len(at) != 0 {
		t.Errorf("the lead was told again at %v", at)
	}
	if len(out.alerts) != 1 || !strings.Contains(out.alerts[0], "task T1") {
		t.Errorf("told %q", out.alerts)
	}
}
