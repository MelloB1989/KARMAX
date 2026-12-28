package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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
	laneStale      = 24 * time.Hour   // what waited longer is not run, and that is said
	laneStaleSaid  = 15 * time.Minute // the same, for a message: the runtime's commsFreshness
	laneMaxEvents  = 200              // what one turn may take
	laneMaxRunes   = 100_000
)

// LaneConfig is how events wait for a turn.
type LaneConfig struct {
	// Quiet is how long a lane must have been silent before its turn. Zero
	// takes whatever is waiting as soon as the session is free.
	Quiet time.Duration
	// MaxWait bounds that wait from the first event.
	MaxWait time.Duration
	// MostInLane and MostInAll bound what waits (lanebound.go); 0 is the default.
	MostInLane, MostInAll int
}

// LaneConfigFromEnv reads KARMAX_COALESCE: a duration, or unset for off (nil).
func LaneConfigFromEnv() (*LaneConfig, error) {
	return laneConfig("KARMAX_COALESCE")
}

// laneStore is the part of the store lanes live in.
type laneStore interface {
	AddLaneEvent(store.LaneEvent) (string, error)
	SetLaneEventScreened(eventID, eventJSON, item string, at time.Time) error
	CloseLaneEvent(eventID, status, why string) error
	StartTurnBatch(store.TurnBatch) error
	FinishTurnBatch(id, status, why string) error
	SplitTurnBatch(id string, died bool) error
	ForgetTurnStart(id string) error
	OpenLanes(agentID string) ([]store.LaneEvent, []store.TurnBatch, error)
	MarkBatchActed(batchID string, eventIDs []string, what string) error
	CloseFinishedLanes(agentID string) (int64, error)
	MoveLaneItem(agentID, from, to string) (int64, error)
	BeginTurnSend(store.TurnSend) error
	EndTurnSend(id string, sent bool) error
	TurnSends(batchID string) ([]store.TurnSend, error)
	OtherSends(batchID string, since time.Time) ([]store.TurnSend, error)
	OtherSendsTried(batchID string, since time.Time) ([]store.TurnSend, error)
	BeginTurnRun(id, batchID string) error
	RunIn(id, agentID, owner string) error
	EndTurnRun(id string) error
	CloseDeadTurnRuns(agentID, owner string) error
	TurnRunsAt(since, leaseNow time.Time) ([]store.TurnRun, error)
	LaneState(agentID string) (map[string]string, error)
	SetLaneState(agentID, name, value string) error
	LaneLeaseOf(agentID string) (store.LaneLease, bool, error)
	TakeLaneLease(l store.LaneLease, now time.Time, dead string) (bool, store.LaneLease, error)
	LeaveLaneLease(owner string) error
	Clock() (time.Time, error)
	PruneLanes(before time.Time) (int64, error)
	ParkedLaneEvents(agentID string, limit int) ([]store.LaneEvent, error)
	ParkedLanes(agentID string) (int, time.Time, error)
	ParkedByLane(agentID string) (map[string]int, error)
	UnparkLaneEvent(eventID string) (bool, error)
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
	id         string // evt.ID, which screening leaves as it is: read without mu
	evt        bus.Event
	lane, item string
	// party is whose words it carries and with what rights: only events of
	// one party share a turn (partyOf).
	party string
	// circle is whose session answers it, "" with circles off.
	circle           string
	pos              int64
	at               time.Time
	screened, saved  bool
	operator, urgent bool
	alone            bool // never shares a turn
	size             int  // runes it adds to a prompt
	over             bool // its turn has ended, whether or not that is stored
	starts           int
	tried            bool // it was in a turn that failed for want of the model
	begun            bool // too old to go on with, though its turn had sent something, or may have
	// part is the share of a failed turn it is tried again with.
	part *turnPart
	// folded is the older news it stands for (lanebound.go).
	folded *folded
	// old: it waited longer than staleAfter before anything screened it.
	old bool
	// unjudged: the screener let it through with no verdict (it is down), so
	// it is read whole, never folded.
	unjudged bool
}

// turnPart is the events of a failed turn that are tried again together: one bad
// event should not fail the rest.
type turnPart struct {
	size int
	// unshown: with what came after in view it failed again, so it is read
	// without it.
	unshown bool
}

