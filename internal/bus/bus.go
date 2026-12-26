package bus

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// The durable event log. An event is on disk before any subscriber sees it, and
// each subscriber records how far it has read, so a crash resumes rather than
// starting blind.
//
// Delivery is at-least-once: after a crash between a handler's return and the
// saving of its position, the subscriber gets that event again, so every handler
// must tolerate a repeat.

const (
	batchSize = 128
	// idlePoll is the backstop for a wake-up missed between append and notify.
	idlePoll = 5 * time.Second
	// maxAttempts before dead-lettering, so one bad event cannot block the rest.
	maxAttempts = 3
)

// Attempts is how many times a subscriber is handed an event before the event
// is given up on (dead-lettered).
const Attempts = maxAttempts

// Handler processes one event. Returning nil advances the subscriber's offset;
// returning an error retries, and then dead-letters.
type Handler func(context.Context, Event) error

// Journal is the durable storage the log needs, narrowed to what it uses.
type Journal interface {
	AppendLogEvent(store.LogEvent) (int64, error)
	LogEventsAfter(workspace string, after int64, kinds []string, limit int) ([]store.LogEvent, error)
	ConsumerOffset(name, workspace string) (int64, bool, error)
	LogHead(workspace string) (int64, error)
	SetConsumerOffset(name, workspace string, seq int64) error
	RecordDeadLetter(store.DeadLetter) error
}

// Log is the append-only event log and its subscribers.
type Log struct {
	journal   Journal
	workspace string
	log       *zap.Logger

	onDead func(store.DeadLetter)
	// retryDelay is a field so tests can collapse the backoff.
	retryDelay func(attempt int) time.Duration

	// held, when set, says that no event may be delivered now.
	held func() bool

	// notify is closed and replaced on each publish to wake waiting consumers.
	mu     sync.Mutex
	notify chan struct{}
	// published is told of each event once it is recorded; nil is nobody.
	published func(Event)
	// read is how far each subscriber running in this process has read, so
	// that Passed asks no database on every publish.
	read map[string]int64
}

func NewLog(j Journal, workspace string, log *zap.Logger) *Log {
	if workspace == "" {
		workspace = store.DefaultWorkspace
	}
	return &Log{
		journal:    j,
		workspace:  workspace,
		log:        log,
		notify:     make(chan struct{}),
		retryDelay: backoff,
	}
}

// OnDeadLetter installs the notifier for events that were given up on.
func (l *Log) OnDeadLetter(fn func(store.DeadLetter)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.onDead = fn
}

// Hold installs what keeps events back for a while: they stay in the log and
// are delivered when held says no. Called before the first Consume.
func (l *Log) Hold(held func() bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held = held
}

// holdPoll is how often a held subscriber asks again.
const holdPoll = 250 * time.Millisecond

// Held reports whether events are kept back now. What starts work without an
// event asks it first.
func (l *Log) Held() bool {
	l.mu.Lock()
	held := l.held
	l.mu.Unlock()
	return held != nil && held()
}

// release waits while events are held, and reports false when cancelled.
func (l *Log) release(ctx context.Context) bool {
	for l.Held() {
		if !sleepOrDone(ctx, holdPoll) {
			return false
		}
	}
	return true
}

// Publish appends an event, durable once this returns nil. A failed append
// means no subscriber will ever see it, so the error is worth handling.
func (l *Log) Publish(e Event) error {
	if e.ID == "" {
		e.ID = uuid.New().String()
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now()
	}
	seq, err := l.journal.AppendLogEvent(store.LogEvent{
		ID:        e.ID,
		Workspace: l.workspace,
		Kind:      string(e.Kind),
		AgentID:   e.AgentID,
		Payload:   e.Payload,
		Meta:      e.Meta,
		CreatedAt: e.Timestamp,
	})
	if err != nil {
		l.log.Error("event could not be recorded; no subscriber will see it",
			zap.String("kind", string(e.Kind)), zap.Error(err))
		return fmt.Errorf("bus: append %s: %w", e.Kind, err)
	}
	e.Seq = seq
	l.mu.Lock()
	told := l.published
	l.mu.Unlock()
	if told != nil {
		told(e) // before the wake, so that it is told before it is read
	}
	l.wake()
	return nil
}

