package bus

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func TestHeldEventsAreDeliveredLater(t *testing.T) {
	db, err := store.New(filepath.Join(t.TempDir(), "b.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	l := NewLog(db, store.DefaultWorkspace, zap.NewNop())
	var held atomic.Bool
	held.Store(true)
	l.Hold(held.Load)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan string, 4)
	l.Consume(ctx, "s", nil, func(_ context.Context, e Event) error { got <- e.ID; return nil })
	e := NewEvent(EventCommsMessage, "main", nil)
	if err := l.Publish(e); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-got:
		t.Fatalf("%s was delivered while held", id)
	case <-time.After(700 * time.Millisecond):
	}
	if !l.Held() {
		t.Error("not said to be held")
	}
	held.Store(false)
	if l.Held() || (&Log{}).Held() {
		t.Error("said to be held")
	}
	select {
	case id := <-got:
		if id != e.ID {
			t.Errorf("delivered %s", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("never delivered")
	}
}
