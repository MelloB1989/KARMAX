package comms

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"
)

// SendLog remembers what KARMAX itself wrote through people's own accounts. A
// provider shows such a message as the person's; this is how one is told from
// what the person typed. A send is written down before it is made, so that
// nobody can read the message before its record is there.
type SendLog interface {
	SendStarts(service, account, producer, text string, at time.Time) (id string, err error)
	// SendEnds names the message a send became; sent false is one that surely
	// did not go out.
	SendEnds(id, message string, sent bool) error
}

type sendLogBox struct{ SendLog }

var sendLog atomic.Pointer[sendLogBox]

// KeepSends writes every guarded send (Guarded) down in l from now on.
func KeepSends(l SendLog) { sendLog.Store(&sendLogBox{l}) }

type sentNameKey struct{}

// SentMessage names the message the guarded send under ctx became.
func SentMessage(ctx context.Context, id string) {
	if name, _ := ctx.Value(sentNameKey{}).(*string); name != nil {
		*name = id
	}
}

// writtenDown is send with its record around it; without a log it is send.
func writtenDown(o Outgoing, send func(ctx context.Context) error) func(ctx context.Context) error {
	l := sendLog.Load()
	if l == nil {
		return send
	}
	return func(ctx context.Context) error {
		id, err := l.SendStarts(o.Service, o.Account, o.Producer, o.Text, time.Now())
		if err != nil {
			return NotSent(fmt.Errorf("the send could not be written down: %w", err))
		}
		name := new(string)
		err = send(context.WithValue(ctx, sentNameKey{}, name))
		// Left without its name on a failure here, the record still says what
		// was written and when.
		_ = l.SendEnds(id, *name, !DidNotSend(err))
		return err
	}
}
