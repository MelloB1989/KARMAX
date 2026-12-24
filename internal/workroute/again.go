package workroute

import (
	"context"
	"regexp"
	"strings"
	"unicode"

	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

const (
	askAgain = "finished_item is a piece of work that is finished. new_event just arrived about it. " +
		"Does new_event need the work taken up again: does it say that it is not solved, that it is wrong or incomplete, or ask for something more to be done or answered?" + askQuoted
	askAgainYes = "It reports that the matter is not settled, or asks for something."
	askAgainNo  = "It thanks, confirms, reacts, only passes on an address, or is news that needs nothing done, or it cannot be told."
	againID     = "again"
)

type againState struct {
	NewEvent stateMessage `json:"new_event"`
	Finished stateItem    `json:"finished_item"`
}

// again is asked of what people write about finished work. Such an event goes
// on the item and leaves it finished, with its outcome; the item opens only if
// the model says that the message needs it to. Without an answer it stays
// finished, and Reask asks later. News from a system reopens as the record
// says: an alarm that fires again needs no reading.
func (r *Router) again(ctx context.Context, ev Event, d *Decision, p *work.Placed, limit int64) error {
	if !ev.Quiet || p.Item.ID == "" || p.Created || p.Item.Status.Live() || ev.Outcome != "" || !says(ev.Text) {
		return nil
	}
	mask := func(s string) string { return safety.MaskForSending(r.o.Filter(s)) }
	st := againState{NewEvent: stateMessage{Where: mask(ev.Where), From: mask(ev.From), Says: short(mask(ev.Text), 1200)},
		Finished: stateItem{ID: option(0), Title: mask(p.Item.Title), Kind: string(p.Item.Kind), Note: "finished as: " + short(mask(p.Item.Outcome), 280)}}
	got, reason := r.consultAgain(ctx, st, limit)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	d.Reason = reason
	if reason != "" {
		return nil
	}
	d.Asked++
	d.Again, d.Model = got.p[0], got.model
	if d.Again < r.o.Policy.Reopen {
		return nil
	}
	// What reopens it is an entry of its own: the event is on the item already.
	next := work.Event{ID: fitID(ev.ID + "/again"), Arrival: ev.Arrival, Kind: ev.Kind, Title: ev.Title, What: "taken up again",
		Audience: ev.Audience, At: ev.At}
	opened, err := r.svc.AttachTo(ctx, next, p.Item.ID, d.Again)
	if err != nil {
		return err
	}
	p.Item, p.Reopened = opened.Item, true
	return nil
}

func (r *Router) consultAgain(ctx context.Context, st againState, limit int64) (answer, string) {
	qs := loopkit.Questions{againID: loopkit.Noul(askAgain).When(askAgainYes, askAgainNo)}
	return r.consulted(ctx, limit, func(ctx context.Context) (answer, error) {
		return r.asked(ctx, st, qs, "", againID)
	})
}

// personal reports an event that is what a person wrote.
func (e Event) personal() bool { return !e.Object || e.comment }

var addresses = regexp.MustCompile(`(?i)\b(?:https?://|www\.)\S+|@[\w.-]+`)

// says reports a text with words of its own: not only an emoji, an address, a
// name called or a quote of somebody else.
func says(text string) bool {
	if text = flat(text); quotes(text) {
		if own := ownWords(text); len(own) > 0 {
			text = own[len(own)-1]
		}
	}
	return strings.ContainsFunc(addresses.ReplaceAllString(text, " "), func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}
