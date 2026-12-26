package memory

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
)

const (
	mergeDoc = "facts/projects/heron.md"
	mergeOne = "The heron checklist lives in the shared drive"
	mergeTwo = "The heron checklist lives in the shared drive for engineers"
	mergeNew = "The heron checklist for engineers lives in the shared drive"
)

func mergeRig(t *testing.T) *outRig {
	for _, k := range []string{"KARMAX_MEMORY_FACTS", "KARMAX_MEMORY_RECONCILE", "KARMAX_MEMORY_CAPTURE", "KARMAX_MEMORY_PEOPLE_DIRS"} {
		t.Setenv(k, "")
	}
	r := newOutRig(t)
	r.st.files[mergeDoc] = "## 2026-10-01\n\n" + mergeOne + "\n\n## 2026-10-05\n\nLunch is on the terrace\n\n## 2026-10-09\n\n" + mergeTwo
	return r
}

func (r *outRig) mergeDocs() (out map[string]string) {
	r.st.set(func() { out = maps.Clone(r.st.files) })
	return
}

func mergeNotes(t *testing.T, r *outRig) []MergeNote {
	t.Helper()
	got, err := r.m.MergeNotes(context.Background(), []string{mergeDoc + "#2026-10-01", mergeDoc + "#2026-10-09"})
	if err != nil || got[0].Hold+got[1].Hold != "" || got[0].Text != mergeOne || got[1].Text != mergeTwo {
		t.Fatalf("%+v %v", got, err)
	}
	return got
}

func mergedEntry(text string) MemoryEntry {
	return MemoryEntry{Role: "system", Content: "[context][medium] " + text, Tags: []string{"heron", "merged"}, Category: "context", Importance: 2, Source: Internal("test")}
}

func (r *outRig) says(text string) (n int) {
	for _, doc := range r.mergeDocs() {
		for _, f := range splitFacts(doc) {
			if SameFact(f.text(), text) {
				n++
			}
		}
	}
	return
}

// In GitLoom: merged and undone through the outbox, sent before the undo or not.
func TestAMergeInGitLoomIsUndoneToTheLetter(t *testing.T) {
	for name, tc := range map[string]struct {
		text string
		sent bool
	}{"sent": {mergeNew, true}, "not sent yet": {mergeNew, false}, "a note's own words": {mergeTwo, true}, "own words, not sent": {mergeTwo, false}} {
		t.Run(name, func(t *testing.T) {
			r := mergeRig(t)
			before := r.mergeDocs()
			if _, err := r.m.MergeNow(context.Background(), "run-1", mergeNotes(t, r), mergedEntry(tc.text)); err != nil {
				t.Fatal(err)
			}
			if tc.sent {
				r.settle()
				if r.says(mergeOne) != 0 || r.says(tc.text) != 1 || r.says("Lunch is on the terrace") != 1 {
					t.Fatalf("after the merge: %q", r.mergeDocs())
				}
			}
			got, err := r.m.UndoMerges(context.Background(), "run-1")
			if err != nil || len(got) != 1 || got[0].Why != "" {
				t.Fatalf("%+v %v", got, err)
			}
			r.settle()
			if after := r.mergeDocs(); !maps.Equal(before, after) {
				t.Fatalf("before %q\nafter  %q", before, after)
			}
		})
	}
}

