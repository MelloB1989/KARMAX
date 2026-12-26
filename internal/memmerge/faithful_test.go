package memmerge

import (
	"context"
	"strings"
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
		{"Priya does not eat fish", []string{"Priya not eat fish", "Priya does not eat fish"}, true},
		{"the photo is of Omar", []string{"the photo is Omar", "the photo is of Omar"}, true},
		{"the photo is Omar", []string{"the photo is Omar", "the photo is of Omar"}, false},
		{"the parcel goes when Omar comes", []string{"the parcel goes", "Omar comes"}, false},
		{"the red red box", []string{"the red box", "the box red"}, false},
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

func TestTwoDaysAreTwoEventsUnlessBothNameOneDate(t *testing.T) {
	on := func(day, text string) memory.MergeNote {
		at, _ := time.Parse("2006-01-02", day)
		return memory.MergeNote{Text: text, OccurredAt: at}
	}
	for text, two := range map[string]bool{
		"Priya is allergic to peanuts":                        true, // for good or not: code cannot tell
		"Omar called about the heron invoice":                 true,
		"The heron rent is due on 3 November":                 true, // of which year
		"The heron lease ends on 3 November 2026":             false,
		"The heron lease ends on November 3rd, 2026":          false,
		"The heron lease ends on the 3rd of November 2026":    false,
		"The heron lease ends on 2026-11-03":                  false,
		"The heron lease ends on 3/11/2026":                   true,
		"[2026-10-01] Omar called about the invoice of 2026.": true,
	} {
		a, b := on("2026-10-01", text), on("2026-10-09", text)
		if strings.HasPrefix(text, "[") {
			b.Text = strings.Replace(text, "10-01", "10-09", 1)
		}
		if got := twoEvents(a, b); got != two {
			t.Errorf("%q on two days: %v", text, got)
		}
		if twoEvents(a, a) {
			t.Errorf("%q on one day is two events", text)
		}
		if got := twoEvents(memory.MergeNote{Text: stripped(text)}, memory.MergeNote{Text: stripped(text)}); got != two {
			t.Errorf("%q on days not known: %v", text, got)
		}
	}
	if twoEvents(on("2026-10-01", "The lease ends on 3 November 2026"), on("2026-10-09", "The heron lease ends on 2026-11-03")) {
		t.Error("one date written two ways is two events")
	}
	if !twoEvents(on("2026-10-01", "Paid from 1 May 2026 to 3 May 2026"), on("2026-10-09", "Paid on 3 May 2026")) {
		t.Error("one of two dates is enough")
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

func stripped(text string) string { _, rest := stampOf(text); return rest }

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
