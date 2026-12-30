package daemon

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// personEvery is the least time between two writes of one person.
const personEvery = time.Minute

// visits are what the ledger is still to be told of each person.
type visits struct {
	mu    sync.Mutex
	due   map[string]ledger.PersonSeen // by login
	set   bool                         // a write is set
	wrote time.Time                    // the last write began
	every time.Duration                // personEvery; a test makes it shorter

	writing sync.Mutex // one write at a time, so a stop waits for the one under way
}

// seenToo is p with what came after it.
func seenToo(p, next ledger.PersonSeen) ledger.PersonSeen {
	if p.Login == "" {
		p.Shared = next.Shared
	}
	p.Login, p.Client, p.Shared = next.Login, cmp.Or(next.Client, p.Client), p.Shared && next.Shared
	if next.Seen.After(p.Seen) {
		p.Seen = next.Seen
	}
	if next.File != "" {
		p.File, p.Fetched = next.File, next.Fetched
	}
	return p
}

// PersonSeen notes that a person came. It never waits for the ledger: the write
// comes after, at most one in personEvery, with all that was noted until then.
func (f *Fleet) PersonSeen(p ledger.PersonSeen) {
	p.Login = strings.ToLower(strings.TrimSpace(p.Login))
	if p.Login == "" {
		return
	}
	f.visits.mu.Lock()
	defer f.visits.mu.Unlock()
	if f.visits.due == nil {
		f.visits.due = map[string]ledger.PersonSeen{}
	}
	f.visits.due[p.Login] = seenToo(f.visits.due[p.Login], p)
	f.setPeopleWrite()
}

// setPeopleWrite sets the next write, personEvery after the last began. f.visits.mu is held.
func (f *Fleet) setPeopleWrite() {
	v := &f.visits
	if v.set {
		return
	}
	v.set = true
	time.AfterFunc(max(0, cmp.Or(v.every, personEvery)-time.Since(v.wrote)), func() {
		v.mu.Lock()
		v.set = false
		v.mu.Unlock()
		if !f.stopping() { // KeepPeople came before
			f.writePeople()
		}
	})
}

// writePeople writes all who are due in one transaction. What it could not write
// is due again, under what came meanwhile, and tried again after personEvery.
func (f *Fleet) writePeople() {
	v := &f.visits
	v.writing.Lock()
	defer v.writing.Unlock()
	v.mu.Lock()
	due := v.due
	v.due, v.wrote = nil, time.Now()
	v.mu.Unlock()
	if len(due) == 0 {
		return
	}
	ps := slices.SortedFunc(maps.Values(due), func(a, b ledger.PersonSeen) int { return strings.Compare(a.Login, b.Login) })
	err := f.db.SeePeople(ps)
	if err == nil {
		return
	}
	f.Log("people: that %d came was not recorded, tried again in %s: %v", len(ps), cmp.Or(v.every, personEvery), err)
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.due == nil {
		v.due = map[string]ledger.PersonSeen{}
	}
	for login, p := range due {
		if next, ok := v.due[login]; ok {
			p = seenToo(p, next)
		}
		v.due[login] = p
	}
	f.setPeopleWrite()
}

// KeepPeople writes at once what still waits, in one transaction: fleetd stops.
func (f *Fleet) KeepPeople() { f.writePeople() }

// PeopleSeen is everybody who ever came, by login, with what is not written yet.
func (f *Fleet) PeopleSeen() ([]ledger.PersonSeen, error) {
	f.visits.mu.Lock()
	due := map[string]ledger.PersonSeen{}
	maps.Copy(due, f.visits.due)
	f.visits.mu.Unlock() // the ledger may be slow, and PersonSeen never waits for it
	out, err := f.db.PeopleSeen()
	if err != nil {
		return nil, err
	}
	for i, p := range out {
		if d, ok := due[p.Login]; ok {
			out[i] = seenToo(p, d)
			delete(due, p.Login)
		}
	}
	for _, d := range due {
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b ledger.PersonSeen) int { return strings.Compare(a.Login, b.Login) })
	return out, nil
}

// SetSetupCard keeps where a person stands in a client's setup, in place of the one before.
func (f *Fleet) SetSetupCard(c ledger.SetupCard) error { return f.db.SetSetupCard(c) }

// SetupCards is each person's last card of a client's setup, by login.
func (f *Fleet) SetupCards() ([]ledger.SetupCard, error) { return f.db.SetupCards() }