type laneQueue struct {
	key    string
	events []*waiting
	// screening: a worker is going through the events in order. hurry tells it
	// that something urgent came in behind what it is at.
	screening bool
	hurry     chan struct{}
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
	id string
	// unrecorded: a call or a send of it could not be written down (acting,
	// recordSend).
	unrecorded atomic.Bool
	lanes      []*laneQueue
	events     []*waiting
	started    time.Time
	saved      bool
	session    bool // it holds the session
	// past: the session has been taken too long for a person to wait for, so
	// this goes ahead without it, as every turn did before there were lanes.
	past bool
	// again: the process died during it. sends is what it had recorded, and
	// maybeAnswered that its answer may have reached its own chat.
	again         bool
	sends         []store.TurnSend
	maybeAnswered bool
	// acted is what a turn the process died during had begun that a read
	// does not: it is not run again (recover).
	acted string
	// outcome is why it needs no second run, "" when it does; unfinished is
	// what it had said when that was not its answer.
	outcome, unfinished string
	final               bool
	// changed is its messages as they read when it began (standing), by id.
	changed map[string]bus.Event
	// spoke: its own chat heard from it. owned: a task has its request.
	spoke, owned bool
	// acks stop the "on it" its lanes promised while it waited.
	acks []func()
	ctx  context.Context
	// thinks: it uses the model, as a turn over what needs the session does.
	// trial: it is let through an outage to see whether turns work.
	thinks, trial bool
	// before is what failed turns of its lanes had done, and open what else is
	// open that the operator may ask about (laneopen.go).
	before, open []*turnDid
	// openHere counts what is open from the turn's own lanes, not elsewhere.
	openHere int
	// after is what came after its events. reading: it could not be shown, so
	// the turn may not act (lanewhole.go).
	after   []*waiting
	afterAt []string // afterLine of each, taken under mu: a screening rewrites w.evt
	reading bool
	// end is what became of its answer, one for each time it runs (endOf).
	end *turnEnd
	// over: its turn has returned. A late answer after it, when the turn was
	// cut, is not said: the next start runs the turn again.
	over bool
	// of is the agent whose turn it is, and refusals what its tools were
	// refused (laneopen.go).
	of       string
	refusals refusals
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

func (b *turnBatch) ids() []string {
	out := make([]string, len(b.events))
	for i, w := range b.events {
		out[i] = w.id
	}
	return out
}

// evts is the turn's own to read, once standing has.
func (b *turnBatch) evts() []bus.Event {
	out := make([]bus.Event, len(b.events))
	for i, w := range b.events {
		out[i] = w.evt
		if e, ok := b.changed[w.id]; ok {
			out[i] = e
		}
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
	// sayMax stands for sayLimit in a test.
	sayMax time.Duration

	// The operator waits behind no screening, and what is urgent only behind
	// what is urgent.
	screens, urgentScreens chan struct{}

	wg sync.WaitGroup
	// step is told each point a crash can fall at. Tests only.
	step func(string)
	// since is when these lanes could first run a turn.
	since time.Time

	mu      sync.Mutex
	queues  map[string]*laneQueue
	known   map[string]*waiting
	coming  []*waiting // announced, and not here yet (lanecoming.go)
	taking  []*waiting // accepted, not in their lane yet: waited for as coming are
	asks    []*sessionAsk
	current *turnBatch // the turn holding the session
	busy    bool       // the session is taken, by current or by an ask
	lastPos int64
	closed  bool
	loading bool
	// unread: what the last process left has not been read yet. mine is what
	// this one took in meanwhile, which that read will find too.
	unread   bool
	mine     map[string]bool
	early    []*waiting // see leaveToLoad
	released bool
	// holding: what the last process left, parked news too, waits for release.
	holding bool
	// heldTill is when what was held was let go: a turn of it waits from then.
	heldTill time.Time
	wake     func()
	// owed are writes the disk refused, oldest first.
	owed     []func() error
	owedWake func()
	pruned   time.Time
	// did is what the last failed turns of each lane had done (lanedid.go).
	did map[string][]*turnDid
	// open is what they left open, by id. full: more waits than may, and the
	// operator has been told.
	open map[string]*turnDid
	full bool
	// parked counts news kept on disk only, the oldest since parkedSince
	// (lanepark.go). screenedAt is when a screening last ended; downTold: the
	// operator has heard that nothing is screened.
	parked      int
	parkedIn    map[string]int // parked, by lane
	parkedSince time.Time
	screenedAt  time.Time
	downTold    bool
	downWake    func()
	takingBack  sync.Mutex
	backAgain   bool // takeBack is asked again while it runs
	// unjudged counts screenings in a row that gave no verdict, and probeAt
	// is when parked news is next put to the screener (lanepark.go).
	unjudged  int
	probeAt   time.Time
	lookAgain func()
	// out is the outage in progress, or nil (laneoutage.go). lone counts the
	// events that failed alone since a turn last worked, and trial lets one
	// turn through to see.
	out       *outage
	lone      int
	trial     bool
	probeWait time.Duration
	probeStop func()
	telling   sync.Mutex
	// leased: this process may work these lanes (lanelease.go).
	holder    laneHolder
	owner     string
	leased    bool
	lost      bool                // another process took them while this one had them
	atWork    map[*turnBatch]bool // turns begun and not yet returned
	holds     []*sessionHold      // who had the session, oldest first (whosesend.go)
	leftMu    sync.Mutex          // tellAllLeft; taken before mu
	heldUntil time.Time           // how long the hold lasts at least, by this process's own clock
	leaseTime func() (time.Time, error)
	refused   bool
	renewStop func()
	// shadow: these only say what they would do. start takes the place of run
	// (laneshadow.go).
	shadow bool
	start  func(*turnBatch)
}

func newLanes(ctx context.Context, a *Agent, cfg LaneConfig, st laneStore, clock laneClock) *lanes {
	return &lanes{
		leaseTime: func() (time.Time, error) { return st.Clock() },
		a:         a, cfg: cfg, st: st, clock: clock, log: a.log, ctx: ctx,
		screens: make(chan struct{}, laneScreeners), urgentScreens: make(chan struct{}, laneScreeners),
		queues: map[string]*laneQueue{}, known: map[string]*waiting{}, mine: map[string]bool{}, parkedIn: map[string]int{}, since: clock.Now(), screenedAt: clock.Now(),
		did: map[string][]*turnDid{}, open: map[string]*turnDid{}, probeWait: laneProbeFirst,
		holder: thisProcess, owner: uuid.New().String(),
	}
}

func (l *lanes) at(step string) {
	if l.step != nil {
		l.step(step)
	}
}

// accept takes an event for good: it is on disk when this returns nil, or in
// memory with the write owed when the disk refuses it, or parked on disk
// (lanepark.go). It never refuses an event for being behind.
func (l *lanes) accept(e bus.Event) error {
	if e.ID == "" {
		e.ID = uuid.New().String()
	}
	w := l.newWaiting(e, l.clock.Now())
	l.mu.Lock()
	l.cameAt(w)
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
	if l.mustPark(w) {
		l.mu.Unlock()
		if done, err := l.park(w); done {
			return err
		}
		l.mu.Lock()
	}
	l.known[e.ID] = w
	l.taking = append(l.taking, w)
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
		l.took(w)
		l.mu.Unlock()
		return nil
	case state == store.LaneOpen && l.leaveToLoad(w):
		l.mu.Lock()
		l.took(w)
		l.mu.Unlock()
		return nil
	default:
		w.saved = true
	}
	l.at("accepted")

	l.mu.Lock()
	if l.unread {
		l.mine[e.ID] = true
	}
	l.took(w)
	l.enqueue(w)
	l.mu.Unlock()
	l.bound(w.lane)
	l.pump()
	return nil
}

// took ends w's acceptance, in the step that puts it in its lane if it goes
// there. Held under mu.
func (l *lanes) took(w *waiting) {
	l.taking = slices.DeleteFunc(l.taking, func(t *waiting) bool { return t == w })
}

func (l *lanes) newWaiting(e bus.Event, at time.Time) *waiting {
	whose := ""
	if c, on := l.a.turnCircle(e); on {
		whose = circleKey(c)
	}
	return &waiting{id: e.ID, evt: e, lane: laneKey(e), at: at, party: l.a.partyOf(e), circle: whose, alone: runsAlone(e),
		operator: l.a.isOperatorMessage(e), urgent: turnIsUrgent(e, l.a.operatingPolicy())}
}

func (w *waiting) row(agentID string) store.LaneEvent {
	raw, _ := json.Marshal(w.evt)
	return store.LaneEvent{EventID: w.id, AgentID: agentID, Lane: w.lane, Item: w.item, Pos: w.pos,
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
	q.insert(w)
	if w.urgent && q.hurry != nil {
		close(q.hurry)
		q.hurry = nil
	}
	if !q.screening && !l.closed {
		q.screening = true
		l.wg.Add(1)
		go l.screenLane(q)
	}
	return q
}

func (q *laneQueue) insert(w *waiting) {
	at := sort.Search(len(q.events), func(i int) bool { return q.events[i].pos > w.pos })
	q.events = append(q.events[:at:at], append([]*waiting{w}, q.events[at:]...)...)
}

// changes reports an edit or a deletion of a message still waiting in the lane.
func (q *laneQueue) changes(w *waiting) bool {
	r := revisionOf(w.evt)
	if r.Kind == comms.RevisionNew || r.Of == "" {
		return false
	}
	for _, c := range q.events {
		if c != w && messageID(c.evt) == r.Of && chatOf(c.evt) == chatOf(w.evt) {
			return true
		}
	}
	return false
}

// screenLane puts a lane's events to the screener in order, and closes those
// no turn is needed for.
func (l *lanes) screenLane(q *laneQueue) {
	defer l.wg.Done()
	for {
		l.mu.Lock()
		var w *waiting
		urgent := false // so is everything ahead of what is urgent
		for _, c := range q.events {
			if c.screened {
				continue
			}
			if w == nil {
				w = c
			}
			urgent = urgent || c.urgent
		}
		if w == nil || l.ctx.Err() != nil {
			q.screening = false
			l.drop(q)
			l.mu.Unlock()
			return
		}
		changes := q.changes(w)
		var hurry chan struct{}
		if !urgent {
			hurry = make(chan struct{})
		}
		q.hurry = hurry
		l.mu.Unlock()

		if !l.waitUnpaused() {
			continue
		}
		slots := l.screens
		if urgent {
			slots = l.urgentScreens
		}
		if !w.operator {
			select {
			case slots <- struct{}{}:
			case <-hurry:
				continue // looked at again, as what is ahead of something urgent
			case <-l.ctx.Done():
				continue
			}
		}
		evt, proceed, err := l.screen(w.evt)
		if !w.operator {
			<-slots
		}
		// Whatever it is worth by itself, the turn must not act on what was
		// taken back.
		proceed = proceed || (changes && !l.a.leftToLoops(evt))
		if l.ctx.Err() != nil {
			continue // cut off, not decided: it is screened again at start
		}
		open := evt.Meta[bus.MetaReflexOpen] != ""
		l.mu.Lock()
		news := w.isNews() // its fields change under l.mu, as a fold or a turn takes it
		l.mu.Unlock()
		if news && l.a.hasScreener() {
			l.judged(!open)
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
		urgent = turnIsUrgent(evt, l.a.operatingPolicy())
		l.mu.Lock()
		w.evt, w.item, w.urgent, w.size, w.screened, w.unjudged = evt, item, urgent, promptSize(evt), true, open
		saved, news := w.saved, w.isNews()
		if w.operator && q.ack == nil && (q.running || l.busy) {
			q.ack = l.a.startAckWatchdog(evt)
		}
		l.mu.Unlock()
		if saved {
			raw, _ := json.Marshal(evt)
			if err := l.st.SetLaneEventScreened(evt.ID, string(raw), item, l.clock.Now()); err != nil {
				l.log.Warn("could not store a screening; a restart asks again", zap.String("event", evt.ID), zap.Error(err))
			}
		}
		l.at("screened-saved")
		if news {
			l.bound(q.key) // screened news may be folded now
		}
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

// ready is what a lane's next turn may take: what is screened at its head, of
// one party, as much as one turn may hold.
func (q *laneQueue) ready() []*waiting {
	var room turnRoom
	item := ""
	for i, w := range q.events {
		if item == "" {
			item = w.item
		} else if w.item != "" && w.item != item && revisionOf(w.evt).Kind == comms.RevisionNew {
			return q.events[:i] // other work: a turn of its own
		}
		if head := q.events[0]; !w.screened || w.party != head.party || w.part != head.part ||
			(i > 0 && (w.solo() || head.solo())) || !room.take(w) {
			return q.events[:i]
		}
	}
	return q.events
}

// solo reports an event whose turn is its own: a job's run, or one that was in
// a turn that died twice.
func (w *waiting) solo() bool { return w.alone || w.starts >= laneSoloAfter }

// turnRoom is how much of what one turn may hold is taken.
type turnRoom struct{ events, runes int }

// take makes room for an event, and reports whether there was any. The first
// always fits.
func (r *turnRoom) take(w *waiting) bool {
	size := w.size
	if r.events >= batchInFull {
		size = min(size, batchLineRunes)
	}
	if r.events > 0 && (r.events >= laneMaxEvents || r.runes+size > laneMaxRunes) {
		return false
	}
	r.events, r.runes = r.events+1, r.runes+size
	return true
}

// due is when a lane's turn may start: now for the operator and for anything
// urgent, otherwise once the lane is quiet or its first event has waited
// long enough. What is ahead of something urgent does not wait either.
func (l *lanes) due(q *laneQueue, ready []*waiting) time.Time {
	first := ready[0].at
	if l.cfg.Quiet < time.Millisecond { // none: KARMAX_COALESCE=1ns in tests, as 0 is off
		return first
	}
	at, limit := q.events[len(q.events)-1].at.Add(l.cfg.Quiet), l.waitsFrom(first).Add(l.cfg.MaxWait)
	for _, w := range q.events {
		if w.screened && (w.operator || w.urgent) {
			at = first
			break
		}
	}
	if more := l.moreComing(q, ready); more.After(at) {
		at = more
	}
	if limit.Before(at) {
		return limit
	}
	return at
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
	l.takeBack()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.loading || !l.leased || l.ctx.Err() != nil {
		return
	}
	now := l.clock.Now()
	paused := !l.shadow && l.a.isPaused() // a paused agent handles no events; it still answers when asked
	for l.startNext(now, paused) {
	}
	l.setTimer(now)
}

type candidate struct {
	q             *laneQueue
	ask           *sessionAsk
	take          []*waiting
	rank          int
	pos           int64
	session, past bool
	thinks        bool
}

// pastWaiting is when a lane goes ahead without the session, which another turn
// has: the zero time is never. Only the operator's do, so a storm never leaves
// the session for the engine behind it.
func (l *lanes) pastWaiting(take []*waiting) time.Time {
	limit, ok := l.a.sessionPatience()
	if !ok {
		return time.Time{}
	}
	for _, w := range take {
		if w.operator {
			if w.at.Before(l.since) {
				return l.since.Add(limit)
			}
			return w.at.Add(limit)
		}
	}
	return time.Time{}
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
		c := &candidate{q: q, take: take, rank: min(rankOf(take, now), rankOf(q.events, now)), pos: take[0].pos}
		c.session = l.a.needsSession(take)
		if l.blocked(take, c.session) {
			continue
		}
		c.thinks = c.session
		if c.session && l.busy {
			at := l.pastWaiting(take)
			if at.IsZero() || now.Before(at) {
				continue
			}
			c.session, c.past = false, true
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
	b.session, b.past, b.thinks, b.ctx = best.session, best.past, best.thinks, l.ctx
	if b.trial = l.trial && b.thinks; b.trial {
		l.trial = false
	}
	l.remembered(b)
	l.lookAfter(b)
	if b.session {
		l.busy, l.current = true, b
	}
	if l.start != nil {
		l.start(b)
		return true
	}
	if l.atWork == nil {
		l.atWork = map[*turnBatch]bool{}
	}
	l.atWork[b] = true
	l.wg.Add(1)
	go l.run(b)
	return true
}

// claim takes a turn's events out of their lanes: the lane's own, those of
// other lanes about the same items when they are the same party's, and, for a
// condition beginning, all the others beginning on that account. A share of a
// failed turn takes the rest of that share, and nothing else. Held under mu.
func (l *lanes) claim(c *candidate) *turnBatch {
	b := &turnBatch{id: uuid.New().String(), of: l.a.def.ID, started: time.Now()} // compared with the store's times, so never the test clock's
	var room turnRoom
	take := func(q *laneQueue, ws []*waiting) {
		n := 0
		for n < len(ws) && room.take(ws[n]) {
			n++
		}
		if ws = ws[:n]; n == 0 {
			return
		}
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
	head := c.take[0]
	take(c.q, c.take)
	if head.solo() || !(c.session || c.past) {
		return b
	}
	for _, q := range l.queues {
		if q == c.q || q.running || q.held || len(q.again) > 0 {
			continue
		}
		ws := q.ready()
		if len(ws) == 0 || ws[0].solo() || ws[0].part != head.part || !l.a.needsSession(ws) {
			continue
		}
		if head.part != nil {
			take(q, ws)
			continue
		}
		if storm != "" && stormOf(ws) == storm && ws[0].circle == head.circle {
			take(q, ws)
			continue
		}
		if ws[0].party != head.party {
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
	if l.busy {
		for _, q := range l.queues {
			ready := q.ready()
			if q.running || q.held || len(ready) == 0 || len(q.again) > 0 {
				continue
			}
			if d := l.pastWaiting(ready); d.After(now) && (next.IsZero() || d.Before(next)) {
				next = d
			}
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
	l.standing(b)
	if !nothingLeft(b.evts()) {
		err = l.a.runLaneTurn(b)
	}
	for _, stop := range b.acks {
		stop()
	}
	l.mu.Lock()
	b.over = true
	delete(l.atWork, b)
	left := l.endHolds(b)
	l.mu.Unlock()
	l.a.tellLeft(left)
	l.at("turn-over")
	switch {
	case errors.Is(err, errCut):
		// The agent was stopped under it: it stays open, and runs again. A stop
		// it may have caused counts against it, as a crash does; the agent
		// starting afresh after other turns failed does not.
		// One another process has now is counted there.
		l.mu.Lock()
		lost := l.lost
		l.mu.Unlock()
		if b.saved && !lost && l.a.startingAfresh() {
			if err := l.st.ForgetTurnStart(b.id); err != nil {
				l.log.Warn("a turn cut off by the agent's own restart counts as one that died", zap.String("turn", b.id), zap.Error(err))
			}
		}
	case errors.Is(err, errInParts), errors.Is(err, errHeld):
		// Its events wait again: in smaller turns, or for the model.
	default:
		status, why := store.LaneDone, ""
		if err != nil {
			status, why = store.LaneFailed, err.Error()
		}
		l.finish(b, status, why)
		l.at("finished")
	}

	l.mu.Lock()
	for _, q := range b.lanes {
		q.running = false
		l.drop(q)
	}
	l.mu.Unlock()
	l.letGo(b)
	if b.trial {
		l.armProbe() // unless it worked, and the outage is over
	}
	l.prune()
	l.pump()
}

// standing gives a turn's messages the words they have now: nothing is
// published when one is edited or deleted while it waits. They are the turn's
// own: what waited is read elsewhere, and is never changed under a reader.
func (l *lanes) standing(b *turnBatch) {
	changed := map[string]bus.Event{}
	for _, w := range b.events {
		now, err := comms.Standing(l.a.store, w.evt)
		if err != nil {
			l.log.Warn("could not read whether a waiting message was changed; it is answered as it came", zap.String("event", w.id), zap.Error(err))
			continue
		}
		changed[w.id] = now
	}
	l.mu.Lock()
	b.changed = changed
	l.mu.Unlock()
}

// letGo gives up the session, once: when the turn is over, or before that when
// the rest of it does not use it.
func (l *lanes) letGo(b *turnBatch) {
	l.mu.Lock()
	had := b.session
	if had {
		b.session, l.busy = false, false
		if l.current == b {
			l.current = nil
		}
	}
	l.mu.Unlock()
	if had {
		l.pump()
	}
}

// record stores the turn before it acts. A disk that refuses is tried again
// for a moment; then the turn runs unrecorded, because a person waiting for
// an answer matters more than the record of it.
func (l *lanes) record(b *turnBatch) {
	row := store.TurnBatch{ID: b.id, AgentID: l.a.def.ID, StartedAt: b.started}
	for _, w := range b.events {
		row.EventIDs = append(row.EventIDs, w.id)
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
	l.mu.Lock()
	for _, w := range b.events {
		w.over = true
	}
	l.mu.Unlock()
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
		l.dropFolds(b.events...)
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
		if err := l.st.CloseLaneEvent(w.id, status, why); err != nil {
			return err
		}
		l.forget(w)
		l.dropFolds(w)
		return nil
	}
	if err := done(); err != nil {
		l.log.Warn("could not close an event; it is tried again", zap.String("event", w.id), zap.Error(err))
		l.owe(done)
	}
}

// forget lets go of finished events: from here the disk recognises a repeat.
func (l *lanes) forget(ws ...*waiting) {
	l.mu.Lock()
	for _, w := range ws {
		delete(l.known, w.id)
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
// in other lanes does not. A read that fails is tried again until it works.
func (l *lanes) load(hold bool) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.loading = true
	leased := l.leased
	l.mu.Unlock()
	if !leased && !l.lease() {
		l.clock.AfterFunc(laneRetry, func() { l.load(hold) })
		return
	}
	left, err := l.readLeft()
	if err == nil {
		l.takeUp(left, hold)
	}
	l.mu.Lock()
	l.loading = false
	l.mu.Unlock()
	if err != nil {
		l.log.Error("could not read what was waiting before the restart; trying again", zap.Error(err))
		l.clock.AfterFunc(laneRetry, func() { l.load(hold) })
	}
	l.pump()
}

// leftOver is what the last process left open.
type leftOver struct {
	events  []*waiting
	inBatch map[string]string // event to turn
	turns   []*turnBatch
	stale   []*waiting
	did     map[string][]*turnDid
	open    map[string]*turnDid
	full    bool
	out     *outage
}

// LeftState is what a stopped process left of one piece of work.
type LeftState int

const (
	LeftOpen     LeftState = iota // to be taken up again
	LeftAnswered                  // done: it only was not closed
	LeftTooOld                    // to be given up, and said so
)

// StateOfLeft decides it, the same with lanes and without: work that had its
// answer is done, however old. Only what had none can be too old.
func StateOfLeft(answered func() (bool, error), tooOld func() bool) (LeftState, error) {
	if done, err := answered(); err != nil {
		return LeftOpen, err
	} else if done {
		return LeftAnswered, nil
	}
	if tooOld() {
		return LeftTooOld, nil
	}
	return LeftOpen, nil
}

// readLeft reads what the last process left open, and decides nothing that a
// second read would not decide again.
func (l *lanes) readLeft() (*leftOver, error) {
	id := l.a.def.ID
	if n, err := l.st.CloseFinishedLanes(id); err != nil {
		return nil, err
	} else if n > 0 {
		l.log.Info("events were finished outside their lanes", zap.Int64("events", n))
	}
	rows, batches, err := l.st.OpenLanes(id)
	if err != nil {
		return nil, err
	}
	state, err := l.st.LaneState(id)
	if err != nil {
		return nil, err
	}
	now := l.clock.Now()
	lately := map[*waiting]bool{} // screened within its staleAfter
	left := &leftOver{inBatch: map[string]string{}, did: readDid(state, time.Now()), open: readOpen(state, time.Now()), full: state[laneFullState] != ""}
	if raw := state[laneOutState]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &left.out)
	}
	byID := map[string]*waiting{}
	var open []*waiting
	for _, r := range rows {
		l.mu.Lock()
		mine := l.mine[r.EventID]
		l.mu.Unlock()
		if mine {
			continue // this process took it in, or has finished it since
		}
		var e bus.Event
		if err := json.Unmarshal([]byte(r.EventJSON), &e); err != nil || e.ID != r.EventID {
			l.log.Error("a stored event is unreadable", zap.String("event", r.EventID), zap.Error(err))
			_ = l.st.CloseLaneEvent(r.EventID, store.LaneDead, "its stored event is unreadable")
			continue
		}
		at := r.CreatedAt
		if at.After(now) {
			at = now // the clock was set back; nothing waits for it to catch up
		}
		w := l.newWaiting(e, at)
		w.lane, w.item, w.pos, w.screened, w.saved, w.starts = r.Lane, r.Item, r.Pos, r.Screened, true, r.Attempts
		w.old = now.Sub(w.at).Truncate(time.Millisecond) > staleAfter(w.evt)
		if r.Screened && now.Sub(r.UpdatedAt).Truncate(time.Millisecond) <= staleAfter(w.evt) {
			lately[w] = true
		}
		w.size = promptSize(e)
		if raw := state[laneFoldState+e.ID]; raw != "" {
			_ = json.Unmarshal([]byte(raw), &w.folded)
		}
		byID[e.ID], left.inBatch[e.ID] = w, r.BatchID
		open = append(open, w)
	}
	turnOf := map[*waiting]*turnBatch{}
	for _, row := range batches {
		b := &turnBatch{id: row.ID, started: row.StartedAt, saved: true, again: true, acted: row.Acted}
		mine := false
		l.mu.Lock()
		for _, id := range row.EventIDs {
			mine = mine || l.mine[id]
		}
		l.mu.Unlock()
		if mine {
			continue
		}
		for _, id := range row.EventIDs {
			if w := byID[id]; w != nil {
				b.events = append(b.events, w)
				turnOf[w] = b
			}
		}
		if len(b.events) > 0 {
			if err := l.readOutcome(b, row.EventIDs); err != nil {
				return nil, err
			}
		}
		left.turns = append(left.turns, b)
	}
	for _, w := range open {
		b := turnOf[w]
		state, err := StateOfLeft(func() (bool, error) { return b != nil && b.outcome != "", nil }, func() bool {
			// The row keeps milliseconds: an event at the limit exactly is not over it.
			return now.Sub(w.at).Truncate(time.Millisecond) > staleAfter(w.evt)
		})
		if err != nil {
			return nil, err
		}
		// News nobody saw yet is folded once screened (lanepark.go), and so is
		// news screened lately, however old: the stop came before its fold.
		if state != LeftTooOld || (b == nil && w.isNews() && (lately[w] || !w.screened && l.a.hasScreener())) {
			left.events = append(left.events, w)
			continue
		}
		if b != nil {
			b.events = slices.DeleteFunc(b.events, func(o *waiting) bool { return o == w })
			w.begun = b.maybeAnswered || len(b.sends) > 0
		}
		left.stale = append(left.stale, w)
	}
	if len(rows)+len(batches) > 0 {
		l.log.Info("taking up events the last run did not finish", zap.Int("events", len(rows)), zap.Int("turns", len(batches)))
	}
	return left, nil
}

// takeUp puts what was left where it goes on from.
func (l *lanes) takeUp(left *leftOver, hold bool) {
	l.mu.Lock()
	for lane, ds := range left.did {
		l.did[lane] = append(ds, l.did[lane]...)
	}
	for id, d := range left.open {
		if l.open[id] == nil {
			l.open[id] = d
		}
	}
	l.full = l.full || left.full
	if l.out == nil {
		l.out = left.out
	}
	l.mu.Unlock()
	l.armProbe()
	l.dropStale(left.stale)
	placed := map[string]bool{}
	var cut []string
	for _, b := range left.turns {
		placed[b.id] = true
		if line := l.recover(b); line != "" {
			cut = append(cut, line)
		}
	}
	l.tellCut(cut)
	seen := map[string]bool{}
	for _, w := range left.stale {
		seen[w.id] = true
	}
	var early []*waiting
	defer func() {
		l.countParked()
		for _, w := range early { // on disk before, and not open now: accept knows whether it is over
			if err := l.accept(w.evt); err != nil {
				l.log.Warn("could not take up an event again", zap.String("event", w.id), zap.Error(err))
			}
		}
	}()
	l.mu.Lock()
	defer l.mu.Unlock()
	hold = hold && !l.released
	l.holding = hold
	for _, w := range left.events {
		seen[w.id] = true
		l.lastPos = max(l.lastPos, w.pos)
		if !placed[left.inBatch[w.id]] && l.known[w.id] == nil && !l.mine[w.id] {
			l.known[w.id] = w
			l.enqueue(w)
		}
		if q := l.queues[w.lane]; q != nil {
			q.held = hold
		}
	}
	for _, w := range l.early {
		if !seen[w.id] && l.known[w.id] == nil {
			early = append(early, w)
		}
	}
	l.unread, l.early, l.mine = false, nil, map[string]bool{}
}

// staleAfter is how long an event may wait across a restart and still be
// acted on: as long as the router would still hand it over (staleEvent in
// the runtime). An answer to this morning's message can be worse than none.
func staleAfter(e bus.Event) time.Duration {
	switch e.Kind {
	case bus.EventCommsMessage, bus.EventAgentMessage, bus.EventSystemCritical:
		return laneStaleSaid
	}
	return laneStale
}

// dropStale closes what waited so long that acting on it now would be a
// surprise, and says so, naming where each came from.
func (l *lanes) dropStale(ws []*waiting) {
	if len(ws) == 0 {
		return
	}
	var heads strings.Builder
	for i, w := range ws {
		l.settle(w, store.LaneDead, "too old to act on")
		if i < 10 {
			heads.WriteString("\n• " + l.a.fromWhere(w.evt) + ": " + truncateStr(eventHeadline(w.evt), 200))
			if w.begun {
				heads.WriteString(" (it was begun and may be partly done: look before you ask again)")
			}
		}
	}
	if n := len(ws) - 10; n > 0 {
		fmt.Fprintf(&heads, "\nand %d more", n)
	}
	l.log.Warn("not acting on events that waited too long", zap.Int("events", len(ws)))
	builtin.PushAppNotification(l.a.store, l.a.def.ID, "abandoned", fmt.Sprintf("%d thing(s) waited too long and were not handled", len(ws)),
		"KARMAX stopped while these waited, and they are now too old to act on (15 minutes for a message, a day for the rest). Ask again for what you still want:"+heads.String())
}

// tellCut tells, in one message, of every turn a restart found cut after it had
// begun to act, each by its own id.
func (l *lanes) tellCut(lines []string) {
	if len(lines) == 0 {
		return
	}
	builtin.PushAppNotification(l.a.store, l.a.def.ID, "abandoned", "Stopped in the middle of a task",
		fmt.Sprintf("KARMAX stopped after it had begun %d turn(s). They will not be done again by themselves; check what was done, and ask again for the rest:\n%s",
			len(lines), strings.Join(lines, "\n")))
}

// recover decides what becomes of a turn the process died during. A turn that
// had begun to act is not run again; what it began is returned, for tellCut.
func (l *lanes) recover(b *turnBatch) (cut string) {
	if len(b.events) == 0 {
		_ = l.st.FinishTurnBatch(b.id, store.LaneDone, "")
		return ""
	}
	starts := 0
	for _, w := range b.events {
		starts = max(starts, w.starts)
	}
	if b.outcome != "" {
		l.log.Info("not running a turn again", zap.String("turn", b.id), zap.String("why", b.outcome))
		if b.acted != "" {
			heads := make([]string, 0, len(b.events))
			for _, w := range b.events[:min(len(b.events), 10)] {
				heads = append(heads, l.a.fromWhere(w.evt)+": "+truncateStr(eventHeadline(w.evt), 200))
			}
			cut = "• " + strings.Join(heads, "; ") + " (turn " + b.id + ", it had begun: " + b.acted + ")"
		} else if b.unfinished != "" {
			heads := make([]string, 0, len(b.events))
			for _, w := range b.events[:min(len(b.events), 10)] {
				heads = append(heads, "• "+truncateStr(eventHeadline(w.evt), 200))
			}
			builtin.PushAppNotification(l.a.store, l.a.def.ID, "undelivered", "KARMAX stopped part-way through a turn",
				fmt.Sprintf("It had already said %q, so it was not started again. Whatever that does not cover may be undone:\n%s",
					truncateStr(b.unfinished, 500), strings.Join(heads, "\n")))
		}
		l.leftShort(b)
		l.finish(b, store.LaneDone, b.outcome)
		return cut
	}
	switch {
	case len(b.events) > 1 && (starts >= laneSoloAfter || !oneCircle(b.events)):
		// One of them may be what kills it. Alone, the others get through. Or
		// it is from before turns were kept to one circle.
		if err := l.st.SplitTurnBatch(b.id, true); err != nil {
			l.log.Warn("could not take a turn apart; running it whole", zap.String("turn", b.id), zap.Error(err))
			break
		}
		l.mu.Lock()
		for _, w := range b.events {
			l.known[w.id] = w
			l.enqueue(w)
		}
		l.mu.Unlock()
		return ""
	case starts >= laneMaxStarts:
		w := b.events[0]
		why := fmt.Sprintf("abandoned after %d turns that never ended", starts)
		l.log.Error("giving up on an event that keeps ending the process", zap.String("event", w.id), zap.String("kind", string(w.evt.Kind)))
		l.finish(b, store.LaneDead, why)
		builtin.PushAppNotification(l.a.store, l.a.def.ID, "abandoned", "A task was abandoned",
			fmt.Sprintf("%s: KARMAX stopped %d times while working on it, and will not try again.", eventHeadline(w.evt), starts))
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	seen := map[string]bool{}
	for _, w := range b.events {
		l.known[w.id] = w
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
	return ""
}

// readOutcome finds why a turn that was cut off needs no second run, if it does
// not: a task took its request, or its own chat got the answer. It also gathers
// what the turn sent, for the run that follows when neither is so. took is every
// event it took, open or not: a request a task took over stands for them all.
func (l *lanes) readOutcome(b *turnBatch, took []string) error {
	if err := l.readAnswer(b, took); err != nil {
		if b.acted == "" {
			return err
		}
		l.log.Warn("could not read what a cut turn had said; only the operator is told of it", zap.String("turn", b.id), zap.Error(err))
		b.owned = true
	}
	if b.final {
		b.acted = "" // its answer is in the chat: nothing of it is in doubt
	}
	if b.acted != "" {
		b.outcome = "it had begun " + b.acted
	}
	return nil
}

func (l *lanes) readAnswer(b *turnBatch, took []string) error {
	for _, id := range took {
		if row, ok, err := l.a.store.AgentTurnByEvent(id); err != nil {
			return err
		} else if ok && row.Status == store.TurnHandedOff {
			b.outcome, b.owned = "a task owns the request", true
			return nil
		}
		if t, ok, err := l.a.store.GetTaskForRequest(id); err != nil {
			return err
		} else if ok {
			b.outcome, b.owned = "task "+t.ID+" owns the request", true
			return nil
		}
	}
	sends, err := l.st.TurnSends(b.id)
	if err != nil {
		return err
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
			b.answered(s.Content, s.Final)
		case store.SendUnknown:
			b.maybeAnswered = true
		}
	}
	// The outbound record knows of sends made by any route.
	rows, err := l.sentDuring(b.id, b.started) // a cut turn's calls are not all known: nothing is others' but by record
	if err != nil {
		return err
	}
	for _, r := range rows {
		if confirmed, final := b.confirm(r); chats[r.ChannelID] {
			// From the second it began in, and nobody's on record: it cannot
			// be told whose it is.
			if confirmed || r.CreatedAt.Unix() > b.started.Unix() {
				b.answered(r.Content, final)
				continue
			}
			b.maybeAnswered = true
		} else if confirmed {
			continue
		}
		b.sends = append(b.sends, sendOf(r))
	}
	return nil
}

// answered notes that a turn's chat heard from it. Unless that was the turn's
// own answer, there may have been more to come.
func (b *turnBatch) answered(said string, final bool) {
	b.outcome, b.unfinished, b.spoke = "its chat was answered", said, true
	if b.final = b.final || final; b.final {
		b.unfinished = ""
	}
}

// confirm matches a delivered message to a send the turn recorded, which it
// then knows went.
func (b *turnBatch) confirm(r store.StoredChannelMessage) (confirmed, final bool) {
	for i, s := range b.sends {
		if s.Chat == r.ChannelID && s.Status != store.SendFailed && s.Content == truncateStr(r.Content, laneSendLength) {
			b.sends[i].Status = store.SendSent
			return true, s.Final
		}
	}
	return false, false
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
	if l.holding {
		l.heldTill = l.clock.Now()
	}
	l.released, l.holding = true, false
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
	if l.probeStop != nil {
		l.probeStop()
	}
	if l.renewStop != nil {
		l.renewStop()
	}
	if l.downWake != nil {
		l.downWake()
	}
	if l.lookAgain != nil {
		l.lookAgain()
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
// caller goes ahead as it would have without lanes. Granted, it is the caller's
// until free, or until the turn it was for lets go of it.
func (l *lanes) enter(ctx context.Context, rank int, limit time.Duration, b *turnBatch) (granted bool) {
	l.mu.Lock()
	if l.closed || !l.leased {
		l.mu.Unlock()
		return false
	}
	s := &sessionAsk{rank: rank, pos: l.nextPos(), at: l.clock.Now(), grant: make(chan struct{})}
	l.asks = append(l.asks, s)
	l.mu.Unlock()
	l.pump()

	mine := func() bool {
		if b != nil {
			l.mu.Lock()
			b.session, l.current = true, b
			l.mu.Unlock()
		}
		return true
	}
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-s.grant:
		return mine()
	case <-ctx.Done():
	case <-l.ctx.Done():
	case <-t.C:
	}
	l.mu.Lock()
	n := len(l.asks)
	l.asks = withoutAsk(l.asks, s)
	granted = len(l.asks) == n
	l.mu.Unlock()
	return granted && mine()
}

// free gives back what enter granted a caller that is no lane turn.
func (l *lanes) free() {
	l.mu.Lock()
	l.busy = false
	l.mu.Unlock()
	l.pump()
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
func (l *lanes) recordSend(b *turnBatch, channelID, chat, thread, content string, final bool) func(sent bool) {
	id := uuid.New().String()
	if err := l.st.BeginTurnSend(store.TurnSend{ID: id, BatchID: b.id, ChannelID: channelID, Chat: chat, Thread: thread,
		Content: truncateStr(content, laneSendLength), Final: final}); err != nil {
		b.unrecorded.Store(true)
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

// acting writes down that a call that may act runs for a turn, or for
// nobody, until the function it returns is called: what the call puts in the
// record of messages is not another turn's (sentDuring).
func (l *lanes) acting(b *turnBatch) func() {
	who := nobodysTurn
	if b != nil {
		who = b.id
	}
	id := uuid.New().String()
	if err := l.st.BeginTurnRun(id, who); err != nil {
		if b != nil {
			b.unrecorded.Store(true) // nothing is another's then (others)
		}
		l.log.Warn("could not record a call before it runs", zap.String("turn", who), zap.Error(err))
		return func() {}
	}
	if err := l.st.RunIn(id, l.a.def.ID, l.owner); err != nil {
		if b != nil {
			b.unrecorded.Store(true) // it would count as a dead process's
		}
		l.log.Warn("could not record where a call runs", zap.String("turn", who), zap.Error(err))
	}
	return func() {
		if err := l.st.EndTurnRun(id); err != nil {
			l.log.Warn("could not record that a call is over", zap.String("turn", who), zap.Error(err))
			l.owe(func() error { return l.st.EndTurnRun(id) })
		}
	}
}

// leaveToLoad gives up an event that was on disk already while load has yet to
// read it: load knows what turn it was in. It reports false once load is over.
func (l *lanes) leaveToLoad(w *waiting) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w.saved = true
	if !l.unread {
		return false
	}
	delete(l.known, w.id)
	l.early = append(l.early, w)
	return true
}

func (l *lanes) currentTurn() *turnBatch {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.current
}

// stillAtWork writes down, for each turn a stop cut that has not returned by
// the time the process ends, that its session was at work: it may have done
// anything, and what it did comes back only with its return. The next start
// tells of it once rather than running it again (recover).
func (l *lanes) stillAtWork() {
	l.mu.Lock()
	if !l.closed {
		l.mu.Unlock()
		return
	}
	var left []*turnBatch
	for b := range l.atWork {
		if !b.over && b.saved {
			left = append(left, b)
		}
	}
	l.mu.Unlock()
	for _, b := range left {
		if err := l.st.MarkBatchActed(b.id, b.ids(), stillAtWorkMark); err != nil {
			l.log.Warn("could not write down a turn still at work", zap.String("turn", b.id), zap.Error(err))
		}
	}
}

// stillAtWorkMark is what a turn that had not returned is said to have begun.
const stillAtWorkMark = "its session, still at work when KARMAX stopped"
