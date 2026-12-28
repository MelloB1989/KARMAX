package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// The agent's side of its lanes. Every function here does nothing, or what it
// always did, when KARMAX_COALESCE is unset.

// laneDeps are what tests replace.
type laneDeps struct {
	clock laneClock
	store laneStore
	step  func(string)
	// holder is the process these lanes are in.
	holder *laneHolder
	// leaseTime is the time processes share.
	leaseTime func() (time.Time, error)
	// noQuiet starts each turn at once: a test's lanes, for which the
	// switch cannot say a quiet of 0, which is off.
	noQuiet bool
}

func (a *Agent) laneSet() *lanes {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.lanes
}

// settleLanes waits, on a restart within the process, for the turn the stopped
// agent was in: starting beside it would run its events twice. When it has not
// ended in time it returns those lanes, and the new ones take up nothing until
// they are done (Start).
func (a *Agent) settleLanes() (prior *lanes) {
	a.mu.RLock()
	l, running := a.lanes, a.status == StatusRunning
	a.mu.RUnlock()
	if l == nil || running {
		return nil
	}
	l.close()
	if !l.wait(laneCloseWait) {
		a.log.Warn("the last turn has not ended; the lanes wait for it", zap.Duration("waited", laneCloseWait))
		return l
	}
	return nil
}

// loadAfter loads this run's lanes once the last run's turns are over: the
// turn left at work is still open on disk, and taken up beside itself it
// would be done twice at once.
func (a *Agent) loadAfter(prior *lanes, run context.Context) {
	prior.wg.Wait()
	if a.runCtx() != run {
		return // stopped, or started again, meanwhile: that run loads its own
	}
	a.log.Info("the last turn has ended; the lanes take up what waits")
	a.loadLanes()
}

// openLanes builds the lanes KARMAX_COALESCE asks for, or nil. They hold what
// arrives until loadLanes has read what was left. Held under mu.
func (a *Agent) openLanes() *lanes {
	cfg, err := LaneConfigFromEnv()
	if err != nil {
		a.log.Error("events are not coalesced", zap.Error(err))
	}
	if cfg == nil || a.store == nil {
		return nil
	}
	if a.laneDeps.noQuiet {
		cfg.Quiet = 0
	}
	st, clock := laneStore(a.store), laneClock(wallClock{})
	if a.laneDeps.store != nil {
		st = a.laneDeps.store
	}
	if a.laneDeps.clock != nil {
		clock = a.laneDeps.clock
	}
	l := newLanes(a.ctx, a, *cfg, st, clock)
	if a.laneDeps.clock != nil {
		l.leaseTime = func() (time.Time, error) { return clock.Now(), nil }
	}
	if a.laneDeps.leaseTime != nil {
		l.leaseTime = a.laneDeps.leaseTime
	}
	l.step, l.loading, l.unread = a.laneDeps.step, true, true
	if a.laneDeps.holder != nil {
		l.holder = *a.laneDeps.holder
	}
	return l
}

// loadLanes takes up what the last run left. With lanes off that goes back to
// the recovery every other event uses.
func (a *Agent) loadLanes() {
	l := a.laneSet()
	if l == nil {
		if a.store == nil {
			return
		}
		n, err := a.store.ReleaseLanes(a.def.ID)
		for try := 0; err != nil && try < 3; try++ {
			time.Sleep(200 * time.Millisecond)
			n, err = a.store.ReleaseLanes(a.def.ID)
		}
		if err != nil {
			a.log.Warn("could not hand back events left in lanes", zap.Error(err))
		} else if n > 0 {
			a.log.Info("lanes are off; the turn journal resumes what they had waiting", zap.Int("events", n))
		}
		return
	}
	a.mu.RLock()
	// The engine is wired after the agent starts. What is left from before
	// waits for it, so a restart does not answer from the fallback.
	hold := a.harnessBrain == nil
	a.mu.RUnlock()
	l.load(hold)
	if hold {
		a.holdLanes(l.clock, l.release)
	}
}

