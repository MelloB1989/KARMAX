package comms

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func accountsManager(t *testing.T, durable bool, ids ...string) ([]*fakeChannel, *store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "karmax.db")
	s, err := store.New(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	mgr := NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop())
	mgr.durableAck = durable
	var chs []*fakeChannel
	for _, id := range ids {
		ch := newFakeChannel(id, "slack")
		if err := mgr.Register(ch, "agent"); err != nil {
			t.Fatal(err)
		}
		chs = append(chs, ch)
	}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	if err := mgr.StartAll(ctx); err != nil {
		t.Fatal(err)
	}
	return chs, s, path
}

func handledBy(ch *fakeChannel, m Message) error {
	ack := make(chan error, 1)
	m.Done = func(err error) { ack <- err }
	ch.inbox <- m
	return <-ack
}

// Two accounts see one message under the provider's one id.
func TestTwoAccountsKeepTheirOwnCopyOfOneMessage(t *testing.T) {
	for _, durable := range []bool{false, true} {
		chs, s, _ := accountsManager(t, durable, "acct-a", "acct-b")
		for _, ch := range chs {
			if err := handledBy(ch, Message{ID: "1700.0001", ChannelID: "C1", Direction: Inbound, Content: "hi", Timestamp: time.Now().Add(time.Second)}); err != nil {
				t.Fatal(err)
			}
		}
		if n := inboundEvents(t, s); n != 2 {
			t.Errorf("durable=%v: both acknowledged, %d events, want 2", durable, n)
		}
	}
}

// A channel that never waits for Done (webhook chat) has already said 200.
func TestAChannelThatAnsweredAlreadyLosesNothingWhenTheMarkFails(t *testing.T) {
	for _, durable := range []bool{false, true} {
		chs, s, path := accountsManager(t, durable, "gchat")
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`DROP TABLE kv_memory`); err != nil {
			t.Fatal(err)
		}
		db.Close()
		chs[0].inbox <- Message{ID: "w1", ChannelID: "spaces/A", Direction: Inbound, Content: "hi", Timestamp: time.Now()}
		time.Sleep(500 * time.Millisecond)
		if n := inboundEvents(t, s); n != 1 {
			t.Errorf("durable=%v: %d events, want 1", durable, n)
		}
	}
}

// Switched off with a message stored, unpublished and unacknowledged.
func TestAMessageLeftPendingIsPublishedAfterTheSwitchIsOff(t *testing.T) {
	ch, s := startRepublishing(t, false, true)
	if err := handledBy(ch, Message{ID: "m1", ChannelID: "chat-1", Direction: Inbound, Content: "hello", Timestamp: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if n := inboundEvents(t, s); n != 1 {
		t.Fatalf("acknowledged, %d events, want 1", n)
	}
}