// A merged text within the words of an original, in the same file, is a note of
// its own before that original goes.
func TestAMergedTextWithinAnOriginalIsNotLost(t *testing.T) {
	r := mergeRig(t)
	const file = "facts/context/heron.md"
	r.st.files = map[string]string{file: "## 2026-10-01\n\n" + mergeOne + "\n\n## 2026-10-09\n\nNote: " + mergeTwo + "."}
	before := r.mergeDocs()
	notes, err := r.m.MergeNotes(context.Background(), []string{file + "#2026-10-01", file + "#2026-10-09"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.MergeNow(context.Background(), "run-1", notes, mergedEntry(mergeTwo)); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if docs := r.mergeDocs(); r.says(mergeTwo) != 1 || r.says(mergeOne) != 0 || len(docs) != 1 {
		t.Fatalf("%q", docs)
	}
	if _, err := r.m.UndoMerges(context.Background(), "run-1"); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if after := r.mergeDocs(); !maps.Equal(before, after) {
		t.Fatalf("before %q\nafter  %q", before, after)
	}
}

// A crash after any step loses no note, and the next run takes the merge back.
func TestAMergeCutOffIsTakenBack(t *testing.T) {
	for _, step := range []string{"written down", "merged note queued", "one original queued to go", "sent"} {
		t.Run(step, func(t *testing.T) {
			r := mergeRig(t)
			ctx, before, notes := context.Background(), r.mergeDocs(), mergeNotes(t, r)
			raw, _ := json.Marshal(notes)
			e := mergedEntry(mergeNew)
			into, _ := json.Marshal(mergedInto{Path: PathFor(e, nil), Text: mergeNew})
			if err := r.db.AddMergeUndo(store.MergeUndo{ID: "m", Namespace: "test-ns", Run: "run-1", State: store.MergeBegun, Merged: string(into), Notes: string(raw)}); err != nil {
				t.Fatal(err)
			}
			if step != "written down" {
				saved, err := r.m.addWith(e, nil)
				if err != nil {
					t.Fatal(err)
				}
				if step != "merged note queued" {
					if err := r.m.inPlaceOf(ctx, notes[0].Handle, saved); err != nil {
						t.Fatal(err)
					}
				}
			}
			if step == "sent" {
				r.settle()
			}
			r.restart(true)
			if n, err := r.m.FinishMerges(ctx); err != nil || n != 1 {
				t.Fatalf("%d %v", n, err)
			}
			r.restart(true)
			if n, err := r.m.FinishMerges(ctx); err != nil || n != 0 {
				t.Fatalf("again: %d %v", n, err)
			}
			r.settle()
			if after := r.mergeDocs(); !maps.Equal(before, after) {
				t.Fatalf("before %q\nafter  %q", before, after)
			}
		})
	}
}

// The originals stay until the store shows the merged note, and for good when
// it refuses it.
func TestARefusedMergeLosesNothing(t *testing.T) {
	r := mergeRig(t)
	r.st.refuse = func(content string) int {
		if strings.Contains(content, mergeNew) {
			return 400
		}
		return 0
	}
	if _, err := r.m.MergeNow(context.Background(), "run-1", mergeNotes(t, r), mergedEntry(mergeNew)); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		r.pass()
		r.clock.advance(5 * 60e9)
		if r.says(mergeOne) != 1 || r.says(mergeTwo) != 1 {
			t.Fatalf("an original went: %q", r.mergeDocs())
		}
	}
}

func TestANoteWithAWriteOnItsWayIsHeld(t *testing.T) {
	r := mergeRig(t)
	if err := r.m.inPlaceOf(context.Background(), mergeDoc+"#2026-10-05", Saved{State: SaveStored}); err != nil {
		t.Fatal(err)
	}
	got, err := r.m.MergeNotes(context.Background(), []string{mergeDoc + "#2026-10-01"})
	if err != nil || got[0].Hold == "" || !got[0].Passing {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestAMarkedOrUncomparedNoteIsHeld(t *testing.T) {
	for name, c := range map[string]store.NoteChange{
		"open": {Said: []store.SaidRow{{ID: "s", Namespace: "test-ns", Doc: docKey("test-ns", mergeDoc), Path: mergeDoc, Fact: factHash(mergeOne), At: 1, Open: 1}}},
		"outdated": {Marks: []store.MarkRow{{ID: "k", Namespace: "test-ns", Kind: store.MarkOutdated,
			Old: store.MarkSide{Doc: docKey("test-ns", mergeDoc), Fact: factHash(mergeOne)}, New: store.MarkSide{Doc: "x", Fact: "y"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			r := mergeRig(t)
			c.Namespace, c.Seen = "test-ns", -1
			if err := r.db.SaveNoteChange(c); err != nil {
				t.Fatal(err)
			}
			got, err := r.m.MergeNotes(context.Background(), []string{mergeDoc + "#2026-10-01", mergeDoc + "#2026-10-09"})
			if err != nil || got[0].Hold == "" || got[1].Hold != "" {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}

func TestWithoutTheOutboxNothingInGitLoomIsMerged(t *testing.T) {
	r := mergeRig(t)
	notes := mergeNotes(t, r)
	r.restart(false)
	if _, err := r.m.MergeNow(context.Background(), "run-1", notes, mergedEntry(mergeNew)); err == nil {
		t.Fatal("merged without the outbox")
	}
}

// A deleted message is not kept in the undo of a merge.
func TestADeletedMessageLeavesTheUndo(t *testing.T) {
	for _, tc := range []struct {
		id   string
		left int
	}{{"comms:wa:C1/m1", 0}, {"comms:wa:C1/m2", 1}} {
		r := mergeRig(t)
		src, _ := json.Marshal(Source{Channel: "whatsapp", Account: "wa", Chat: "C1", MessageID: "m1", Audience: AudienceOperator})
		if err := r.db.AddMemorySources([]store.MemorySourceRow{{ID: "s", Namespace: "test-ns", Doc: docKey("test-ns", mergeDoc), Fact: factHash(mergeOne), Source: string(src)}}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.m.MergeNow(context.Background(), "run-1", mergeNotes(t, r), mergedEntry(mergeNew)); err != nil {
			t.Fatal(err)
		}
		if err := r.db.ScrubWords(store.Scrub{Chat: "C1", EventIDs: []string{tc.id}}); err != nil {
			t.Fatal(err)
		}
		if rows, err := r.db.MergeUndos("test-ns", "run-1"); err != nil || len(rows) != tc.left {
			t.Errorf("%s: %d rows, want %d (%v)", tc.id, len(rows), tc.left, err)
		}
	}
}
