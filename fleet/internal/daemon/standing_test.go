package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/observe"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

const finalReport = "branch: fleet/agent-03/cart @ abc1234, pushed\ndid: cart.go — the cart\ntests: `go test ./...` → ok\nundone: none\nneeds: none\ndone"

// given is a fleet where giver gave agent-03 the task T1 at t0.
func given(t *testing.T, giver string) (*Fleet, map[string]*box) {
	t.Helper()
	f, boxes, _ := newFleet(t)
	boxes["agent-03"].transcript["s-agent-03"] = `{"type":"user"}` + "\n"
	f.Tick(context.Background(), t0)
	if err := f.Assign(context.Background(), "agent-03", "T1", giver, "build the cart", t0); err != nil {
		t.Fatal(err)
	}
	return f, boxes
}

func says(t *testing.T, f *Fleet, to, text, kind string, at time.Time) {
	t.Helper()
	if err := f.TellKind(context.Background(), "agent-03", to, text, kind, at); err != nil {
		t.Fatal(err)
	}
}

func tick(f *Fleet, after time.Duration) time.Time {
	now := t0.Add(after)
	f.Tick(context.Background(), now)
	return now
}

func rowOf(f *Fleet, name string, now time.Time) Row {
	for _, r := range f.Status(now) {
		if r.Agent == name {
			return r
		}
	}
	return Row{}
}

func taskOpen(t *testing.T, f *Fleet, id string) bool {
	t.Helper()
	k, err := f.db.Task(id)
	if err != nil {
		t.Fatal(err)
	}
	return k.Closed.IsZero()
}

func TestAReportSaysWhetherItIsDone(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]struct{ needs, done bool }{
		finalReport:                               {false, true},
		"**needs:** none\n**done**":               {false, true},
		"- needs: nothing.\n- done.":              {false, true},
		"all merged\n\ndone":                      {false, true},
		finalReport + "\n\n[fleetd] main in x is": {false, true},
		"needs: the key of the build host\ndone":  {true, false},
		"needs: none\nneeds: a decision\ndone":    {true, false},
		"needs: none, but look at b.go\ndone":     {false, false},
		"needs:\ndone":                            {false, false},
		"blocked. on: the schema":                 {true, false},
		"needs-confirm. op: rm -rf build\ndone":   {true, false},
		"the branch is pushed, tests pass":        {false, false},
		"needs: none\nshall I merge it?":          {false, false},
		"I am not done":                           {false, false},
		"":                                        {false, false},
	} {
		if needs, done := readReport(text); needs != want.needs || done != want.done {
			t.Errorf("%q: needs %v done %v, want %+v", text, needs, done, want)
		}
	}
}

func TestAnIdleAgentsTaskSaysWhatItWaitsFor(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		do   func(t *testing.T, f *Fleet)
		why  string
		text string
		at   time.Duration
	}{
		"a question": {func(t *testing.T, f *Fleet) {
			says(t, f, "operator", "a or b?", ledger.KindQuestion, t0.Add(time.Minute))
		}, "asks", "asks you", time.Minute},
		"a report with needs": {func(t *testing.T, f *Fleet) { says(t, f, "operator", "needs: a key\ndone", "", t0.Add(time.Minute)) }, "asks", "asks you", time.Minute},
		"a final report":      {func(t *testing.T, f *Fleet) { says(t, f, "operator", finalReport, "", t0.Add(time.Minute)) }, "reported", "done, report not closed yet", time.Minute},
		"a report in doubt":   {func(t *testing.T, f *Fleet) { says(t, f, "operator", "pushed it", "", t0.Add(time.Minute)) }, "reported", "reported, but does not say it is done", time.Minute},
		"no word":             {func(*testing.T, *Fleet) {}, "silent", "stopped without a report", 0},
		"only progress": {func(t *testing.T, f *Fleet) {
			says(t, f, "operator", "halfway", ledger.KindProgress, t0.Add(time.Minute))
		}, "silent", "stopped without a report", time.Minute},
		"a follow-up after the report": {func(t *testing.T, f *Fleet) {
			says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
			if err := f.Followup(context.Background(), "T1", "operator", "one more", t0.Add(2*time.Minute)); err != nil {
				t.Fatal(err)
			}
		}, "silent", "stopped without a report", 2 * time.Minute},
		"a word from the orchestrator after the report": {func(t *testing.T, f *Fleet) {
			says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
			if err := f.Tell(context.Background(), "karmax", "agent-03", "look at b.go too", t0.Add(2*time.Minute)); err != nil {
				t.Fatal(err)
			}
		}, "silent", "stopped without a report", 2 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := given(t, "operator")
			c.do(t, f)
			now := tick(f, 20*time.Minute)
			r := rowOf(f, "agent-03", now)
			if r.State != "waiting" || r.Task != "T1" { // what an old client reads
				t.Fatalf("state %q task %q", r.State, r.Task)
			}
			if r.Waits == nil || r.Waits.Why != c.why || r.Waits.Text != c.text || !r.Waits.Since.Equal(t0.Add(c.at)) {
				t.Fatalf("waits = %+v", r.Waits)
			}
		})
	}
}

