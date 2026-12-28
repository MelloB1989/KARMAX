package daemon

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// offCalls takes a task through a report, a follow-up, a question, its end,
// the rotation and the next task, and returns every call to a box, every event
// and every message. It uses nothing newer than closing by itself, so that it
// runs on the fleetd before it too: testdata/closing_off.txt is what
// 710ea7a5~1 did (KARMAX_OFF_GOLDEN=<file> writes it).
func offCalls(t *testing.T, f *Fleet, boxes map[string]*box) string {
	t.Helper()
	ctx, at := context.Background(), t0
	var out []string
	step := func(name string, err error) {
		at = at.Add(time.Minute)
		f.Tick(ctx, at)
		f.Settle()
		out = append(out, fmt.Sprintf("== %s: %v", name, err))
	}
	wait := func(d time.Duration) {
		for end := at.Add(d); at.Before(end); {
			step("look", nil)
			at = at.Add(29 * time.Minute)
		}
	}
	boxes["agent-03"].transcript["s-agent-03"] = "{}\n"
	step("start", nil)
	step("assign", f.Assign(ctx, "agent-03", "T1", "karmax", "build the cart", at))
	step("report", f.TellKind(ctx, "agent-03", "karmax", "tests: ok\nundone: none\ndone", "", at))
	wait(5 * time.Hour)
	step("follow-up", f.Followup(ctx, "T1", "operator", "one more", at))
	step("question", f.TellKind(ctx, "agent-03", "agent-05", "which port?", ledger.KindQuestion, at))
	wait(5 * time.Hour)
	step("done", f.Done("agent-03", "T1", "done", "", "", at))
	wait(time.Hour)
	step("follow-up to a closed task", f.Followup(ctx, "T1", "operator", "too late", at))
	step("next", f.Assign(ctx, "agent-03", "T2", "operator", "build the shop", at))
	for _, n := range []string{"agent-03", "agent-05", "karmax"} {
		for _, c := range boxes[n].snapshotCalls() {
			out = append(out, n+": "+c)
		}
		evs, err := f.db.Events(n, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range evs {
			out = append(out, n+" event "+e.Kind)
		}
	}
	for _, task := range []string{"T1", "T2"} {
		th, err := f.db.TaskThread(task)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range th {
			out = append(out, fmt.Sprintf("%s: %s to %s %s %v %q", task, m.From, m.To, m.Kind, m.Delivered, m.Text))
		}
	}
	return strings.ReplaceAll(strings.Join(out, "\n")+"\n", f.cfg.StateDir, "STATE")
}

// tasks: {close_reported_after: 0} is the one switch. With it fleetd does what
// it did before there was closing by itself, and does not touch what closing
// and opening again keep: their tables are gone here, so any use is an error.
func TestSwitchedOffNothingOfClosingOrReopeningRuns(t *testing.T) {
	t.Parallel()
	was, boxes, out := newFleet(t)
	off, err := config.Parse([]byte(fleetYAML + "\ntasks: {close_reported_after: 0}\n"))
	if err != nil {
		t.Fatal(err)
	}
	off.StateDir = was.cfg.StateDir
	raw, err := sql.Open("sqlite", was.cfg.StateDir+"/fleet.db")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, q := range []string{`DROP TABLE reopenings`, `DROP TABLE said_once`, `ALTER TABLE tasks DROP COLUMN ended_grants`} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	f, err := New(off, was.db, func(n string) Box { return boxes[n] }, out, out)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
	f.relayBackoff, f.soonEvery = []time.Duration{time.Millisecond, time.Millisecond}, 0
	f.beforeStandingClose = func() { t.Error("a close was begun") }
	f.Log = func(format string, a ...any) {
		if s := fmt.Sprintf(format, a...); strings.Contains(s, "no such") {
			t.Error(s)
		}
	}
	got := offCalls(t, f, boxes)
	want, err := os.ReadFile("testdata/closing_off.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		g, w := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := range max(len(g), len(w)) {
			if i >= len(g) || i >= len(w) || g[i] != w[i] {
				t.Fatalf("not as before, from line %d:\ngot  %q\nwant %q", i+1, slices.Concat(g, []string{""})[min(i, len(g))], slices.Concat(w, []string{""})[min(i, len(w))])
			}
		}
	}
	f.stand.mu.Lock()
	defer f.stand.mu.Unlock()
	if !f.stand.since.IsZero() || f.stand.following != nil || f.stand.turns != nil || f.stand.sender != nil || f.stand.reopening != nil {
		t.Errorf("closing or reopening kept something: %+v", f.stand.following)
	}
}

// A task that closed by itself before the switch stays closed.
func TestSwitchedOffAClosedTaskIsNotOpenedAgain(t *testing.T) {
	t.Parallel()
	f, boxes := closedNotRotated(t)
	var zero config.OffDuration
	f.cfg.Tasks.CloseReportedAfter = &zero
	n := len(boxes["agent-03"].snapshotCalls())
	if err := f.Followup(context.Background(), "T1", "operator", "one more", t0.Add(62*time.Minute)); err == nil || !strings.Contains(err.Error(), "task T1 is closed") {
		t.Fatalf("err = %v", err)
	}
	if st := f.State("agent-03"); taskOpen(t, f, "T1") || !st.Done || len(boxes["agent-03"].snapshotCalls()) != n {
		t.Fatalf("something was done for it: %+v", st)
	}
}
