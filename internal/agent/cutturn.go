package agent

import (
	"context"
	"errors"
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
// task goes on with it, or the operator is told once.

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

	mu    sync.Mutex
	older map[string]bool // turnInput.older, as the turn itself refined it
}

// settle reports whether the caller is the first to decide what becomes of the
// cut turn: put back, answered late, handed over or told of.
func (w *turnWork) settle() bool { return w == nil || w.settled.CompareAndSwap(false, true) }

func (w *turnWork) cut() bool { return w != nil && w.run.Err() != nil }

func (w *turnWork) sentBefore(older map[string]bool) {
	if w != nil {
		w.mu.Lock()
		w.older = older
		w.mu.Unlock()
	}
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
func (a *Agent) cutAfterActing(w *turnWork, calls []karmahelper.ToolCallRecord) bool {
	if !w.cut() {
		return false
	}
	calls = slices.DeleteFunc(slices.Clone(calls), func(c karmahelper.ToolCallRecord) bool { return onlyLoads(c.Name) })
	return w.acted.Load() || !a.onlyRead(calls)
}

// answeredBeforeCut reports whether the message had its answer before the cut.
func (a *Agent) answeredBeforeCut(w *turnWork) bool {
	return w.evt.Kind == bus.EventCommsMessage && a.repliedSince(chatOf(w.evt), w.started.Truncate(time.Second), w.olderSends())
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
	if a.answeredBeforeCut(w) {
		a.finishTurn(evt, store.TurnOK, "")
		return nil
	}
	var f *turnFailure
	known := errors.As(cause, &f)
	if known && !a.cutAfterActing(w, f.calls) {
		a.log.Info("a turn was cut off by a stop before it did anything; it will be taken up again",
			zap.String("event", evt.ID), zap.String("kind", string(evt.Kind)))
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
	older := w.olderSends()
	cause := &turnFailure{calls: calls, err: errTurnCut}
	done, _ := a.doneDuring(w.started, cause, older)
	in := turnInput{events: []bus.Event{w.evt}, older: older, unsure: acted && len(done) == 0, work: w}
	a.log.Warn("a turn was cut off by a stop and is not run again",
		zap.String("event", w.evt.ID), zap.String("kind", string(w.evt.Kind)), zap.Strings("done", done))
	if !a.processStopping() {
		told := a.tellOperatorTurnFailed(in, w.evt, w.started, cause)
		a.deliverReport(in, w.evt, w.started.Truncate(time.Second), "")
		if told {
			return
		}
	}
	builtin.PushAppNotification(a.store, a.def.ID, "alert", "Cut off by a restart",
		a.FromWhere(w.evt)+": "+EventHeadline(w.evt)+"\n"+turnFailedNotice(rootCause(cause), done, in.unsure, 1))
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
	return func() {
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
// then and may have done something is closed here, or the next start would run
// it again; the rest stays open for that start.
func (a *Agent) endTurns(until time.Time) {
	for len(a.openTurns()) > 0 && time.Now().Before(until) {
		time.Sleep(10 * time.Millisecond)
	}
	for _, w := range a.openTurns() {
		if !w.acted.Load() || a.store == nil || a.answeredBeforeCut(w) {
			continue
		}
		if row, found, err := a.store.AgentTurnByEvent(w.evt.ID); err == nil && found && row.Status != store.TurnRunning {
			continue // a task has it by now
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