func TestAnAgentJustGivenWorkIsNotSilent(t *testing.T) {
	t.Parallel()
	f, _ := given(t, "operator")
	if r := rowOf(f, "agent-03", t0.Add(time.Minute)); r.State != "waiting" || r.Waits != nil {
		t.Fatalf("row = %+v", r)
	}
	if r := rowOf(f, "agent-05", t0); r.Waits != nil {
		t.Fatalf("a free agent waits: %+v", r.Waits)
	}
}

func TestAReportedTaskIsClosedAfterItsTimeWithOneLineAndNoTurn(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "review-1")
	says(t, f, "review-1", finalReport, "", t0.Add(time.Minute))
	before := len(boxes["karmax"].snapshotCalls())
	now := tick(f, 60*time.Minute)
	if !taskOpen(t, f, "T1") {
		t.Fatal("closed before its time")
	}
	if w := rowOf(f, "agent-03", now).Waits; w == nil || !w.Closes.Equal(t0.Add(61*time.Minute)) {
		t.Fatalf("waits = %+v", w)
	}
	now = tick(f, 61*time.Minute)
	k, _ := f.db.Task("T1")
	if k.Closed.IsZero() || k.Outcome != "done" || !k.AutoClosed {
		t.Fatalf("task = %+v", k)
	}
	if r := rowOf(f, "agent-03", now); r.State != "standby" || r.Task != "" || r.Waits != nil {
		t.Fatalf("row = %+v", r)
	}
	tick(f, 62*time.Minute)
	tick(f, 63*time.Minute)
	th, _ := f.db.TaskThread("T1")
	if len(th) != 3 || th[2].From != "fleetd" || th[2].To != "review-1" || strings.Contains(th[2].Text, "\n") || !strings.Contains(th[2].Text, "fleetctl followup T1") {
		t.Fatalf("thread = %+v", th)
	}
	if got := boxes["karmax"].snapshotCalls(); len(got) != before {
		t.Fatalf("the orchestrator was woken: %q", got)
	}
	if rs, _ := f.db.TaskReports("T1", 0); len(rs) != 1 || rs[0].Text != finalReport {
		t.Fatalf("reports = %+v", rs)
	}
}

func TestZeroClosesAndRemindsNothing(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "karmax")
	var zero config.OffDuration
	f.cfg.Tasks.CloseReportedAfter = &zero
	says(t, f, "karmax", finalReport, "", t0.Add(time.Minute))
	n := len(boxes["karmax"].snapshotCalls())
	now := tick(f, 90*time.Minute)
	if w := rowOf(f, "agent-03", now).Waits; !taskOpen(t, f, "T1") || w == nil || w.Why != "reported" || !w.Closes.IsZero() {
		t.Fatalf("waits = %+v", w)
	}
	if got := boxes["karmax"].snapshotCalls(); len(got) != n {
		t.Fatalf("told: %q", got)
	}
}

func TestATaskWithWorkLeftIsNotClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, c := range map[string]struct {
		do   func(t *testing.T, f *Fleet, b *box)
		open string // what the row says of it
	}{
		"a report in doubt": {func(t *testing.T, f *Fleet, _ *box) { says(t, f, "operator", "pushed it", "", t0.Add(2*time.Minute)) }, ""},
		"a turn going on": {func(_ *testing.T, _ *Fleet, b *box) {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.obs.Sessions = []observe.Agent{{PID: 7, Kind: "interactive", Name: "agent-03", SessionID: "s-agent-03", Status: "busy"}}
		}, ""},
		"a job": {func(t *testing.T, f *Fleet, _ *box) {
			if err := f.db.AddJob(ledger.Job{ID: "j1", Task: "T1", Agent: "agent-03", Kind: ledger.JobBuild, Cmd: "make", State: ledger.JobRunning, Queued: t0}); err != nil {
				t.Fatal(err)
			}
		}, "job j1"},
		"a merge": {func(t *testing.T, f *Fleet, _ *box) {
			if _, err := f.db.AddMerge(ledger.Merge{Project: "shop", Task: "T1", Repo: "shop", Branch: "b", Base: "main", At: t0}); err != nil {
				t.Fatal(err)
			}
		}, "merge 1"},
		"a peer's question": {func(t *testing.T, f *Fleet, _ *box) {
			if _, err := f.SendThread(ctx, fleetapi.ThreadSend{From: "agent-05", To: "agent-03", Text: "which port?", Kind: ledger.KindQuestion}, t0.Add(2*time.Minute)); err != nil {
				t.Fatal(err)
			}
		}, "agent-05 asked"},
		"work that did not come back": {func(_ *testing.T, f *Fleet, _ *box) {
			f.links.mu.Lock()
			defer f.links.mu.Unlock()
			w := &backWant{worker: "agent-03", task: "T1"}
			w.add("shop", "fleet/agent-03/cart")
			if f.links.backs == nil {
				f.links.backs = map[string]*backWant{}
			}
			f.links.backs["agent-03 T1"] = w
		}, "not in canonical"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, boxes := given(t, "operator")
			says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
			c.do(t, f, boxes["agent-03"])
			tick(f, 90*time.Minute)
			now := tick(f, 95*time.Minute)
			if !taskOpen(t, f, "T1") {
				t.Fatal("closed")
			}
			if w := rowOf(f, "agent-03", now).Waits; c.open != "" && (w == nil || !strings.Contains(w.Open, c.open) || !w.Closes.IsZero()) {
				t.Fatalf("waits = %+v", w)
			}
		})
	}
}

