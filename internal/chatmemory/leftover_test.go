package chatmemory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// at is a line of a session said at a moment, by the person or the assistant.
func (r *logRig) at(session, id, role string, at time.Time, text string) string {
	rec := userLine(session, id, dirAcme, at, text)
	if role == "assistant" {
		rec = assistantLine(session, id, dirAcme, at, text)
	}
	b, _ := json.Marshal(rec)
	return string(b) + "\n"
}

// The calls of a day are counted across restarts, and a pass that runs over
// midnight counts what it asks after it on the new day.
func TestTheDaysCallsAcrossRestartAndMidnight(t *testing.T) {
	r := newLogRig(t)
	r.limit.Calls = 6
	r.now = time.Date(2026, 12, 21, 20, 0, 0, 0, time.UTC)
	for i := range 6 {
		id := fmt.Sprintf("s%d", i)
		r.putAt(id, r.at(id, "u", "user", r.now.Add(-time.Duration(i+1)*time.Minute), id), r.now)
	}
	r.calls = 4
	for range 6 { // each pass is a new start
		if err := r.pass(); err != nil {
			t.Fatal(err)
		}
	}
	if d, err := readDay(r.kv, "2026-12-21"); err != nil || d.Calls != 6 || r.model.calls != 6 || !d.Full {
		t.Fatalf("%d calls, the day has %+v, %v", r.model.calls, d, err)
	}
	r.now = time.Date(2026, 12, 21, 23, 59, 0, 0, time.UTC)
	r.limit.Calls = 8
	r.model.then = func() { r.now = time.Date(2026, 12, 22, 0, 1, 0, 0, time.UTC) }
	if err := r.pass(); err != nil {
		t.Fatal(err)
	}
	old, err := readDay(r.kv, "2026-12-21")
	if err != nil {
		t.Fatal(err)
	}
	now, err := readDay(r.kv, "2026-12-22")
	if err != nil || old.Calls != 7 || now.Calls != r.model.calls-7 || now.Calls == 0 {
		t.Errorf("%d calls: %d on the old day, %d on the new one, %v", r.model.calls, old.Calls, now.Calls, err)
	}
	r.model.then = nil
	for range 4 {
		if err := r.pass(); err != nil {
			t.Fatal(err)
		}
	}
	r.once("after midnight", "s0", "s1", "s2", "s3", "s4", "s5")
}

// What a pass or a day left of a session is read later, also when it is older
// than capture looks back by then: the cursor stands before it.
func TestWhatIsLeftIsReadHoweverLate(t *testing.T) {
	r := newLogRig(t)
	r.calls = 4
	var text string
	var all []string
	for i := range 9 { // each in another boundary than the last, so a call each
		dir := []string{dirAcme, dirPersonal}[i%2]
		b, _ := json.Marshal(userLine("s1", fmt.Sprintf("u%d", i), dir, logStart.Add(time.Duration(i)*time.Minute), fmt.Sprintf("t%d", i)))
		text += string(b) + "\n"
		all = append(all, fmt.Sprintf("t%d", i))
	}
	for i := range 5 {
		r.put("s1", text) // somebody writes to it, so that it is listed
		if err := r.pass(); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if n := len(r.model.order); n == 0 || n == len(all) {
				t.Fatalf("the first pass read %d", n)
			}
			r.now = r.now.Add(captureRecent)
		}
	}
	r.once("later", all...)
}

// Two short messages in one transcript are two when they differ in the time or
// in who said them, and one only when nothing tells them apart.
func TestTwoOfTheSameWords(t *testing.T) {
	for name, c := range map[string]struct {
		role  string
		later time.Duration
		want  int
	}{
		"in one second":           {"user", 300 * time.Millisecond, 2},
		"from the two of them":    {"assistant", 0, 2},
		"at the same millisecond": {"user", 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLogRig(t)
			at := logStart.Add(100 * time.Millisecond)
			r.put("s1", r.at("s1", "u1", "user", at, "yes")+r.at("s1", "u2", c.role, at.Add(c.later), "yes"))
			for range 2 {
				if err := r.pass(); err != nil {
					t.Fatal(err)
				}
			}
			if got := r.model.heard["yes"]; got != c.want {
				t.Errorf("read %d times, want %d", got, c.want)
			}
		})
	}
}