// holdGate is shared by a registry's agents. While it waits, a hold's timer
// starts when it opens: once what the last process left unread is announced,
// not when each agent starts, which may be long before. With no gate, or one
// already open, the timer starts at once.
type holdGate struct {
	mu      sync.Mutex
	waiting bool
	open    bool
	pending []func()
}

// wait has f run when the gate opens, and says so; false runs nothing.
func (g *holdGate) wait(f func()) bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.waiting || g.open {
		return false
	}
	g.pending = append(g.pending, f)
	return true
}

func (g *holdGate) close() {
	g.mu.Lock()
	g.waiting = !g.open
	g.mu.Unlock()
}

func (g *holdGate) openNow() {
	g.mu.Lock()
	g.open = true
	fs := g.pending
	g.pending = nil
	g.mu.Unlock()
	for _, f := range fs {
		f()
	}
}

// laneHoldUnopened ends a hold whose gate never opened.
const laneHoldUnopened = 4 * laneHold

// holdLanes ends the hold laneHold after the gate opens. A gate that never
// opens ends it after laneHoldUnopened, so nothing waits forever; one that
// opens stops that fallback, so a long start does not cut the hold short.
func (a *Agent) holdLanes(clock laneClock, release func()) {
	var mu sync.Mutex
	var opened bool
	var fallback func()
	start := func() {
		mu.Lock()
		opened = true
		if fallback != nil {
			fallback()
		}
		mu.Unlock()
		clock.AfterFunc(laneHold, release)
	}
	if !a.holdGate.wait(start) {
		start()
		return
	}
	mu.Lock()
	if !opened {
		fallback = clock.AfterFunc(laneHoldUnopened, release)
	}
	mu.Unlock()
}

func (a *Agent) releaseLanes() {
	if l := a.laneSet(); l != nil {
		l.release()
	}
}

// SetItemResolver gives lanes a way to name the work item an event is about,
// so events in different lanes about one item share a turn. "" is none.
func (a *Agent) SetItemResolver(f func(context.Context, bus.Event) string) {
	a.mu.Lock()
	a.itemFor = f
	a.places.Store(f != nil)
	a.mu.Unlock()
}

func (a *Agent) itemOf(ctx context.Context, e bus.Event) string {
	a.mu.RLock()
	f := a.itemFor
	a.mu.RUnlock()
	if f == nil {
		return ""
	}
	return strings.TrimSpace(f(ctx, e))
}

// JoinItems makes what waits for one item wait for another: two that turned
// out to be the same.
func (a *Agent) JoinItems(from, to string) error {
	l := a.laneSet()
	if l == nil {
		return nil
	}
	return l.moveItem(from, to)
}

// CurrentBatch is the turn holding the session: its id, and the events it is
// for. "" when none is, or without lanes.
func (a *Agent) CurrentBatch() (id string, eventIDs []string) {
	l := a.laneSet()
	if l == nil {
		return "", nil
	}
	b := l.currentTurn()
	if b == nil {
		return "", nil
	}
	for _, w := range b.events {
		eventIDs = append(eventIDs, w.id)
	}
	return b.id, eventIDs
}

// RecordSend writes down that the turn holding the session is about to send.
// Call the result with what became of it; not calling it leaves the outcome
// unknown, which is what a crash in between is.
func (a *Agent) RecordSend(channelID, chat, thread, content string) func(sent bool) {
	if l := a.laneSet(); l != nil {
		if b := l.currentTurn(); b != nil {
			return l.recordSend(b, channelID, chat, thread, content, false)
		}
	}
	return func(bool) {}
}