func TestAPeersWordOnlyStartsTheTimeAgain(t *testing.T) {
	t.Parallel()
	f, _ := given(t, "operator")
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	if err := f.Tell(context.Background(), "agent-05", "agent-03", "thanks for the port", t0.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if tick(f, 80*time.Minute); !taskOpen(t, f, "T1") {
		t.Fatal("closed an hour after the report, not after the word")
	}
	if tick(f, 90*time.Minute); taskOpen(t, f, "T1") {
		t.Fatal("still open")
	}
}

func TestAMessageJustBeforeTheTimeKeepsTheTaskOpen(t *testing.T) {
	t.Parallel()
	f, _ := given(t, "operator")
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	if err := f.Followup(context.Background(), "T1", "operator", "one more", t0.Add(60*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if tick(f, 61*time.Minute); !taskOpen(t, f, "T1") {
		t.Fatal("closed under a follow-up")
	}
}

func TestWhatComesInWhileATaskIsClosingKeepsItOpen(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]func(t *testing.T, f *Fleet){
		"a report": func(t *testing.T, f *Fleet) { says(t, f, "operator", "wait: a test fails", "", t0.Add(61*time.Minute)) },
		"a question": func(t *testing.T, f *Fleet) {
			says(t, f, "operator", "a or b?", ledger.KindQuestion, t0.Add(61*time.Minute))
		},
		"a message": func(t *testing.T, f *Fleet) {
			_ = f.Tell(context.Background(), "karmax", "agent-03", "and b.go", t0.Add(61*time.Minute))
		},
		"a follow-up on its way": func(_ *testing.T, f *Fleet) { f.followStart("T1") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := given(t, "operator")
			says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
			ran := false
			f.beforeStandingClose = func() {
				if !ran {
					ran = true
					in(t, f)
				}
			}
			tick(f, 61*time.Minute)
			if !ran || !taskOpen(t, f, "T1") {
				t.Fatalf("looked %v, open %v", ran, taskOpen(t, f, "T1"))
			}
			if th, _ := f.db.TaskThread("T1"); strings.Contains(th[len(th)-1].Text, "closed by itself") {
				t.Fatalf("thread = %+v", th)
			}
		})
	}
}

// again is a new fleetd on the same ledger.
func again(t *testing.T, f *Fleet, boxes map[string]*box) *Fleet {
	t.Helper()
	g, err := New(f.cfg, f.db, func(n string) Box { return boxes[n] }, &outbox{}, &outbox{})
	if err != nil {
		t.Fatal(err)
	}
	g.relayBackoff, g.soonEvery = f.relayBackoff, 0
	t.Cleanup(g.Shutdown)
	return g
}

func TestARestartClosesNeitherEarlyNorTwice(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "operator")
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	tick(f, 10*time.Minute)
	// An old report under a fleetd that has just started: its hour is from now.
	f = again(t, f, boxes)
	for _, m := range []time.Duration{300, 330, 359} {
		if tick(f, m*time.Minute); !taskOpen(t, f, "T1") {
			t.Fatalf("closed %d minutes in", m)
		}
	}
	if tick(f, 360*time.Minute); taskOpen(t, f, "T1") {
		t.Fatal("still open an hour after the start")
	}
	k, _ := f.db.Task("T1")
	f = again(t, f, boxes)
	tick(f, 500*time.Minute)
	tick(f, 600*time.Minute)
	if l, _ := f.db.Task("T1"); !l.Closed.Equal(k.Closed) {
		t.Fatalf("closed twice: %v, %v", k.Closed, l.Closed)
	}
	if th, _ := f.db.TaskThread("T1"); len(th) != 3 {
		t.Fatalf("thread = %+v", th)
	}
}

func TestAFollowupOpensATaskClosedByItselfInItsSession(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "operator")
	b := boxes["agent-03"]
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	tick(f, 61*time.Minute)
	tick(f, 62*time.Minute) // rotated: the session is in the archive
	b.mu.Lock()
	b.obs.Sessions[0].SessionID = "s-fresh"
	b.mu.Unlock()
	b.transcript["s-fresh"] = "{}\n"
	tick(f, 63*time.Minute)
	if st := f.State("agent-03"); st.SessionID != "s-fresh" || st.Task != "" {
		t.Fatalf("state = %+v", st)
	}
	if err := f.Followup(context.Background(), "T1", "operator", "one more test", t0.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	k, _ := f.db.Task("T1")
	if !k.Closed.IsZero() || k.Outcome != "" || k.AutoClosed || k.Agent != "agent-03" || !k.Assigned.Equal(t0) || k.Assigner != "operator" {
		t.Fatalf("task = %+v", k)
	}
	if st := f.State("agent-03"); st.Task != "T1" || st.SessionID != "s-agent-03" || st.Done {
		t.Fatalf("state = %+v", st)
	}
	calls := strings.Join(b.snapshotCalls(), "\n")
	i, j := strings.Index(calls, "restart s-agent-03"), strings.LastIndex(calls, "Task T1 follow-up from operator. one more test")
	if i < 0 || j < i {
		t.Fatalf("calls:\n%s", calls)
	}
	if rs, _ := f.db.TaskReports("T1", 0); len(rs) != 1 {
		t.Fatalf("reports = %+v", rs)
	}
	// And it closes by itself again, in its turn.
	b.mu.Lock()
	b.obs.Sessions[0].SessionID = "s-agent-03"
	b.mu.Unlock()
	tick(f, 181*time.Minute)
	says(t, f, "operator", finalReport, "", t0.Add(182*time.Minute))
	if tick(f, 250*time.Minute); taskOpen(t, f, "T1") {
		t.Fatal("not closed after its second report")
	}
}

