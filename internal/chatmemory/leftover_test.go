package chatmemory

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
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
// younger than capture looks back once the fork can be read, and not when it is
// older.
func TestAForkThatWasAtWorkForDays(t *testing.T) {
	for name, c := range map[string]struct {
		busy time.Duration
		want []string
	}{
		"for two days":  {48 * time.Hour, []string{"one", "parent", "child"}},
		"for four days": {96 * time.Hour, []string{"one", "parent"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLogRig(t)
			one := r.line("s1", "u1", 0, "one")
			r.put("s1", one+r.line("s1", "u3", 50, "parent"))
			fork := one + r.line("s2", "c2", 10, "child")
			r.put("s2", fork)
			r.opened("s2", "busy", r.now)
			if err := r.pass(); err != nil {
				t.Fatal(err)
			}
			r.once("while it is at work", "one", "parent")
			r.now = r.now.Add(c.busy)
			r.alive = false
			r.put("s2", fork)
			for range 2 {
				if err := r.pass(); err != nil {
					t.Fatal(err)
				}
			}
			r.once(name, c.want...)
		})
	}
}

// A fact holds to the end of the day it names: one that ends today is kept
// until midnight, one that ended yesterday is over.
func TestAFactEndsWithItsDay(t *testing.T) {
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
