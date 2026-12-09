package tui

import (
	"bytes"
	"fmt"
	"sync"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// A desk terminal's outbox: keys coalesced, each paste whole and confirmed read, resent after a lost link.

var (
	partMax   = 768 << 10       // one message of a paste: fleetd reads 1 MiB at most
	keysMax   = 32 << 10        // one message of keys and answers
	maxPaste  = 8 << 20         // the longest text typed as a paste
	queueMax  = 64 << 20        // all a terminal holds for its link
	pasteKeep = 2 * time.Minute // a paste the link never took is dropped after this
	maxTries  = 3               // connections a part of a paste is tried on
)

const landSettle = 2 * time.Second // fleetd may still lose a paste read this recently, if its link drops

// unit is what goes in one message, or a paste in as many as it takes.
type unit struct {
	b     []byte
	paste bool
	at    time.Time
	off   int  // bytes across (a paste's: confirmed read)
	busy  bool // on its way
	tries int
	spilt bool // a paste over queueMax, dropped whole
	close bool // the closing bracket of a paste given up: never dropped
}

type outbox struct {
	part   int           // partMax, as made
	max    int           // queueMax, as made
	keep   time.Duration // pasteKeep, as made
	mu     sync.Mutex
	q      []*unit
	open   *unit // the paste being drained
	size   int
	landed time.Time     // a paste part was last read by fleetd
	ready  chan struct{} // something to send (cap 1)
	gone   chan struct{} // the emulator ended
	say    func(string)  // a notice for the operator
}

func newOutbox(say func(string)) *outbox {
	return &outbox{part: partMax, max: queueMax, keep: pasteKeep, ready: make(chan struct{}, 1), gone: make(chan struct{}), say: say}
}

func (b *outbox) kick() {
	select {
	case b.ready <- struct{}{}:
	default:
	}
}

// put queues what the emulator sent, into the paste being drained if there is one.
func (b *outbox) put(p []byte, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.open != nil && b.open.spilt {
		return
	}
	if b.size+len(p) > b.max {
		b.say(fmt.Sprintf("not typed: %s already waits for the link", bytesOf(int64(b.size))))
		if b.open != nil {
			b.remove(b.open)
			b.open.spilt = true
		}
		return
	}
	b.size += len(p)
	if b.open != nil {
		b.open.b = append(b.open.b, p...)
		return
	}
	if n := len(b.q); n > 0 && !b.q[n-1].paste && !b.q[n-1].busy && len(b.q[n-1].b)+len(p) <= keysMax {
		b.q[n-1].b = append(b.q[n-1].b, p...)
	} else {
		b.q = append(b.q, &unit{b: append([]byte(nil), p...), at: now})
	}
	b.kick()
}

// begin starts a paste: what the emulator sends until seal is its.
func (b *outbox) begin(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.open = &unit{paste: true, at: now}
	b.q = append(b.q, b.open)
}

// seal ends the paste begun: it may go.
func (b *outbox) seal() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if u := b.open; u != nil && len(u.b) == 0 {
		b.remove(u)
	}
	b.open = nil
	b.kick()
	time.AfterFunc(b.keep+time.Second, b.kick) // expire it then if no link took it
}

// next is what to send, marked busy; until primed, pastes wait and the answers to tmux's queries go.
func (b *outbox) next(primed bool) (*unit, []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, u := range b.q {
		switch {
		case u == b.open || u.busy:
			return nil, nil
		case u.paste && !primed:
			continue
		}
		u.busy = true
		if !u.paste {
			return u, u.b
		}
		return u, u.b[u.off:min(len(u.b), u.off+b.part)]
	}
	return nil, nil
}

// sent is n bytes of u across, a paste's confirmed read by fleetd.
func (b *outbox) sent(u *unit, n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	u.busy, u.tries = false, 0
	u.off += n
	if u.paste {
		b.landed = time.Now()
	}
	if u.off >= len(u.b) {
		b.remove(u)
	}
}

// lost is u's message lost with its link: a paste part is retried, then given up and its bracket closed.
func (b *outbox) lost(u *unit, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	u.busy = false
	if !b.has(u) {
		return
	}
	if !u.paste {
		b.remove(u)
		return
	}
	if u.tries++; u.tries < maxTries || u.close {
		return
	}
	b.remove(u)
	if u.off == 0 {
		b.say(fmt.Sprintf("a paste of %s was not typed: the link failed it %d times", bytesOf(int64(len(u.b))), maxTries))
		return
	}
	b.say(fmt.Sprintf("a paste was cut short at %s of %s: the link failed it %d times", bytesOf(int64(u.off)), bytesOf(int64(len(u.b))), maxTries))
	typed := u.b[:u.off]
	if bytes.LastIndex(typed, []byte(ansi.BracketedPasteStart)) > bytes.LastIndex(typed, []byte(ansi.BracketedPasteEnd)) {
		end := &unit{b: []byte(ansi.BracketedPasteEnd), paste: true, at: now, close: true}
		b.q = append([]*unit{end}, b.q...)
		b.size += len(end.b)
	}
}

// cut is the link lost: a paste fleetd read just before may not have reached the session.
func (b *outbox) cut(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.landed.IsZero() && now.Sub(b.landed) < landSettle {
		b.say("the link dropped just as a paste reached fleetd: check it arrived whole")
	}
	b.landed = time.Time{}
}

// fresh is a new connection: keys and answers left from the last are dropped.
func (b *outbox) fresh() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, u := range append([]*unit(nil), b.q...) {
		if !u.paste && !u.busy {
			b.remove(u)
		}
	}
}

// prime is the session's tmux drawn: its answers go ahead of the pastes that waited.
func (b *outbox) prime() {
	b.mu.Lock()
	defer b.mu.Unlock()
	var first, then []*unit
	for _, u := range b.q {
		if u.paste {
			then = append(then, u)
		} else {
			first = append(first, u)
		}
	}
	b.q = append(first, then...)
	b.kick()
}

// expire drops the pastes that waited too long for a link.
func (b *outbox) expire(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, u := range append([]*unit(nil), b.q...) {
		if u.paste && !u.close && u != b.open && !u.busy && u.off == 0 && now.Sub(u.at) > b.keep {
			b.remove(u)
			b.say(fmt.Sprintf("a paste of %s was not typed: no link for %s", bytesOf(int64(len(u.b))), b.keep))
		}
	}
}

// clear drops what waits, which can never be typed, for why.
func (b *outbox) clear(why string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, u := range append([]*unit(nil), b.q...) {
		if u.paste && u != b.open {
			n++
		}
		if u != b.open {
			b.remove(u)
		}
	}
	if n > 0 {
		b.say(fmt.Sprintf("%d %s not typed: %s", n, plural(n, "paste", "pastes"), why))
	}
}

// end is the emulator gone: nothing more is sent.
func (b *outbox) end() { close(b.gone) }

func (b *outbox) has(u *unit) bool {
	for _, x := range b.q {
		if x == u {
			return true
		}
	}
	return false
}

func (b *outbox) remove(u *unit) {
	for i, x := range b.q {
		if x == u {
			b.q = append(b.q[:i], b.q[i+1:]...)
			b.size -= len(u.b)
			return
		}
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
