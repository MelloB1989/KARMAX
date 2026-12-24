package memory

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// A fact held until a date and later told for good stays; one held for good and
// later told with an end ends then. An older telling changes neither.
func TestForGoodAndUntil(t *testing.T) {
	now := time.Now()
	at := func(h int) time.Time { return now.Add(time.Duration(h) * time.Hour) }
	task := func(told time.Time) MemoryEntry {
		e := lasting(stall, told)
		e.Category = "task"
		return e
	}
	sharing := func(told, end time.Time) MemoryEntry { // in the document of its subject
		e := withEnd(stall, told, end)
		e.Category, e.EndsApart = "task", false
		return e
	}
	for name, c := range map[string]struct {
		said []MemoryEntry
		end  time.Time
	}{
		"until, for good":               {[]MemoryEntry{withEnd(stall, at(-50), at(90)), lasting(stall, at(-20))}, time.Time{}},
		"until, for good as a task":     {[]MemoryEntry{withEnd(stall, at(-50), at(90)), task(at(-20))}, time.Time{}},
		"until, for good, one document": {[]MemoryEntry{sharing(at(-50), at(90)), task(at(-20))}, time.Time{}},
		"twice for good":                {[]MemoryEntry{sharing(at(-50), at(90)), task(at(-20)), task(at(-10))}, time.Time{}},
		"until, for good before that":   {[]MemoryEntry{withEnd(stall, at(-20), at(90)), lasting(stall, at(-50))}, at(90)},
		"for good, until":               {[]MemoryEntry{lasting(stall, at(-50)), withEnd(stall, at(-20), at(90))}, at(90)},
		"for good as a task, until":     {[]MemoryEntry{task(at(-50)), withEnd(stall, at(-20), at(90))}, at(90)},
		"for good, until before that":   {[]MemoryEntry{lasting(stall, at(-20)), withEnd(stall, at(-50), at(90))}, time.Time{}},
		"back and forth":                {[]MemoryEntry{lasting(stall, at(-50)), withEnd(stall, at(-40), at(90)), lasting(stall, at(-30)), withEnd(stall, at(-20), at(60))}, at(60)},
	} {
		t.Run(name, func(t *testing.T) {
			bothWays(t, "RECONCILE", func(t *testing.T, r *endRig) {
				r.m.reconcile = &decider{verdict: VerdictNew, p: 1}
				for _, e := range c.said {
					r.save(e)
				}
				r.ends(name, stall, c.end)
			})
		})
	}
}

// What else its document says stays when a fact that was held for good ends,
// and an end that is past ends it at once.
func TestAnEndForWhatWasHeldForGood(t *testing.T) {
	const other = "Asha has the key."
	for _, on := range []string{"RECONCILE", "CAPTURE"} {
		for _, over := range []bool{false, true} {
			t.Run(on+map[bool]string{true: ", over"}[over], func(t *testing.T) {
				bothWays(t, on, func(t *testing.T, r *endRig) {
					if on == "RECONCILE" {
						r.m.reconcile = &decider{verdict: VerdictNew, p: 1}
					}
					now := time.Now()
					r.hold("facts/context/stall.md", other+"\n\n## Stall\n\n"+stall, now.Add(-50*time.Hour), time.Time{})
					end := now.Add(90 * time.Hour)
					if over {
						end = now.Add(-time.Hour)
					}
					r.save(withEnd(stall, now.Add(-20*time.Hour), end))
					r.flush()
					if over {
						r.until("over", func() bool { return len(r.live(stall)) == 0 })
					} else {
						r.ends("the fact", stall, end)
					}
					r.ends("the other", other, time.Time{})
				})
			})
		}
	}
}

