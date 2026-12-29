package memory

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
)

// cut makes the merge of mergeRig's two notes and leaves it as a crash right
// before the last write would: everything queued, the state still "begun".
func r17Cut(t *testing.T, r *outRig) {
	t.Helper()
	if _, err := r.m.MergeNow(WithEveryMemory(context.Background()), "run-1", mergeNotes(t, r), mergedEntry(mergeNew)); err != nil {
		t.Fatal(err)
	}
	rows, _ := r.db.MergeUndos("test-ns", "run-1")
	if err := r.db.SetMergeUndo(rows[0].ID, store.MergeBegun); err != nil {
		t.Fatal(err)
	}
	r.restart(true)
	r.settle()
	if r.says(mergeNew) != 1 || r.says(mergeOne)+r.says(mergeTwo) != 0 {
		t.Fatalf("%q", r.mergeDocs())
	}
}

// After a crash the outbox finishes the merge. The operator forgets the merged
// note before the next run: the originals may not come back.
func TestR17ForgottenAfterACutMerge(t *testing.T) {
	r := mergeRig(t)
	r17Cut(t, r)
	if ok, err := r.m.ForgetFact(WithEveryMemory(context.Background()), PathFor(mergedEntry(mergeNew), nil)); err != nil || !ok {
		t.Fatal(ok, err)
	}
	r.settle()
	n, err := r.m.FinishMerges(WithEveryMemory(context.Background()))
	r.settle()
	if r.says(mergeOne)+r.says(mergeTwo) != 0 {
		t.Errorf("FinishMerges (%d, %v) brought back what the operator forgot: %q", n, err, r.mergeDocs())
	}
}

func TestR17CorrectedAfterACutMerge(t *testing.T) {
	r := mergeRig(t)
	r17Cut(t, r)
	path := PathFor(mergedEntry(mergeNew), nil)
	r.st.set(func() { r.st.files[path] = "The heron checklist moved to the wiki" })
	r.restart(true)
	_, _ = r.m.FinishMerges(WithEveryMemory(context.Background()))
	r.settle()
	if r.says(mergeOne)+r.says(mergeTwo) != 0 {
		t.Errorf("the old words stand beside the correction: %q", r.mergeDocs())
	}
}

func TestR17ForgottenThenUndone(t *testing.T) {
	r := mergeRig(t)
	if _, err := r.m.MergeNow(WithEveryMemory(context.Background()), "run-1", mergeNotes(t, r), mergedEntry(mergeNew)); err != nil {
		t.Fatal(err)
	}
	r.settle()
	_, _ = r.m.ForgetFact(WithEveryMemory(context.Background()), PathFor(mergedEntry(mergeNew), nil))
	u, err := r.m.UndoMerges(WithEveryMemory(context.Background()), "run-1") // the removal still waits
	r.settle()
	t.Log(u, err)
	if r.says(mergeOne)+r.says(mergeTwo) != 0 {
		t.Errorf("%q", r.mergeDocs())
	}
}

// A document's links are lost when its only note goes and is put back.
func TestR17LinksAreKept(t *testing.T) {
	r := mergeRig(t)
	a, b := "facts/projects/heron.md", "facts/reference/heron.md"
	r.st.files = map[string]string{a: mergeOne, b: mergeTwo}
	r.st.related = map[string][]string{a: {"facts/people/priya.md"}, b: {"facts/people/omar.md"}}
	r.st.supersedes = map[string]string{}
	notes, err := r.m.MergeNotes(context.Background(), []string{a, b})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.MergeNow(WithEveryMemory(context.Background()), "run-1", notes, mergedEntry(mergeNew)); err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.st.set(func() {
		if got := r.st.related[PathFor(mergedEntry(mergeNew), nil)]; len(got) != 2 {
			t.Errorf("the merged note has the links %q", got)
		}
		r.st.related = map[string][]string{}
	})
	if _, err := r.m.UndoMerges(WithEveryMemory(context.Background()), "run-1"); err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.st.set(func() {
		if len(r.st.related[a]) != 1 || len(r.st.related[b]) != 1 {
			t.Errorf("after the undo: %q", r.st.related)
		}
	})
}

