package memmerge

import (
	"context"
	"errors"
	"testing"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/memory"
)

// waitingMem answers SaveInPlaceOf as the manager does with the outbox on.
type waitingMem struct {
	saved  memory.Saved
	err    error
	kept   map[string]bool // originals that stay
	forgot []string
}

func (w *waitingMem) SaveInPlaceOf(_ context.Context, _ memory.MemoryEntry, handles ...string) (memory.Saved, []error, error) {
	if w.err != nil {
		return memory.Saved{}, nil, w.err
	}
	kept := make([]error, len(handles))
	for i, h := range handles {
		if w.kept[h] {
			kept[i] = memory.ErrKept
		}
	}
	return w.saved, kept, nil
}

func (w *waitingMem) TakeBack(s memory.Saved) (bool, error) {
	w.forgot = append(w.forgot, s.ID)
	return s.State == memory.SaveQueued, nil
}

func TestAMergeWithTheOutbox(t *testing.T) {
	queued := memory.Saved{State: memory.SaveQueued, ID: "mo_new"}
	same := memory.Saved{State: memory.SaveSame, Of: "facts/context/a.md"}
	for name, c := range map[string]struct {
		w       waitingMem
		deleted int
		forgot  []string // what is taken back
	}{
		"all go":                     {w: waitingMem{saved: queued}, deleted: 3},
		"it says what one says":      {w: waitingMem{saved: same, kept: map[string]bool{"facts/context/a.md": true}}, deleted: 2},
		"one may go":                 {w: waitingMem{saved: queued, kept: map[string]bool{"facts/context/a.md": true, "facts/context/b.md": true}}, deleted: 1},
		"none may go":                {w: waitingMem{saved: queued, kept: map[string]bool{"facts/context/a.md": true, "facts/context/b.md": true, "facts/context/c.md": true}}, forgot: []string{"mo_new"}},
		"none may go, already there": {w: waitingMem{saved: same, kept: map[string]bool{"facts/context/a.md": true, "facts/context/b.md": true, "facts/context/c.md": true}}, forgot: []string{""}},
		"refused":                    {w: waitingMem{err: errors.New("safety: refusing")}},
	} {
		t.Run(name, func(t *testing.T) {
			mg := &Merger{cfg: Config{Namespace: "ns"}, log: zap.NewNop(), waiting: &c.w}
			got, _ := mg.applyOne(cluster{subject: "desk", category: "context", importance: "medium", fact: "The desk opens at ten.",
				ids: []string{"facts/context/a.md", "facts/context/b.md", "facts/context/c.md"}})
			if got != c.deleted {
				t.Errorf("deleted %d, want %d", got, c.deleted)
			}
			if len(c.w.forgot) != len(c.forgot) || len(c.forgot) > 0 && c.w.forgot[0] != c.forgot[0] {
				t.Errorf("taken back %v, want %v", c.w.forgot, c.forgot)
			}
		})
	}
}