// Passed reports that the subscriber name has read past the event at seq.
func (l *Log) Passed(name string, seq int64) bool {
	if seq <= 0 {
		return false
	}
	l.mu.Lock()
	offset, known := l.read[name]
	l.mu.Unlock()
	if !known { // not running here: what it recorded
		var err error
		offset, known, err = l.journal.ConsumerOffset(name, l.workspace)
		known = known && err == nil
	}
	return known && offset >= seq
}

// readTo notes that the subscriber name has read up to seq.
func (l *Log) readTo(name string, seq int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.read == nil {
		l.read = map[string]int64{}
	}
	if was, ok := l.read[name]; !ok || seq > was {
		l.read[name] = seq
	}
}

// Unread is up to limit events of these kinds the subscriber name has not read,
// oldest first; none for a subscriber that never ran.
func (l *Log) Unread(name string, kinds []EventKind, limit int) ([]Event, error) {
	offset, known, err := l.journal.ConsumerOffset(name, l.workspace)
	if err != nil || !known {
		return nil, err
	}
	filter := make([]string, 0, len(kinds))
	for _, k := range kinds {
		filter = append(filter, string(k))
	}
	recs, err := l.journal.LogEventsAfter(l.workspace, offset, filter, limit)
	events := make([]Event, 0, len(recs))
	for _, rec := range recs {
		events = append(events, eventFrom(rec))
	}
	return events, err
}

// OnPublish installs what is told of each event once it is recorded, with its
// Seq, in the publisher's goroutine, before Publish returns and before any
// subscriber is woken for it. It must not block.
func (l *Log) OnPublish(fn func(Event)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.published = fn
}

// Consume runs a durable subscriber until ctx is cancelled. The name is the
// offset's identity: stable across restarts, unique per subscriber.
// Consume registers a durable subscriber and returns once its starting point is
// fixed.
//
// The offset is resolved SYNCHRONOUSLY, before the worker is spawned. If it were
// resolved in the goroutine, an event published in the moment after registering
// could land before the subscriber had recorded its head — and a new subscriber
// starting at the head would then skip it. Registration has to be a point in
// time, not a race.
func (l *Log) Consume(ctx context.Context, name string, kinds []EventKind, h Handler) {
	offset, ok := l.startingPoint(name)
	if !ok {
		return
	}
	l.readTo(name, offset)
	go l.consume(ctx, name, kinds, h, offset)
}

// Reserve fixes where a subscriber that has never run begins, as Consume
// would, for one that starts consuming later: what is published meanwhile
// waits for it rather than being behind its head.
func (l *Log) Reserve(name string) {
	if offset, ok := l.startingPoint(name); ok {
		l.readTo(name, offset) // kept here too, should it not have been written
	}
}

// startingPoint fixes where a subscriber begins.
func (l *Log) startingPoint(name string) (int64, bool) {
	offset, known, err := l.journal.ConsumerOffset(name, l.workspace)
	if err != nil {
		// Starting from zero would replay everything retained.
		l.log.Error("could not read subscriber offset; not starting",
			zap.String("subscriber", name), zap.Error(err))
		return 0, false
	}
	if !known {
		l.mu.Lock()
		reserved, ok := l.read[name]
		l.mu.Unlock()
		if ok { // Reserve fixed it, and could not write it
			return reserved, true
		}
		// A subscriber that has never run starts at the HEAD, not at zero.
		//
		// Starting at zero replays the whole retained history through it, which
		// for the agent router means re-delivering every WhatsApp message ever
		// received — the agent would answer conversations that finished months
		// ago. Events are durable so that nothing is lost while a subscriber is
		// DOWN; a subscriber that never existed missed nothing.
		head, err := l.journal.LogHead(l.workspace)
		if err != nil {
			l.log.Error("could not read the log head; not starting",
				zap.String("subscriber", name), zap.Error(err))
			return 0, false
		}
		offset = head
		if err := l.journal.SetConsumerOffset(name, l.workspace, offset); err != nil {
			l.log.Warn("could not record a new subscriber's starting point",
				zap.String("subscriber", name), zap.Error(err))
		}
		l.log.Info("new subscriber starts at the head rather than replaying history",
			zap.String("subscriber", name), zap.Int64("from_seq", offset))
	}
	return offset, true
}

