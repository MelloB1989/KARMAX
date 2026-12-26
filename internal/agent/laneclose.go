package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// How a turn's messages are closed.
//
// The operator's message is closed as answered only when something reached
// their chat, or a task has the work. Everything else ends in exactly one way:
// it runs again (nothing was done), it waits (the model is down), or the
// operator gets one notice (it is in doubt, or could not be said). Of what
// others sent, and of events, a turn may decide in silence that there is
// nothing to say; an answer it does have is held to the same rule.
//
// closeEnded is where that is decided for a turn that ended with something, in
// time or late; failedIdle and runLaneTurn decide for one that did not.

// turnEnd is what became of a turn's answer. Held under the lanes' mu.
type turnEnd struct {
	// ended: its answer was said, in time or late, or it needed none.
	ended bool
	// waits: its events were put back to run again, so a late answer to them is
	// not said.
	waits bool
	// saying is held by the one that says the turn's answer (takeWord), since
	// sayingAt, and closed when it is known whether it got there. next is the
	// other one, waiting for that; closed, the word is its.
	saying, next chan struct{}
	sayingAt     time.Time
	// unsaid is the answer being said, or one whose send failed with unsaidWhy.
	unsaid    string
	unsaidWhy error
	// mute: it finished in time with no words for the operator, who asked.
	mute bool
	// lateRan is what a late end without an answer, or a mute turn, had run.
	lateRan []karmahelper.ToolCallRecord
}

var (
	errUnsaid   = errors.New("its answer could not be sent")
	errNoAnswer = errors.New("it ended without an answer")
	errNoWord   = fmt.Errorf("the send has not come back: %w", comms.ErrUnknownOutcome)
)

// sayLimit is how long an answer may be on its way before what became of it is
// in doubt: the longest a send may be at its provider, after the longest wait
// for its chat's turn, which may be taken twice (sendReply).
const sayLimit = comms.WireLimit + 4*time.Minute

func (l *lanes) sayFor() time.Duration {
	if l.sayMax > 0 {
		return l.sayMax
	}
	return sayLimit
}

// takeWord decides who says a turn's answer: the turn itself, or its session,
// which gave one late. The first to ask does. The other waits until it is known
// what became of that, and has the word only if surely nothing went. Whoever
// has it (true) gives it back with spoken.
func (l *lanes) takeWord(b *turnBatch, late bool, answer string) bool {
	if b == nil || l == nil {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case b.ended, late && b.waits, late && b.unsaidWhy != nil:
		return false // the last: the turn's own failed, and is told with its text
	case b.saying == nil:
		if b.unsaidWhy != nil && !comms.DidNotSend(b.unsaidWhy) {
			return false
		}
		b.saying = make(chan struct{})
	case b.next != nil:
		return false
	default:
		next := make(chan struct{})
		b.next = next
		l.untilSaid(b, next)
		select {
		case <-next:
		default:
			if b.next == next {
				b.next = nil
			}
			return false
		}
	}
	b.sayingAt = time.Now()
	if late {
		b.mute = false // it has words after all
	}
	if b.unsaidWhy == nil {
		b.unsaid = answer
	}
	return true
}

// spoken gives the word back. What was said is on the turn by then: unsaidWhy
// (answerFrom), or mute (noAnswer). If nothing went, the one that waits has it.
func (l *lanes) spoken(b *turnBatch) {
	if b == nil || l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if errors.Is(b.unsaidWhy, errNoWord) {
		b.unsaidWhy = nil // it came back after all
	}
	b.ended = b.unsaidWhy == nil && !b.mute
	if b.next != nil && (b.mute || comms.DidNotSend(b.unsaidWhy)) {
		close(b.next)
		b.next, b.sayingAt = nil, time.Now()
		return
	}
	close(b.saying)
	b.saying, b.next = nil, nil
}

