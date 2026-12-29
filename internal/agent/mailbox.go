package agent

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"go.uber.org/zap"
)

// Per-conversation mailboxes.
//
// One inbox worker handled one event to completion, so a claude_code.call that
// took eight minutes left the agent deaf to every other chat, loop and mesh
// peer for eight minutes. Ordering was the reason it was serial, but ordering
// only matters WITHIN a conversation: two WhatsApp chats have no order between
// them, and neither does a chat and a scheduled job.
//
// So events are keyed by conversation. Each key gets its own worker, sequential
// within itself and concurrent with every other.

const (
	// maxConversations bounds how many conversations are at work at once, so a
	// flood of distinct chats cannot hold a model call each. One more waits for
	// a place.
	maxConversations = 64
	// manyWait is how many messages may wait before the log says so.
	manyWait = 500
	// idleTimeout retires a worker whose conversation has gone quiet.
	idleTimeout = 5 * time.Minute
)

// turnOverWait is how long a conversation's next event waits for the turn an
// ended run left at work there. That turn was cancelled and is nearly over; one
// that will not end must not silence its chat for good.
const turnOverWait = time.Minute

// letter is an event in a mailbox. cut: a turn over it began and was cut off,
// so taking it up is another attempt. open, when set, is called as its turn
// is about to begin, and the letter is let go when it says no: a turn a
// restart took up waits in the journal until then (Agent.SendResumed).
type letter struct {
	evt  bus.Event
	cut  bool
	open func() bool
}

// mailbox is one conversation. It outlives a run: the next one takes it over
// with what is in it and with the turn still at work on it.
type mailbox struct {
	mu    sync.Mutex
	queue []letter
	taken []bus.Event   // out of the queue and not dealt with yet
	wake  chan struct{} // something is in the queue
	turn  chan struct{} // full while a turn of this conversation is at work
}

func newMailbox() *mailbox {
	return &mailbox{wake: make(chan struct{}, 1), turn: make(chan struct{}, 1)}
}

func (b *mailbox) signal() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// add puts a letter at the end of the queue, however long it is: the journal
// holds its turn already (KarmaxRuntime.openTurn), so what waits here is taken
// up after a restart too, while an event refused here was tried again for a few
// seconds and then given up.
func (b *mailbox) add(w letter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.queue = append(b.queue, w)
	b.signal()
}

// putBack returns an event to the head of the queue: it came before the rest.
func (b *mailbox) putBack(w letter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.queue = append([]letter{w}, b.queue...)
	b.signal()
}

func (b *mailbox) next() (letter, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.queue) == 0 {
		return letter{}, false
	}
	w := b.queue[0]
	b.queue = b.queue[1:]
	b.taken = append(b.taken, w.evt)
	return w, true
}

// dealtWith is called when a letter that next gave is closed or put back.
func (b *mailbox) dealtWith(w letter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if i := slices.IndexFunc(b.taken, func(e bus.Event) bool { return e.ID == w.evt.ID }); i >= 0 {
		b.taken = slices.Delete(b.taken, i, i+1)
	}
}

func (b *mailbox) empty() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.queue) == 0
}

// done reports that nothing waits and no turn is at work, which may yet put
// its event back.
func (b *mailbox) done() bool { return b.empty() && len(b.turn) == 0 }

type mailboxes struct {
	ctx context.Context
	// handler handles an event, or returns it to be put back when the run ended
	// before it could.
	handler  func(letter) *letter
	log      *zap.Logger
	open     chan struct{} // nothing is handled before it closes; nil is open
	turnWait time.Duration // turnOverWait
	places   chan struct{} // one is held by each turn at work: maxConversations

	mu    sync.Mutex
	boxes map[string]*mailbox
	many  bool // the log said that more than manyWait wait
}

func newMailboxes(ctx context.Context, log *zap.Logger, handler func(bus.Event)) *mailboxes {
	return &mailboxes{
		ctx:      ctx,
		handler:  func(w letter) *letter { handler(w.evt); return nil },
		log:      log,
		turnWait: turnOverWait,
		places:   make(chan struct{}, maxConversations),
		boxes:    make(map[string]*mailbox),
	}
}

// deliver routes an event to its conversation. It is never refused: it waits
// there behind what came before it, and a conversation beyond maxConversations
// waits for a place.
func (m *mailboxes) deliver(e bus.Event) { m.put(letter{evt: e}) }

// deliverResumed is deliver for a turn a restart took up.
func (m *mailboxes) deliverResumed(e bus.Event, open func() bool) {
	m.put(letter{evt: e, open: open})
}

func (m *mailboxes) put(w letter) {
	key := conversationKey(w.evt)

	m.mu.Lock()
	defer m.mu.Unlock() // to the end: a worker drops its mailbox only while it is empty
	box, ok := m.boxes[key]
	if !ok {
		box = newMailbox()
		m.boxes[key] = box
		go m.work(key, box)
	}
	box.add(w)
	m.sayMany(key)
}