func TestAFollowupBeforeTheSessionIsArchivedGoesOnInPlace(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "operator")
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	tick(f, 61*time.Minute)
	if err := f.Followup(context.Background(), "T1", "operator", "one more", t0.Add(61*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if st := f.State("agent-03"); !taskOpen(t, f, "T1") || st.Done || st.Task != "T1" {
		t.Fatalf("state = %+v", st)
	}
	tick(f, 62*time.Minute)
	if c := strings.Join(boxes["agent-03"].snapshotCalls(), "\n"); strings.Contains(c, "fresh") {
		t.Fatalf("rotated away: %s", c)
	}
}

func TestAFollowupWithNoFreeSlotSaysWhatToDo(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "operator")
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	tick(f, 61*time.Minute)
	tick(f, 62*time.Minute)
	b := boxes["agent-03"]
	b.mu.Lock()
	b.obs.Sessions[0].SessionID = "s-fresh"
	b.mu.Unlock()
	tick(f, 63*time.Minute)
	if err := f.Assign(context.Background(), "agent-03", "T2", "operator", "other work", t0.Add(64*time.Minute)); err != nil {
		t.Fatal(err)
	}
	err := f.Followup(context.Background(), "T1", "operator", "one more", t0.Add(65*time.Minute))
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "no free slot") || !strings.Contains(err.Error(), "holds open task T2") || !strings.Contains(err.Error(), "fleetctl run") {
		t.Fatalf("err = %v", err)
	}
	if taskOpen(t, f, "T1") || !taskOpen(t, f, "T2") || f.State("agent-03").Task != "T2" {
		t.Fatal("the other work was disturbed")
	}
	// done by hand, late and by habit, only touches the record.
	if err := f.Done("", "T1", "done", "fleet/agent-03/cart", "", t0.Add(66*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if st := f.State("agent-03"); st.Done || st.Task != "T2" || !taskOpen(t, f, "T2") {
		t.Fatalf("done of a closed task ended the next one: %+v", st)
	}
	if k, _ := f.db.Task("T1"); k.Branch != "fleet/agent-03/cart" {
		t.Fatalf("task = %+v", k)
	}
}

func TestATaskThatCannotBeResumedStaysClosed(t *testing.T) {
	t.Parallel()
	f, _ := given(t, "operator")
	says(t, f, "operator", finalReport, "", t0.Add(time.Minute))
	tick(f, 61*time.Minute)
	set(f, "agent-03", func(s *reconcile.State) { s.Task, s.Done, s.SessionID = "", false, "s-fresh" })
	err := f.Followup(context.Background(), "T1", "operator", "one more", t0.Add(65*time.Minute))
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "its session was not kept") {
		t.Fatalf("err = %v", err)
	}
	k, _ := f.db.Task("T1")
	if k.Closed.IsZero() || !k.AutoClosed {
		t.Fatalf("task = %+v", k)
	}
}

