package runtime

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Two processes on one database: an edit one of them holds is not read into
// memory after the other took the message's deletion.
func TestReviewAnEditHeldInOneProcessIsNotReadAfterADeletionInAnother(t *testing.T) {
	bothOn(t)
	path := filepath.Join(t.TempDir(), "k.db")
	now := time.Unix(3000, 0)
	a, logA, pending := testReviser(t, &now)
	b, logB, _ := testReviser(t, &now)
	for _, m := range []*memoryReviser{a, b} {
		s, err := store.New(path, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		m.Store = s
	}
	if err := a.Revise(context.Background(), waEdit); err != nil {
		t.Fatal(err)
	}
	gone := waEdit
	gone.Kind, gone.Text = comms.RevisionDeleted, ""
	if err := b.Revise(context.Background(), gone); err != nil {
		t.Fatal(err)
	}
	if len(logB.gone) != 1 {
		t.Fatal("memory was not told of the deletion")
	}
	runPending(pending)
	if len(logA.again) != 0 {
		t.Errorf("after the deletion the first process read the old words into memory: %+v", logA.again)
	}
}