// The same with the end in a note.
func TestForGoodAndUntilInANote(t *testing.T) {
	for _, on := range []string{"RECONCILE", "CAPTURE"} {
		t.Run(on, func(t *testing.T) {
			r := newEndRig(t, true, on)
			e, clock := worktest.New(t)
			r.m.notes = e
			now := clock.Now()
			at := func(h int) time.Time { return now.Add(time.Duration(h) * time.Hour) }
			notes := func() int {
				got, err := r.m.liveNotes(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				return len(got)
			}
			r.save(lasting(stall, at(-50)))
			r.ends("for good", stall, time.Time{})
			if _, err := r.m.AddNote(context.Background(), withEnd(stall, at(-40), at(90))); err != nil {
				t.Fatal(err)
			}
			r.flush()
			r.until("only the note", func() bool { return len(r.live(stall)) == 0 && notes() == 1 })
			r.save(lasting(stall, at(-45)))
			if notes() != 1 || len(r.live(stall)) != 0 {
				t.Error("an older telling took the note's place")
			}
			r.save(lasting(stall, at(-30)))
			r.ends("for good again", stall, time.Time{})
			if notes() != 0 {
				t.Error("the note still says that it ends")
			}
		})
	}
}

// A date without a time ends with its day where the operator is, whatever the
// clocks do that day.
func TestADateEndsWithItsDay(t *testing.T) {
	for _, c := range []struct{ zone, day, want string }{
		{"Pacific/Kiritimati", "2026-12-25", "2026-12-25T09:59:59Z"},
		{"Pacific/Honolulu", "2026-12-25", "2026-12-26T09:59:59Z"},
		{"Europe/Berlin", "2027-03-28", "2027-03-28T21:59:59Z"},    // 23 hours
		{"America/New_York", "2026-11-01", "2026-11-02T04:59:59Z"}, // 25 hours
		{"America/Santiago", "2026-04-04", "2026-04-05T03:59:59Z"}, // its last hour comes twice
	} {
		t.Setenv("KARMAX_TIMEZONE", c.zone)
		got := LastDay(c.day, OperatorLocation())
		if s := got.UTC().Format(time.RFC3339); s != c.want {
			t.Errorf("%s in %s ends %s, want %s", c.day, c.zone, s, c.want)
		}
	}
}

// A row that was over stays for as long as a write queued before it was done is
// not in memory: that may be the one that ends what is held.
func TestAnEndedRowOutlivesWhatItQueued(t *testing.T) {
	r := newEndRig(t, true, "RECONCILE")
	now := time.Now()
	r.m.reconcile = &decider{verdict: VerdictUpdates, of: "open", p: 1}
	r.hold("incidents/2026/12/other-until-2026-12-28.md", stall, now.Add(-90*time.Hour), now.Add(90*time.Hour))
	r.takesWrites(false)
	if _, err := r.m.Save(context.Background(), withEnd("The stall in the yard closed on Monday.", now, time.Now().Add(700*time.Millisecond))); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	_ = r.f.FlushOutbox(context.Background()) // it is down: the correction waits
	ended := func() int {
		t.Helper()
		if err := r.db.PruneMemoryOutbox(time.Now().Add(time.Hour).UnixMilli()); err != nil {
			t.Fatal(err)
		}
		n, err := r.db.EndedMemory()
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	r.until("ended", func() bool { n, err := r.db.EndedMemory(); return err == nil && n == 1 })
	if ended() != 1 {
		t.Error("pruned while what it ends is still held")
	}
	r.takesWrites(true)
	r.flush()
	r.until("corrected", func() bool { return len(r.live(stall)) == 0 })
}

// Another namespace, or a write from after, holds nothing back.
func TestPruningWaitsForNoOther(t *testing.T) {
	r := newEndRig(t, false, "RECONCILE")
	entry, _ := json.Marshal(MemoryEntry{})
	for _, row := range []store.MemoryOutboxRow{
		{ID: "a", Namespace: "one", Status: store.OutboxEnded, CreatedAt: 10, DoneAt: 20},
		{ID: "b", Namespace: "two", Status: store.OutboxPending, CreatedAt: 15},
		{ID: "c", Namespace: "one", Status: store.OutboxPending, CreatedAt: 30},
		{ID: "d", Namespace: "two", Status: store.OutboxEnded, CreatedAt: 10, DoneAt: 20},
		{ID: "e", Namespace: "two", Status: store.OutboxSaved, CreatedAt: 10, DoneAt: 20},
		{ID: "f", Namespace: "three", Status: store.OutboxEnded, CreatedAt: 10, DoneAt: 20},
	} {
		row.Path, row.Kind, row.Entry, row.Old = "facts/x.md", rowFact, string(entry), "[]"
		if err := r.db.AddMemoryOutbox(row, nil, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.db.PruneMemoryOutbox(100); err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, id := range []string{"a", "b", "c", "d", "e", "f"} {
		if rows, err := r.db.MemoryOutboxByID(id); err != nil {
			t.Fatal(err)
		} else if len(rows) > 0 {
			left = append(left, id)
		}
	}
	if !slices.Equal(left, []string{"b", "c", "d"}) {
		t.Errorf("left %q", left)
	}
}
