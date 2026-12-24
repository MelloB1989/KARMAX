package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/identity"
)

// heldWork is what a worker's session was given, kept so that who may see
// its screen is not read from the ledger again and again.
type heldWork struct {
	read    bool   // session and tasks are the ledger's
	seq     uint64 // moves with each assignment
	session string // whose tasks these are, "" for not read yet
	tasks   []string
}

// Holding is what a worker and the slots it shares a container with are on,
// from memory alone: a string that changes whenever a session, a task or who
// gave it does. While it stays the same, so does what may be seen of them.
func (f *Fleet) Holding(worker string) string {
	base := identity.Base(worker)
	var b strings.Builder
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.cfg.Workers() {
		if identity.Base(a.Name) == base {
			st := f.states[a.Name]
			fmt.Fprintf(&b, "%q %q %q %v %d\n", a.Name, st.SessionID, st.Task, st.Done, f.held[a.Name].seq)
		}
	}
	return b.String()
}

// heldChanged says a worker was given a task, once the ledger has it.
func (f *Fleet) heldChanged(worker string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held == nil {
		f.held = map[string]heldWork{}
	}
	f.held[worker] = heldWork{seq: f.held[worker].seq + 1}
}

// SessionTasks is the tasks a worker was given in a session. The ledger is
// read once for a session, and again after each assignment. A session
// whose id is not known yet is "", and a fresh one starts anew (event).
func (f *Fleet) SessionTasks(worker, session string) ([]string, error) {
	f.mu.Lock()
	h := f.held[worker]
	f.mu.Unlock()
	if h.read && h.session == session {
		return h.tasks, nil
	}
	details, err := f.db.AssignedIn(worker, session)
	if err != nil {
		return nil, err
	}
	if f.heldRead != nil {
		f.heldRead()
	}
	h.read, h.session, h.tasks = true, session, nil
	for _, s := range details {
		var d struct{ Task string }
		if json.Unmarshal([]byte(s), &d) == nil && d.Task != "" && !slices.Contains(h.tasks, d.Task) {
			h.tasks = append(h.tasks, d.Task)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held == nil {
		f.held = map[string]heldWork{}
	}
	if f.held[worker].seq == h.seq { // else it was given another while the ledger was read
		f.held[worker] = h
	}
	return h.tasks, nil
}
