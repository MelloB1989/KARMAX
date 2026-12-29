package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// standing is what an open request rests on when its caller's rights can be
// taken away: a device's tag, or a project lead's token. The operator's and
// the orchestrator's tokens have none. A stream follows it (follow) and ends
// when the rights are gone.
type standing struct {
	changed func() <-chan struct{}  // the fleet's: closed when anyone's rights change
	again   func() (*Caller, error) // who the caller is now, nil for a lead; an error when what the request rests on is gone

	notice func()       // when set, has what changed since be told to changed now, for a right about to be used
	still  func() error // when set, asks Tailscale again whether the device is still there and the same person's (a terminal's, terminals.go)

	readFor, readEvery time.Duration // how long rights that cannot be read are tried again, and how often
	every              time.Duration // follow reads the rights this often though nobody's changed; 0 does not

	look   sync.Mutex // held for a read of the rights, which may be slow; mu is not
	unread time.Time  // since when they cannot be read; look guards it

	mu      sync.Mutex
	c       *Caller
	next    <-chan struct{} // taken before c was read, so that no change is missed
	renewed chan struct{}   // closed when c is replaced
	lost    error           // once the rights are gone; they do not come back to an open request
}

// A busy ledger answers "database is locked" for a moment: that is no answer about anyone's rights.
const (
	rightsReadFor   = 30 * time.Second
	rightsReadEvery = time.Second
)

// unreadable is an error of again's that says nothing about the rights: they could not be read.
type unreadable struct{ error }

func isUnreadable(err error) bool { _, ok := err.(unreadable); return ok }

type standingKey struct{}

func standingOf(r *http.Request) *standing {
	st, _ := r.Context().Value(standingKey{}).(*standing)
	return st
}

// newStanding is the standing of a caller read after next was taken.
func newStanding(c *Caller, next <-chan struct{}, changed func() <-chan struct{}, again func() (*Caller, error)) *standing {
	return &standing{changed: changed, again: again, c: c, next: next, renewed: make(chan struct{}),
		readFor: rightsReadFor, readEvery: rightsReadEvery}
}

// caller is who the caller is, as last read.
func (st *standing) caller() *Caller {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.c
}

// renewal is closed when the caller is read again.
func (st *standing) renewal() <-chan struct{} {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.renewed
}

// check is why the caller's rights are gone, nil while they are not, or while
// that cannot be told: what is open goes on meanwhile.
func (st *standing) check() error {
	if err := st.read(); !isUnreadable(err) {
		return err
	}
	return nil
}

// now is read after a look at all the rights rest on: nil when the caller may
// go on to do something, with the rights they have at this moment.
func (st *standing) now() error {
	if st != nil && st.notice != nil {
		st.notice()
	}
	return st.read()
}

// read is check for something new, which rights that cannot be read do not
// allow: it says so (isUnreadable). It reads them again only when somebody's
// have changed since they were last read. After readFor of failures the
// rights count as gone, but an admin's: its streams stay, and it is tried on.
func (st *standing) read() error { return st.readAgain(false) }

