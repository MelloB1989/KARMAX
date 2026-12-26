package bus

import (
	"context"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

// Review 2: a reservation whose offset could not be written, on an install
// with nothing in its log yet (head 0). What is published between Reserve and
// Consume should still reach the subscriber.
func TestReview2AReservationAtAnEmptyLogThatCouldNotBeWrittenLosesNothing(t *testing.T) {
	s := testStore(t)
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
