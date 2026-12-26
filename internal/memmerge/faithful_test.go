package memmerge

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

func TestAMergeKeepsEveryWordInItsOrder(t *testing.T) {
	l := newLexicon(nil)
	for _, c := range []struct {
		merged string
		of     []string
		ok     bool
	}{
		{"the desk keeps the spare keys in the red box", []string{"the desk is keeping the spare key in a red box", "the desk keeps spare keys in the red box"}, false}, // "is"
		{"the desk keeps the spare keys in the red box", []string{"the desk keeps the spare key in a red box", "the desk keeps spare keys in the red box"}, true},
		{"the desk was in the hall", []string{"the desk is in the hall", "the desk was in the hall"}, false},
		{"the parcel is for the office", []string{"the parcel is from the office", "the parcel is for the office"}, false},
		{"chai subah peeta hai bina cheeni", []string{"chai subah peeta hai", "chai subah peeta hai bina cheeni"}, true},
		{"chai subah peeta hai", []string{"chai subah peeta hai", "chai subah peeta hai bina cheeni"}, false},
		{"office ki bus lo velladu", []string{"office ki bus lo velladu", "office ki train lo velladu"}, false},
	} {
		if why := l.unfaithful(c.merged, c.of); (why == "") != c.ok {
			t.Errorf("%q of %q: %q", c.merged, c.of, why)
		}
	}
}

func TestTwoDaysAreTwoEventsUnlessItLasts(t *testing.T) {
	on := func(day, text string) memory.MergeNote {
		at, _ := time.Parse("2006-01-02", day)
		return memory.MergeNote{Text: text, OccurredAt: at}
	}
	for text, two := range map[string]bool{
		"Priya is allergic to peanuts":           false,
		"Omar lives in the north wing":           false,
		"Priya ko chai pasand hai":               false,
		"Omar called about the heron invoice":    true,
		"The heron server is down":               true,
		"Priya always came late":                 true,
		"Omar office vachadu":                    true,
		"The heron desk is staffed in the lobby": true,
	} {
		if got := twoEvents(on("2026-10-01", text), on("2026-10-09", text)); got != two {
			t.Errorf("%q on two days: %v", text, got)
		}
		if twoEvents(on("2026-10-01", text), on("2026-10-01", text)) {
			t.Errorf("%q on one day is two events", text)
		}
		if got := twoEvents(memory.MergeNote{Text: text}, memory.MergeNote{Text: text}); got != two {
			t.Errorf("%q on days not known: %v", text, got)
		}
	}
	in := func(header string) memory.MergeNote {
		n := on("2026-10-09", "Omar called about the heron invoice")
		n.File, n.Stood = "facts/projects/heron.md", &memory.Stood{Header: header}
		return n
	}
	if !twoEvents(in("2026-10-01 — Omar called"), in("2026-10-09 — Omar called")) || !twoEvents(in(""), in("2026-10-09 — Omar called")) || !twoEvents(in("Calls"), in("More calls")) {
		t.Error("two sections of one document are taken for one day")
	}
	if twoEvents(in("2026-10-09 — Omar called"), in("2026-10-09 — Omar called again")) {
		t.Error("two sections of one day are two events")
	}
	if !twoEvents(on("2026-10-09", "[2026-10-01] Omar called"), on("2026-10-09", "[2026-10-03] Omar called")) {
		t.Error("the stamps of the texts do not count")
	}
}

func TestADateStampIsNoNumber(t *testing.T) {
	a := store.StoredMemoryEntry{ID: "facts/projects/heron.md#a", Content: "[2026-10-01] The heron checklist lives in the shared drive"}
	b := store.StoredMemoryEntry{ID: "facts/projects/heron.md#b", Content: "[2026-10-09 14:30] The heron checklist lives in the shared drive for engineers"}
	es := []store.StoredMemoryEntry{a, b}
	l := newLexicon(es)
	if g := findGroups(es, l, func(string, string) bool { return false }); len(g) != 1 {
		t.Fatalf("%d groups", len(g))
	}
	notes := []memory.MergeNote{{Text: a.Content}, {Text: b.Content}}
	for fact, want := range map[string]string{
		"The heron checklist lives in the shared drive for engineers":              b.Content,
		"[2020-01-01] The heron checklist lives in the shared drive for engineers": b.Content,
		"The heron checklist lives in the shared drive for all engineers":          "[2026-10-09 14:30] The heron checklist lives in the shared drive for all engineers",
	} {
		if got := stamped(fact, notes); got != want {
			t.Errorf("%q: %q", fact, got)
		}
	}
}

func TestTooLittleTimeIsNoFailure(t *testing.T) {
	r := newSweepRig(t, SweepOn)
	r.answer = longest
	r.alikeNotes(1)
	r.mg.askTime, r.mg.mergeTime = 0, time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for range maxTries + 1 {
		if _, err := r.mg.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if pairs, _ := r.s.MergePairs("ns", ""); len(pairs) != 0 || len(r.asked) != maxTries+1 {
		t.Fatalf("%+v, %d calls", pairs, len(r.asked))
	}
	r.mg.mergeTime = 0
	if n := r.tick(); n != 1 {
		t.Fatalf("%d gone", n)
	}
}

func TestUndoCopiesGoWithTheSwitchOff(t *testing.T) {
	r := newSweepRig(t, "")
	for id, age := range map[string]time.Duration{"old": keepUndo + time.Hour, "new": time.Hour} {
		if err := r.s.AddMergeUndo(store.MergeUndo{ID: id, Namespace: "ns", Run: id, State: store.MergeDone, Merged: "{}", Notes: "[]", At: time.Now().Add(-age).UnixMilli()}); err != nil {
			t.Fatal(err)
		}
	}
	r.tick()
	if rows, _ := r.s.MergeUndos("ns", ""); len(rows) != 1 || rows[0].ID != "new" {
		t.Fatalf("%+v", rows)
	}
}

func TestAPlanReadsTheNotesInFull(t *testing.T) {
	r := newSweepRig(t, "")
	r.add("facts/projects/heron.md#1", "[2026-10-01] Omar called the heron desk about the late invoice")
	r.add("facts/projects/heron.md#2", "[2026-10-09] Omar called the heron desk about the late invoice")
	p, err := r.mg.Plan(context.Background())
	if err != nil || p.Listed != 1 || len(p.Groups) != 0 || p.WouldGo != 0 {
		t.Fatalf("%+v %v", p, err)
	}
	if pairs, _ := r.s.MergePairs("ns", ""); len(pairs) != 0 {
		t.Fatal("the plan wrote something down")
	}
}
