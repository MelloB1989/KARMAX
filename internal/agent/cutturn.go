package agent

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// Turns cut off by a stop, without lanes (the lanes have their own way).
//
// A turn that ends because its run was stopped did not fail. While it has done
// nothing, its journal row stays open and its event goes back to the head of
// its mailbox: the next run takes it up, and if the process ends first, the
// next start does (resumeInterruptedTurns). One that acted is not run again: a
// task goes on with it, or the operator is told once. What it sent to its own
// chat before its model had finished is such an act, not its answer. In doubt
// it acted: only a turn known to have done nothing is run again.

// errTurnCut is why a cut turn ended, in the words the operator reads.
var errTurnCut = errors.New("KARMAX was stopped in the middle of it")

// turnsEndWithin is how long a stopping process waits for its turns to end, so
// that what became of them is on record before the store closes.
const turnsEndWithin = 5 * time.Second

// turnWork is what is known of a turn while it is at work.
type turnWork struct {
	run     context.Context
	evt     bus.Event
	started time.Time
	acted   atomic.Bool // a tool that may change something was begun
	settled atomic.Bool
	asked   atomic.Bool // its model was given the message
	replied atomic.Bool // its model has finished; what is left is to deliver

	mu    sync.Mutex
	older map[string]bool // turnInput.older, as the turn itself refined it
	goOn  func() bool     // hands the turn over to a task; nil when none can have it

	sends  workSpan
	beside []*workSpan // of the turns at work at some time while this one was
}

func (w *turnWork) modelAsked() {
	if w != nil {
		w.sends.begin()
		w.asked.Store(true)
	}
}

func (w *turnWork) modelDone() {
	if w != nil {
		w.replied.Store(true)
	}
}

func (w *turnWork) canGoOn(as func() bool) {
	if w != nil {
		w.mu.Lock()
		w.goOn = as
		w.mu.Unlock()
	}
}

// handOver has a task go on with a turn that does not end. One whose model had
// finished has nothing left to go on with.
func (w *turnWork) handOver() bool {
	w.mu.Lock()
	goOn := w.goOn
	w.mu.Unlock()
	return goOn != nil && !w.replied.Load() && goOn()
}

// settle reports whether the caller is the first to decide what becomes of the
// cut turn: put back, answered late, handed over or told of.
func (w *turnWork) settle() bool { return w == nil || w.settled.CompareAndSwap(false, true) }

func (w *turnWork) cut() bool { return w != nil && w.run.Err() != nil }

// sentBefore adds what was on record when the turn looked again: what was there
// when it began is no more its own for that.
func (w *turnWork) sentBefore(older map[string]bool) {
	if w != nil {
		w.mu.Lock()
		all := maps.Clone(older)
		maps.Copy(all, w.older)
		w.older = all
		w.mu.Unlock()
	}
}

// since is from when a send may be the turn's: its model was asked then. A turn
// whose model was not asked yet counts from its start.
func (w *turnWork) since() time.Time {
	if from, _ := w.sends.times(); !from.IsZero() {
		return from
	}
	return w.started
}

func (w *turnWork) olderSends() map[string]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.older
}

// watch has the tools called under ctx noted before they run.
func (w *turnWork) watch(ctx context.Context) context.Context {
	if w == nil {
		return ctx
	}
	return karmahelper.WithGuard(ctx, func(t tools.Tool) error {
		if m := t.Manifest(); !m.ReadOnly && !onlyLoads(m.Name) {
			w.acted.Store(true)
		}
		return nil
	})
}

// onlyLoads: asking for a tool's definition changes nothing.
func onlyLoads(name string) bool { return tools.CanonicalName(name) == "tools_load" }

// cutAfterActing reports whether the turn was cut and may have done something.
// cause is what it ended with.
func (a *Agent) cutAfterActing(w *turnWork, calls []karmahelper.ToolCallRecord, cause error) bool {
	if !w.cut() {
		return false
	}
	calls = slices.DeleteFunc(slices.Clone(calls), func(c karmahelper.ToolCallRecord) bool { return onlyLoads(c.Name) })
	return w.acted.Load() || errors.Is(cause, ErrMayHaveActed) || !a.onlyRead(calls) || a.mayHaveSpoken(w) || a.mayHaveSent(w)
}

