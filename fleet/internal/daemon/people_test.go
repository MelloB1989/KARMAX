package daemon

import (
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// Many requests of a person at once are one write, and what came after it is told at once and written at the end.
func TestAPersonIsWrittenOnceAMinute(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	at := time.Unix(1790000000, 0).UTC()
	inLedger := func() ledger.PersonSeen {
		t.Helper()
		ps, err := f.db.PeopleSeen()
		if err != nil {
			t.Fatal(err)
		}
		if len(ps) == 0 {
			return ledger.PersonSeen{}
		}
		return ps[0]
	}
	f.PersonSeen(ledger.PersonSeen{Login: "Ada@example.com", Seen: at, File: "tool/install.sh", Fetched: at})
	for end := time.Now().Add(10 * time.Second); inLedger().Login == ""; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the first visit is not written")
		}
	}
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			f.PersonSeen(ledger.PersonSeen{Login: "ada@example.com", Seen: at.Add(time.Duration(i) * time.Second), Client: "tool/1.0"})
		})
	}
	wg.Wait()
	time.Sleep(50 * time.Millisecond)
	if p := inLedger(); !p.Seen.Equal(at) || p.Client != "" {
		t.Errorf("a second write within the minute: %+v", p)
	}
	want := ledger.PersonSeen{Login: "ada@example.com", Seen: at.Add(49 * time.Second), Client: "tool/1.0", File: "tool/install.sh", Fetched: at}
	if ps, err := f.PeopleSeen(); err != nil || len(ps) != 1 || ps[0] != want {
		t.Errorf("told %+v %v", ps, err)
	}
	f.KeepPeople()
	if p := inLedger(); p != want {
		t.Errorf("kept %+v", p)
	}
}

// A request does not wait for a ledger that is locked or gone.
func TestAPersonIsNotedWithoutTheLedger(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.Log = func(string, ...any) {}
	f.db.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.PersonSeen(ledger.PersonSeen{Login: "ada@example.com", Seen: time.Now()})
		f.KeepPeople()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("it waits")
	}
}
