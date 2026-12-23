package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Lanes: one turn for a burst, and nothing lost when it crashes.
//
// With KARMAX_COALESCE set, lanes take the mailboxes' place. An event is on
// disk before the bus moves past it, and it is acknowledged only when the turn
// that took it is over. What must stay in order shares a lane; lanes do not
// wait for each other, except for the session, which runs one turn at a time.
// While it is busy events wait here, where the operator's can go first and
// several from one lane can share a turn, rather than in a queue on the
// session itself, where they could only wait their turn and time out.
//
// Unset, none of this runs: see mailbox.go.

const (
	laneMaxWait    = 20 * time.Second
	laneUrgentAge  = 10 * time.Minute
	laneScreeners  = 8
	laneHold       = 15 * time.Second
	laneRetry      = 5 * time.Second
	laneKeep       = 14 * 24 * time.Hour
	laneSoloAfter  = 2 // crashes a shared turn may survive before each event runs alone
	laneMaxStarts  = 3 // turns one event may start; the runtime's maxTurnAttempts
	laneCloseWait  = 30 * time.Second
	laneSendLength = 500
)

// LaneConfig is how events wait for a turn.
type LaneConfig struct {
	// Quiet is how long a lane must have been silent before its turn. Zero
	// takes whatever is waiting as soon as the session is free.
	Quiet time.Duration
	// MaxWait bounds that wait from the first event.
	MaxWait time.Duration
}

// LaneConfigFromEnv reads KARMAX_COALESCE: a duration, or unset for off (nil).
func LaneConfigFromEnv() (*LaneConfig, error) {
	raw := strings.TrimSpace(os.Getenv("KARMAX_COALESCE"))
	if raw == "" {
		return nil, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return nil, fmt.Errorf("KARMAX_COALESCE: %w", err)
	}
	if d < 0 {
		return nil, fmt.Errorf("KARMAX_COALESCE: %s is negative", raw)
	}
	return &LaneConfig{Quiet: d, MaxWait: max(laneMaxWait, d)}, nil
}

// laneStore is the part of the store lanes live in.
type laneStore interface {
	AddLaneEvent(store.LaneEvent) (string, error)
	SetLaneEventScreened(eventID, eventJSON, item string) error
	CloseLaneEvent(eventID, status, why string) error
	StartTurnBatch(store.TurnBatch) error
	FinishTurnBatch(id, status, why string) error
	SplitTurnBatch(id string) error
	OpenLanes(agentID string) ([]store.LaneEvent, []store.TurnBatch, error)
	OwnLaneTurns(agentID string) error
	MoveLaneItem(agentID, from, to string) (int64, error)
	BeginTurnSend(store.TurnSend) error
	EndTurnSend(id string, sent bool) error
	TurnSends(batchID string) ([]store.TurnSend, error)
	OtherSends(batchID string, since time.Time) ([]store.TurnSend, error)
	PruneLanes(before time.Time) (int64, error)
}

// laneClock is time, replaceable in tests.
type laneClock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) (stop func())
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }
func (wallClock) AfterFunc(d time.Duration, f func()) func() {
	t := time.AfterFunc(d, f)
	return func() { t.Stop() }
}

// waiting is one event in a lane.
type waiting struct {
	evt               bus.Event
	lane, item, actor string
	pos               int64
	at                time.Time
	screened, saved   bool
	operator, urgent  bool
	over              bool // its turn has ended, whether or not that is stored
	starts            int
}

type laneQueue struct {
	key    string
	events []*waiting
	// screening: a worker is going through the events in order.
	screening bool
	// running: a turn has events from this lane.
	running bool
	// again are turns the last process did not finish; they go first.
	again []*turnBatch
	// held waits for the agent's engine to be in place.
	held bool
	// ack stops the "on it" the operator is owed if this takes long.
	ack func()
}

// turnBatch is one turn and the events it took.
type turnBatch struct {
	id      string
	lanes   []*laneQueue
	events  []*waiting
	started time.Time
	saved   bool
	session bool // it holds the session
	// again: the process died during it. sends is what it had recorded, and
	// maybeAnswered that its answer may have reached its own chat.
	again         bool
	sends         []store.TurnSend
	maybeAnswered bool
	// acks stop the "on it" its lanes promised while it waited.
	acks []func()
	ctx  context.Context
	// before is what had gone to its chat when it started. The record is kept
	// to the second, and one lane turn starts as another's answer goes out:
	// without this the second would take that answer for its own.
	before map[string]bool
}

func (b *turnBatch) sentBefore() map[string]bool {
	if b == nil {
		return nil
	}
	return b.before
}

