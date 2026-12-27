// Package agentwatch follows the transcripts of the agents' sessions for those
// who watch them: one reader for each slot, however many watch, started with the
// first and stopped soon after the last.
package agentwatch

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/panics"
)

const (
	// Back is how much of a transcript's end a reader begins with.
	Back = 2 << 20
	// keep is what a reader holds in memory at most; keepLess what is left when it is over that.
	keep, keepLess = 6 << 20, 4 << 20
	maxOpen        = 12 // readers at once
	maxHost        = 4  // of them on one host: they are streams of its ssh connection
	maxLogin       = 2  // of a host's, for one login that may only watch
	maxHeader      = 64 << 10
	maxRange       = 2 // reads beside the readers at once
	rangeFor       = 30 * time.Second
	maskFor        = 5 * time.Second // how long the secrets fleetd knows are not listed again
	againMax       = 15 * time.Second
)

// ErrBusy is a watch refused because as many slots are watched as may be.
var ErrBusy = errors.New("as many agents are watched as can be at once: try again in a moment")

// Source is a slot's container.
type Source interface {
	// Follow writes a session's transcript to w, and what is added to it, until
	// ctx ends: first the container's own keys, one a line, an empty line and
	// a line with the byte it begins at and the transcript's size. That is from when the transcript is as
	// long as that, else its last back bytes. os.ErrNotExist: there is none yet.
	Follow(ctx context.Context, session string, from, back int64, w io.Writer) error
	// Range is at most limit bytes of it from byte from on.
	Range(ctx context.Context, session string, from int64, limit int) ([]byte, error)
}

// Manager has the readers.
type Manager struct {
	// Source is a slot's container and the host it is on, nil for none.
	Source func(slot string) (s Source, host string)
	// Mask gives what blanks the secrets that fleetd holds. An error is not
	// passed over: nothing is shown then.
	Mask   func() (func(string) string, error)
	Log    func(format string, args ...any)
	Linger time.Duration // how long a reader stays after its last watcher; 0 is 20 s

	mu     sync.Mutex
	open   map[key]*Reader
	ranges chan struct{}

	maskMu sync.Mutex
	mask   func(string) string
	maskAt time.Time
}

type key struct{ slot, session string }

// Watcher is who watches. Of the readers of a host, and of all, one place is
// kept for those who may steer the agent too.
type Watcher struct {
	Login  string
	Steers bool
}

// Reader is one transcript as it is followed.
type Reader struct {
	m       *Manager
	key     key
	host    string
	src     Source
	stop    context.CancelFunc
	users   map[*Watcher]bool // Manager.mu
	idle    *time.Timer
	mu      sync.Mutex
	begun   bool   // buf begins at start
	size    int64  // of the transcript when the reading began: before that is here, nothing is shown
	caught  bool   // it was
	start   int64  // of buf, in the transcript
	buf     []byte // never changed in place: who has read a piece of it keeps it
	keys    []string
	grew    chan struct{}
	failing time.Time // since when it does not come through
	missing bool      // there is no transcript yet
}

// Watch is the reader of a slot's session, and leave, to be called once.
func (m *Manager) Watch(slot, session string, by Watcher) (r *Reader, leave func(), err error) {
	src, host := m.Source(slot)
	if src == nil || session == "" {
		return nil, nil, fmt.Errorf("%s has no session to read", slot)
	}
	k := key{slot, session}
	m.mu.Lock()
	defer m.mu.Unlock()
	r = m.open[k]
	if !by.Steers && !m.mayWatch(r, host, by.Login) {
		return nil, nil, ErrBusy
	}
	if r == nil {
		if err := m.room(host); err != nil {
			return nil, nil, err
		}
		ctx, cancel := context.WithCancel(context.Background())
		r = &Reader{m: m, key: k, host: host, src: src, stop: cancel, grew: make(chan struct{}), users: map[*Watcher]bool{}}
		if m.open == nil {
			m.open = map[key]*Reader{}
		}
		m.open[k] = r
		go func() {
			_ = panics.Caught("watching "+slot, m.Log, func() error { r.follow(ctx); return nil })
		}()
	}
	r.users[&by] = true
	if r.idle != nil {
		r.idle.Stop()
		r.idle = nil
	}
	return r, sync.OnceFunc(func() { m.leave(r, &by) }), nil
}

