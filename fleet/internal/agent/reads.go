package agent

import (
	"cmp"
	"context"
	"path"
	"strconv"
	"sync"
)

// Reads joins the reads that are the same for every slot of a container.
type Reads struct {
	mu  sync.Mutex
	wts *read
}

// read is one under way; out and err are set once done is closed.
type read struct {
	done chan struct{}
	out  []byte
	err  error
}

// worktrees runs do, or waits for the one another slot has under way.
func (r *Reads) worktrees(ctx context.Context, do func() ([]byte, error)) ([]byte, error) {
	if r == nil {
		return do()
	}
	r.mu.Lock()
	if w := r.wts; w != nil {
		r.mu.Unlock()
		select {
		case <-w.done:
			return w.out, w.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	w := &read{done: make(chan struct{})}
	r.wts = w
	r.mu.Unlock()
	w.out, w.err = do()
	r.mu.Lock()
	r.wts = nil
	r.mu.Unlock()
	close(w.done)
	return w.out, w.err
}

// lockFile is the container's lock for one kind of read.
func (a *Agent) lockFile(kind string) string {
	return path.Join(cmp.Or(a.LockDir, "/tmp"), "fleet-read-"+kind+".lock")
}

// readLock is lockFile for a read of this slot's own.
func (a *Agent) readLock(kind string) string {
	return a.lockFile(kind + "-" + strconv.Itoa(max(a.Slot, 1)))
}
