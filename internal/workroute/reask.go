package workroute

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// router is who a late join is recorded as.
var router = work.Actor{Kind: work.Orchestrator, Session: "work-routing", Reason: "the decision model answered late"}

// Reask puts the oldest event the model never answered about to it again, and
// joins the item that event started if nothing was done on it. It reports
// whether there was one. Call it at ReaskEvery's pace; while the model is down
// it costs one probe every few minutes.
//
// This is the only case where a decision is made twice: the first one was not
// a decision, only the lack of an answer.
func (r *Router) Reask(ctx context.Context) (bool, error) {
	if r.o.Decide == nil || r.o.Words == nil {
		return false, nil
	}
	var row store.WorkDecisionRow
	var found bool
	since := r.o.Now().Add(-r.o.Policy.Idle).Unix()
	err := r.st.WorkRead(func(t *store.WorkTx) (err error) {
		row, found, err = t.WaitingDecision(since)
		return err
	})
	if err != nil || !found {
		return false, err
	}
	defer r.lock(row.Boundary)()

	var d Decision
	if err := json.Unmarshal([]byte(row.Doc), &d); err != nil {
		return true, r.revise(row, Decision{How: Undecided, Reason: ReasonNoAnswer})
	}
	if d.Chosen != "" && d.Reason == ReasonNoAnswer {
		return r.reopenLate(ctx, row, d)
	}
	own, ok, err := r.untouched(ctx, row.EventID)
	if err != nil {
		return false, err
	}
	late := d
	if d.Reason == ReasonNoAnswer { // else it was answered, and stopped before it was carried out
		ev, known := r.readBack(ctx, row.BusID)
		if !ok || !known {
			return true, r.revise(row, d)
		}
		var kept bool
		if late, kept = r.answered(row.EventID); !kept {
			if late, err = r.decide(ctx, own.Boundary, ev, nil, own.ID); err != nil {
				return false, err
			}
		}
		if late.Reason == ReasonNoAnswer || late.Reason == ReasonLimit {
			return false, nil // still waiting
		}
		if err := r.keep(row, late); err != nil {
			r.keepAnswer(row.EventID, late)
			return false, err
		}
		r.dropAnswer(row.EventID)
	}
	switch {
	case !ok && own.ID == late.Chosen: // joined before the stop
	case !ok:
		return true, r.revise(row, Decision{How: Undecided, Reason: ReasonNoAnswer})
	case late.Chosen != "":
		if _, err := r.svc.Join(ctx, own.ID, late.Chosen, router); err != nil {
			if ctx.Err() != nil {
				return false, err
			}
			// Whatever the reason, the wait ends here: each new try would be
			// paid for, and would hold up the events behind it.
			r.log.Info("work: a late join was refused", zap.String("event", row.EventID), zap.String("item", late.Chosen), zap.Error(err))
			late.Links = append([]work.Related{{Item: late.Chosen, P: late.P}}, late.Links...)
			late.Chosen, late.How, late.Reason = "", work.Started, ReasonRefused
		}
	}
	if l, ok := r.svc.(Linker); ok && len(late.Links) > 0 {
		if err := l.Relate(ctx, first(late.Chosen, own.ID), late.Links, row.EventID); err != nil {
			r.log.Warn("work: could not add the links of a late decision", zap.String("event", row.EventID), zap.Error(err))
		}
	}
	r.log.Info("work: routed late", zap.String("event", row.EventID), zap.String("item", first(late.Chosen, own.ID)),
		zap.String("how", string(late.How)), zap.Float64("p", late.P), zap.Int("links", len(late.Links)))
	return true, r.revise(row, late)
}

// reopenLate asks again whether a message needs the finished work it is on. If
// the item is open by now, or gone, there is nothing left to ask.
func (r *Router) reopenLate(ctx context.Context, row store.WorkDecisionRow, d Decision) (bool, error) {
	d.Reason = ""
	it, err := r.svc.Get(ctx, d.Chosen)
	if err != nil && !errors.Is(err, work.ErrNotFound) {
		return false, err
	}
	ev, known := r.readBack(ctx, row.BusID)
	if err != nil || !known {
		return true, r.revise(row, d)
	}
	p := work.Placed{Item: it}
	if err := r.again(ctx, ev, &d, &p, CallsPerDay*reaskPercent/100); err != nil {
		return false, err
	}
	if d.Reason == ReasonNoAnswer || d.Reason == ReasonLimit {
		return false, nil // still waiting
	}
	return true, r.revise(row, d)
}

// keep stores the late answer before it is carried out, so that a crash does
// not pay for it twice.
func (r *Router) keep(row store.WorkDecisionRow, d Decision) error {
	doc, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return r.st.WorkTx(func(t *store.WorkTx) error { return t.KeepDecision(row.EventID, string(doc)) })
}

func (r *Router) revise(row store.WorkDecisionRow, d Decision) error {
	doc, err := json.Marshal(d)
	if err != nil {
		return err
	}
	row.How, row.Reason, row.Doc = string(d.How), d.Reason, string(doc)
	return r.st.WorkTx(func(t *store.WorkTx) error {
		return t.ReviseDecision(row, store.WorkRouteRow{Chosen: d.Chosen, P: d.P, How: string(d.How), Model: d.Model})
	})
}

// untouched is the event's item, and whether the event is still all there is to it:
// nobody claimed it, wrote on it or judged it, and nothing else joined.
func (r *Router) untouched(ctx context.Context, eventID string) (work.Item, bool, error) {
	var row store.WorkEventRow
	var found bool
	var notes []store.WorkNoteRow
	err := r.st.WorkRead(func(t *store.WorkTx) (err error) {
		if row, found, err = t.Event(eventID); err == nil && found {
			notes, err = t.NotesOf("", row.ItemID, "", r.o.Now().Unix(), 1)
		}
		return err
	})
	if err != nil || !found {
		return work.Item{}, false, err
	}
	it, err := r.svc.Get(ctx, row.ItemID)
	if errors.Is(err, work.ErrNotFound) {
		return it, false, nil
	}
	ok := len(notes) == 0 && it.Status == work.Open && it.Epoch == 0 && it.Owner.Kind == "" && it.Count == 1 && it.JoinedInto == "" &&
		it.NextStep+it.WaitingFor+it.Summary+it.Outcome == "" && len(it.Helpers)+len(it.Watching)+len(it.NotSame) == 0
	return it, ok, err
}

// Run asks again at its pace until ctx ends.
func (r *Router) Run(ctx context.Context) {
	t := time.NewTicker(ReaskEvery)
	defer t.Stop()
	hourly := time.NewTicker(time.Hour)
	defer hourly.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-hourly.C:
			if err := r.Purge(ctx); err != nil && ctx.Err() == nil {
				r.log.Warn("work: old decisions are still there", zap.Error(err))
			}
		case <-t.C:
			if _, err := r.Reask(ctx); err != nil && ctx.Err() == nil {
				r.log.Warn("work: could not ask again about a missed event", zap.Error(err))
			}
		}
	}
}

// keepUnrouted is how long an event without an item stays counted. One with an
// item is forgotten together with the item.
const keepUnrouted = 30 * 24 * time.Hour

// Purge forgets the decisions whose item the record no longer has.
func (r *Router) Purge(context.Context) error {
	return r.st.WorkTx(func(t *store.WorkTx) error {
		return t.PurgeDecisions(r.o.Now().Add(-keepUnrouted).Unix(), string(NotRouted))
	})
}
