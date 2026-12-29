package daemon

import (
	"cmp"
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
	mu  sync.Mutex
	all map[string]*personDue
}

type personDue struct {
	due   ledger.PersonSeen
	set   bool // a write is set
	wrote time.Time
}

// seenToo is p with what came after it.
func seenToo(p, next ledger.PersonSeen) ledger.PersonSeen {
	p.Login, p.Client = next.Login, cmp.Or(next.Client, p.Client)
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
	d := f.visits.all[p.Login]
	if d == nil {
		if f.visits.all == nil {
			f.visits.all = map[string]*personDue{}
		}
		d = &personDue{}
		f.visits.all[p.Login] = d
	}
	d.due = seenToo(d.due, p)
	if !d.set {
		d.set = true
		time.AfterFunc(max(0, personEvery-time.Since(d.wrote)), func() { f.writePerson(p.Login) })
	}
}

func (f *Fleet) writePerson(login string) {
	f.visits.mu.Lock()
	d := f.visits.all[login]
	p := d.due
	d.due, d.set, d.wrote = ledger.PersonSeen{}, false, time.Now()
	f.visits.mu.Unlock()
	if p.Login == "" { // KeepPeople was first
		return
	}
	if err := f.db.SeePerson(p); err != nil {
		f.Log("people: that %s came was not recorded: %v", login, err)
	}
}

// KeepPeople writes at once what still waits: fleetd stops.
func (f *Fleet) KeepPeople() {
	f.visits.mu.Lock()
	var due []string
	for login, d := range f.visits.all {
		if d.due.Login != "" {
			due = append(due, login)
		}
	}
	f.visits.mu.Unlock()
	for _, login := range due {
		f.writePerson(login)
	}
}

// PeopleSeen is everybody who ever came, by login, with what is not written yet.
func (f *Fleet) PeopleSeen() ([]ledger.PersonSeen, error) {
	f.visits.mu.Lock()
	due := map[string]ledger.PersonSeen{}
	for login, d := range f.visits.all {
		if d.due.Login != "" {
			due[login] = d.due
		}
	}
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
