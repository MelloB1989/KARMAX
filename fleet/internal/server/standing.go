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

	mu      sync.Mutex
	c       *Caller
	next    <-chan struct{} // taken before c was read, so that no change is missed
	renewed chan struct{}   // closed when c is replaced
	lost    error           // once the rights are gone; they do not come back to an open request
}

type standingKey struct{}

func standingOf(r *http.Request) *standing {
	st, _ := r.Context().Value(standingKey{}).(*standing)
	return st
}

// newStanding is the standing of a caller read after next was taken.
func newStanding(c *Caller, next <-chan struct{}, changed func() <-chan struct{}, again func() (*Caller, error)) *standing {
	return &standing{changed: changed, again: again, c: c, next: next, renewed: make(chan struct{})}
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

// check is why the caller's rights are gone, nil while they are not. It reads
// them again only when somebody's have changed since.
func (st *standing) check() error {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.lost != nil {
		return st.lost
	}
	select {
	case <-st.next:
	default:
		return nil
	}
	next := st.changed()
	c, err := st.again()
	if err == nil && st.c != nil && c.Role != st.c.Role {
		err = fmt.Errorf("this device's role is now %s, not %s: connect again", c.Role, st.c.Role)
	}
	if err != nil {
		st.lost = lostRights{err}
		return st.lost
	}
	st.c, st.next = c, next
	close(st.renewed)
	st.renewed = make(chan struct{})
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
		for {
			st.mu.Lock()
			next := st.next
			st.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-next:
				if err := st.check(); err != nil {
					cancel(err)
					return
				}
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
