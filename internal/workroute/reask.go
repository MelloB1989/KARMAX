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
	if r.o.Decide == nil || r.o.Words == nil || !r.gate.open() {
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
		return true, r.revise(row, Decision{How: work.Started, Reason: ReasonNoAnswer})
	}
	own, ok, err := r.untouched(ctx, row.EventID)
	if err != nil {
		return false, err
	}
	ev, known := r.o.Words(ctx, row.BusID)
	if !ok || !known {
		return true, r.revise(row, d)
	}
	late, err := r.decide(ctx, own.Boundary, ev, nil, own.ID)
	if err != nil {
		return false, err
	}
	if late.Reason == ReasonNoAnswer || late.Reason == ReasonLimit {
		return false, nil // still waiting
	}
	if late.Chosen != "" {
		_, err := r.svc.Join(ctx, own.ID, late.Chosen, router)
		switch {
		case err == nil:
		case errors.Is(err, work.ErrBoundary), errors.Is(err, work.ErrNotSame), errors.Is(err, work.ErrState), errors.Is(err, work.ErrNotFound):
			late.Links = append([]work.Related{{Item: late.Chosen, P: late.P}}, late.Links...)
			late.Chosen, late.How, late.Reason = "", work.Started, ReasonRefused
		default:
			return false, err
		}
	}
	if l, ok := r.svc.(Linker); ok && len(late.Links) > 0 {
		if err := l.Relate(ctx, first(late.Chosen, own.ID), late.Links, row.EventID); err != nil {
			return false, err
		}
	}
	r.log.Info("work: routed late", zap.String("event", row.EventID), zap.String("item", first(late.Chosen, own.ID)),
		zap.String("how", string(late.How)), zap.Float64("p", late.P), zap.Int("links", len(late.Links)))
	return true, r.revise(row, late)
}

func (r *Router) revise(row store.WorkDecisionRow, d Decision) error {
	doc, err := json.Marshal(d)
	if err != nil {
		return err
	}
	row.Doc = string(doc)
	return r.st.WorkTx(func(t *store.WorkTx) error {
		return t.ReviseDecision(row, store.WorkRouteRow{Chosen: d.Chosen, P: d.P, How: string(d.How), Model: d.Model})
	})
}

// untouched is the event's item when the event is still all there is to it:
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
	if err != nil || !found || len(notes) > 0 {
		return work.Item{}, false, err
	}
	it, err := r.svc.Get(ctx, row.ItemID)
	if errors.Is(err, work.ErrNotFound) {
		return it, false, nil
	}
	ok := it.Status == work.Open && it.Epoch == 0 && it.Owner.Kind == "" && it.Count == 1 && it.JoinedInto == "" &&
		it.NextStep+it.WaitingFor+it.Summary+it.Outcome == "" && len(it.Helpers)+len(it.Watching)+len(it.NotSame) == 0
	return it, ok, err
}

// Run asks again at its pace until ctx ends.
func (r *Router) Run(ctx context.Context) {
	t := time.NewTicker(ReaskEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := r.Reask(ctx); err != nil && ctx.Err() == nil {
				r.log.Warn("work: could not ask again about a missed event", zap.Error(err))
			}
		}
	}
}