// mayHaveSent reports whether something went out since the turn's model was
// asked, to anyone, which its own calls may not show, or nobody can say because
// the record cannot be read. What is another turn's does not count (cutsends.go).
// A turn whose model was never asked has sent nothing.
func (a *Agent) mayHaveSent(w *turnWork) bool {
	if a.store == nil || !w.asked.Load() {
		return false
	}
	rows, err := store.ReadTwice(func() ([]store.StoredChannelMessage, error) { return a.store.ListOutboundSince(w.since(), 50) })
	if err != nil {
		a.log.Warn("could not list what a cut turn had sent", zap.Error(err))
		return true
	}
	older := w.olderSends()
	rows = slices.DeleteFunc(rows, func(r store.StoredChannelMessage) bool { return older[r.ID] || !agentsSend(r) })
	return a.anyCounts(w, rows)
}

// mayHaveSpoken is spokeInChat, and also true when the record cannot say.
func (a *Agent) mayHaveSpoken(w *turnWork) bool {
	if w.evt.Kind != bus.EventCommsMessage {
		return false
	}
	said, known := a.saidInChat(w)
	return said || !known
}

// spokeInChat reports whether the turn sent something to the message's own chat,
// by whatever route. Only for a turn whose model had finished is that its answer.
func (a *Agent) spokeInChat(w *turnWork) bool {
	if w.evt.Kind != bus.EventCommsMessage {
		return false
	}
	said, _ := a.saidInChat(w)
	return said
}

// saidInChat is spokeInChat, and whether the chat could be read. What is
// another's there does not count, as in mayHaveSent, and a turn whose model was
// never asked has said nothing.
func (a *Agent) saidInChat(w *turnWork) (said, known bool) {
	if !w.asked.Load() {
		return false, true // nobody was there to send anything
	}
	rows, known := a.replyRows(nil, chatOf(w.evt), w.since().Truncate(time.Second), w.olderSends())
	return a.anyCounts(w, rows), known
}

// goOnAsTask hands a cut turn's request to a task. The task is also told what
// went to the request's own chat since the turn began, which listSent leaves
// out, and whether there may be more than that.
func (a *Agent) goOnAsTask(ctx context.Context, req *Request, turnCtx string, calls []karmahelper.ToolCallRecord, cause error) (HandoffResult, bool) {
	said, known := a.repliesOf(nil, req.Target, req.Started.Truncate(time.Second), req.older)
	slices.Reverse(said)
	var out []string
	for _, text := range said {
		out = append(out, fmt.Sprintf("sent to the chat the result goes to, so do not say it again: %q", truncateStr(text, 300)))
	}
	if !known {
		out = append(out, "perhaps something to this chat: what went there could not be read, so look before you answer")
	}
	if errors.Is(cause, ErrMayHaveActed) {
		out = append(out, "perhaps something nobody saw: it was cut off at work, so look before repeating anything that sends or changes something")
	}
	return a.handOff(ctx, req, turnCtx, calls, cause, errTurnCut.Error(), out...)
}

// cutTurn decides what becomes of a turn that ended because its run did. It
// returns the event when it is to be taken up again.
func (a *Agent) cutTurn(in turnInput, cause error) *letter {
	w := in.work
	evt := w.evt
	if !w.settle() {
		// Its session finished it while it was being closed: the late reply is
		// the answer. Or the process gave up waiting and told of it.
		a.finishTurn(evt, store.TurnOK, "")
		return nil
	}
	var f *turnFailure
	known := errors.As(cause, &f)
	if known && !a.cutAfterActing(w, f.calls, cause) {
		a.log.Info("a turn was cut off by a stop before it did anything; it will be taken up again",
			zap.String("event", evt.ID), zap.String("kind", string(evt.Kind)))
		a.noteAnswer(evt, answerNone)
		return &letter{evt: evt, cut: true}
	}
	var calls []karmahelper.ToolCallRecord
	if known {
		calls = f.calls
	}
	a.finishTurn(evt, store.TurnFailed, errTurnCut.Error()+"; it had acted, so it is not run again")
	a.tellCut(w, calls, true)
	return nil
}

// takeUpAgain counts another attempt at a cut turn. Out of attempts, the turn
// is closed and told of.
func (a *Agent) takeUpAgain(run context.Context, evt bus.Event) bool {
	if a.store != nil {
		ok, err := a.store.RetakeAgentTurn(evt.ID, laneMaxStarts)
		if ok {
			return true
		}
		if err != nil {
			a.log.Warn("could not count another attempt at a turn", zap.String("event", evt.ID), zap.Error(err))
		}
	}
	a.finishTurn(evt, store.TurnFailed, errTurnCut.Error()+", too often to try again")
	ended, end := context.WithCancel(run) // the run it was cut off in
	end()
	a.tellCut(&turnWork{run: ended, evt: evt, started: time.Now()}, nil, false)
	return false
}

