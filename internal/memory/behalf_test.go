package memory

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A change to memory that says not for whom it is made is refused by whatever
// changes one, so that a new tool or route cannot leave the rule out.
func TestAChangeThatSaysNotForWhomIsRefused(t *testing.T) {
	m := localManager(t)
	save := func(id string) {
		t.Helper()
		if _, err := m.Save(context.Background(), MemoryEntry{ID: id, Role: "fact", Content: "The harbour desk opens at nine " + id}); err != nil {
			t.Fatal(err)
		}
	}
	member := ChatSource("slack", "", "C1", "ana", "m1", time.Now())
	changes := map[string]func(ctx context.Context, id string) error{
		"Update": func(ctx context.Context, id string) error { return m.Update(ctx, id, "It opens at ten") },
		"Correct": func(ctx context.Context, id string) error {
			_, err := m.Correct(ctx, id, "It opens at ten")
			return err
		},
		"ForgetFact": func(ctx context.Context, id string) error { _, err := m.ForgetFact(ctx, id); return err },
		"Forget":     func(ctx context.Context, id string) error { return m.Forget(ctx, id) },
		"ReplaceFact": func(ctx context.Context, id string) error {
			_, err := m.ReplaceFact(ctx, id, "x", MemoryEntry{Content: "It opens at ten"})
			return err
		},
		"SaveInPlaceOf": func(ctx context.Context, id string) error {
			_, kept, err := m.SaveInPlaceOf(ctx, MemoryEntry{Role: "fact", Content: "Lunch is at one " + id}, id)
			return errors.Join(append(kept, err)...)
		},
		"MergeNow": func(ctx context.Context, _ string) error {
			_, err := m.MergeNow(ctx, "run", nil, MemoryEntry{})
			return err
		},
		"UndoMerges": func(ctx context.Context, _ string) error { _, err := m.UndoMerges(ctx, "run"); return err },
		"UndoMarks":  func(ctx context.Context, _ string) error { _, err := m.UndoMarks(ctx, "", time.Now()); return err },
	}
	for name, change := range changes {
		save(name)
		for who, ctx := range map[string]context.Context{
			"nobody":                 context.Background(),
			"a chat's turn":          WithSource(context.Background(), member),
			"a session's turn":       WithTurnOf(context.Background(), member),
			"a turn begun by upkeep": WithSource(WithEveryMemory(context.Background()), member),
		} {
			if err := change(ctx, name); !errors.Is(err, ErrNotThisChats) {
				t.Errorf("%s for %s: %v", name, who, err)
			}
		}
		if got, err := m.Recall(context.Background(), Query{Text: "harbour desk opens at nine " + name, TopK: 20}, TheOperator); err != nil || !holdsID(got, name) {
			t.Errorf("%s: the memory went (%v)", name, err)
		}
		if err := change(WithEveryMemory(context.Background()), name); errors.Is(err, ErrNotThisChats) {
			t.Errorf("%s for everybody: %v", name, err)
		}
	}
}

func holdsID(r Recalled, id string) bool {
	for _, h := range r.Results {
		if h.Entry.ID == id {
			return true
		}
	}
	return false
}
