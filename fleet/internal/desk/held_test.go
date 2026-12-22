package desk

import (
	"sync"
	"testing"
	"time"
)

// A slow look answers with the last answer at once, and looks again in the
// background only once that is stale.
func TestHeldCache(t *testing.T) {
	t.Parallel()
	var c heldCache
	var mu sync.Mutex
	now := time.Unix(1000, 0)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	answer, looks := "a", 0
	look := func() string { mu.Lock(); defer mu.Unlock(); looks++; return answer }
	changed := make(chan struct{}, 4)
	of := func() string { return c.of(7, clock, look, func() { changed <- struct{}{} }) }
	settled := func() {
		t.Helper()
		select {
		case <-changed:
		case <-time.After(5 * time.Second):
			t.Fatal("no change after a look")
		}
	}

	if got := of(); got != "" {
		t.Fatalf("first look = %q, want none yet", got)
	}
	settled()
	if got := of(); got != "a" {
		t.Fatalf("after the look = %q, want a", got)
	}
	mu.Lock()
	answer, now = "b", now.Add(heldTTL-time.Millisecond)
	mu.Unlock()
	if got := of(); got != "a" {
		t.Fatalf("within heldTTL = %q, want a", got)
	}
	mu.Lock()
	n := looks
	now = now.Add(time.Millisecond)
	mu.Unlock()
	if n != 1 {
		t.Fatalf("%d looks within heldTTL, want 1", n)
	}
	if got := of(); got != "a" {
		t.Fatalf("stale = %q, want a until the look answers", got)
	}
	settled()
	if got := of(); got != "b" {
		t.Fatalf("after the second look = %q, want b", got)
	}
}
