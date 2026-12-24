package comms

import (
	"context"
	"errors"
	"sync/atomic"
)

// Who answers an event. When the work record says exactly one of an item's
// owner and today's route answers each event (KARMAX_WORK_CLAIMS), a send made
// as an answer asks, right before the provider is called, whether it is still
// this speaker's to make. A send that is not an answer to an event (news, a
// reminder, the operator's own request) carries no Answering and is not held.

// Answering is what a send answers: the events (by the id the work record
// knows them by) and who is speaking, "owner" or "route". Turn tells one
// turn of a speaker from another: two turns of today's route on one event
// (the router's and a loop beside it) are two answers, and only the first
// may send. A turn sends as many messages as it needs.
type Answering struct {
	Events []string
	Who    string
	Turn   string
}

type answeringKey struct{}

// AnsweringFor marks ctx: sends under it answer events, as who.
func AnsweringFor(ctx context.Context, who string, events ...string) context.Context {
	if len(events) == 0 || who == "" {
		return ctx
	}
	return context.WithValue(ctx, answeringKey{}, Answering{Events: events, Who: who})
}

// AnsweringIn names the turn ctx's sends come from (Answering.Turn).
func AnsweringIn(ctx context.Context, turn string) context.Context {
	a, ok := AnsweringOf(ctx)
	if !ok || turn == "" {
		return ctx
	}
	a.Turn = turn
	return context.WithValue(ctx, answeringKey{}, a)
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