func TestAMembersTaskClosesAndOpensAsTheirs(t *testing.T) {
	t.Parallel()
	const ram = "ram@example.com/review"
	f, _ := given(t, ram)
	if err := f.db.SetTaskGiven("T1", "dev-1"); err != nil {
		t.Fatal(err)
	}
	says(t, f, ram, finalReport, "", t0.Add(time.Minute))
	tick(f, 61*time.Minute)
	in, _ := f.InboxOf(ram, 0)
	if taskOpen(t, f, "T1") || len(in) != 2 || in[1].From != "fleetd" {
		t.Fatalf("open %v, inbox %+v", taskOpen(t, f, "T1"), in)
	}
	if err := f.Followup(context.Background(), "T1", ram, "one more", t0.Add(62*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if k, _ := f.db.Task("T1"); !k.Closed.IsZero() || k.Assigner != ram || k.Given != "dev-1" || k.AdminWork {
		t.Fatalf("task = %+v", k)
	}
}

// turnDesk is a desk whose lead last ended a turn at a time.
type turnDesk struct {
	fakeDesk
	turn time.Time
	busy bool
}

func (d *turnDesk) List(context.Context, int) (fleetapi.DeskList, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := fleetapi.DeskSession{Name: "lead-shop", Running: true, Busy: d.busy}
	if !d.turn.IsZero() {
		s.Note = &fleetapi.DeskNote{Kind: fleetapi.NoteDone, At: d.turn}
	}
	return fleetapi.DeskList{Sessions: []fleetapi.DeskSession{s}}, nil
}

func (d *turnDesk) set(turn time.Time, busy bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.turn, d.busy = turn, busy
}

func TestALeadsTaskClosesOnlyOnceTheLeadDealtWithIt(t *testing.T) {
	t.Parallel()
	for name, turn := range map[string]func(t *testing.T, f *Fleet, d *turnDesk){
		"it read it back": func(t *testing.T, f *Fleet, _ *turnDesk) {
			r, err := f.Result("T1")
			if err != nil {
				t.Fatal(err)
			}
			f.LeadRead("shop", "T1", r.Reports)
		},
		"it had the branch merged": func(t *testing.T, f *Fleet, _ *turnDesk) {
			id, err := f.db.AddMerge(ledger.Merge{Project: "shop", Task: "T1", Repo: "shop", Branch: "b", Base: "main", At: t0.Add(70 * time.Minute)})
			if err == nil {
				at := t0.Add(71 * time.Minute)
				err = f.db.UpdateMerge(id, ledger.MergeUpdate{State: ptr(ledger.MergeMerged), Merged: &at}, at)
			}
			if err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _ := given(t, "lead-shop")
			d := &turnDesk{turn: t0} // its last turn ended before the report
			f.SetLeadDesk(d)
			says(t, f, "lead-shop", finalReport, "", t0.Add(time.Minute))
			now := tick(f, 90*time.Minute)
			if w := rowOf(f, "agent-03", now).Waits; !taskOpen(t, f, "T1") || w == nil || !strings.Contains(w.Open, "neither read the report") {
				t.Fatalf("waits = %+v", w)
			}
			// A turn, a word to somebody and a wait that handed the report over are no act on it.
			d.set(t0.Add(80*time.Minute), false)
			if err := f.Tell(context.Background(), "lead-shop", "agent-05", "go on", t0.Add(80*time.Minute)); err != nil {
				t.Fatal(err)
			}
			if err := f.db.SetCursor("T1", "lead-shop", 1000); err != nil {
				t.Fatal(err)
			}
			if tick(f, 91*time.Minute); !taskOpen(t, f, "T1") {
				t.Fatal("closed unread")
			}
			turn(t, f, d)
			if tick(f, 92*time.Minute); taskOpen(t, f, "T1") {
				t.Fatal("still open after the lead dealt with it")
			}
		})
	}
}

func remindersIn(calls []string) (n int) {
	for _, c := range calls {
		if strings.Contains(c, "for an answer from") {
			n++
		}
	}
	return n
}

func TestOneWhoAsksIsRemindedOfOnceEach(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ text, kind string }{
		"a report with needs": {"needs: the key\ndone", ""},
		"a question":          {"a or b?", ledger.KindQuestion},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, boxes := given(t, "agent-05")
			says(t, f, "agent-05", c.text, c.kind, t0.Add(time.Minute))
			giver := func() int { return remindersIn(boxes["agent-05"].snapshotCalls()) }
			orch := func() int { return remindersIn(boxes["karmax"].snapshotCalls()) }
			if tick(f, 60*time.Minute); giver() != 0 || orch() != 0 {
				t.Fatal("reminded early")
			}
			tick(f, 61*time.Minute)
			if tick(f, 90*time.Minute); giver() != 1 || orch() != 0 {
				t.Fatalf("giver %d, orchestrator %d", giver(), orch())
			}
			f = again(t, f, boxes)
			for m := time.Duration(121); m < 1400; m += 60 {
				tick(f, m*time.Minute)
			}
			want := 1
			if c.kind == ledger.KindQuestion {
				want = 0 // it was told of the question itself (escalate)
			}
			if giver() != 1 || orch() != want {
				t.Fatalf("giver %d, orchestrator %d", giver(), orch())
			}
			if r := rowOf(f, "agent-03", t0.Add(1400*time.Minute)); !taskOpen(t, f, "T1") || r.Waits == nil || r.Waits.Why != "asks" || r.Waits.Of != "agent-05" {
				t.Fatalf("row = %+v", r)
			}
		})
	}
}

