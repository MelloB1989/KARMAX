package store

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
)

// Two processes over one database file claim one key at once: exactly one
// wins. An expired claim is taken over, and the claimer sees what lapsed.
func TestOnlyOneProcessWinsAClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	claimRace(t, func() *Store {
		s, err := New(path, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

// The same, on a throwaway Postgres server when one is named.
func TestOnlyOneProcessWinsAClaimOnPostgres(t *testing.T) {
	dsn, cleanup := postgresLiveDSN(t)
	defer cleanup()
	claimRace(t, func() *Store {
		s, err := New(dsn, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

func claimRace(t *testing.T, open func() *Store) {
	t.Helper()
	stores := []*Store{open(), open()}
	for round := 0; round < 20; round++ {
		key := "k" + time.Now().Format("150405.000000000")
		var wg sync.WaitGroup
		wins := make([]bool, len(stores))
		for i, s := range stores {
			wg.Add(1)
			go func(i int, s *Store) {
				defer wg.Done()
				won, _, err := s.KVClaim("test.claims", key, "mine", time.Hour)
				if err != nil {
					t.Error(err)
				}
				wins[i] = won
			}(i, s)
		}
		wg.Wait()
		if wins[0] == wins[1] {
			t.Fatalf("round %d: wins %v, want exactly one", round, wins)
		}
	}

	s := stores[0]
	if won, _, _ := s.KVClaim("test.claims", "lapsing", "first", time.Second); !won {
		t.Fatal("a fresh key was not claimed")
	}
	if won, _, _ := s.KVClaim("test.claims", "lapsing", "second", time.Hour); won {
		t.Fatal("a live claim was taken over")
	}
	time.Sleep(2100 * time.Millisecond)
	won, lapsed, err := stores[1].KVClaim("test.claims", "lapsing", "third", time.Hour)
	if err != nil || !won || lapsed != "first" {
		t.Fatalf("expired claim: won %v, lapsed %q, err %v; want won, lapsed \"first\"", won, lapsed, err)
	}
	if v, _, _ := s.KVGet("test.claims", "lapsing"); v != "third" {
		t.Fatalf("value %q, want third", v)
	}
}

// A deleted message's text leaves the history, under either id form; the
// lookup finds a message stored after a moment and not one before.
func TestABlankedMessageLeavesTheHistory(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, id := range []string{"acct/m1", "m2"} {
		if err := s.SaveChannelMessage(StoredChannelMessage{ID: id, ChannelID: "C1", ChannelType: "slack",
			Direction: "inbound", Content: "secret " + id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.BlankChannelMessage("C1", []string{"acct/m1", "m1"}, "(deleted)"); err != nil {
		t.Fatal(err)
	}
	rows, _ := s.ListChannelMessages("C1", 10)
	for _, r := range rows {
		if r.ID == "acct/m1" && r.Content != "(deleted)" || r.ID == "m2" && r.Content != "secret m2" {
			t.Fatalf("row %s: %q", r.ID, r.Content)
		}
	}
	if ok, err := s.ChannelMessageExists("m2", time.Now().Add(-time.Hour)); err != nil || !ok {
		t.Fatalf("exists since an hour ago: %v %v", ok, err)
	}
	if ok, _ := s.ChannelMessageExists("m2", time.Now().Add(time.Hour)); ok {
		t.Fatal("found a message stored before the moment")
	}
	if ok, _ := s.ChannelMessageExists("nope", time.Now().Add(-time.Hour)); ok {
		t.Fatal("found a message never stored")
	}
}

// Only the holder of a claim may change or drop it.
func TestOnlyTheClaimsHolderChangesIt(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if won, _, _ := s.KVClaim("g", "k", `{"Claim":"aa01"}`, time.Hour); !won {
		t.Fatal("not claimed")
	}
	if ok, _ := s.KVReplaceIf("g", "k", "bb02", `{"Claim":"bb02"}`, time.Hour); ok {
		t.Fatal("another claim replaced it")
	}
	if ok, _ := s.KVDeleteIf("g", "k", "bb02"); ok {
		t.Fatal("another claim deleted it")
	}
	if ok, _ := s.KVReplaceIf("g", "k", "aa01", `{"Claim":"aa01","State":"sent"}`, time.Hour); !ok {
		t.Fatal("the holder could not replace it")
	}
	if ok, _ := s.KVDeleteIf("g", "k", "aa01"); !ok {
		t.Fatal("the holder could not delete it")
	}
}

// The store keeps whole seconds: a claim lasts at least as long as was asked
// for, whatever part of a second it was made in.
func TestAClaimNeverEndsEarly(t *testing.T) {
	for i := 0; i < 50; i++ {
		before := time.Now()
		end, err := time.Parse("2006-01-02 15:04:05", claimEnd(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if lasts := end.Sub(before); lasts < time.Second || lasts > 2*time.Second+100*time.Millisecond {
			t.Fatalf("a claim of 1s made at %s lasts %s", before.Format("05.000"), lasts)
		}
		time.Sleep(23 * time.Millisecond)
	}
}