// mayWatch says one who only watches may have r, nil for one more on host. m.mu is held.
func (m *Manager) mayWatch(r *Reader, host, login string) bool {
	all, here, theirs := 0, 0, 0 // the others that have somebody who only watches
	for _, x := range m.open {
		only, mine := false, false
		for u := range x.users {
			only = only || !u.Steers
			mine = mine || u.Login == login
		}
		switch {
		case x == r && only && mine:
			return true
		case x == r || !only:
			continue
		}
		all++
		if x.host == host {
			here++
			if mine {
				theirs++
			}
		}
	}
	return all < maxOpen-1 && here < maxHost-1 && theirs < maxLogin
}

// room makes sure that one more may be opened on host: one that nobody watches any more goes for it. m.mu is held.
func (m *Manager) room(host string) error {
	for {
		all, here := 0, 0
		var spare *Reader
		for _, r := range m.open {
			all++
			if r.host == host {
				here++
			}
			if len(r.users) == 0 && (spare == nil || r.host == host) {
				spare = r
			}
		}
		if all < maxOpen && here < maxHost {
			return nil
		}
		if spare == nil || here >= maxHost && spare.host != host {
			return ErrBusy
		}
		m.end(spare)
	}
}

func (m *Manager) leave(r *Reader, by *Watcher) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if delete(r.users, by); len(r.users) > 0 || m.open[r.key] != r {
		return
	}
	wait := m.Linger
	if wait == 0 {
		wait = 20 * time.Second
	}
	var t *time.Timer
	t = time.AfterFunc(wait, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if r.idle == t {
			m.end(r)
		}
	})
	r.idle = t
}

// end stops a reader. m.mu is held.
func (m *Manager) end(r *Reader) {
	if r.idle != nil {
		r.idle.Stop()
		r.idle = nil
	}
	r.stop()
	if m.open[r.key] == r {
		delete(m.open, r.key)
	}
}

// Open is how many readers there are.
func (m *Manager) Open() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.open)
}

// Masker is what blanks the secrets fleetd holds.
func (m *Manager) Masker() (func(string) string, error) {
	m.maskMu.Lock()
	defer m.maskMu.Unlock()
	if m.mask != nil && time.Since(m.maskAt) < maskFor {
		return m.mask, nil
	}
	f, err := m.Mask()
	if err != nil {
		m.mask = nil
		return nil, err
	}
	m.mask, m.maskAt = f, time.Now()
	return f, nil
}