// What a fork said by itself while the cursor passed it is read when it is
// younger than capture looks back once the fork can be read. What is older is
// not, and that is told: in the log once, and in the status.
func TestAForkThatWasAtWorkForDays(t *testing.T) {
	for name, c := range map[string]struct {
		busy time.Duration
		own  bool // its copied turns bear its own id
		want []string
		told int
	}{
		"for two days":           {48 * time.Hour, false, []string{"one", "parent", "child", "child 2"}, 0},
		"for four days":          {96 * time.Hour, false, []string{"one", "parent"}, 2},
		"for four days, own ids": {96 * time.Hour, true, []string{"one", "parent"}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLogRig(t)
			core, logs := observer.New(zap.WarnLevel)
			r.log = zap.New(core)
			one := r.line("s1", "u1", 0, "one")
			r.put("s1", one+r.line("s1", "u3", 50, "parent"))
			fork := one
			if c.own {
				fork = r.line("s2", "u1", 0, "one")
			}
			fork += r.line("s2", "c2", 10, "child") + r.line("s2", "c3", 11, "child 2")
			r.put("s2", fork)
			r.opened("s2", "busy", r.now)
			pass := func() {
				t.Helper()
				if err := errors.Join(r.pass(), NotePass(r.kv, r.now, nil)); err != nil {
					t.Fatal(err)
				}
			}
			pass()
			r.once("while it is at work", "one", "parent")
			if line := CaptureLine(r.kv, r.now); strings.Contains(line, "fork") {
				t.Errorf("told too early: %q", line)
			}
			r.now = r.now.Add(c.busy)
			r.alive = false
			for range 3 { // each a new start, and somebody writes to it
				r.put("s2", fork)
				pass()
			}
			r.once(name, c.want...)
			line, want := CaptureLine(r.kv, r.now), fmt.Sprintf("%d turns of 1 forked sessions", c.told)
			if strings.Contains(line, want) != (c.told > 0) || c.told == 0 && strings.Contains(line, "fork") {
				t.Errorf("status %q, want %q", line, want)
			}
			if n := logs.FilterMessageSnippet("fork").Len(); n != btoi(c.told > 0) {
				t.Errorf("logged %d times", n)
			}
		})
	}
}

// A crash after the turns were counted and before it was stored how far the
// transcript was read does not count them again. What is found later is added,
// and not logged again.
func TestAForksTurnsAreCountedOnce(t *testing.T) {
	r := newLogRig(t)
	core, logs := observer.New(zap.WarnLevel)
	r.log = zap.New(core)
	one := r.line("s1", "u1", 0, "one")
	r.put("s1", one+r.line("s1", "u3", 50, "parent"))
	fork := one + r.line("s2", "c2", 10, "child")
	r.put("s2", fork)
	r.opened("s2", "busy", r.now)
	pass := func(want string) {
		t.Helper()
		if err := errors.Join(r.pass(), NotePass(r.kv, r.now, nil)); err != nil {
			t.Fatal(err)
		}
		if line := CaptureLine(r.kv, r.now); !strings.Contains(line, want) {
			t.Errorf("status %q, want %q", line, want)
		}
	}
	pass("")
	r.now = r.now.Add(96 * time.Hour)
	r.alive = false
	r.put("s2", fork)
	pass("1 turns of 1 forked sessions")
	rows, err := r.kv.KVList(placeGroup)
	if err != nil || len(rows) == 0 {
		t.Fatalf("%d places, %v", len(rows), err)
	}
	for _, row := range rows {
		if err := r.kv.KVDelete(placeGroup, row.Key); err != nil {
			t.Fatal(err)
		}
	}
	r.put("s2", fork)
	pass("1 turns of 1 forked sessions")
	r.put("s2", fork+r.line("s2", "c3", 11, "child 2"))
	pass("2 turns of 1 forked sessions")
	r.once("all along", "one", "parent")
	if n := logs.FilterMessageSnippet("fork").Len(); n != 1 {
		t.Errorf("logged %d times", n)
	}
}

