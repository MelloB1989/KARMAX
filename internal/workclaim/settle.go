package workclaim

import (
	"context"
	"errors"
	"slices"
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
	var redo, tell bool
	r, _, err := d.change(event, func(r *ActorRow, found bool) bool {
		if !found || !r.Sending || r.Spoke != who || r.Turn != turn {
			return false
		}
		switch o {
		case comms.Sent:
			r.Sending = false
		case comms.Unknown:
			r.Sending, r.Unknown = false, true
			tell = !r.Told
		default:
			redo = d.free(r, "its answer could not be sent")
		}
		return true
	})
	switch {
	case err != nil:
		return err
	case redo:
		return d.answerAgain(ctx, event, r)
	case tell:
		return d.tellUnknown(ctx, event, r)
	}
	return nil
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
	r.Redo = r.Fails <= failsBeforePage
	r.Page = !r.Redo // too often: the operator is told instead, until that goes
	return true
}

// CutShort is told that an owner's turn ended before it finished: what it had
// said was on the way to an answer, so the event is today's route's to answer.
// An error: its last word is not settled yet, ask again. One that may or may
// not have gone (Unknown) stays as it is, never answered again blindly.
func (d *Desk) CutShort(ctx context.Context, event string, turns []string) error {
	var redo, wait bool
	r, _, err := d.change(event, func(r *ActorRow, found bool) bool {
		if !found || r.Spoke != WhoOwner || r.Unknown || !slices.Contains(turns, r.Turn) {
			return false
		}
		if wait = r.Sending; wait {
			return false
		}
		redo = d.free(r, "it was cut off after a first word, before it answered")
		return true
	})
	switch {
	case err != nil:
		return err
	case wait:
		return errors.New("work: the owner's last word is still being sent")
	case redo:
		return d.answerAgain(ctx, event, r)
	}
	return nil
}

// answerAgain has today's route answer an event whose answer failed, or
// pages the operator when it has failed too often. A page that fails is made
// again at the next sweep (Page stays set until one goes).
func (d *Desk) answerAgain(ctx context.Context, event string, r ActorRow) error {
	if !r.Page {
		return d.routeActs(ctx, r, event)
	}
	if r.Unknown && !r.Told {
		return d.tellUnknown(ctx, event, r)
	}
	if err := d.o.Hands.Page(ctx, "An answer could not be sent", "Every try to answer "+event+" failed ("+r.Why+"). Nobody else will try."); err != nil {
		return err
	}
	_, _, err := d.change(event, func(x *ActorRow, found bool) bool {
		if !found || !x.Page {
			return false
		}
		x.Page = false
		return true
	})
	return err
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
			tell = !x.Told
		}
		return true
	})
	switch {
	case err != nil:
		return err
	case redo:
		return d.answerAgain(ctx, key, after)
	case tell:
		return d.tellUnknown(ctx, key, after)
	}
	return nil
}

// tellUnknown tells the operator, once, of an answer that may or may not have
// reached the person: nobody sends it again. A page that fails is made again
// at the next sweep (Page).
func (d *Desk) tellUnknown(ctx context.Context, key string, r ActorRow) error {
	d.log.Warn("work: an answer may or may not have reached the person", zap.String("event", key))
	err := d.o.Hands.Page(ctx, "An answer may not have reached the person", "KARMAX cannot tell whether its answer to "+key+
		" went: "+r.Said+". Nobody will send it again.")
	_, _, cerr := d.change(key, func(x *ActorRow, found bool) bool {
		if !found {
			return false
		}
		x.Told, x.Page = err == nil, err != nil
		return true
	})
	return errors.Join(err, cerr)
}

// clamp: a stored time in the future (the clock was set back) counts as now.
// The row's times move back with it, its due time by as much, so that no wait
// grows by what the clock lost.
func (d *Desk) clamp(key string, r *ActorRow, now time.Time) error {
	n := now.Unix()
	if r.At <= n && r.Given <= n && r.SpokeAt <= n {
		return nil
	}
	after, _, err := d.change(key, func(x *ActorRow, found bool) bool {
		if !found {
			return false
		}
		shift := max(x.At, x.Given) - n
		if shift > 0 {
			x.Due -= shift
			if x.At > n {
				x.At -= shift
			}
			if x.Given > n {
				x.Given -= shift
			}
		}
		if x.SpokeAt > n {
			x.SpokeAt = n
		}
		return true
	})
	if err == nil {
		*r = after
	}
	return err
}

// TakeAgain reports, once per giving back, that the event's turn may open
// again: today's route is to answer it anew, as its answer failed and nobody
// has spoken for it since.
func (d *Desk) TakeAgain(event string) bool {
	if d == nil {
		return false
	}
	ok := false
	_, _, err := d.change(event, func(r *ActorRow, found bool) bool {
		if !found || r.Who != WhoRoute || r.Fails == 0 || r.Spoke != "" || r.Page || r.Lapsed || r.Again >= r.Fails {
			return false
		}
		r.Again, ok = r.Fails, true
		return true
	})
	return err == nil && ok
}