// follow reads until ctx ends, anew whenever the reading breaks off.
func (r *Reader) follow(ctx context.Context) {
	wait := time.Second
	for ctx.Err() == nil {
		from := int64(-1)
		r.mu.Lock()
		if r.begun {
			from = r.start + int64(len(r.buf))
		}
		r.mu.Unlock()
		w := &intake{r: r}
		err := r.src.Follow(ctx, r.key.session, from, Back, w)
		if ctx.Err() != nil {
			return
		}
		if w.body {
			wait = time.Second
		}
		r.mu.Lock()
		r.missing = errors.Is(err, os.ErrNotExist)
		first := !r.missing && r.failing.IsZero()
		if first {
			r.failing = time.Now()
		}
		r.told()
		r.mu.Unlock()
		if first {
			r.m.Log("watching %s: its transcript is read again: %v", r.key.slot, err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait = min(wait*2, againMax)
	}
}

// told wakes whoever waits for more. r.mu is held.
func (r *Reader) told() {
	close(r.grew)
	r.grew = make(chan struct{})
}

// Now is how the reading goes: ready once there is something to show or known
// that there is nothing yet, since when it fails (zero: it does not), and a
// channel that is closed when any of it changes or the transcript grows.
func (r *Reader) Now() (ready bool, failing time.Time, grew <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.caught || r.missing, r.failing, r.grew
}

// Held is the piece of the transcript in memory and the byte it begins at.
func (r *Reader) Held() (b []byte, from int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf, r.start
}

// From is what the transcript has from byte from on, at most limit bytes: from
// memory, or read for itself where that no longer has it.
func (r *Reader) From(ctx context.Context, from int64, limit int) ([]byte, error) {
	b, start := r.Held()
	if from >= start {
		b = b[min(from-start, int64(len(b))):]
		return b[:min(limit, len(b))], nil
	}
	r.m.mu.Lock()
	if r.m.ranges == nil {
		r.m.ranges = make(chan struct{}, maxRange)
	}
	slots := r.m.ranges
	r.m.mu.Unlock()
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-slots }()
	ctx, cancel := context.WithTimeout(ctx, rangeFor)
	defer cancel()
	out, err := r.src.Range(ctx, r.key.session, from, int(min(int64(limit), start-from)))
	if err == nil && int64(len(out)) == start-from { // up to what is in memory, and on with that: a line may lie across
		out = append(out, b[:min(limit-len(out), len(b))]...)
	}
	return out, err
}

// ErrNoKeys is a reader that has not heard the container's own keys yet.
var ErrNoKeys = errors.New("the container has not said which keys are its own")

// Mask blanks every secret in a text: those fleetd holds, the container's own keys, and what looks like one.
func (r *Reader) Mask() (func(string) string, error) {
	r.mu.Lock()
	begun := r.begun
	r.mu.Unlock()
	if !begun {
		return nil, ErrNoKeys
	}
	held, err := r.m.Masker()
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	var pairs []string
	for _, k := range r.keys {
		pairs = append(pairs, k, blank)
	}
	r.mu.Unlock()
	own := strings.NewReplacer(pairs...)
	return func(s string) string { return Blank(own.Replace(held(s))) }, nil
}

// intake takes what Follow writes.
type intake struct {
	r    *Reader
	head []byte
	keys []string
	last bool // the keys are read: the byte is next
	body bool
}

func (w *intake) Write(p []byte) (int, error) {
	n := len(p)
	for !w.body {
		line, rest, whole := bytes.Cut(p, []byte{'\n'})
		if w.head = append(w.head, line...); len(w.head) > maxHeader {
			return 0, errors.New("what follows the transcript says no byte that it begins at")
		}
		if !whole {
			return n, nil
		}
		s := string(w.head)
		w.head, p = nil, rest
		switch {
		case w.last:
			from, whole, _ := strings.Cut(strings.TrimSpace(s), " ")
			at, err := strconv.ParseInt(from, 10, 64)
			size, serr := strconv.ParseInt(whole, 10, 64)
			if err != nil || serr != nil || at < 0 || size < at {
				return 0, fmt.Errorf("the transcript begins at %.40q", s)
			}
			w.body = true
			w.r.begin(at, size, w.keys)
		case s == "":
			w.last = true
		default:
			w.keys = append(w.keys, s)
		}
	}
	if len(p) > 0 {
		w.r.add(p)
	}
	return n, nil
}

func (r *Reader) begin(at, size int64, keys []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.begun || at != r.start+int64(len(r.buf)) { // the first, or a transcript that is another than it was
		r.start, r.buf = at, nil
	}
	r.size, r.caught = size, r.caught || at == size
	for _, k := range keys { // one from before a restart is still in the transcript
		if !slices.Contains(r.keys, k) {
			r.keys = append(r.keys, k)
		}
	}
	slices.SortFunc(r.keys, func(a, b string) int { return len(b) - len(a) })
	r.begun, r.missing, r.failing = true, false, time.Time{}
	r.told()
}

func (r *Reader) add(p []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.buf)+len(p) > keep {
		cut := max(0, len(r.buf)-keepLess)
		r.buf, r.start = bytes.Clone(r.buf[cut:]), r.start+int64(cut)
	}
	r.buf = append(r.buf, p...)
	r.caught = r.caught || r.start+int64(len(r.buf)) >= r.size
	r.told()
}