// executeRecorded runs a tool, recording it first when it sends something.
// Without lanes, or outside a turn, it only runs it: a send belongs to the
// turn whose session made it (callingTurn), and any other is nobody's.
func (a *Agent) executeRecorded(ctx context.Context, t tools.Tool, input map[string]any) (tools.ToolResult, error) {
	l := a.laneSet()
	var b *turnBatch
	if l != nil {
		b = l.callingTurn(ctx)
		if b != nil || l.currentTurn() != nil {
			if err := a.guardOf(b)(t); err != nil {
				l.noteRefused(b, t.Manifest().Name)
				return tools.ErrorResult(err), nil
			}
		}
	}
	if l != nil && !t.Manifest().ReadOnly {
		defer l.acting(b)()
	}
	_, acts := t.(tools.SendsAsOperator)
	if !acts && tools.CanonicalName(t.Manifest().Name) != "comms_send" {
		return tools.Run(ctx, t, input)
	}
	first := func(keys ...string) string {
		for _, k := range keys {
			if s, _ := input[k].(string); strings.TrimSpace(s) != "" {
				return s
			}
		}
		return ""
	}
	content := first("content", "text", "message", "body")
	if content == "" {
		raw, _ := json.Marshal(input)
		content = string(raw)
	}
	channel := first("channel_id")
	if acts {
		channel = t.Manifest().Name
	}
	done := func(bool) {}
	if l != nil {
		if b == nil {
			b = &turnBatch{id: nobodysTurn} // on record, so that no turn takes it for its own
		}
		done = l.recordSend(b, channel, first("target", "to"), first("thread", "thread_id"), content, false)
	}
	res, err := tools.Run(ctx, t, input)
	done(err == nil && !res.IsError)
	return res, err
}

// answerFrom delivers a turn's answer to the chat it came from, on record, and
// notes on end, its run's, what became of it.
func (a *Agent) answerFrom(ctx context.Context, b *turnBatch, end *turnEnd, channelID, target, reply string) {
	l := a.laneSet()
	if b == nil || l == nil {
		a.deliverFallbackReply(ctx, channelID, target, reply)
		return
	}
	if err := l.stillHeld(); err != nil {
		a.log.Warn("not sending an answer", zap.String("turn", b.id), zap.String("chat", target), zap.Error(err))
		l.outcome(end, notTried{err})
		return
	}
	if b.reading && !b.events[0].operator {
		l.outcome(end, nil)
		return // it says what was not done, which is for the operator
	}
	if channelID == "" {
		l.outcome(end, errNowhere)
		return
	}
	if b.maybeAnswered {
		// The run that was cut off may have answered already. Nobody can tell
		// from here, and an answer sent twice cannot be taken back.
		a.log.Warn("not sending an answer that may already have been sent", zap.String("turn", b.id), zap.String("chat", target))
		builtin.PushAppNotification(a.store, a.def.ID, "undelivered", "An answer may not have been delivered",
			fmt.Sprintf("KARMAX stopped while answering %s, and cannot tell whether that went. Its answer: %s", shortTarget(target), truncateStr(reply, 1500)))
		if err := a.sendStatus(channelID, target, "I was cut off while answering this, and can't tell whether my answer reached you. If it isn't above, ask me again: it's in the app too."); err != nil {
			a.log.Warn("could not say an answer may be missing", zap.String("chat", target), zap.Error(err))
		}
		l.outcome(end, nil) // told of here
		return
	}
	done := l.recordSend(b, channelID, target, "", reply, true)
	err := a.sendReply(ctx, channelID, target, reply)
	if errors.Is(err, comms.ErrDuplicateSend) || errors.Is(err, comms.ErrAnswered) {
		err = nil // held back because the chat has it
	}
	done(err == nil)
	l.outcome(end, err)
}

// needsSession reports whether a turn over these events uses the session.
// Those that do not never wait for it.
func (a *Agent) needsSession(ws []*waiting) bool {
	if len(ws) == 1 && isHarnessLoop(ws[0].evt) {
		return false
	}
	evts := make([]bus.Event, len(ws))
	for i, w := range ws {
		evts[i] = w.evt
	}
	lead := turnInput{events: evts}.lead()
	if c, on := a.turnCircle(lead); on && !c.Own() {
		return false // its session is its circle's, never the agent's
	}
	if _, cheap := a.cheapBrain(lead); cheap {
		return false
	}
	return !(screeningOf(lead).Effort == effortHeavy && a.commsSend != nil && a.isOperatorMessage(lead) && a.owner() != nil)
}

