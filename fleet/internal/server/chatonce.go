package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
)

// onces are requests that their clients gave an id: one that is asked again,
// because its answer was lost, is not done again. They are in memory: after a
// restart of fleetd an id is new.
type onces struct {
	mu    sync.Mutex
	asked map[string]*onceDone
	order []string
}

type onceDone struct {
	what [sha256.Size]byte
	done chan struct{}
	v    any
	err  error
}

const onceKept = 5000

// once does what login asks of scope under id, "" for no id. With one it goes
// on when the client goes away, and is done again only after an error.
func (o *onces) once(r *http.Request, login, id, scope string, what any, do func(*http.Request) (any, error)) (any, error) {
	if id == "" {
		return do(r)
	}
	b, err := json.Marshal(what)
	if err != nil {
		return nil, err
	}
	key, sum := strings.ToLower(login)+"\n"+scope+"\n"+id, sha256.Sum256(b)
	o.mu.Lock()
	x := o.asked[key]
	if x == nil {
		if o.asked == nil {
			o.asked = map[string]*onceDone{}
		}
		if len(o.order) >= onceKept {
			delete(o.asked, o.order[0])
			o.order = o.order[1:]
		}
		x = &onceDone{what: sum, done: make(chan struct{}), err: errChatFailed} // should it panic
		o.asked[key], o.order = x, append(o.order, key)
		o.mu.Unlock()
		defer func() {
			if x.err != nil && !errors.Is(x.err, desk.ErrUnsure) { // that one may be there: never twice under one id
				o.mu.Lock()
				if o.asked[key] == x {
					delete(o.asked, key)
				}
				o.mu.Unlock()
			}
			close(x.done)
		}()
		x.v, x.err = do(r.WithContext(context.WithoutCancel(r.Context())))
		return x.v, x.err
	}
	o.mu.Unlock()
	if x.what != sum {
		return nil, conflict{errors.New("this id was used for another message: make a new one for each")}
	}
	select {
	case <-x.done:
		return x.v, x.err
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}

// turns let one at a time into each session, in the order they came.
type turns struct {
	mu sync.Mutex
	m  map[string]*turnsOf
}

type turnsOf struct {
	last chan struct{} // closed when who came last is out
	n    int           // in it, or waiting
}

func (t *turns) enter(ctx context.Context, name string) (leave func(), err error) {
	t.mu.Lock()
	if t.m == nil {
		t.m = map[string]*turnsOf{}
	}
	x := t.m[name]
	if x == nil {
		x = &turnsOf{last: make(chan struct{})}
		close(x.last)
		t.m[name] = x
	}
	before, mine := x.last, make(chan struct{})
	x.last = mine
	x.n++
	t.mu.Unlock()
	out := func() {
		close(mine)
		t.mu.Lock()
		defer t.mu.Unlock()
		if x.n--; x.n == 0 {
			delete(t.m, name)
		}
	}
	select {
	case <-before:
		return out, nil
	case <-ctx.Done():
		go func() { <-before; out() }() // who comes after still waits for who was before
		return nil, ctx.Err()
	}
}