// startable reports that every lane a repeated turn needs is free, and has
// nothing older to repeat.
func (b *turnBatch) startable() bool {
	for _, q := range b.lanes {
		if q.running || len(q.again) == 0 || q.again[0] != b {
			return false
		}
	}
	return true
}

func (b *turnBatch) evts() []bus.Event {
	out := make([]bus.Event, len(b.events))
	for i, w := range b.events {
		out[i] = w.evt
	}
	return out
}

// sessionAsk is a caller outside the lanes waiting for the session.
type sessionAsk struct {
	rank  int
	pos   int64
	at    time.Time
	grant chan struct{}
}

type lanes struct {
	a     *Agent
	cfg   LaneConfig
	st    laneStore
	clock laneClock
	log   *zap.Logger
	ctx   context.Context

	screens chan struct{}
	wg      sync.WaitGroup
	// step is told each point a crash can fall at. Tests only.
	step func(string)

	mu      sync.Mutex
	queues  map[string]*laneQueue
	known   map[string]*waiting
	asks    []*sessionAsk
	current *turnBatch // the turn holding the session
	busy    bool       // the session is taken, by current or by an ask
	lastPos int64
	closed  bool
	loading bool
	early   []*waiting // see leaveToLoad
	wake    func()
	// owed are writes the disk refused, oldest first.
	owed     []func() error
	owedWake func()
	pruned   time.Time
}

func newLanes(ctx context.Context, a *Agent, cfg LaneConfig, st laneStore, clock laneClock) *lanes {
	return &lanes{
		a: a, cfg: cfg, st: st, clock: clock, log: a.log, ctx: ctx,
		screens: make(chan struct{}, laneScreeners),
		queues:  map[string]*laneQueue{}, known: map[string]*waiting{},
	}
}

func (l *lanes) at(step string) {
	if l.step != nil {
		l.step(step)
	}
}

// accept takes an event for good: it is on disk when this returns nil, or in
// memory with the write owed when the disk refuses it. It never refuses an
// event for being behind.
func (l *lanes) accept(e bus.Event) error {
	if e.ID == "" {
		e.ID = uuid.New().String()
	}
	w := l.newWaiting(e, l.clock.Now())
	l.mu.Lock()
	if l.closed {
		w.pos = l.nextPos()
		l.mu.Unlock()
		// The agent is stopped, perhaps for longer than the bus keeps trying.
		// On disk the event waits for the next start.
		if _, err := l.st.AddLaneEvent(w.row(l.a.def.ID)); err != nil {
			return fmt.Errorf("agent %s is stopped: %w", l.a.def.ID, err)
		}
		if next := l.a.laneSet(); next != nil && next != l {
			return next.accept(e) // it started meanwhile, and may have read the disk already
		}
		return nil
	}
	if l.known[e.ID] != nil {
		l.mu.Unlock()
		return nil // waiting, or in a turn right now
	}
	w.pos = l.nextPos()
	l.known[e.ID] = w
	l.mu.Unlock()

	state, err := l.st.AddLaneEvent(w.row(l.a.def.ID))
	switch {
	case err != nil:
		// The bus gives up on an event after three tries, so refusing it here
		// would lose it. It runs from memory, and the write is made when it can be.
		l.log.Warn("could not store an event; it is handled from memory until the disk takes it",
			zap.String("event", e.ID), zap.Error(err))
		l.owe(func() error {
			l.mu.Lock()
			over := w.over
			l.mu.Unlock()
			if over {
				return nil
			}
			return l.saveWaiting(w)
		})
	case state == store.LaneClosed:
		l.mu.Lock()
		delete(l.known, e.ID)
		l.mu.Unlock()
		return nil
	case state == store.LaneOpen && l.leaveToLoad(w):
		return nil
	default:
		w.saved = true
	}
	l.at("accepted")

	l.mu.Lock()
	l.enqueue(w)
	l.mu.Unlock()
	l.pump()
	return nil
}

func (l *lanes) newWaiting(e bus.Event, at time.Time) *waiting {
	return &waiting{evt: e, lane: laneKey(e), at: at, operator: l.a.isOperatorMessage(e), actor: l.a.actingMember(e)}
}

func (w *waiting) row(agentID string) store.LaneEvent {
	raw, _ := json.Marshal(w.evt)
	return store.LaneEvent{EventID: w.evt.ID, AgentID: agentID, Lane: w.lane, Item: w.item, Pos: w.pos,
		EventJSON: string(raw), Screened: w.screened, CreatedAt: w.at}
}

// nextPos orders events by when they were accepted. Held under mu.
func (l *lanes) nextPos() int64 {
	l.lastPos = max(l.lastPos+1, time.Now().UnixNano())
	return l.lastPos
}