// takeSession waits for the session on behalf of a lane turn that was started
// without it and turned out to need it.
func (a *Agent) takeSession(in turnInput, brain Brain) func() {
	l := a.laneSet()
	if in.other || in.batch == nil || in.batch.session || in.batch.past || l == nil || brain != a.thinkingBrain() {
		// Another circle's turn never uses the agent's session.
		return func() {}
	}
	if in.batch.past = !l.enter(in.set.ctx, rankOperator, a.sessionWait(brain), in.batch); !in.batch.past {
		now := time.Now()
		l.tookSession(in.batch, now, a.sentInSecond(now))
	}
	return func() { l.letGo(in.batch) }
}

// leaveSession lets the next turn have the session when the rest of this one
// does not use it.
func (a *Agent) leaveSession(b *turnBatch) {
	if l := a.laneSet(); l != nil && b != nil {
		l.letGo(b)
	}
}

// laneContext tells a turn's calls what its lane has of the session.
func (a *Agent) laneContext(ctx context.Context, b *turnBatch) context.Context {
	if b == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, laneTurnKey{}, b)
	ctx = karmahelper.WithGuard(ctx, a.guardOf(b))
	if l := a.laneSet(); l != nil {
		ctx = karmahelper.WithAround(ctx, func(t tools.Tool) func() {
			if t.Manifest().ReadOnly {
				return func() {}
			}
			return l.acting(b)
		})
	}
	// The harness has a shell of its own that nothing here can refuse it, so a
	// turn that may only read goes to the model behind it.
	return withSessionUse(ctx, sessionUse{skip: b.past || b.reading, left: func() { a.leaveSession(b) }})
}

// enterSession waits for the session on behalf of a chat or an ask. The
// context it returns is for the call that uses it.
func (a *Agent) enterSession(ctx context.Context, req *Request, brain Brain) (_ context.Context, leave func()) {
	l := a.laneSet()
	if l == nil {
		return ctx, func() {}
	}
	rank := rankOperator
	if req != nil && req.Kind == RequestAsk {
		rank = rankOther
	}
	if !l.enter(ctx, rank, a.sessionWait(brain), nil) {
		return withSessionUse(ctx, sessionUse{skip: true}), func() {}
	}
	leave = sync.OnceFunc(l.free)
	return withSessionUse(ctx, sessionUse{left: leave}), leave
}

// sessionPatience is how long somebody waits for the session before going
// ahead without it, as a turn that found it busy always has. ok is false when
// there is nothing else to answer with.
func (a *Agent) sessionPatience() (limit time.Duration, ok bool) {
	b := a.thinkingBrain()
	if h, is := b.(interface {
		SessionPatience() (time.Duration, bool)
	}); is {
		return h.SessionPatience()
	}
	return turnBudget(b), true
}

func (a *Agent) sessionWait(brain Brain) time.Duration {
	if limit, ok := a.sessionPatience(); ok {
		return limit
	}
	return turnBudget(brain)
}

// errCut is a turn ended by the agent stopping rather than by itself.
var errCut = errors.New("stopped during the turn")

// errInParts is a turn that failed, whose events are tried again in smaller ones.
var errInParts = errors.New("tried again in smaller turns")

