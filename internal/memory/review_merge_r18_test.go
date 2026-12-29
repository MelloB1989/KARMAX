package memory

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
)

// r18Merged merges a note of another file into the file a, bringing a link, a
// cue and a tag there.
func r18Merged(t *testing.T) (*outRig, string, string) {
	r := mergeRig(t)
	a, b := "facts/projects/heron.md", "facts/reference/heron.md"
	r.st.files = map[string]string{a: "## 2026-10-01 list\n\n" + mergeOne + "\n\n## 2026-10-05 lunch\n\nLunch is on the terrace", b: mergeTwo}
	r.st.related = map[string][]string{a: {"facts/people/priya.md"}, b: {"facts/people/omar.md"}}
	r.st.supersedes = map[string]string{}
	ctx := context.Background()
	notes, err := r.m.MergeNotes(ctx, []string{a + "#" + serverSlug("2026-10-01 list"), b})
	if err != nil || notes[0].Hold+notes[1].Hold != "" {
		t.Fatalf("%+v %v", notes, err)
	}
	e := mergedEntry(mergeNew)
	e.File, e.Tags = a, append(e.Tags, "omar")
	if _, err := r.m.MergeNow(WithEveryMemory(ctx), "run-1", notes, e); err != nil {
		t.Fatal(err)
	}
	r.settle()
	return r, a, b
}

// Somebody files another note there with the link and the tag the merge brought.
func TestR18AnUndoLeavesTheLinkAndTagOfALaterNote(t *testing.T) {
	r, a, _ := r18Merged(t)
	later := MemoryEntry{Role: "system", Content: "Omar has the heron door code", Tags: []string{"heron", "omar"}, Category: "context", Importance: 2,
		File: a, Related: []string{"facts/people/omar.md"}, Source: Internal("test")}
	if _, err := r.m.addWith(later, nil); err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.st.set(func() { t.Logf("before the undo: links %q tags %q", r.st.related[a], r.st.last[a].Tags) })
	if _, err := r.m.UndoMerges(WithEveryMemory(context.Background()), "run-1"); err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.st.set(func() {
		t.Logf("after the undo:  links %q tags %q", r.st.related[a], r.st.last[a].Tags)
		if !slices.Contains(r.st.related[a], "facts/people/omar.md") {
			t.Error("the later note's link went with the undo")
		}
		if !strings.Contains(r.st.files[a], "door code") {
			t.Error("the later note went")
		}
	})
}

// A cut merge, and the operator forgets one of the originals before the next run.
func TestR18AnOriginalForgottenAfterACut(t *testing.T) {
	r := mergeRig(t)
	ctx, notes := context.Background(), mergeNotes(t, r)
	if _, err := r.m.MergeNow(WithEveryMemory(ctx), "run-1", notes, mergedEntry(mergeNew)); err != nil {
		t.Fatal(err)
	}
	rows, _ := r.db.MergeUndos("test-ns", "run-1")
	if err := r.db.SetMergeUndo(rows[0].ID, store.MergeBegun); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if n, err := r.m.FinishMerges(WithEveryMemory(ctx)); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	r.settle()
	if r.says(mergeOne) != 1 || r.says(mergeTwo) != 1 || r.says(mergeNew) != 0 {
		t.Fatalf("a cut merge that nobody touched is not taken back: %q", r.mergeDocs())
	}
}

// A second undo, and an undo cut in the middle and gone on with.
func TestR18UndoCutAndGoneOnWith(t *testing.T) {
	r, a, b := r18Merged(t)
	rows, _ := r.db.MergeUndos("test-ns", "run-1")
	if _, err := r.m.UndoMerges(WithEveryMemory(context.Background()), "run-1"); err != nil {
		t.Fatal(err)
	}
	if err := r.db.SetMergeUndo(rows[0].ID, store.MergeUndoing); err != nil {
		t.Fatal(err)
	}
	r.restart(true)
	if _, err := r.m.FinishMerges(WithEveryMemory(context.Background())); err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.st.set(func() {
		if strings.Count(r.st.files[a], mergeOne) < 1 || !strings.Contains(r.st.files[b], mergeTwo) || strings.Contains(r.st.files[a], mergeNew) {
			t.Errorf("%q", r.st.files)
		}
		t.Logf("%q %q", r.st.files, r.st.related)
	})
}
