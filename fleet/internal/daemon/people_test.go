package daemon

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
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

// A write that fails loses nothing: what was due is due again, with what came meanwhile, and written once the ledger is well.
func TestAFailedPeopleWriteIsTriedAgain(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	var mu sync.Mutex
	var logged []string
	f.Log = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logged = append(logged, fmt.Sprintf(format, args...))
	}
	f.visits.every = 20 * time.Millisecond
	raw, err := sql.Open("sqlite", filepath.Join(f.cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TRIGGER full BEFORE INSERT ON people_seen BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1790000000, 0).UTC()
	f.PersonSeen(ledger.PersonSeen{Login: "ada@example.com", Seen: at, Client: "tool/1.0", File: "tool/install.sh", Fetched: at})
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		mu.Lock()
		n := len(logged)
		mu.Unlock()
		if n >= 2 { // it was tried again
			break
		}
		if time.Now().After(end) {
			t.Fatal("no failed write")
		}
	}
	f.PersonSeen(ledger.PersonSeen{Login: "ada@example.com", Seen: at.Add(time.Minute)})
	want := ledger.PersonSeen{Login: "ada@example.com", Seen: at.Add(time.Minute), Client: "tool/1.0", File: "tool/install.sh", Fetched: at}
	if ps, err := f.PeopleSeen(); err != nil || len(ps) != 1 || ps[0] != want {
		t.Errorf("while the ledger fails: %+v %v", ps, err)
	}
	if _, err := raw.Exec(`DROP TRIGGER full`); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		ps, err := f.db.PeopleSeen()
		if err != nil {
			t.Fatal(err)
		}
		if len(ps) == 1 && ps[0] == want {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("not written: %+v", ps)
		}
	}
}

// A ledger another process holds locked costs one wait for all who are due, not one for each, and a stop keeps them for later.
func TestALockedLedgerIsWaitedForOnce(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.Log = func(string, ...any) {}
	f.visits.every = time.Hour
	f.visits.wrote = time.Now() // no write before KeepPeople
	raw, err := sql.Open("sqlite", filepath.Join(f.cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	ctx := context.Background()
	conn, err := raw.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1790000000, 0).UTC()
	logins := []string{"ada@example.com", "bob@example.org", "carol@example.org", "dana@example.org"}
	for _, l := range logins {
		f.PersonSeen(ledger.PersonSeen{Login: l, Seen: at})
	}
	start := time.Now()
	f.KeepPeople()
	if took := time.Since(start); took > 9*time.Second {
		t.Errorf("a stop waited %s for %d people", took, len(logins))
	}
	if _, err := conn.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	f.KeepPeople()
	if ps, err := f.db.PeopleSeen(); err != nil || len(ps) != len(logins) {
		t.Errorf("kept %+v %v", ps, err)
	}
}