// untilSaid waits, with mu given up meanwhile, until nobody is saying the
// turn's answer any more, or next is closed. A send that does not come back in
// time is in doubt: nothing else is said for the turn.
func (l *lanes) untilSaid(b *turnBatch, next chan struct{}) {
	for b.saying != nil {
		saying, left := b.saying, time.Until(b.sayingAt.Add(l.sayFor()))
		if left <= 0 {
			if b.unsaidWhy == nil || comms.DidNotSend(b.unsaidWhy) {
				b.unsaidWhy = errNoWord
			}
			return
		}
		late := time.NewTimer(left)
		l.mu.Unlock()
		select {
		case <-saying:
		case <-next:
		case <-late.C:
		}
		late.Stop()
		l.mu.Lock()
		select {
		case <-next:
			return
		default:
		}
	}
}

// endedLate reports whether a turn that failed ended with something after all,
// waiting for a late answer that is on its way.
func (l *lanes) endedLate(b *turnBatch) bool {
	return !l.unlessEnded(b, func() {})
}

// toRunAgain claims a failed turn's messages for another run: a late answer to
// them is not said from here on. It reports false when one was said already.
func (l *lanes) toRunAgain(b *turnBatch) bool {
	return l.unlessEnded(b, func() { b.waits = true })
}

// unlessEnded calls do, under mu, unless the turn ended with something.
func (l *lanes) unlessEnded(b *turnBatch, do func()) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.untilSaid(b, nil)
	if b.ended || b.unsaidWhy != nil || (len(b.lateRan) > 0 && !l.a.onlyRead(b.lateRan)) {
		return false
	}
	do()
	return true
}

// closeEnded closes a turn that ended with something: in time (cause is nil),
// or after it had failed of cause. An error it returns is what its messages are
// closed as failed with; the operator has been told by then.
func (l *lanes) closeEnded(b *turnBatch, in turnInput, lead bus.Event, started time.Time, cause error) error {
	a := l.a
	l.mu.Lock()
	l.untilSaid(b, nil)
	if cause == nil && !b.mute && b.unsaidWhy == nil {
		b.ended = true // nothing more is said for it
	}
	end := b.turnEnd
	l.mu.Unlock()

	if cause == nil || end.ended || end.unsaidWhy != nil {
		l.worked(b) // the model did
		a.resetEventErrors()
	}
	switch {
	case end.unsaidWhy != nil:
		l.tellActed(in, lead, unsaidNotice(a.leftLines(in.events), end.unsaid, end.unsaidWhy))
		return fmt.Errorf("%w: %w", errUnsaid, end.unsaidWhy)
	case end.ended, cause == nil && !end.mute:
		return nil
	}
	calls := end.lateRan
	if cause == nil {
		cause = errNoAnswer
	} else {
		var f *turnFailure
		if errors.As(cause, &f) {
			calls = append(calls[:len(calls):len(calls)], f.calls...)
		}
		if err := a.store.MarkBatchActed(b.id, eventIDs(in.events), ranNames(calls)); err != nil {
			a.log.Warn("could not write down what a turn ran", zap.String("turn", b.id), zap.Error(err))
		}
	}
	failed := &turnFailure{calls: calls, err: cause}
	did, _ := l.whatItDid(b, started, in.older, failed)
	left := a.leftLines(a.unanswered(in.events, did))
	l.leaveOpen(b, did, left)
	l.remember(b, did)
	if done, _ := a.doneDuring(started, failed, in.older); end.mute && len(a.withSent(done, did)) == 0 {
		l.tellActed(in, lead, "I have no answer to this, and nothing was done for it:\n• "+strings.Join(left, "\n• ")+
			"\nSay \"do it\" and I'll try it again.")
	} else {
		l.tellActed(in, lead, l.actedText(in, started, did, failed))
	}
	return cause
}

// unsaidNotice is what the operator hears of an answer that could not be sent.
func unsaidNotice(to []string, answer string, why error) string {
	s := "I handled this, but my answer did not go out"
	if !comms.DidNotSend(why) {
		s = "I handled this, but I can't tell whether my answer went out"
	}
	return fmt.Sprintf("%s (%s). It is not sent again on its own:\n• %s\nThe answer was: “%s”",
		s, rootCause(why), strings.Join(to, "\n• "), truncateStr(answer, 1500))
}