// The start of a session that is older than capture looks back when it first
// sees it is no fork's, and nothing is told of it.
func TestAnOldSessionIsNoFork(t *testing.T) {
	r := newLogRig(t)
	r.now = logStart.Add(96 * time.Hour)
	r.put("s1", r.line("s1", "u1", 0, "old")+r.line("s1", "u2", 95*60, "new"))
	for range 3 {
		if err := errors.Join(r.pass(), NotePass(r.kv, r.now, nil)); err != nil {
			t.Fatal(err)
		}
	}
	r.once("the new one", "new")
	if line := CaptureLine(r.kv, r.now); strings.Contains(line, "fork") {
		t.Errorf("status %q", line)
	}
}

// A fact holds to the end of the day it names: one that ends today is kept
// until midnight, one that ended yesterday is over.
func TestAFactEndsWithItsDay(t *testing.T) {
	t.Setenv("KARMAX_TIMEZONE", "UTC")
	r := newCapRig(t, []session{{id: "p1", cwd: dirAcme, ended: capT0, lines: []rec{userLine("p1", "u1", dirAcme, capT0, "two freezes")}}})
	const today, yesterday = "The shop is frozen today.", "The depot was frozen yesterday."
	m := &Recorded{Proposals: map[string][]Proposal{"p1/u1": {
		{Fact: today, Basis: BasisSaid, Ends: capNow.Format(time.DateOnly)},
		{Fact: yesterday, Basis: BasisSaid, Ends: capNow.AddDate(0, 0, -1).Format(time.DateOnly)}}},
		Verdicts: map[string]Verdict{today: {Outcome: Until}, yesterday: {Outcome: Until}}}
	if _, err := r.capturer(m).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.mem.notes) != 1 || r.mem.notes[0].Content != today || len(r.mem.over) != 1 || r.mem.over[0].Content != yesterday {
		t.Fatalf("notes %q, over %q", contents(r.mem.notes), contents(r.mem.over))
	}
	if want := time.Date(2026, 12, 21, 23, 59, 59, 0, time.UTC); !r.mem.notes[0].ExpiresAt.Equal(want) {
		t.Errorf("ends %v, want %v", r.mem.notes[0].ExpiresAt, want)
	}
}

// The day is the operator's, and so are the times the model reads "tomorrow"
// from.
func TestTheDayIsTheOperators(t *testing.T) {
	for zone, c := range map[string]struct{ end, shown string }{
		"Pacific/Kiritimati": {"2026-12-25T09:59:59Z", "2026-12-20 23:00 person"},
		"Pacific/Honolulu":   {"2026-12-26T09:59:59Z", "2026-12-19 23:00 person"},
	} {
		t.Run(zone, func(t *testing.T) {
			r := newCapRig(t, []session{{id: "p1", cwd: dirAcme, ended: capT0, lines: []rec{userLine("p1", "u1", dirAcme, capT0, "a freeze")}}})
			t.Setenv("KARMAX_TIMEZONE", zone)
			const frozen = "The shop is frozen until 2026-12-25."
			m := &Recorded{Proposals: map[string][]Proposal{"p1/u1": {{Fact: frozen, Basis: BasisSaid, Ends: "2026-12-25"}}},
				Verdicts: map[string]Verdict{frozen: {Outcome: Until}}}
			res, err := r.capturer(m).Run(context.Background())
			if err != nil || len(r.mem.notes) != 1 || len(res.Facts) != 1 {
				t.Fatalf("%+v, %v", res, err)
			}
			if got := r.mem.notes[0].ExpiresAt.UTC().Format(time.RFC3339); got != c.end || res.Facts[0].Ends != "2026-12-25" {
				t.Errorf("ends %s, shown as %s; want %s", got, res.Facts[0].Ends, c.end)
			}
			var asked string
			live := liveModel{ask: func(_ context.Context, prompt string) (string, error) { asked = prompt; return `{"facts":[]}`, nil }}
			if _, err := live.Propose(context.Background(), Stretch{Turns: []Turn{{Role: "user", Text: "a freeze", At: capT0}}}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(asked, c.shown) {
				t.Errorf("the model does not read %q", c.shown)
			}
		})
	}
}
