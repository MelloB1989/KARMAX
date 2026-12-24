package workclaim

import (
	"context"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"go.uber.org/zap"
)

// An answer is reserved at the door (Speak), sent, then settled here.

const (
	// diedAfter: a reservation not settled by then was made by a process
	// that died half way; the sweep looks it up in the once-only ledger.
	diedAfter = 2 * time.Minute
	// ledgerKept: past it the ledger no longer has a sent answer, so not
	// finding it says nothing.
	ledgerKept = 6 * time.Hour
	// failsBeforePage: today's route's own answer failed this often; the
	// operator is paged instead of trying again.
	failsBeforePage = 3
)

// settled is what became of the answer speaker (who, turn) let out on event.
func (d *Desk) settled(ctx context.Context, event, who, turn string, o comms.Outcome) error {
	var redo bool
	r, _, err := d.change(event, func(r *ActorRow, found bool) bool {
		if !found || !r.Sending || r.Spoke != who || r.Turn != turn {
			return false
		}
		switch o {
		case comms.Sent:
			r.Sending = false
		case comms.Unknown:
			r.Sending, r.Unknown = false, true
		default:
			redo = d.free(r, "its answer could not be sent")
		}
		return true
	})
	if err != nil || !redo {
		return err
	}
	return d.answerAgain(ctx, event, r)
}

// free undoes a failed answer: the event is today's route's to answer again,
// unless that failed too often. Reports that today's route must act.
func (d *Desk) free(r *ActorRow, why string) bool {
	was := r.Spoke
	r.Spoke, r.Turn, r.Said, r.Sending, r.Unknown, r.Ledger = "", "", "", false, false, ""
	r.Fails++
	if was == WhoOwner || r.Who == WhoOwner {
		r.Who, r.Why = WhoRoute, r.Owner+": "+why
	} else {
		r.Why = why
	}
	r.Redo = true
	return r.Fails <= failsBeforePage
}

// answerAgain has today's route answer an event whose answer failed, or
// pages the operator when it has failed too often.
func (d *Desk) answerAgain(ctx context.Context, event string, r ActorRow) error {
	if r.Fails > failsBeforePage {
		return d.o.Hands.Page(ctx, "An answer could not be sent", "Every try to answer "+event+" failed ("+r.Why+"). Nobody else will try.")
	}
	return d.routeActs(ctx, r, event)
}

// died looks up a reservation whose process died before it was settled, as
// the once-only ledger's sweep does (comms.LookAgain): sent is an answer; not
// at the provider frees the event again; while nothing can tell it waits,
// never sent twice blindly. With no ledger to look in it is unknown, and the
// operator is told once.
func (d *Desk) died(ctx context.Context, key string, r ActorRow, now time.Time) error {
	age := now.Unix() - r.SpokeAt
	if !r.Sending || age < int64(diedAfter/time.Second) {
		return nil
	}
	var outcome string
	switch sent, known := comms.LookAgain(ctx, r.Ledger); {
	case r.Ledger == "" || age >= int64(ledgerKept/time.Second):
		outcome = "unknown"
	case !known && age < int64(comms.WireLimit/time.Second):
		return nil // its run still runs, or nothing can tell yet: never twice blindly
	case !known:
		outcome = "unknown" // the ledger's sweep tells the operator
	case sent:
		outcome = "sent"
	default:
		outcome = "failed"
	}
	var redo, tell bool
	after, _, err := d.change(key, func(x *ActorRow, found bool) bool {
		if !found || !x.Sending || x.Spoke != r.Spoke || x.Turn != r.Turn || x.SpokeAt != r.SpokeAt {
			return false
		}
		switch outcome {
		case "sent":
			x.Sending = false
		case "failed":
			redo = d.free(x, "its answer did not reach the person")
		default:
			x.Sending, x.Unknown = false, true
			tell = r.Ledger == "" && !x.Told
			x.Told = x.Told || tell
		}
		return true
	})
	switch {
	case err != nil:
		return err
	case redo:
		return d.answerAgain(ctx, key, after)
	case tell:
		d.log.Warn("work: an answer may or may not have reached the person", zap.String("event", key))
		return d.o.Hands.Page(ctx, "An answer may not have reached the person", "KARMAX stopped while answering "+key+
			" and cannot tell whether that went: "+after.Said+". Nobody will send it again.")
	}
	return nil
}