// noAnswer notes that the turn ended in time with no words for the operator.
func (l *lanes) noAnswer(b *turnBatch, calls []karmahelper.ToolCallRecord) {
	l.mu.Lock()
	b.mute, b.lateRan = true, b.refusals.without(calls)
	l.mu.Unlock()
}

// heard notes that the chat has the turn's answer by a send of its own, so one
// that could not be said before is not owed any more.
func (l *lanes) heard(b *turnBatch) {
	if b == nil || l == nil {
		return
	}
	l.mu.Lock()
	b.unsaid, b.unsaidWhy = "", nil
	l.mu.Unlock()
}

// owedAnswer reports whether the operator waits in their chat for an answer to
// evt. An edit or a deletion may need none.
func (a *Agent) owedAnswer(evt bus.Event) bool {
	k := revisionOf(evt).Kind
	return a.isOperatorMessage(evt) && k != comms.RevisionEdited && k != comms.RevisionDeleted
}

// heardFrom reports whether evt's chat got something from the turn, by its own
// record or by that of all messages.
func (a *Agent) heardFrom(b *turnBatch, evt bus.Event, started time.Time, older map[string]bool) bool {
	chat := chatOf(evt)
	if a.repliedSince(chat, started, older) {
		return true
	}
	sends, err := a.laneSet().st.TurnSends(b.id)
	if err != nil {
		a.log.Warn("could not read what a turn sent", zap.String("turn", b.id), zap.Error(err))
	}
	for _, s := range sends {
		if s.Chat == chat && s.Status == store.SendSent && s.CreatedAt.UnixMilli() >= started.UnixMilli() {
			return true
		}
	}
	return false
}

// ClosingTurn keeps what a session ends a turn with after the call gave up on
// it and before the call has returned: that is still the call's result. What
// comes later goes to late.
type ClosingTurn struct {
	req  *Request
	late func(HarnessTurn)

	mu       sync.Mutex
	returned bool
	kept     *HarnessTurn
}

type closingKey struct{}

// KeepsLateReply reports whether the late-reply handler of ctx returns at once,
// also for a request, whose late answer otherwise waits for the call's outcome.
func KeepsLateReply(ctx context.Context) bool {
	keeps, _ := ctx.Value(closingKey{}).(bool)
	return keeps
}

// KeepClosing is a ClosingTurn for a call that answers req, or none (nil).
func KeepClosing(req *Request, late func(HarnessTurn)) *ClosingTurn {
	return &ClosingTurn{req: req, late: late}
}

// Hear is the call's late-reply handler.
func (c *ClosingTurn) Hear(t HarnessTurn) {
	c.mu.Lock()
	keep := !c.returned && c.kept == nil && (!t.Failed || c.req != nil)
	if keep {
		c.kept = &t
	}
	c.mu.Unlock()
	if !keep {
		c.late(t)
	}
}

// Over ends the wait: the call returns. A task the session itself gave the
// request to has the rest before anything else is done with it.
func (c *ClosingTurn) Over() HarnessTurn {
	if c == nil {
		return HarnessTurn{}
	}
	c.mu.Lock()
	c.returned = true
	kept := c.kept
	c.mu.Unlock()
	if kept == nil {
		return HarnessTurn{}
	}
	if c.req != nil && c.req.TaskID() != "" {
		c.late(*kept)
	}
	return *kept
}

// Finished reports whether the turn came to its end with an answer, or with
// work done and no words, as a turn in time may.
func (c *ClosingTurn) Finished() bool {
	if c == nil || c.kept == nil || c.kept.Failed || c.kept.TimedOut || (c.req != nil && c.req.TaskID() != "") {
		return false
	}
	return strings.TrimSpace(cleanOutboundResponse(c.kept.Text)) != "" || len(c.kept.ToolCalls) > 0
}

// withCalls is calls with those of more it lacks.
func withCalls(calls, more []HarnessToolCall) []HarnessToolCall {
	key := func(c HarnessToolCall) string { b, _ := json.Marshal(c); return string(b) }
	have := map[string]int{}
	for _, c := range calls {
		have[key(c)]++
	}
	for _, c := range more {
		if have[key(c)]--; have[key(c)] < 0 {
			calls = append(calls, c)
		}
	}
	return calls
}
