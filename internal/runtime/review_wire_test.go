package runtime

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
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

// slowReread is memory in one process, which takes its time over an edit.
type slowReread struct {
	*rereadLog
	during func()
}

func (s *slowReread) Again(ctx context.Context, chat chatmemory.Chat, ms ...chatmemory.Message) error {
	if f := s.during; f != nil {
		s.during = nil
		f()
	}
	return s.rereadLog.Again(ctx, chat, ms...)
}

// Two processes hold two edits of one message: whichever reads first, and
// however slowly, memory reads the later one last.
func TestTheLaterOfTwoEditsHeldInTwoProcessesIsReadLast(t *testing.T) {
	later := waEdit
	later.Text, later.At = "meet at 6", waEdit.At.Add(time.Minute)
	for _, slow := range []bool{false, true} {
		bothOn(t)
		path := filepath.Join(t.TempDir(), "k.db")
		now := time.Unix(3000, 0)
		a, log, pendingA := testReviser(t, &now)
		b, _, pendingB := testReviser(t, &now)
		for _, m := range []*memoryReviser{a, b} {
			s, err := store.New(path, zap.NewNop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close() })
			m.Store = s
		}
		b.Attach("whatsapp", log)
		tell := func(m *memoryReviser, r comms.Revised) {
			if err := m.Revise(context.Background(), r); err != nil {
				t.Fatal(err)
			}
		}
		if slow {
			a.Attach("whatsapp", &slowReread{rereadLog: log, during: func() { tell(b, later); runPending(pendingB) }})
		}
		tell(a, waEdit)
		if !slow {
			tell(b, later)
			tell(a, waEdit) // told again, late
		}
		runPending(pendingA)
		runPending(pendingB)
		if n := len(log.again); n == 0 || log.again[n-1][0].Content != "meet at 6" {
			t.Errorf("slow %v: memory read %+v; want the later edit last", slow, log.again)
		}
		if rows, _ := a.Store.KVList(heldEditsGroup); len(rows) != 0 {
			t.Errorf("slow %v: %d edits still kept once read", slow, len(rows))
		}
	}
}
