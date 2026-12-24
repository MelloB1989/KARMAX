package comms

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
)

// Who answers an event. When the work record says exactly one of an item's
// owner and today's route answers each event (KARMAX_WORK_CLAIMS), a send made
// as an answer asks, right before the provider is called, whether it is still
// this speaker's to make. A send that is not an answer to an event (news, a
// reminder, the operator's own request) carries no Answering and is not held.

// Answering is what a send answers: the events (by the id the work record
// knows them by) and who is speaking, "owner" or "route".
type Answering struct {
	Events []string
	Who    string
}

type answeringKey struct{}

// AnsweringFor marks ctx: sends under it answer events, as who.
func AnsweringFor(ctx context.Context, who string, events ...string) context.Context {
	if len(events) == 0 || who == "" {
		return ctx
	}
	return context.WithValue(ctx, answeringKey{}, Answering{Events: events, Who: who})
}

// AnsweringOf is what AnsweringFor set; ok false when nothing.
func AnsweringOf(ctx context.Context) (Answering, bool) {
	a, ok := ctx.Value(answeringKey{}).(Answering)
	return a, ok
}

// AnswerCheck says whether who may answer event with text. ok false: another
// answered it, by, with said. Errors keep the send back (nobody answers until
// the record can be read).
type AnswerCheck func(ctx context.Context, event, who, text string) (ok bool, by, said string, err error)

var answerCheck atomic.Pointer[AnswerCheck]

// SetAnswerCheck installs the check; nil removes it.
func SetAnswerCheck(f AnswerCheck) {
	if f == nil {
		answerCheck.Store(nil)
		return
	}
	answerCheck.Store(&f)
}

// ErrAnswered: the event this send answers was answered by the other one.
var ErrAnswered = errors.New("comms: answered already")

// answerAtWire holds back a send whose events are all another's to answer.
// One event of a turn that is free, or the speaker's, lets it go.
func answerAtWire(ctx context.Context) error {
	a, ok := AnsweringOf(ctx)
	f := answerCheck.Load()
	if !ok || f == nil {
		return nil
	}
	text := ""
	if p, _ := ctx.Value(wireKey{}).(*Pending); p != nil {
		text = p.record.Text
	}
	var lost []error
	for _, ev := range a.Events {
		may, by, said, err := (*f)(ctx, ev, a.Who, text)
		if err != nil {
			lost = append(lost, err)
			continue
		}
		if may {
			return nil
		}
		lost = append(lost, fmt.Errorf("%w: %s was answered by %s: %q. Send nothing about it", ErrAnswered, ev, by, said))
	}
	return errors.Join(lost...)
}
