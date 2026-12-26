package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// failingOffsets fails the first write of a subscriber's offset, as a busy or
// locked database does.
type failingOffsets struct {
	*store.Store
	failed bool
}

func (f *failingOffsets) SetConsumerOffset(name, workspace string, seq int64) error {
	if !f.failed {
		f.failed = true
		return errors.New("database is locked")
	}
	return f.Store.SetConsumerOffset(name, workspace, seq)
}

// Review: a reservation whose offset could not be written. What is published
// between Reserve and Consume should still reach the subscriber.
func TestReviewAReservationThatCouldNotBeWrittenLosesNothing(t *testing.T) {
	s := testStore(t)
	mustPublish(t, newTestLog(t, s), EventUserDefined, 2) // an install with history
	l := NewLog(&failingOffsets{Store: s}, store.DefaultWorkspace, zap.NewNop())
	l.Reserve("late")
	mustPublish(t, l, EventUserDefined, 1) // while the agents start
	got := make(chan Event, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l.Consume(ctx, "late", nil, func(_ context.Context, e Event) error { got <- e; return nil })
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("the event published after the reservation never reached the subscriber")
	}
}
