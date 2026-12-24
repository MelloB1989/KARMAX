package circle

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"
)

type poolRig struct {
	mu     sync.Mutex
	now    time.Time
	closed []string
}

func (r *poolRig) pool(max int) *Pool {
	return &Pool{Max: max, Idle: 30 * time.Minute,
		Now:   func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now },
		Close: func(k string) { r.mu.Lock(); r.closed = append(r.closed, k); r.mu.Unlock() }}
}

func (r *poolRig) advance(d time.Duration) { r.mu.Lock(); r.now = r.now.Add(d); r.mu.Unlock() }

func (r *poolRig) gone() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.closed)
}

// Never more than Max alive: a fifth circle closes the longest idle.
func TestAFifthCircleClosesTheLongestIdle(t *testing.T) {
	r := &poolRig{now: testTime}
	p := r.pool(4)
	for _, k := range []string{"a", "b", "c", "d"} {
		done, err := p.Take(context.Background(), k)
		if err != nil {
			t.Fatal(err)
		}
		r.advance(time.Minute)
		done()
	}
	// b speaks again, so a has waited longest.
	done, _ := p.Take(context.Background(), "b")
	done()
	done, _ = p.Take(context.Background(), "e")
	done()
	if got := r.gone(); !slices.Equal(got, []string{"a"}) || p.Alive() != 4 {
		t.Fatalf("closed %v, %d alive", got, p.Alive())
	}
}

// With every session in a turn, a new circle's turn waits, and goes once one
// ends; it is not dropped, and nothing busy is closed.
func TestATurnWaitsWhenEverySessionIsBusy(t *testing.T) {
	r := &poolRig{now: testTime}
	p := r.pool(2)
	d1, _ := p.Take(context.Background(), "a")
	d2, _ := p.Take(context.Background(), "b")
	got := make(chan error, 1)
	go func() {
		done, err := p.Take(context.Background(), "c")
		if err == nil {
			done()
		}
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("it did not wait: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if len(r.gone()) != 0 {
		t.Fatalf("a busy session was closed: %v", r.gone())
	}
	d2()
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("it never went")
	}
	if !slices.Equal(r.gone(), []string{"b"}) {
		t.Fatalf("closed %v", r.gone())
	}
	d1()
	// Its own circle's second turn takes the same session, alive.
	d, _ := p.Take(context.Background(), "a")
	d()
}

// A turn gives up only with its caller.
func TestAWaitingTurnGivesUpOnlyWithItsCaller(t *testing.T) {
	r := &poolRig{now: testTime}
	p := r.pool(1)
	d, _ := p.Take(context.Background(), "a")
	defer d()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := p.Take(ctx, "b"); err == nil {
		t.Fatal("it went while a turn held the only session")
	}
}

// Idle for 30 minutes, it closes; at 29 it does not; a busy one never.
func TestAnIdleSessionClosesAfterThirtyMinutes(t *testing.T) {
	r := &poolRig{now: testTime}
	p := r.pool(4)
	d, _ := p.Take(context.Background(), "idle")
	d()
	busy, _ := p.Take(context.Background(), "busy")
	r.advance(29 * time.Minute)
	p.Reap()
	if len(r.gone()) != 0 {
		t.Fatalf("closed early: %v", r.gone())
	}
	r.advance(time.Minute)
	p.Reap()
	if !slices.Equal(r.gone(), []string{"idle"}) {
		t.Fatalf("closed %v", r.gone())
	}
	busy()
}