// runLaneTurn is handleOne for a lane's turn.
func (a *Agent) runLaneTurn(b *turnBatch) (err error) {
	in := turnInput{events: b.evts(), batch: b, set: a.runSet()}
	lead := in.lead()
	defer func() {
		if r := recover(); r != nil {
			err = a.panicked(lead, r)
		}
	}()
	a.mu.Lock()
	a.lastEvent = time.Now()
	a.mu.Unlock()

	started := time.Now()
	b.refusals.reset()
	l := a.laneSet()
	l.mu.Lock()
	b.end = &turnEnd{}
	l.mu.Unlock()
	in.older = a.sentInSecond(started)
	l.mu.Lock()
	has := b.session
	l.mu.Unlock()
	if has {
		l.tookSession(b, started, in.older)
	}
	func() {
		// One that panics ends as any other turn does: nobody knows what it did.
		defer func() {
			if r := recover(); r != nil {
				err = a.panicked(lead, r)
			}
		}()
		err = a.handleTurn(in)
	}()
	if herr := l.stillHeld(); errors.Is(herr, errNotHeld) {
		// Its events are another process's now: what became of them is for
		// that one to say.
		a.log.Warn("leaving a turn open", zap.String("turn", b.id), zap.Error(herr))
		return errCut
	}
	if err != nil {
		if a.lanesStopped(b) {
			// Left for the next start, which does not run it again if it had
			// begun to act: what a cut session ran is known only from here.
			var f *turnFailure
			if errors.As(err, &f) && !a.onlyRead(b.refusals.without(f.calls)) {
				if merr := a.store.MarkBatchActed(b.id, eventIDs(in.events), ranNames(b.refusals.without(f.calls))); merr != nil {
					a.log.Warn("could not write down what a cut turn ran", zap.String("turn", b.id), zap.Error(merr))
				}
			}
			return errCut
		}
		if l.endedLate(b) {
			a.log.Info("a turn given up on finished after all", zap.String("turn", b.id))
			return l.closeEnded(b, in, lead, started, err)
		}
		did, acted := l.whatItDid(b, started, in.older, err)
		if !acted {
			if errors.Is(err, ErrRanOutOfTime) && errors.Is(err, ErrMayHaveActed) {
				// Before anything else: a start after a crash must not run it again.
				if merr := a.store.MarkBatchActed(b.id, eventIDs(in.events), "a session that ran out of time"); merr != nil {
					a.log.Warn("could not write down that a turn may have acted", zap.String("turn", b.id), zap.Error(merr))
				}
			}
			return l.failedIdle(b, in, lead, started, err)
		}
		in.unsure = did == nil || did.Unread || len(did.Sent)+len(did.Ran) == 0
		if l.endedLate(b) {
			return l.closeEnded(b, in, lead, started, err)
		}
		if did == nil {
			did = l.aboutTurn(b, started, err)
			did.Unread = true
		}
		l.leaveOpen(b, did, a.leftLines(a.unanswered(in.events, did)))
		l.remember(b, did)
		in.acted, in.did = true, did
		// An event nobody reads is told of here too, once.
		in.told = len(in.events) == 1 && !a.isOperatorMessage(lead)
		var text string
		if len(in.events) > 1 || in.told {
			// Before turnFailed: its report marks what was sent as told.
			text = l.actedText(in, started, did, err)
		}
		a.turnFailed(in, lead, started, err)
		if text != "" {
			l.tellActed(in, lead, text)
		}
		return err
	}
	if b.reading {
		l.onlyRead(b, in, started)
	}
	return l.closeEnded(b, in, lead, started, nil)
}

// nobodysTurn is the turn of a send no turn made.
const nobodysTurn = "nobody"

// onlyRead writes down what a turn that might only read has left undone.
func (l *lanes) onlyRead(b *turnBatch, in turnInput, started time.Time) {
	d := l.aboutTurn(b, started, nil)
	d.Read = true
	left := l.a.leftLines(in.events)
	l.leaveOpen(b, d, left)
	l.remember(b, d)
	if !b.events[0].operator {
		l.a.sendReport("I read these and did nothing about them, because what came after could not be read with them:\n• " +
			strings.Join(left, "\n• ") + "\nSay \"do it\" if I should.")
	}
}

// startingAfresh reports whether the agent is restarting itself after errors.
func (a *Agent) startingAfresh() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.restartPending
}

func (a *Agent) lanesStopped(b *turnBatch) bool { return b.ctx != nil && b.ctx.Err() != nil }

// ackFor is the "on it" for a turn: the one its lane started while the message
// waited, or a new one.
func (a *Agent) ackFor(in turnInput, evt bus.Event) func() {
	if in.batch == nil || len(in.batch.acks) == 0 {
		return a.startAckWatchdog(evt)
	}
	return func() {
		for _, stop := range in.batch.acks {
			stop()
		}
	}
}

// ranNames names the tools of calls, each once.
func ranNames(calls []karmahelper.ToolCallRecord) string {
	var names []string
	for _, c := range calls {
		if !slices.Contains(names, c.Name) {
			names = append(names, c.Name)
		}
	}
	return strings.Join(names, ", ")
}

func eventIDs(events []bus.Event) []string {
	out := make([]string, len(events))
	for i, e := range events {
		out[i] = e.ID
	}
	return out
}
