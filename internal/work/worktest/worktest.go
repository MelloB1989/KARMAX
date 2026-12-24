// Package worktest is work's in-memory fake: the real rules on a database
// that lives in memory, so what a test sees is what the daemon does. It also
// has a fake of GitLoom's /v1/state.
package worktest

import (
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// Clock is a clock a test moves by hand.
type Clock struct {
	mu sync.Mutex
	at time.Time
}

func NewClock() *Clock { return &Clock{at: time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)} }

func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *Clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// New is an empty record, switched on, with a clock the test moves.
func New(t testing.TB) (*work.Engine, *Clock) {
	t.Helper()
	c := NewClock()
	return Open(t, Store(t, ":memory:"), c), c
}

// Store opens a database at path, ":memory:" for one that goes with the test.
func Store(t testing.TB, path string) *store.Store {
	t.Helper()
	st, err := store.New(path, zap.NewNop())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// Open is the record kept in st.
func Open(t testing.TB, st *store.Store, c *Clock) *work.Engine {
	t.Helper()
	return OpenAs(t, st, c, "test-install")
}

// OpenAs is Open for an install of its own, as on another machine.
func OpenAs(t testing.TB, st *store.Store, c *Clock, install string) *work.Engine {
	t.Helper()
	return work.New(st, work.Options{Mode: work.On, Claims: true, Now: c.Now, Install: install})
}