func (l *Log) consume(ctx context.Context, name string, kinds []EventKind, h Handler, offset int64) {
	filter := make([]string, 0, len(kinds))
	for _, k := range kinds {
		filter = append(filter, string(k))
	}
	l.log.Info("event subscriber started",
		zap.String("subscriber", name), zap.Int64("from_seq", offset))

	for {
		waiter := l.waiter() // before the read, or a publish in between is missed

		batch, err := l.journal.LogEventsAfter(l.workspace, offset, filter, batchSize)
		if err != nil {
			l.log.Warn("could not read the event log",
				zap.String("subscriber", name), zap.Error(err))
			if !sleepOrDone(ctx, idlePoll) {
				return
			}
			continue
		}

		for _, rec := range batch {
			if !l.release(ctx) || !l.deliver(ctx, name, h, rec) {
				return // cancelled mid-event; it stays unacked and is redelivered
			}
			offset = rec.Seq
			l.readTo(name, offset)
			if err := l.journal.SetConsumerOffset(name, l.workspace, offset); err != nil {
				l.log.Warn("could not record subscriber progress",
					zap.String("subscriber", name), zap.Error(err))
			}
		}
		if len(batch) > 0 {
			continue
		}

		select {
		case <-ctx.Done():
			return
		case <-waiter:
		case <-time.After(idlePoll):
		}
	}
}

// deliver retries before giving up, reporting false only when cancelled, which
// leaves the event unacked on purpose.
func (l *Log) deliver(ctx context.Context, name string, h Handler, rec store.LogEvent) bool {
	e := eventFrom(rec)
	var lastErr error

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if ctx.Err() != nil {
			return false
		}
		err := call(ctx, h, e)
		if err == nil {
			return true
		}
		lastErr = err
		l.log.Warn("event handler failed",
			zap.String("subscriber", name), zap.String("kind", rec.Kind),
			zap.Int("attempt", attempt), zap.Error(err))
		if attempt < maxAttempts && !sleepOrDone(ctx, l.retryDelay(attempt)) {
			return false
		}
	}

	dead := store.DeadLetter{
		Subscriber: name, EventSeq: rec.Seq, EventID: rec.ID,
		Kind: rec.Kind, Attempts: maxAttempts, LastError: lastErr.Error(),
	}
	if err := l.journal.RecordDeadLetter(dead); err != nil {
		l.log.Error("could not record a dead-lettered event",
			zap.String("subscriber", name), zap.Error(err))
	}
	l.log.Error("event dead-lettered; the work it would have triggered did NOT happen",
		zap.String("subscriber", name), zap.String("kind", rec.Kind),
		zap.String("event_id", rec.ID), zap.Error(lastErr))

	l.mu.Lock()
	fn := l.onDead
	l.mu.Unlock()
	if fn != nil {
		fn(dead)
	}
	return true
}

// call turns a handler panic into a retryable error, so one bad payload cannot
// take every later event with it.
func call(ctx context.Context, h Handler, e Event) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("handler panicked: %v\n%s", r, debug.Stack())
		}
	}()
	return h(ctx, e)
}

func eventFrom(rec store.LogEvent) Event {
	return Event{
		ID:        rec.ID,
		Kind:      EventKind(rec.Kind),
		AgentID:   rec.AgentID,
		Timestamp: rec.CreatedAt,
		Payload:   rec.Payload,
		Meta:      rec.Meta,
		Seq:       rec.Seq,
	}
}

func backoff(attempt int) time.Duration {
	switch attempt {
	case 1:
		return time.Second
	case 2:
		return 5 * time.Second
	default:
		return 15 * time.Second
	}
}

func sleepOrDone(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (l *Log) wake() {
	l.mu.Lock()
	defer l.mu.Unlock()
	close(l.notify)
	l.notify = make(chan struct{})
}

func (l *Log) waiter() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.notify
}
