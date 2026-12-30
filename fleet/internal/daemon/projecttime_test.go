package daemon

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// timedDesk is a desk that noted its lead's turns.
type timedDesk struct {
	*homeDesk
	turns []fleetapi.DeskTurn
}

func (d timedDesk) LeadTurns(_ string, from int64) ([]fleetapi.DeskTurn, int64, error) {
	return d.turns[min(int(from), len(d.turns)):], int64(len(d.turns)), nil
}

func minute(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }

func rawLedger(t *testing.T, f *Fleet) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(f.cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func timeOf(t *testing.T, f *Fleet, now time.Time) (*fleetapi.ProjectTime, map[string]int64) {
	t.Helper()
	pt, err := f.ProjectTime(t.Context(), "wordcount", now)
	if err != nil {
		t.Fatal(err)
	}
	parts := map[string]int64{}
	for _, p := range pt.Parts {
		if !p.Unknown {
			parts[p.Kind] = p.Seconds / 60
		}
	}
	return pt, parts
}

// leadWorked has the lead at work from one minute to another.
func leadWorked(t *testing.T, f *Fleet, from, to int) {
	t.Helper()
	if err := f.db.AddLeadTurns("wordcount", []ledger.LeadTurn{{At: minute(from), Event: "prompt"}, {At: minute(to), Event: "stop"}}); err != nil {
		t.Fatal(err)
	}
}

// The project begins at 0. T1 is given at 0, asks at 10, is answered at 40, reports done at 60, is sent back at 90,
// reports done at 100 and is closed at 110.
func TestWhereAProjectsTimeWent(t *testing.T) {
	t.Parallel()
	f, d, _, p := wakeFleet(t)
	if _, err := rawLedger(t, f).Exec(`UPDATE time_recorded SET since=?`, t0.Unix()); err != nil {
		t.Fatal(err)
	}
	desk := timedDesk{homeDesk: d}
	f.SetLeadDesk(desk)
	if _, parts := timeOf(t, f, minute(5)); parts["agents"] != 5 || parts["nobody"] != 0 {
		t.Fatalf("at work from the start: %v", parts)
	}
	if pt, _ := timeOf(t, f, minute(5)); !pt.Parts[6].Unknown || pt.Parts[6].Kind != "lead" {
		t.Errorf("the lead's work is told though nothing noted it: %+v", pt.Parts)
	}
	writes(t, f, p.Lead, ledger.KindQuestion, "which?", minute(10))
	if pt, parts := timeOf(t, f, minute(30)); parts["lead_answer"] != 20 || parts["agents"] != 10 || len(pt.Waits) == 0 || !pt.Waits[0].Open {
		t.Fatalf("while it waits: %v %+v", parts, pt.Waits)
	}
	if _, err := f.Answer(t.Context(), "T1", p.Lead, "the first", minute(40)); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	const done = "branch: x @ 1234567, pushed\ndid: a — b\ntests: `go test` → ok\nundone: none\nseen, not touched: none\nneeds: none\ndone"
	writes(t, f, p.Lead, "", done, minute(60))
	if err := f.Followup(t.Context(), "T1", p.Lead, "one more thing", minute(90)); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	writes(t, f, p.Lead, "", done, minute(100))
	if err := f.db.CloseTask("T1", minute(110), "done", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := rawLedger(t, f).Exec(`INSERT INTO approvals(agent, task, tool, state, at, decided, expires) VALUES('agent-03','T1','merge','approved',?,?,?)`,
		minute(120).Unix(), minute(150).Unix(), minute(500).Unix()); err != nil {
		t.Fatal(err)
	}
	desk.turns = []fleetapi.DeskTurn{{At: minute(-90), Event: "prompt"}, {At: minute(38), Event: "prompt"}, {At: minute(41), Event: "stop"}, {At: minute(160), Event: "tool"}, {At: minute(165), Event: "stop"}}
	f.SetLeadDesk(desk)
	f.SetExtraSpans(func(context.Context, string) ([]fleetapi.ExtraSpan, []string) {
		return []fleetapi.ExtraSpan{{Kind: "pipelines.ci", Label: "run 4", From: minute(170), To: minute(180), Wait: true}}, []string{"reviews"}
	})
	pt, parts := timeOf(t, f, minute(200))
	for kind, want := range map[string]int64{"agents": 10 + 20 + 10, "lead_answer": 30 + 30 + 10, "person": 30, "lead": 3 + 5, "pipelines.ci": 10, "nobody": 10 + 10 + 5 + 20} {
		if got := parts[kind]; got != want {
			t.Errorf("%s: %d minutes, want %d", kind, got, want)
		}
	}
	if len(pt.Tasks) == 0 || pt.Seconds != 200*60 || pt.Missing[0] != "reviews" {
		t.Fatalf("%+v", pt)
	}
	for _, k := range pt.Tasks {
		if k.Task == "T1" && (k.Worked != 40*60 || k.Waited != 70*60 || k.Reworks != 1) {
			t.Errorf("T1: %+v", k)
		}
	}
	// The plan's two ready tasks waited all the while, then come the three waits of half an hour.
	var kinds []string
	for _, w := range pt.Waits {
		kinds = append(kinds, w.Kind+" "+w.What+" "+w.From.Format("15:04")+" "+w.To.Format("15:04"))
	}
	hm := func(n int) string { return minute(n).UTC().Format("15:04") }
	if want := []string{"ready  " + hm(0) + " " + hm(200), "ready  " + hm(0) + " " + hm(200), "lead_answer question " + hm(10) + " " + hm(40),
		"lead_answer report " + hm(60) + " " + hm(90), "person approval 1 (merge) " + hm(120) + " " + hm(150)}; !slices.Equal(kinds, want) {
		t.Errorf("the longest waits: %q, want %q", kinds, want)
	}
	// A fleetd that starts again tells the same.
	g, err := New(f.cfg, f.db, f.box, f.push, f.notify)
	if err != nil {
		t.Fatal(err)
	}
	if _, again := timeOf(t, g, minute(200)); again["agents"] != parts["agents"] || again["lead"] != 8 || again["nobody"] != parts["nobody"]+10 { // no extension there
		t.Errorf("after a restart %v, before %v", again, parts)
	}
}

func TestTimeFromBeforeItWasKeptIsNotRecorded(t *testing.T) {
	t.Parallel()
	f, _, _, _ := wakeFleet(t)
	if err := f.db.CloseTask("T1", minute(10), "done", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := rawLedger(t, f).Exec(`UPDATE time_recorded SET since=?`, minute(30).Unix()); err != nil {
		t.Fatal(err)
	}
	if pt, parts := timeOf(t, f, minute(50)); parts["not_recorded"] != 20 || !pt.Parts[len(pt.Parts)-1].Unknown {
		t.Errorf("nobody worked, though the lead's work is unknown: %+v", pt.Parts)
	}
	leadWorked(t, f, 0, 5)
	pt, parts := timeOf(t, f, minute(50))
	if parts["not_recorded"] != 20 || parts["nobody"] != 20 || pt.RecordedFrom == nil {
		t.Fatalf("%v, recorded from %v", parts, pt.RecordedFrom)
	}
}

const allDone = "branch: x @ 1234567, pushed\ndid: a — b\ntests: `go test` → ok\nundone: none\nseen, not touched: none\nneeds: none\ndone"

func taskTime(t *testing.T, pt *fleetapi.ProjectTime, task string) fleetapi.TimeTask {
	t.Helper()
	for _, k := range pt.Tasks {
		if k.Task == task {
			return k
		}
	}
	t.Fatalf("no %s in %+v", task, pt.Tasks)
	return fleetapi.TimeTask{}
}

func TestWaitsStayWhenATaskChangesItsAgent(t *testing.T) {
	t.Parallel()
	f, _, _, p := wakeFleet(t)
	writes(t, f, p.Lead, ledger.KindQuestion, "which?", minute(10))
	if _, err := f.Answer(t.Context(), "T1", p.Lead, "the first", minute(40)); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	if err := f.db.OpenTask("T1", "agent-05", p.Lead, minute(60)); err != nil {
		t.Fatal(err)
	}
	pt, _ := timeOf(t, f, minute(100))
	if k := taskTime(t, pt, "T1"); k.Waited != 30*60 || k.Worked != 70*60 {
		t.Errorf("%+v", k)
	}
}

func TestAFollowUpThatOpensATaskAgainIsOneRework(t *testing.T) {
	t.Parallel()
	f, _, _, p := wakeFleet(t)
	writes(t, f, p.Lead, "", allDone, minute(20))
	if err := f.db.CloseTask("T1", minute(30), "done", "", ""); err != nil {
		t.Fatal(err)
	}
	raw := rawLedger(t, f)
	if _, err := raw.Exec(`UPDATE tasks SET auto_closed=1 WHERE id='T1'`); err != nil { // by fleetd itself
		t.Fatal(err)
	}
	if ok, err := f.db.ReopenReported("T1", "agent-03"); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := raw.Exec(`UPDATE work_spans SET began=? WHERE ref='T1' AND ended IS NULL`, minute(50).Unix()); err != nil { // the trigger's clock is the real one
		t.Fatal(err)
	}
	if err := f.db.AddRelay(ledger.Relay{From: p.Lead, To: "agent-03", Task: "T1", Text: "one more thing", At: minute(50), Delivered: true}); err != nil {
		t.Fatal(err)
	}
	pt, _ := timeOf(t, f, minute(60))
	if k := taskTime(t, pt, "T1"); k.Reworks != 1 || k.Waited != 10*60 || k.Worked != 30*60 {
		t.Errorf("%+v", k)
	}
}

func TestWaitsWhoseMessagesAreDeletedArePartial(t *testing.T) {
	t.Parallel()
	f, _, _, _ := wakeFleet(t)
	keep := f.cfg.Thresholds.RelayText
	if keep <= 0 {
		t.Fatalf("messages are kept for %s", keep)
	}
	if pt, _ := timeOf(t, f, t0.Add(keep)); pt.AnswersFrom != nil {
		t.Errorf("partial before %v though all messages are there", pt.AnswersFrom)
	}
	if pt, _ := timeOf(t, f, t0.Add(keep+time.Hour)); pt.AnswersFrom == nil || !pt.AnswersFrom.Equal(t0.Add(time.Hour)) {
		t.Errorf("answers from %v", pt.AnswersFrom)
	}
}

func TestTheTimeAProjectWasClosedIsNotIdle(t *testing.T) {
	t.Parallel()
	f, _, _, _ := wakeFleet(t)
	raw := rawLedger(t, f)
	if _, err := raw.Exec(`UPDATE time_recorded SET since=?`, t0.Unix()); err != nil {
		t.Fatal(err)
	}
	leadWorked(t, f, 0, 5)
	if err := f.db.CloseTask("T1", minute(10), "done", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE projects SET state='closed', closed_at=?1, updated=?1 WHERE id='wordcount'`, minute(20).Unix()); err != nil {
		t.Fatal(err)
	}
	if ok, err := f.db.ReopenProject("wordcount", minute(90)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, parts := timeOf(t, f, minute(100)); parts["closed"] != 70 || parts["nobody"] != 20 {
		t.Errorf("%v", parts)
	}
}

// handOuts files runs of a plan task: when each was given out and closed, and how it ended ("" while it is open).
type handOut struct {
	from, to int
	outcome  string
}

func handOuts(t *testing.T, f *Fleet, item string, runs ...handOut) {
	t.Helper()
	raw := rawLedger(t, f)
	for i, r := range runs {
		id := fmt.Sprintf("%s-%d", item, i)
		if err := f.db.OpenTask(id, "agent-05", "lead-wordcount", minute(r.from)); err != nil {
			t.Fatal(err)
		}
		if err := f.db.SetTaskPlan(id, "wordcount", "", item); err != nil {
			t.Fatal(err)
		}
		for _, s := range []struct {
			at    int
			state string
		}{{r.from, ledger.PlanWorking}, {r.to, ledger.PlanReady}} {
			if s.state == ledger.PlanReady {
				if r.outcome == "" {
					continue
				}
				if err := f.db.CloseTask(id, minute(r.to), r.outcome, "", ""); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := raw.Exec(`UPDATE plan_tasks SET state=?, updated=? WHERE project='wordcount' AND id=?`, s.state, minute(s.at).Unix(), item); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// The plan task is ready at 0 and fails to be handed out at 10, 20 and 30: from the third on it waits for the lead and
// not for an agent, until a run gets through or the lead drops it. None of these is a rework, and nobody worked on them.
func TestAPlanTaskThatCannotBeHandedOutIsItsOwnPart(t *testing.T) {
	t.Parallel()
	failed := []handOut{{10, 11, "undelivered"}, {20, 21, "undelivered"}, {30, 31, "undelivered"}}
	for name, c := range map[string]struct {
		runs                              []handOut
		dropped                           int
		tries, undelivered                int
		queued, notGiven, worked, reworks int
		open                              bool
		what                              string
	}{
		"twice":                {runs: failed[:2], undelivered: 2, queued: 21, notGiven: 79, open: true, what: "failed: the pane is taken"},
		"once, not counted":    {runs: failed[:1], queued: 11, notGiven: 89, open: true, what: "failed: the pane is taken"},
		"often, not counted":   {runs: failed, queued: 31, notGiven: 69, open: true},
		"three times":          {runs: failed, undelivered: 3, queued: 31, notGiven: 69, open: true},
		"then dropped":         {runs: failed, undelivered: 3, dropped: 60, queued: 31, notGiven: 29},
		"then given":           {runs: append(failed[:3:3], handOut{50, 0, ""}), queued: 31, notGiven: 19, worked: 50},
		"given, back, given":   {runs: []handOut{{10, 20, "lost"}, {30, 31, "undelivered"}, {40, 0, ""}}, queued: 30, worked: 70, reworks: 1},
		"ended with no report": {runs: []handOut{{10, 20, "lost"}, {20, 30, "lost"}, {30, 40, "lost"}}, tries: 3, queued: 10, notGiven: 60, worked: 30, reworks: 2, open: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _, _, p := wakeFleet(t)
			raw := rawLedger(t, f)
			var item string
			if err := raw.QueryRow(`SELECT id FROM plan_tasks WHERE project='wordcount' AND state='ready' ORDER BY ord LIMIT 1`).Scan(&item); err != nil {
				t.Fatal(err)
			}
			if p.Lead != "lead-wordcount" {
				t.Fatalf("the lead is %s", p.Lead)
			}
			handOuts(t, f, item, c.runs...)
			if _, err := raw.Exec(`UPDATE plan_tasks SET tries=?, undelivered=?, note='the pane is taken' WHERE project='wordcount' AND id=?`, c.tries, c.undelivered, item); err != nil {
				t.Fatal(err)
			}
			if c.dropped > 0 {
				if _, err := raw.Exec(`UPDATE plan_tasks SET state='cancelled', updated=? WHERE project='wordcount' AND id=?`, minute(c.dropped).Unix(), item); err != nil {
					t.Fatal(err)
				}
			}
			pt, parts := timeOf(t, f, minute(100))
			i := slices.IndexFunc(pt.Tasks, func(k fleetapi.TimeTask) bool { return k.Item == item })
			if i < 0 {
				t.Fatalf("%+v", pt.Tasks)
			}
			if k := pt.Tasks[i]; k.Queued != int64(c.queued*60) || k.NotGiven != int64(c.notGiven*60) || k.Worked != int64(c.worked*60) || k.Reworks != c.reworks {
				t.Errorf("%+v", k)
			}
			if parts["not_given"] != int64(c.notGiven) {
				t.Errorf("%v", parts)
			}
			w := slices.IndexFunc(pt.Waits, func(w fleetapi.TimeWait) bool { return w.Kind == "not_given" })
			if (w >= 0) != (c.notGiven > 0) {
				t.Fatalf("%+v", pt.Waits)
			}
			if w >= 0 && (pt.Waits[w].Open != c.open || c.open && pt.Waits[w].What != firstNonEmpty(c.what, "failed 3 times: the pane is taken")) {
				t.Errorf("%+v", pt.Waits[w])
			}
		})
	}
}
