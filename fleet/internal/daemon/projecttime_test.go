package daemon

import (
	"context"
	"database/sql"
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

func (d timedDesk) LeadTurns(string) ([]fleetapi.DeskTurn, error) { return d.turns, nil }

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
	pt, parts := timeOf(t, f, minute(50))
	if parts["not_recorded"] != 20 || parts["nobody"] != 20 || pt.RecordedFrom == nil {
		t.Fatalf("%v, recorded from %v", parts, pt.RecordedFrom)
	}
}