// enqueue puts an event in its lane and has it screened. Held under mu.
func (l *lanes) enqueue(w *waiting) *laneQueue {
	q := l.queues[w.lane]
	if q == nil {
		q = &laneQueue{key: w.lane}
		l.queues[w.lane] = q
	}
	at := sort.Search(len(q.events), func(i int) bool { return q.events[i].pos > w.pos })
	q.events = append(q.events[:at], append([]*waiting{w}, q.events[at:]...)...)
	if !q.screening && !l.closed {
		q.screening = true
		l.wg.Add(1)
		go l.screenLane(q)
	}
	return q
}

// screenLane puts a lane's events to the screener in order, and closes those
// no turn is needed for.
func (l *lanes) screenLane(q *laneQueue) {
	defer l.wg.Done()
	for {
		l.mu.Lock()
		var w *waiting
		for _, c := range q.events {
			if !c.screened {
				w = c
				break
			}
		}
		if w == nil || l.ctx.Err() != nil {
			q.screening = false
			l.drop(q)
			l.mu.Unlock()
			return
		}
		l.mu.Unlock()

		if !l.waitUnpaused() {
			continue
		}
		// The operator does not wait behind a storm being screened.
		if !w.operator {
			select {
			case l.screens <- struct{}{}:
			case <-l.ctx.Done():
				continue
			}
		}
		evt, proceed, err := l.screen(w.evt)
		if !w.operator {
			<-l.screens
		}
		if l.ctx.Err() != nil {
			continue // cut off, not decided: it is screened again at start
		}
		l.at("screened")
		if err != nil || !proceed {
			status, why := store.LaneDone, ""
			if err != nil {
				status, why = store.LaneFailed, err.Error()
			}
			l.settle(w, status, why)
			l.mu.Lock()
			q.events = without(q.events, w)
			l.mu.Unlock()
			l.pump()
			continue
		}
		item := l.a.itemOf(l.ctx, evt)
		urgent := turnIsUrgent(evt, l.a.operatingPolicy())
		l.mu.Lock()
		w.evt, w.item, w.urgent, w.screened = evt, item, urgent, true
		saved := w.saved
		if w.operator && q.ack == nil && (q.running || l.busy) {
			q.ack = l.a.startAckWatchdog(evt)
		}
		l.mu.Unlock()
		if saved {
			raw, _ := json.Marshal(evt)
			if err := l.st.SetLaneEventScreened(evt.ID, string(raw), item); err != nil {
				l.log.Warn("could not store a screening; a restart asks again", zap.String("event", evt.ID), zap.Error(err))
			}
		}
		l.at("screened-saved")
		l.pump()
	}
}

// screen asks System One about one event, and finds the messages no turn is
// for. A panic over one event is that event's failure.
func (l *lanes) screen(e bus.Event) (out bus.Event, proceed bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = l.a.panicked(e, r)
		}
	}()
	out, proceed = l.a.screen(e)
	return out, proceed && !l.a.leftToLoops(out), nil
}

