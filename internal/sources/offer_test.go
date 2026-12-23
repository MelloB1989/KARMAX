package sources

import (
	"errors"
	"testing"
	"time"
)

// An item is marked seen only once it is published: a failed publish leaves
// it new, so the next poll publishes it.
func TestAnItemIsSeenOnlyAfterItIsPublished(t *testing.T) {
	kv := map[string]string{}
	s := Seen{Group: "src-test", Get: func(g, k string) (string, bool, error) { v, ok := kv[g+"/"+k]; return v, ok, nil },
		Set: func(g, k, v string, _ time.Duration) error { kv[g+"/"+k] = v; return nil }}
	down := errors.New("bus down")
	if ok, err := s.Offer("n-1", func() error { return down }); ok || !errors.Is(err, down) {
		t.Fatalf("failed publish = %v, %v", ok, err)
	}
	calls := 0
	publish := func() error { calls++; return nil }
	if ok, err := s.Offer("n-1", publish); !ok || err != nil {
		t.Fatalf("retry after a failed publish = %v, %v", ok, err)
	}
	if ok, _ := s.Offer("n-1", publish); ok || calls != 1 {
		t.Fatalf("published %d times, want once", calls)
	}
}