// sayMany says in the log that many messages wait: once, and again only after
// they went down to half of that. Called with m.mu held.
func (m *mailboxes) sayMany(key string) {
	switch n := m.waiting(); {
	case n > manyWait && !m.many:
		m.many = true
		m.log.Warn("many messages wait for their turn; none is given up", zap.Int("waiting", n), zap.String("last_for", key))
	case n <= manyWait/2:
		m.many = false
	}
}

// waiting is how many messages are in the queues. Called with m.mu held.
func (m *mailboxes) waiting() (n int) {
	for _, box := range m.boxes {
		box.mu.Lock()
		n += len(box.queue)
		box.mu.Unlock()
	}
	return n
}

func (m *mailboxes) work(key string, box *mailbox) {
	idle := time.NewTimer(idleTimeout)
	defer idle.Stop()
	defer m.leave(key, box)

	if m.open != nil {
		select {
		case <-m.ctx.Done():
		case <-m.open:
		}
	}
	var patience <-chan time.Time // with the turn of the run before
	for m.ctx.Err() == nil {
		if box.empty() {
			select {
			case <-m.ctx.Done():
			case <-box.wake:
			case <-idle.C:
				// Retire only if nothing arrived in the meantime; the delivering
				// goroutine holds the same lock, so this cannot race a new event
				// into a mailbox nobody is reading.
				m.mu.Lock()
				if box.done() {
					delete(m.boxes, key)
					m.mu.Unlock()
					return
				}
				m.mu.Unlock()
				idle.Reset(idleTimeout)
			}
			continue
		}

		// One turn at a time, also across a restart of the agent.
		mine := false
		select {
		case box.turn <- struct{}{}:
			mine = true
		default:
			if patience == nil {
				patience = time.After(m.turnWait)
			}
			select {
			case box.turn <- struct{}{}:
				mine = true
			case <-m.ctx.Done():
				continue
			case <-patience:
				m.log.Warn("a turn of the run before does not end; going on without it", zap.String("conversation", key))
				over := make(chan time.Time)
				close(over)
				patience = over // waited once, not for every event
			}
		}
		placed := false
		select {
		case m.places <- struct{}{}:
			placed = true
		case <-m.ctx.Done():
		}
		if m.ctx.Err() == nil {
			if w, ok := box.next(); ok {
				if w.open == nil || w.open() {
					w.open = nil
					if back := m.handler(w); back != nil {
						box.putBack(*back)
					}
				}
				box.dealtWith(w)
			}
		}
		if placed {
			<-m.places
		}
		if mine {
			<-box.turn
		}
		if !idle.Stop() {
			select {
			case <-idle.C:
			default:
			}
		}
		idle.Reset(idleTimeout)
	}
}

// leave drops the mailbox of a run that ended, unless something is left in it:
// that is the next run's (takeOver).
func (m *mailboxes) leave(key string, box *mailbox) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.boxes[key] == box && box.done() {
		delete(m.boxes, key)
	}
	if !box.empty() {
		box.signal() // this worker may have taken the next one's
	}
}

// takeOver works on what the mailboxes of an ended run still hold.
func (m *mailboxes) takeOver(last *mailboxes) {
	if last == nil {
		return
	}
	last.mu.Lock()
	defer last.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, box := range last.boxes {
		m.boxes[key] = box
		go m.work(key, box)
	}
}

// unfinished are the events in the mailboxes: those that wait, and those a
// worker has taken out and not dealt with yet.
func (m *mailboxes) unfinished() []bus.Event {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []bus.Event
	for _, box := range m.boxes {
		box.mu.Lock()
		out = append(out, box.taken...)
		for _, w := range box.queue {
			out = append(out, w.evt)
		}
		box.mu.Unlock()
	}
	return out
}

// active reports how many conversations are in flight, for the status view.
func (m *mailboxes) active() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.boxes)
}

// conversationKey decides what must stay in order.
//
// Two messages in one chat must be answered in the order they arrived. Two
// messages in different chats must not wait for each other, and a scheduled job
// has no ordering relationship with either.
func conversationKey(e bus.Event) string {
	switch e.Kind {
	case bus.EventCommsMessage, bus.EventCommsSent:
		if id, _ := e.Payload["channel_id"].(string); id != "" {
			return "chat:" + id
		}
	case bus.EventScheduledJob:
		if id, _ := e.Payload["job_id"].(string); id != "" {
			return "job:" + id
		}
	case bus.EventWebhookFired:
		if route, _ := e.Payload["route"].(string); route != "" {
			return "hook:" + route
		}
	case bus.EventTimerFired:
		if id, _ := e.Payload["timer_id"].(string); id != "" {
			return "timer:" + id
		}
	}
	// Anything unkeyed shares one lane, which keeps its relative order and
	// still runs alongside the conversations that matter.
	return "kind:" + string(e.Kind)
}