func (l *lanes) waitUnpaused() bool {
	for l.a.isPaused() {
		select {
		case <-l.ctx.Done():
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
	return true
}

func without(ws []*waiting, w *waiting) []*waiting {
	for i, c := range ws {
		if c == w {
			return append(ws[:i:i], ws[i+1:]...)
		}
	}
	return ws
}

// drop forgets a lane with nothing in it. Held under mu.
func (l *lanes) drop(q *laneQueue) {
	if len(q.events) == 0 && !q.running && !q.screening && len(q.again) == 0 && l.queues[q.key] == q {
		delete(l.queues, q.key)
	}
}

// ready is what a lane's next turn may take: what is screened at its head, on
// one person's behalf. An event that was in a turn that died twice goes alone.
func (q *laneQueue) ready() []*waiting {
	n := 0
	for i, w := range q.events {
		if !w.screened || w.actor != q.events[0].actor {
			break
		}
		if w.starts >= laneSoloAfter {
			if i == 0 {
				n = 1
			}
			break
		}
		n = i + 1
	}
	return q.events[:n]
}

// due is when a lane's turn may start: now for the operator and for anything
// urgent, otherwise once the lane is quiet or its first event has waited
// long enough.
func (l *lanes) due(q *laneQueue, ready []*waiting) time.Time {
	first := ready[0].at
	if l.cfg.Quiet <= 0 {
		return first
	}
	for _, w := range ready {
		if w.operator || w.urgent {
			return first
		}
	}
	quiet, limit := q.events[len(q.events)-1].at.Add(l.cfg.Quiet), first.Add(l.cfg.MaxWait)
	if limit.Before(quiet) {
		return limit
	}
	return quiet
}

// Ranks, best first.
const (
	rankOperator = iota
	rankUrgent
	rankOther
)

func rankOf(ws []*waiting, now time.Time) int {
	rank := rankOther
	for _, w := range ws {
		if w.operator {
			return rankOperator
		}
		if w.urgent || now.Sub(w.at) >= laneUrgentAge {
			rank = rankUrgent
		}
	}
	return rank
}

// pump starts whatever can start. It is called whenever something changed:
// an event, a verdict, a turn ending, a wait running out.
func (l *lanes) pump() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.loading || l.ctx.Err() != nil {
		return
	}
	now := l.clock.Now()
	paused := l.a.isPaused() // a paused agent handles no events; it still answers when asked
	for l.startNext(now, paused) {
	}
	l.setTimer(now)
}

type candidate struct {
	q       *laneQueue
	ask     *sessionAsk
	take    []*waiting
	rank    int
	pos     int64
	session bool
}

// startNext starts the best turn that can run now. Held under mu.
func (l *lanes) startNext(now time.Time, paused bool) bool {
	var best *candidate
	better := func(c *candidate) {
		if best == nil || c.rank < best.rank || (c.rank == best.rank && c.pos < best.pos) {
			best = c
		}
	}
	for _, q := range l.queues {
		if q.running || q.held || paused {
			continue
		}
		take := q.ready()
		if len(q.again) > 0 {
			take = q.again[0].events
			if !q.again[0].startable() {
				continue
			}
		} else if len(take) == 0 || now.Before(l.due(q, take)) {
			continue
		}
		c := &candidate{q: q, take: take, rank: rankOf(take, now), pos: take[0].pos}
		c.session = l.a.needsSession(take)
		if c.session && l.busy {
			continue
		}
		better(c)
	}
	if !l.busy {
		for _, s := range l.asks {
			c := &candidate{ask: s, rank: s.rank, pos: s.pos, session: true}
			if c.rank == rankOther && now.Sub(s.at) >= laneUrgentAge {
				c.rank = rankUrgent
			}
			better(c)
		}
	}
	if best == nil {
		return false
	}
	if best.ask != nil {
		l.busy = true
		l.asks = withoutAsk(l.asks, best.ask)
		close(best.ask.grant)
		return true
	}
	var b *turnBatch
	if len(best.q.again) > 0 {
		b = best.q.again[0]
	} else {
		b = l.claim(best)
	}
	for _, q := range b.lanes {
		q.running = true
		if q.ack != nil {
			b.acks, q.ack = append(b.acks, q.ack), nil
		}
		if len(q.again) > 0 && q.again[0] == b {
			q.again = q.again[1:]
		}
	}
	b.session, b.ctx = best.session, l.ctx
	if b.session {
		l.busy, l.current = true, b
	}
	l.wg.Add(1)
	go l.run(b)
	return true
}

// claim takes a turn's events out of their lanes: the lane's own, those of
// other lanes about the same items, and, for a condition beginning, all the
// others beginning on that account. Held under mu.
func (l *lanes) claim(c *candidate) *turnBatch {
	b := &turnBatch{id: uuid.New().String(), started: time.Now()} // compared with the store's times, so never the test clock's
	take := func(q *laneQueue, ws []*waiting) {
		b.lanes = append(b.lanes, q)
		b.events = append(b.events, ws...)
		q.events = append([]*waiting(nil), q.events[len(ws):]...)
	}
	storm, items := stormOf(c.take), map[string]bool{}
	for _, w := range c.take {
		if w.item != "" {
			items[w.item] = true
		}
	}
	solo, actor := c.take[0].starts >= laneSoloAfter, c.take[0].actor
	take(c.q, c.take)
	if solo || !c.session {
		return b
	}
	for _, q := range l.queues {
		if q == c.q || q.running || q.held || len(q.again) > 0 {
			continue
		}
		ws := q.ready()
		if len(ws) == 0 || ws[0].starts >= laneSoloAfter || ws[0].actor != actor || !l.a.needsSession(ws) {
			continue
		}
		if storm != "" && stormOf(ws) == storm {
			take(q, ws)
			continue
		}
		n := 0
		for n < len(ws) && items[ws[n].item] {
			n++
		}
		if n > 0 {
			take(q, ws[:n])
		}
	}
	sort.SliceStable(b.events, func(i, j int) bool { return b.events[i].pos < b.events[j].pos })
	return b
}

// stormOf is the storm every one of these events belongs to, or "".
func stormOf(ws []*waiting) string {
	key := ""
	for i, w := range ws {
		k := stormKey(w.evt)
		if k == "" || (i > 0 && k != key) {
			return ""
		}
		key = k
	}
	return key
}

// setTimer wakes the lanes when the next wait runs out. Held under mu.
func (l *lanes) setTimer(now time.Time) {
	if l.wake != nil {
		l.wake()
		l.wake = nil
	}
	var next time.Time
	for _, q := range l.queues {
		ready := q.ready()
		if q.running || q.held || len(q.again) > 0 || len(ready) == 0 {
			continue
		}
		if d := l.due(q, ready); d.After(now) && (next.IsZero() || d.Before(next)) {
			next = d
		}
	}
	if !next.IsZero() {
		l.wake = l.clock.AfterFunc(next.Sub(now), l.pump)
	}
}

// run is one turn, from its record to its end.
func (l *lanes) run(b *turnBatch) {
	defer l.wg.Done()
	l.flushOwed()
	l.record(b)
	l.at("claimed")
	l.log.Info("lane turn", zap.String("turn", b.id), zap.Int("events", len(b.events)), zap.Int("lanes", len(b.lanes)),
		zap.Bool("again", b.again), zap.Duration("waited", l.clock.Now().Sub(b.events[0].at)))

	var err error
	if !nothingLeft(b.evts()) {
		err = l.a.runLaneTurn(b)
	}
	for _, stop := range b.acks {
		stop()
	}
	l.at("turn-over")
	if !errors.Is(err, errCut) {
		status, why := store.LaneDone, ""
		if err != nil {
			status, why = store.LaneFailed, err.Error()
		}
		l.finish(b, status, why)
		l.at("finished")
	}
	// Else the agent was stopped under it: it stays open, and runs again.

	l.mu.Lock()
	for _, q := range b.lanes {
		q.running = false
		l.drop(q)
	}
	if b.session {
		l.busy, l.current = false, nil
	}
	l.mu.Unlock()
	l.prune()
	l.pump()
}

// record stores the turn before it acts. A disk that refuses is tried again
// for a moment; then the turn runs unrecorded, because a person waiting for
// an answer matters more than the record of it.
func (l *lanes) record(b *turnBatch) {
	row := store.TurnBatch{ID: b.id, AgentID: l.a.def.ID, StartedAt: b.started}
	for _, w := range b.events {
		row.EventIDs = append(row.EventIDs, w.evt.ID)
	}
	for _, q := range b.lanes {
		row.Lanes = append(row.Lanes, q.key)
	}
	var err error
	for try := range 3 {
		if try > 0 {
			select {
			case <-l.ctx.Done():
				return
			case <-time.After(time.Duration(try) * 250 * time.Millisecond):
			}
		}
		err = nil
		for _, w := range b.events {
			if err = l.saveWaiting(w); err != nil {
				break
			}
		}
		if err == nil {
			err = l.st.StartTurnBatch(row)
		}
		if err == nil {
			b.saved = true
			return
		}
	}
	l.log.Error("could not record a turn; running it anyway", zap.String("turn", b.id), zap.Error(err))
}

// saveWaiting stores an event the disk refused when it arrived.
func (l *lanes) saveWaiting(w *waiting) error {
	l.mu.Lock()
	row, saved := w.row(l.a.def.ID), w.saved
	if w.over {
		row.Status = store.LaneDone // stored closed, or a crash here would run it again
	}
	l.mu.Unlock()
	if saved {
		return nil
	}
	if _, err := l.st.AddLaneEvent(row); err != nil {
		return err
	}
	l.mu.Lock()
	w.saved = true
	l.mu.Unlock()
	return nil
}

// finish acknowledges a turn's events.
func (l *lanes) finish(b *turnBatch, status, why string) {
	if !b.saved {
		for _, w := range b.events {
			l.settle(w, status, why)
		}
		return
	}
	done := func() error {
		if err := l.st.FinishTurnBatch(b.id, status, why); err != nil {
			return err
		}
		l.forget(b.events...)
		return nil
	}
	if err := done(); err != nil {
		l.log.Warn("could not close a turn; it is tried again", zap.String("turn", b.id), zap.Error(err))
		l.owe(done)
	}
}

// settle closes one event outside a recorded turn.
func (l *lanes) settle(w *waiting, status, why string) {
	l.mu.Lock()
	w.over = true
	l.mu.Unlock()
	done := func() error {
		if err := l.saveWaiting(w); err != nil {
			return err
		}
		if err := l.st.CloseLaneEvent(w.evt.ID, status, why); err != nil {
			return err
		}
		l.forget(w)
		return nil
	}
	if err := done(); err != nil {
		l.log.Warn("could not close an event; it is tried again", zap.String("event", w.evt.ID), zap.Error(err))
		l.owe(done)
	}
}

// forget lets go of finished events: from here the disk recognises a repeat.
func (l *lanes) forget(ws ...*waiting) {
	l.mu.Lock()
	for _, w := range ws {
		delete(l.known, w.evt.ID)
	}
	l.mu.Unlock()
}

// owe keeps a write the disk refused, to be made when it can be.
func (l *lanes) owe(f func() error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.owed = append(l.owed, f)
	if l.owedWake == nil && !l.closed {
		l.owedWake = l.clock.AfterFunc(laneRetry, func() {
			l.mu.Lock()
			l.owedWake = nil
			l.mu.Unlock()
			l.flushOwed()
		})
	}
}

// flushOwed makes the owed writes, in order, stopping at the first refused.
func (l *lanes) flushOwed() {
	l.mu.Lock()
	owed := l.owed
	l.owed = nil
	l.mu.Unlock()
	for i, f := range owed {
		if err := f(); err != nil {
			l.mu.Lock()
			l.owed = append(owed[i+1:len(owed):len(owed)], l.owed...)
			l.mu.Unlock()
			l.owe(f)
			return
		}
	}
}

func (l *lanes) prune() {
	now := time.Now()
	l.mu.Lock()
	due := now.Sub(l.pruned) > 24*time.Hour
	if due {
		l.pruned = now
	}
	l.mu.Unlock()
	if !due {
		return
	}
	if _, err := l.st.PruneLanes(now.Add(-laneKeep)); err != nil {
		l.log.Warn("could not prune finished lane events", zap.Error(err))
	}
}

// load takes over what the last process left open. Its events and turns wait
// until release, when the agent's engine is in place; what arrives meanwhile
// in other lanes does not.
func (l *lanes) load(hold bool) {
	id := l.a.def.ID
	seen := map[string]bool{}
	defer func() {
		l.mu.Lock()
		l.loading = false
		for _, w := range l.early {
			if !seen[w.evt.ID] && l.known[w.evt.ID] == nil {
				l.known[w.evt.ID] = w
				l.enqueue(w)
			}
		}
		l.early = nil
		l.mu.Unlock()
		l.pump()
	}()
	// First, so the older start-up recovery finds none of these running.
	if err := l.st.OwnLaneTurns(id); err != nil {
		l.log.Warn("could not take the lanes' journal rows", zap.Error(err))
	}
	rows, batches, err := l.st.OpenLanes(id)
	if err != nil {
		l.log.Error("could not read what was waiting before the restart; it stays on disk for the next start", zap.Error(err))
		return
	}
	if len(rows) == 0 && len(batches) == 0 {
		return
	}
	l.log.Info("taking up events the last run did not finish", zap.Int("events", len(rows)), zap.Int("turns", len(batches)))
	byID := map[string]*waiting{}
	inBatch := map[string]string{}
	var last int64
	for _, r := range rows {
		seen[r.EventID] = true
		var e bus.Event
		if err := json.Unmarshal([]byte(r.EventJSON), &e); err != nil || e.ID != r.EventID {
			l.log.Error("a stored event is unreadable", zap.String("event", r.EventID), zap.Error(err))
			_ = l.st.CloseLaneEvent(r.EventID, store.LaneDead, "its stored event is unreadable")
			continue
		}
		w := l.newWaiting(e, r.CreatedAt)
		w.lane, w.item, w.pos, w.screened, w.saved, w.starts = r.Lane, r.Item, r.Pos, r.Screened, true, r.Attempts
		if w.screened {
			w.urgent = turnIsUrgent(e, l.a.operatingPolicy())
		}
		byID[e.ID], inBatch[e.ID] = w, r.BatchID
		last = max(last, r.Pos)
	}
	known := map[string]bool{}
	for _, row := range batches {
		known[row.ID] = true
		b := &turnBatch{id: row.ID, started: row.StartedAt, saved: true, again: true}
		for _, id := range row.EventIDs {
			if w := byID[id]; w != nil {
				b.events = append(b.events, w)
			}
		}
		l.recover(b)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lastPos = max(l.lastPos, last)
	for id, w := range byID {
		if b := inBatch[id]; b != "" && known[b] {
			continue // recover placed it
		}
		if l.known[id] != nil {
			continue // it arrived while this was reading
		}
		l.known[id] = w
		l.enqueue(w)
	}
	for _, q := range l.queues {
		q.held = hold
	}
}

// recover decides what becomes of a turn the process died during.
func (l *lanes) recover(b *turnBatch) {
	if len(b.events) == 0 {
		_ = l.st.FinishTurnBatch(b.id, store.LaneDone, "")
		return
	}
	starts := 0
	for _, w := range b.events {
		starts = max(starts, w.starts)
	}
	if why := l.alreadyOver(b); why != "" {
		l.log.Info("not running a turn again", zap.String("turn", b.id), zap.String("why", why))
		_ = l.st.FinishTurnBatch(b.id, store.LaneDone, why)
		return
	}
	switch {
	case len(b.events) > 1 && starts >= laneSoloAfter:
		// One of them may be what kills it. Alone, the others get through.
		if err := l.st.SplitTurnBatch(b.id); err != nil {
			l.log.Warn("could not take a turn apart; running it whole", zap.String("turn", b.id), zap.Error(err))
			break
		}
		l.mu.Lock()
		for _, w := range b.events {
			l.known[w.evt.ID] = w
			l.enqueue(w)
		}
		l.mu.Unlock()
		return
	case starts >= laneMaxStarts:
		w := b.events[0]
		why := fmt.Sprintf("abandoned after %d turns that never ended", starts)
		l.log.Error("giving up on an event that keeps ending the process", zap.String("event", w.evt.ID), zap.String("kind", string(w.evt.Kind)))
		_ = l.st.FinishTurnBatch(b.id, store.LaneDead, why)
		builtin.PushAppNotification(l.a.store, l.a.def.ID, "abandoned", "A task was abandoned",
			fmt.Sprintf("%s: KARMAX stopped %d times while working on it, and will not try again.", eventHeadline(w.evt), starts))
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	seen := map[string]bool{}
	for _, w := range b.events {
		l.known[w.evt.ID] = w
		if seen[w.lane] {
			continue
		}
		seen[w.lane] = true
		q := l.queues[w.lane]
		if q == nil {
			q = &laneQueue{key: w.lane}
			l.queues[w.lane] = q
		}
		b.lanes = append(b.lanes, q)
		q.again = append(q.again, b)
	}
}

// alreadyOver says why a turn that was cut off needs no second run: a task
// took its request, or its own chat got the answer. It also gathers what the
// turn sent, for the run that follows when neither is so.
func (l *lanes) alreadyOver(b *turnBatch) string {
	for _, w := range b.events {
		if row, ok, err := l.a.store.AgentTurnByEvent(w.evt.ID); err == nil && ok && row.Status == store.TurnHandedOff {
			return "a task owns the request"
		}
		if t, ok, err := l.a.store.GetTaskForRequest(w.evt.ID); err == nil && ok {
			return "task " + t.ID + " owns the request"
		}
	}
	sends, err := l.st.TurnSends(b.id)
	if err != nil {
		l.log.Warn("could not read what a turn sent", zap.String("turn", b.id), zap.Error(err))
	}
	b.sends = sends
	chats := map[string]bool{}
	for _, w := range b.events {
		if c := chatOf(w.evt); c != "" {
			chats[c] = true
		}
	}
	for _, s := range sends {
		if !chats[s.Chat] {
			continue
		}
		switch s.Status {
		case store.SendSent:
			return "its chat was answered"
		case store.SendUnknown:
			b.maybeAnswered = true
		}
	}
	// The outbound record knows of sends made by any route.
	rows, err := l.a.store.ListOutboundSince(b.started.Truncate(time.Second), 50)
	if err != nil {
		return ""
	}
	// That record is kept to the second, so it can show the answer of the turn
	// before, which went out as this one began. What other turns are on record
	// as sending is theirs. A turn records a send just before it makes it,
	// hence the second of grace.
	theirs := map[string]int{}
	others, err := l.st.OtherSends(b.id, b.started.Truncate(time.Second).Add(-time.Second))
	if err != nil {
		l.log.Warn("could not read what other turns sent", zap.Error(err))
	}
	for _, s := range others {
		theirs[s.Chat+"\x00"+s.Content]++
	}
	for _, r := range rows {
		if k := r.ChannelID + "\x00" + truncateStr(r.Content, laneSendLength); r.CreatedAt.Unix() <= b.started.Unix() && theirs[k] > 0 {
			theirs[k]--
			continue
		}
		if !comms.IsAnswerProducer(r.SenderID) || strings.TrimSpace(r.Content) == ackMessage {
			continue
		}
		if confirmed := b.confirm(r); chats[r.ChannelID] {
			// From the second it began in, and nobody's on record: it cannot
			// be told whose it is.
			if confirmed || r.CreatedAt.Unix() > b.started.Unix() {
				return "its chat was answered"
			}
			b.maybeAnswered = true
		} else if confirmed {
			continue
		}
		b.sends = append(b.sends, store.TurnSend{ChannelID: strings.TrimSpace(channelLabel(r.ChannelType) + " " + r.SenderName),
			Chat: r.ChannelID, Content: r.Content, Status: store.SendSent})
	}
	return ""
}

// confirm matches a delivered message to a send the turn recorded, which it
// then knows went.
func (b *turnBatch) confirm(r store.StoredChannelMessage) bool {
	for i, s := range b.sends {
		if s.Chat == r.ChannelID && s.Status != store.SendFailed && s.Content == truncateStr(r.Content, laneSendLength) {
			b.sends[i].Status = store.SendSent
			return true
		}
	}
	return false
}

// chatOf is where an event's answer goes: its chat, or its conversation on
// the source it came from.
func chatOf(e bus.Event) string {
	if e.Kind == bus.EventCommsMessage {
		id, _ := e.Payload["channel_id"].(string)
		return strings.TrimSpace(id)
	}
	if c, ok := bus.ConversationOf(e); ok {
		return c.ID
	}
	return ""
}

// release lets what was loaded at start run.
func (l *lanes) release() {
	l.mu.Lock()
	for _, q := range l.queues {
		q.held = false
	}
	l.mu.Unlock()
	l.pump()
}

// close stops the lanes. A turn in progress is left open on disk.
func (l *lanes) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.wake != nil {
		l.wake()
	}
	if l.owedWake != nil {
		l.owedWake()
	}
}

// wait gives a closed set of lanes time to let go of its turn.
func (l *lanes) wait(d time.Duration) bool {
	done := make(chan struct{})
	go func() { l.wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// enter waits for the session on behalf of a caller outside the lanes, in the
// same order as they do. It gives up when ctx ends or after limit, and the
// caller goes ahead as it would have without lanes.
func (l *lanes) enter(ctx context.Context, rank int, limit time.Duration) (leave func()) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return func() {}
	}
	s := &sessionAsk{rank: rank, pos: l.nextPos(), at: l.clock.Now(), grant: make(chan struct{})}
	l.asks = append(l.asks, s)
	l.mu.Unlock()
	l.pump()

	free := func() {
		l.mu.Lock()
		l.busy = false
		l.mu.Unlock()
		l.pump()
	}
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-s.grant:
		return free
	case <-ctx.Done():
	case <-l.ctx.Done():
	case <-t.C:
	}
	l.mu.Lock()
	n := len(l.asks)
	l.asks = withoutAsk(l.asks, s)
	granted := len(l.asks) == n
	l.mu.Unlock()
	if granted {
		return free
	}
	return func() {}
}

func withoutAsk(asks []*sessionAsk, s *sessionAsk) []*sessionAsk {
	for i, c := range asks {
		if c == s {
			return append(asks[:i:i], asks[i+1:]...)
		}
	}
	return asks
}

// moveItem makes what waits for one item wait for another.
func (l *lanes) moveItem(from, to string) error {
	if from == "" || to == "" || from == to {
		return errors.New("two different items are needed")
	}
	if _, err := l.st.MoveLaneItem(l.a.def.ID, from, to); err != nil {
		return err
	}
	l.mu.Lock()
	for _, q := range l.queues {
		for _, w := range q.events {
			if w.item == from {
				w.item = to
			}
		}
	}
	l.mu.Unlock()
	l.pump()
	return nil
}

// recordSend writes down a send before it goes; the returned func says what
// became of it.
func (l *lanes) recordSend(b *turnBatch, channelID, chat, thread, content string) func(sent bool) {
	id := uuid.New().String()
	if err := l.st.BeginTurnSend(store.TurnSend{ID: id, BatchID: b.id, ChannelID: channelID, Chat: chat, Thread: thread,
		Content: truncateStr(content, laneSendLength)}); err != nil {
		l.log.Warn("could not record a send before it goes", zap.String("turn", b.id), zap.Error(err))
		return func(bool) {}
	}
	l.at("send-recorded")
	return func(sent bool) {
		l.at("send-made")
		if err := l.st.EndTurnSend(id, sent); err != nil {
			l.log.Warn("could not record what became of a send", zap.String("turn", b.id), zap.Error(err))
			l.owe(func() error { return l.st.EndTurnSend(id, sent) })
		}
		l.at("send-closed")
	}
}

// leaveToLoad gives up an event that was on disk already while load is still
// reading it: load knows what turn it was in. It reports false once load is over.
func (l *lanes) leaveToLoad(w *waiting) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w.saved = true
	if !l.loading {
		return false
	}
	delete(l.known, w.evt.ID)
	l.early = append(l.early, w)
	return true
}

// setCurrent makes to the turn holding the session, if from is.
func (l *lanes) setCurrent(from, to *turnBatch) {
	l.mu.Lock()
	if l.current == from {
		l.current = to
	}
	l.mu.Unlock()
}

func (l *lanes) currentTurn() *turnBatch {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.current
}
