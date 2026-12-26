package daemon

import (
	"slices"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// A session whose archive failed is not archived again at once: on a host too
// slow for it, a try every tick only adds to the load. The wait doubles from
// archiveWaitMin with each failure in a row, up to archiveWaitMax.
const (
	archiveWaitMin = time.Minute
	archiveWaitMax = 10 * time.Minute
)

// archiveWaits is who waits: a worker's rotation by its name, a stray session
// by the worker's name and the session. In memory only.
type archiveWaits struct {
	mu sync.Mutex
	by map[string]archiveWait
}

type archiveWait struct {
	fails int
	until time.Time
	proc  string // reconcile.Obs.Proc when it failed
}

func (w *archiveWaits) waiting(key string, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return now.Before(w.by[key].until)
}

// failed counts a failure that ended at at.
func (w *archiveWaits) failed(key, proc string, at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.by == nil {
		w.by = map[string]archiveWait{}
	}
	n := w.by[key].fails
	w.by[key] = archiveWait{fails: n + 1, until: at.Add(min(archiveWaitMin<<min(n, 10), archiveWaitMax)), proc: proc}
}

func (w *archiveWaits) clear(key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.by, key)
}

// restarted ends a worker's wait when its container was stopped or its session
// is up in another process than at the failure: the agent was restarted.
func (w *archiveWaits) restarted(name string, o reconcile.Obs) {
	w.mu.Lock()
	defer w.mu.Unlock()
	was, ok := w.by[name]
	down := !o.ContainerUp && o.Unreachable == ""
	moved := was.proc != "" && o.Proc != "" && o.Proc != was.proc && len(o.Sessions) > 0
	if ok && (down || moved) {
		delete(w.by, name)
	}
}

func rotates(acts []reconcile.Action) bool {
	return slices.ContainsFunc(acts, func(a reconcile.Action) bool { return a.Kind == reconcile.Rotate })
}