// readAgain is read; due reads them though nobody's changed.
func (st *standing) readAgain(due bool) error {
	if st == nil {
		return nil
	}
	st.look.Lock()
	defer st.look.Unlock()
	st.mu.Lock()
	was, next, lost := st.c, st.next, st.lost
	st.mu.Unlock()
	if lost != nil {
		return lost
	}
	moved := false
	select {
	case <-next:
		moved = true
		next = st.changed()
	default:
		if !due {
			return nil
		}
	}
	c, err := st.again()
	switch {
	case isUnreadable(err):
		if st.unread.IsZero() {
			st.unread = time.Now()
		}
		if was != nil && was.Role == "admin" || time.Since(st.unread) < st.readFor {
			return err // st.next stays closed: the next look reads again
		}
	case err == nil && was != nil && c.Role != was.Role:
		err = fmt.Errorf("this device's role is now %s, not %s: connect again", c.Role, was.Role)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if err != nil {
		st.lost = lostRights{err}
		return st.lost
	}
	st.unread = time.Time{}
	st.c, st.next = c, next
	if moved {
		close(st.renewed)
		st.renewed = make(chan struct{})
	}
	return nil
}

// follow is ctx for as long as the caller has its rights: it ends, with why
// (ended), once they are gone.
func (st *standing) follow(ctx context.Context) (context.Context, context.CancelFunc) {
	if st == nil {
		return ctx, func() {}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		var tick <-chan time.Time
		if st.every > 0 {
			t := time.NewTicker(st.every)
			defer t.Stop()
			tick = t.C
		}
		for {
			st.mu.Lock()
			next := st.next
			st.mu.Unlock()
			due := false
			select {
			case <-ctx.Done():
				return
			case <-next:
			case <-tick:
				due = true
			}
			err := st.readAgain(due)
			if isUnreadable(err) {
				select {
				case <-ctx.Done():
					return
				case <-time.After(st.readEvery):
				}
				continue
			}
			if err != nil {
				cancel(err)
				return
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

// errLeadOver ends what a lead's token opened.
var errLeadOver = errors.New("this project lead's token is no longer good: its project was closed or taken away")

// leadStanding is the project whose lead holds token, and what its open requests rest on.
func (t Tokens) leadStanding(token string) (st *standing, project string, ok bool) {
	if t.RightsChanged == nil {
		project, ok = t.Leads(token)
		return nil, project, ok
	}
	next := t.RightsChanged() // before the token is looked up
	if project, ok = t.Leads(token); !ok {
		return nil, "", false
	}
	return newStanding(nil, next, t.RightsChanged, func() (*Caller, error) {
		if p, ok := t.Leads(token); !ok || p != project {
			return nil, errLeadOver
		}
		return nil, nil
	}), project, true
}

// stopReading ends a read of the request's body when ctx is ended for its
// caller; the response can still say why. Call what it returns when done.
func stopReading(ctx context.Context, w http.ResponseWriter) func() bool {
	return context.AfterFunc(ctx, func() {
		if ended(ctx) != nil {
			_ = http.NewResponseController(w).SetReadDeadline(time.Now())
		}
	})
}

// lostRights is why an open request ended: its caller may no longer make it.
type lostRights struct{ error }

// errUnlent ends an open stream of an agent taken back from the device.
var errUnlent = lostRights{errors.New("the agent is no longer lent to this device")}

// ended is why a stream's context was ended for its caller, nil when it was not.
func ended(ctx context.Context) error {
	cause := context.Cause(ctx)
	if errors.Is(cause, errMovedOn) || errors.As(cause, new(lostRights)) {
		return cause
	}
	return nil
}

// because is err, or why the stream was ended when that made it fail.
func because(ctx context.Context, err error) error {
	if why := ended(ctx); err != nil && why != nil {
		return forbidden{why}
	}
	return err
}

// live is a handler that holds its request open, or moves files: it ends at
// once, with a plain 403, when its caller's rights go. A download under way
// can say nothing more, so its connection is cut.
func live(h func(w http.ResponseWriter, r *http.Request) (any, error)) func(w http.ResponseWriter, r *http.Request) (any, error) {
	return func(w http.ResponseWriter, r *http.Request) (any, error) {
		st := standingOf(r)
		if st == nil {
			return h(w, r)
		}
		ctx, cancel := st.follow(r.Context())
		defer cancel()
		lw := &liveWriter{ResponseWriter: w}
		returned := make(chan struct{})
		watched := make(chan struct{})
		go func() {
			defer close(watched)
			select {
			case <-ctx.Done():
				if ended(ctx) != nil {
					lw.end(r)
				}
			case <-returned:
			}
		}()
		v, err := h(lw, r.WithContext(ctx))
		close(returned)
		<-watched
		why := st.check()
		_, done := v.(streamed)
		switch {
		case why == nil, done && err == nil && lw.sent():
			return v, err
		}
		clear(w.Header()) // what a file's answer had set
		return nil, forbidden{why}
	}
}

// liveWriter passes a response on until end.
type liveWriter struct {
	http.ResponseWriter
	mu    sync.Mutex
	began bool
	over  bool
}

// begin says whether the response may go on.
func (l *liveWriter) begin() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.over {
		return false
	}
	l.began = true
	return true
}

func (l *liveWriter) sent() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.began
}

// end stops what is under way: a body still being read, and a response
// already begun. One not begun is left for the 403.
func (l *liveWriter) end(r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.over = true
	rc := http.NewResponseController(l.ResponseWriter)
	if r.Body != nil && r.Body != http.NoBody {
		_ = rc.SetReadDeadline(time.Now())
	}
	if l.began {
		_ = rc.SetWriteDeadline(time.Now())
	}
}

func (l *liveWriter) Unwrap() http.ResponseWriter { return l.ResponseWriter }

func (l *liveWriter) WriteHeader(code int) {
	if l.begin() {
		l.ResponseWriter.WriteHeader(code)
	}
}

func (l *liveWriter) Write(p []byte) (int, error) {
	if !l.begin() {
		return 0, errEnded
	}
	return l.ResponseWriter.Write(p)
}

// ReadFrom keeps sendfile for a plain file.
func (l *liveWriter) ReadFrom(r io.Reader) (int64, error) {
	if !l.begin() {
		return 0, errEnded
	}
	return io.Copy(l.ResponseWriter, r)
}

var errEnded = errors.New("the caller may no longer read this")
