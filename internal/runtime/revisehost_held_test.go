package runtime

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
	"go.uber.org/zap"
)

// downOnce fails its first re-reads, then reads.
type downOnce struct {
	rereadLog
	mu    sync.Mutex
	fails int
}

func (d *downOnce) Again(ctx context.Context, chat chatmemory.Chat, ms ...chatmemory.Message) error {
	d.mu.Lock()
	if d.fails > 0 {
		d.fails--
		d.mu.Unlock()
		return errors.New("the model is busy")
	}
	d.mu.Unlock()
	return d.rereadLog.Again(ctx, chat, ms...)
}

// A re-read that fails keeps the edit for the next flush.
func TestAFailedRereadKeepsTheEdit(t *testing.T) {
	bothOn(t)
	now := time.Now()
	m, _, pending := testReviser(t, &now)
	m.Store = testStore(t)
	down := &downOnce{fails: 1}
	m.Attach("whatsapp", down)
	if err := m.Revise(context.Background(), waEdit); err != nil {
		t.Fatal(err)
	}
	runPending(pending)
	if len(down.again) != 0 {
		t.Fatal("read while failing")
	}
	runPending(pending)
	if len(down.again) != 1 || down.again[0][0].Content != "meet at 5" {
		t.Fatalf("after the failure: %+v", down.again)
	}
	if rows, _ := m.Store.KVList(heldEditsGroup); len(rows) != 0 {
		t.Errorf("%d edits still kept once read", len(rows))
	}
}

// Held edits are kept in the store: a restart reads them again, and a
// deletion before it lets its edit go.
func TestHeldEditsOutliveARestart(t *testing.T) {
	bothOn(t)
	st := testStore(t)
	now := time.Now()
	first, _, _ := testReviser(t, &now)
	first.Store = st
	first.Attach("whatsapp", &rereadLog{})
	if err := first.Revise(context.Background(), waEdit); err != nil {
		t.Fatal(err)
	}
	gone := waEdit
	gone.MessageID = "M2"
	_ = first.Revise(context.Background(), gone)
	gone.Kind = "deleted"
	_ = first.Revise(context.Background(), gone)

	// The process stops before its flush; the next one starts.
	next := newMemoryReviser(zap.NewNop())
	var pending []func()
	next.After = func(_ time.Duration, f func()) { pending = append(pending, f) }
	next.Store = st
	log := &rereadLog{}
	next.Attach("whatsapp", log)
	runPending(&pending)
	if len(log.again) != 1 || len(log.again[0]) != 1 || log.again[0][0].ID != "M1" || log.again[0][0].Content != "meet at 5" {
		t.Fatalf("after the restart: %+v", log.again)
	}
	if !log.chats[0].IsGroup || log.chats[0].ID != "team@g.us" {
		t.Errorf("read again in %+v", log.chats[0])
	}
	if rows, _ := st.KVList(heldEditsGroup); len(rows) != 0 {
		t.Errorf("%d edits still kept once read", len(rows))
	}
}
