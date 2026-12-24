package workclaim

import (
	"context"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
)

// Uptake is what an owner is doing with a question it was given, as its own
// state says (Options.Uptake). The desk tells "has not begun" from "is
// working on it": only an owner that has begun and still shows life has the
// whole AnswerWait; one that has not begun within BeginWait, or whose state
// says it cannot (ended, or no room), loses the question to today's route.
type Uptake int

const (
	// NotKnown: the owner's state cannot be read; it is taken as not begun.
	NotKnown Uptake = iota
	// NotBegun: given, or still to be given, and not taken up.
	NotBegun
	// Working: taken up, and the owner still runs.
	Working
	// Gone: the owner has ended and will not answer.
	Gone
	// Full: the owner has no room to take it up now.
	Full
)

// beginWait is how long an owner has to take a question up; false when there
// is no such wait (Options.BeginWait below zero, or no Options.Uptake to
// tell it by).
func (d *Desk) beginWait() (time.Duration, bool) {
	switch {
	case d.o.BeginWait < 0 || d.o.Uptake == nil:
		return 0, false
	case d.o.BeginWait == 0:
		return beginWait, true
	}
	return d.o.BeginWait, true
}

func (d *Desk) uptake(ctx context.Context, it work.Item, delivery string, given int64) Uptake {
	if d.o.Uptake == nil {
		return NotKnown
	}
	var at time.Time
	if given > 0 {
		at = time.Unix(given, 0)
	}
	return d.o.Uptake(ctx, it, delivery, at)
}

// cannotBegin: the item's owner is known, from its state, to be unable to
// take anything up now.
func (d *Desk) cannotBegin(ctx context.Context, it work.Item) bool {
	if _, on := d.beginWait(); !on || it.Owner.Kind == work.Operator {
		return false
	}
	u := d.uptake(ctx, it, "", 0)
	return u == Gone || u == Full
}

// begins: the begin wait applies to the row (a question an owner, not the
// operator, has and has not answered), and when it started.
func (d *Desk) begins(r ActorRow) (start int64, ok bool) {
	if _, on := d.beginWait(); !on || r.Who != WhoOwner || !r.Ask || r.Spoke != "" || r.Held || r.Lapsed {
		return 0, false
	}
	start = r.At
	if r.Given > 0 {
		start = r.Given
	}
	return start, start > 0 // a row from before At was kept has only its Due
}

// notTaken says why an owner whose promise still holds by the clock loses a
// question now; "" when it keeps it. An owner seen working is marked Begun.
func (d *Desk) notTaken(ctx context.Context, key string, r *ActorRow, now time.Time) (string, error) {
	start, ok := d.begins(*r)
	if !ok {
		return "", nil
	}
	it, err := d.item(ctx, r.Item)
	if err != nil {
		return "", err
	}
	switch d.uptake(ctx, it, r.Sent, r.Given) {
	case Gone:
		return r.Owner + " has ended without answering", nil
	case Full:
		return r.Owner + " has no room to take it up", nil
	case Working:
		if !r.Begun {
			after, _, err := d.change(key, func(x *ActorRow, found bool) bool {
				if !found || x.Begun || x.Who != WhoOwner {
					return false
				}
				x.Begun = true
				return true
			})
			if err != nil {
				return "", err
			}
			*r = after
		}
		return "", nil
	}
	if r.Begun {
		return r.Owner + " stopped without answering", nil
	}
	wait, _ := d.beginWait()
	if now.Unix() >= start+int64(wait/time.Second) {
		return r.Owner + " did not take it up within " + wait.String(), nil
	}
	return "", nil
}

// deadline is when the sweep must look at a row again; zero for never.
func (d *Desk) deadline(r ActorRow) int64 {
	if r.Who != WhoOwner || r.Lapsed || r.Spoke != "" || !r.Ask && (r.Took || r.Held) {
		return 0 // nothing more to wait for: answered, or news taken up
	}
	at := r.Due
	if start, ok := d.begins(r); ok && !r.Begun {
		wait, _ := d.beginWait()
		at = min(at, start+int64(wait/time.Second))
	}
	return at
}

// soon tells the sweep that a promise needs it at t (unix seconds).
func (d *Desk) soon(t int64) {
	if t <= 0 {
		return
	}
	for {
		was := d.next.Load()
		if was != 0 && was <= t {
			return
		}
		if d.next.CompareAndSwap(was, t) {
			select {
			case d.wake <- struct{}{}:
			default:
			}
			return
		}
	}
}

// Next is the earliest a promise this desk knows of needs the sweep (Tick);
// zero when none. Another process's promises are found at its own sweep,
// or at this one's next beat.
func (d *Desk) Next() time.Time {
	if d == nil {
		return time.Time{}
	}
	if t := d.next.Load(); t > 0 {
		return time.Unix(t, 0)
	}
	return time.Time{}
}

// Woken is told when Next comes sooner than it was.
func (d *Desk) Woken() <-chan struct{} {
	if d == nil {
		return nil
	}
	return d.wake
}