func TestAnAnsweredQuestionIsNotRemindedOf(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "karmax")
	says(t, f, "karmax", "a or b?", ledger.KindQuestion, t0.Add(time.Minute))
	if err := f.Followup(context.Background(), "T1", "karmax", "a", t0.Add(50*time.Minute)); err != nil {
		t.Fatal(err)
	}
	tick(f, 100*time.Minute)
	if tick(f, 200*time.Minute); remindersIn(boxes["karmax"].snapshotCalls()) != 0 {
		t.Fatal("reminded of an answered question")
	}
}

func TestAGuestsQuestionStaysWithTheGuest(t *testing.T) {
	t.Parallel()
	const ram = "ram@example.com"
	f, boxes := given(t, ram)
	says(t, f, ram, "needs: the key\ndone", "", t0.Add(time.Minute))
	tick(f, 61*time.Minute)
	tick(f, 121*time.Minute)
	tick(f, 181*time.Minute)
	in, _ := f.InboxOf(ram, 0)
	if len(in) != 2 || remindersIn([]string{in[1].Text}) != 1 {
		t.Fatalf("inbox = %+v", in)
	}
	if remindersIn(boxes["karmax"].snapshotCalls()) != 0 {
		t.Fatal("the orchestrator heard of a guest's question")
	}
}

func TestAFollowupOnAnotherSlotKeepsTheReports(t *testing.T) {
	t.Parallel()
	db := openLedger(t, filepath.Join(t.TempDir(), "fleet.db"))
	if err := db.OpenTask("T1", "agent-03:2", "agent-05", t0); err != nil {
		t.Fatal(err)
	}
	for _, r := range []ledger.Relay{{From: "agent-05", To: "agent-03", Text: "brief"}, {From: "agent-03", To: "agent-05", Text: "one"},
		{From: "agent-05", To: "agent-03:2", Text: "more"}, {From: "agent-03:2", To: "agent-05", Text: "two"}} {
		r.Task, r.At, r.Delivered = "T1", t0, true
		if err := db.AddRelay(r); err != nil {
			t.Fatal(err)
		}
	}
	if rs, err := db.TaskReports("T1", 0); err != nil || len(rs) != 2 || rs[0].Text != "one" {
		t.Fatalf("reports = %+v, %v", rs, err)
	}
}

func TestALateEscalationIsTheOrchestratorsOnlyWord(t *testing.T) {
	t.Parallel()
	f, boxes := given(t, "review-1")
	f.cfg.Thresholds.QuestionEscalate = 5 * time.Hour
	says(t, f, "review-1", "a or b?", ledger.KindQuestion, t0.Add(time.Minute))
	about := func() (n int) {
		for _, c := range boxes["karmax"].snapshotCalls() {
			if strings.Contains(c, "a or b?") {
				n++
			}
		}
		return n
	}
	for m := time.Duration(61); m < 290; m += 30 {
		tick(f, m*time.Minute)
	}
	if about() != 0 {
		t.Fatalf("told %d times before the escalation", about())
	}
	tick(f, 302*time.Minute)
	if tick(f, 500*time.Minute); about() != 1 {
		t.Fatalf("told %d times", about())
	}
	if in, _ := f.InboxOf("review-1", 0); len(in) != 3 { // the question, the reminder, and the question once more
		t.Fatalf("inbox = %+v", in)
	}
}
