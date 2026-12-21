package store

import (
	"fmt"
	"testing"
	"time"
)

func TestResolveOpsAskHonoursExpiry(t *testing.T) {
	s := newTestStore(t)
	t0 := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	if err := s.CreateOpsAsk(OpsAsk{ID: "a1", Code: "AB23", CreatedAt: t0, ExpiresAt: t0.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if won, err := s.ResolveOpsAsk("a1", OpsAskExpired, "", "", "", "", t0.Add(time.Minute)); err != nil || won {
		t.Fatalf("expired before its time: %v %v", won, err)
	}
	if won, err := s.ResolveOpsAsk("a1", OpsAskDecided, "approve", "", "op", "fleet", t0.Add(time.Hour)); err != nil || won {
		t.Fatalf("decided at its expiry: %v %v", won, err)
	}
	if won, err := s.ResolveOpsAsk("a1", OpsAskDecided, "approve", "", "op", "fleet", t0.Add(59*time.Minute)); err != nil || !won {
		t.Fatalf("decided in time: %v %v", won, err)
	}
	if won, _ := s.ResolveOpsAsk("a1", OpsAskExpired, "", "", "", "", t0.Add(2*time.Hour)); won {
		t.Fatal("a decided ask expired")
	}
}

func TestListOpsAsksAfterPagesThroughAll(t *testing.T) {
	s := newTestStore(t)
	t0 := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	for i := 0; i < 7; i++ {
		// Two share each created_at, so paging must break ties by id.
		at := t0.Add(time.Duration(i/2) * time.Minute)
		if err := s.CreateOpsAsk(OpsAsk{ID: fmt.Sprintf("a%d", i), Code: fmt.Sprintf("C%03d", i), CreatedAt: at, ExpiresAt: at.Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	var last OpsAsk
	for page := 0; page < 10; page++ {
		rows, err := s.ListOpsAsksAfter(OpsAskPending, last.CreatedAt, last.ID, 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			if seen[r.ID] {
				t.Fatalf("%s listed twice", r.ID)
			}
			seen[r.ID] = true
		}
		last = rows[len(rows)-1]
	}
	if len(seen) != 7 {
		t.Errorf("paged %d asks, want 7", len(seen))
	}
}