// A fact that outdated the merged one still does after the undo.
func TestR17MarkOnTheMergedNote(t *testing.T) {
	r := mergeRig(t)
	if _, err := r.m.MergeNow(WithEveryMemory(context.Background()), "run-1", mergeNotes(t, r), mergedEntry(mergeNew)); err != nil {
		t.Fatal(err)
	}
	r.settle()
	path := PathFor(mergedEntry(mergeNew), nil)
	if err := r.db.SaveNoteChange(store.NoteChange{Namespace: "test-ns", Seen: -1, At: 5, Marks: []store.MarkRow{{ID: "k", Namespace: "test-ns", Kind: store.MarkOutdated,
		Old: store.MarkSide{Doc: docKey("test-ns", path), Fact: factHash(mergeNew)}, New: store.MarkSide{Doc: "x", Fact: "y"}}}}); err != nil {
		t.Fatal(err)
	}
	u, err := r.m.UndoMerges(WithEveryMemory(context.Background()), "run-1")
	if err != nil {
		t.Fatal(err)
	}
	if u[0].Why == "" {
		t.Error("the originals are back and nothing marks them outdated")
	}
}

// Somebody else said the merged words since: their telling stays after an undo.
func TestR17SaidByAnotherSince(t *testing.T) {
	r := mergeRig(t)
	if _, err := r.m.MergeNow(WithEveryMemory(context.Background()), "run-1", mergeNotes(t, r), mergedEntry(mergeNew)); err != nil {
		t.Fatal(err)
	}
	r.settle()
	path := PathFor(mergedEntry(mergeNew), nil)
	src := ChatSource("whatsapp", "wa", "C9", "p9", "m9", r.clock.now())
	if err := r.db.AddMemorySources(sourceRows("test-ns", path, mergeNew, src, r.clock.now())); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.UndoMerges(WithEveryMemory(context.Background()), "run-1"); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if r.says(mergeNew) == 0 {
		t.Error("the telling of another chat went with the undo")
	}
}

// Where the merged note is filed, for notes of people filed flat.
func TestR17WhereItIsFiled(t *testing.T) {
	for _, tag := range []string{"priya", "heron"} {
		t.Log(PathFor(MemoryEntry{Role: "system", Content: "[context][medium] x", Tags: []string{tag, "merged"}, Category: "context"}, nil))
	}
}

// Two processes: R17_STEP=make (round10) leaves the rows waiting; the older
// program sends them. R17_KIND is merge or undo.
func TestR17MakeForOld(t *testing.T) {
	dir := os.Getenv("R17_DIR")
	if dir == "" {
		t.Skip()
	}
	r := mergeRig(t)
	const file = "facts/context/heron.md"
	if os.Getenv("R17_KIND") == "merge" {
		r.st.files = map[string]string{file: "## 2026-10-01\n\n" + mergeOne + "\n\n## 2026-10-09\n\nNote: " + mergeTwo + "."}
	} else {
		r.st.files = map[string]string{file: "## 2026-10-01\n\n" + mergeOne + "\n\n## 2026-10-09\n\n" + mergeTwo}
	}
	notes, err := r.m.MergeNotes(context.Background(), []string{file + "#2026-10-01", file + "#2026-10-09"})
	if err != nil {
		t.Fatal(err)
	}
	text := mergeTwo
	if os.Getenv("R17_KIND") == "undo" {
		text = "Note: " + mergeOne + ", " + mergeTwo
	}
	if _, err := r.m.MergeNow(WithEveryMemory(context.Background()), "run-1", notes, mergedEntry(text)); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("R17_KIND") == "undo" {
		r.settle()
		if _, err := r.m.UndoMerges(WithEveryMemory(context.Background()), "run-1"); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := json.Marshal(r.mergeDocs())
	_ = os.WriteFile(dir+"/files.json", b, 0o600)
	if _, err := r.db.DB().Exec("VACUUM INTO '" + dir + "/k.db'"); err != nil {
		t.Fatal(err)
	}
	t.Log(strings.ReplaceAll(string(b), "\\n", " | "))
}
