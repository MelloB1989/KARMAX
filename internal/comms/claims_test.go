package comms

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// twoRuns is two runs of the manager over one database.
func twoRuns(t *testing.T) (*Manager, *Manager, *store.Store) {
	t.Helper()
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	path := filepath.Join(t.TempDir(), "k.db")
	var ms []*Manager
	var first *store.Store
	for i := 0; i < 2; i++ {
		s, err := store.New(path, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		if first == nil {
			first = s
		}
		ms = append(ms, NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop()))
	}
	return ms[0], ms[1], first
}

var owed = Outgoing{Service: "gchat", Account: "me@example.com", Target: "spaces/A", Text: "The report is ready."}

// endRun makes a run's process gone, as a crash and restart do.
func endRun(t *testing.T, s *store.Store, m *Manager) {
	t.Helper()
	if err := s.KVDelete(runsGroup, m.runID()); err != nil {
		t.Fatal(err)
	}
}

// A claim is written, as pending and owned by its run, before the provider
// is called; while that run lives nobody else sends the message.
func TestAClaimIsWrittenBeforeTheProviderAndHeldWhileItsRunLives(t *testing.T) {
	a, b, _ := twoRuns(t)
	p, err := a.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := a.store.KVList(sendsGroup)
	if len(rows) != 1 {
		t.Fatalf("%d ledger entries after Begin, want the claim", len(rows))
	}
	if r := mustRecord(t, rows[0].Value); r.State != SendPending || r.Owner == "" || r.Claim == "" || r.Wire {
		t.Fatalf("claim %+v, want pending, owned, not yet at the provider", r)
	}
	if _, err := b.Begin(context.Background(), owed); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("another run while the first lives: %v, want refused", err)
	}
	p.Done(nil)
}

// A run that died before calling the provider leaves a claim the next run
// takes over at once; one that died while calling it leaves an unknown
// outcome.
func TestAClaimOfADeadRunIsTakenOverOnlyIfItNeverReachedTheProvider(t *testing.T) {
	a, b, s := twoRuns(t)
	if _, err := a.Begin(context.Background(), owed); err != nil {
		t.Fatal(err)
	}
	endRun(t, s, a) // crashed before the provider was called
	p, err := b.Begin(context.Background(), owed)
	if err != nil {
		t.Fatalf("restart: %v, want the claim taken over", err)
	}
	if err := p.Sending(); err != nil {
		t.Fatal(err)
	}
	endRun(t, s, b) // crashed while calling the provider
	c, _, _ := twoRuns(t)
	c.store, c.run = s, run{}
	if _, err := c.Begin(context.Background(), owed); !errors.Is(err, ErrUnknownOutcome) {
		t.Fatalf("after a crash at the provider: %v, want ErrUnknownOutcome", err)
	}
}

// Two runs settle one unknown outcome at once, each asking the provider,
// slowly: only one may send.
func TestASlowLookupDoesNotLetTwoRunsSend(t *testing.T) {
	a, b, _ := twoRuns(t)
	p, err := a.Begin(context.Background(), owed)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Sending()
	p.Done(ErrUnknownOutcome)
	pastTheWire(t, a.store)
	o := owed
	o.Check = func(context.Context, time.Time) (bool, error) {
		time.Sleep(200 * time.Millisecond)
		return false, nil // the provider does not have it
	}
	var sent atomic.Int32
	var wg sync.WaitGroup
	for _, m := range []*Manager{a, b} {
		wg.Add(1)
		go func(m *Manager) {
			defer wg.Done()
			if p, err := m.Begin(context.Background(), o); err == nil {
				_ = p.Sending()
				sent.Add(1)
				time.Sleep(300 * time.Millisecond)
				p.Done(nil)
			}
		}(m)
	}
	wg.Wait()
	if n := sent.Load(); n != 1 {
		t.Fatalf("%d runs sent, want one", n)
	}
}

// A claim that cannot be written means no send.
func TestNoSendWhenTheClaimCannotBeWritten(t *testing.T) {
	a, _, s := twoRuns(t)
	_ = a.runID()
	_ = s.Close()
	a.store = s
	if _, err := a.Begin(context.Background(), owed); err == nil {
		t.Fatal("a send went ahead without its claim")
	}
}