// tellCut tells the operator, once, of a cut turn that is not run again: in
// their chat while the process goes on, in the app when it is stopping, for
// the channels stop with it.
func (a *Agent) tellCut(w *turnWork, calls []karmahelper.ToolCallRecord, acted bool) {
	since := w.since()
	cause := &turnFailure{calls: calls, err: errTurnCut}
	in := turnInput{events: []bus.Event{w.evt}, older: w.olderSends(), work: w}
	done, known := a.doneBy(in, since, cause)
	in.done, in.unsure = done, !known || (acted && len(done) == 0)
	a.log.Warn("a turn was cut off by a stop and is not run again",
		zap.String("event", w.evt.ID), zap.String("kind", string(w.evt.Kind)), zap.Strings("done", done))
	if !a.processStopping() {
		told := a.tellOperatorTurnFailed(in, w.evt, since, cause)
		a.deliverReport(in, w.evt, since.Truncate(time.Second), "")
		if told {
			return
		}
	}
	// Not an "alert": the same alert again within hours is dropped, and each
	// cut turn is a message of its own.
	builtin.PushAppNotification(a.store, a.def.ID, "abandoned", "Cut off by a restart",
		a.FromWhere(w.evt)+": "+EventHeadline(w.evt)+"\n"+turnFailedNotice(rootCause(cause), done, in.unsure, 1)+maybeNotice(a.maybeDone(in, since)))
}

// processStopping reports whether it is not only this agent that stops.
func (a *Agent) processStopping() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.parentCtx != nil && a.parentCtx.Err() != nil
}

// atWork lists a turn as at work until the returned func is called.
func (a *Agent) atWork(w *turnWork) func() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.turnsAtWork == nil {
		a.turnsAtWork = map[*turnWork]bool{}
	}
	a.turnsAtWork[w] = true
	leave := joinWork(a.store, &w.sends, w)
	return func() {
		leave()
		a.mu.Lock()
		defer a.mu.Unlock()
		delete(a.turnsAtWork, w)
	}
}

func (a *Agent) openTurns() []*turnWork {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]*turnWork, 0, len(a.turnsAtWork))
	for w := range a.turnsAtWork {
		out = append(out, w)
	}
	return out
}

// endTurns waits for the turns a stop cut off to end. What has not ended by
// then and may have done something, as any whose model was given the message
// may, is handed over or closed here, or the next start would run it again;
// the rest stays open for that start, with a note of what is its answer
// (startsends.go).
func (a *Agent) endTurns(until time.Time) {
	for len(a.openTurns()) > 0 && time.Now().Before(until) {
		time.Sleep(10 * time.Millisecond)
	}
	if a.actsOnce() {
		a.mu.RLock()
		l := a.lanes
		a.mu.RUnlock()
		if l != nil && !l.wait(time.Until(until)) {
			l.stillAtWork()
		}
	}
	if a.store == nil {
		return
	}
	a.mu.RLock()
	boxes := a.boxes
	a.mu.RUnlock()
	waiting, open := boxes.unfinished(), a.openTurns() // in this order: one may begin in between
	for _, e := range waiting {
		if !slices.ContainsFunc(open, func(w *turnWork) bool { return w.evt.ID == e.ID }) {
			a.noteAnswer(e, answerNone)
		}
	}
	for _, w := range open {
		spoke := a.spokeInChat(w)
		if !w.acted.Load() && !w.asked.Load() || spoke && w.replied.Load() {
			if spoke {
				a.noteAnswer(w.evt, answerGiven)
			} else {
				a.noteAnswer(w.evt, answerNone)
			}
			continue
		}
		if row, found, err := a.store.AgentTurnByEvent(w.evt.ID); err == nil && found && row.Status != store.TurnRunning {
			continue // a task has it by now
		}
		if w.handOver() {
			continue
		}
		if !w.settle() {
			continue
		}
		a.finishTurn(w.evt, store.TurnFailed, errTurnCut.Error()+"; it had acted and did not end, so it is not run again")
		a.tellCut(w, nil, true)
	}
}

// stillAsksForTools reports whether a turn ended in a request for tools it
// never got to use.
func stillAsksForTools(calls []karmahelper.ToolCallRecord) bool {
	return len(requestedTools(calls)) > 0
}
