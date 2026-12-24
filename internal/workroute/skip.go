package workroute

import (
	"context"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// Skip is why FromBus gives no event to route, "" when it gives one.
type Skip string

const (
	// Own: the daemon talking to itself. It is not counted.
	Own           Skip = "own"
	SkipBacklog   Skip = "it happened before KARMAX was watching"
	SkipNoChat    Skip = "the message names no conversation"
	SkipNotJSON   Skip = "a webhook whose body is not a JSON object"
	SkipNoSubject Skip = "a webhook that names no task, ticket, issue, incident or pull request"
	SkipNoRef     Skip = "a tracker event without a source or a reference"
)

// Skipped keeps why an event has no item, so that the gap can be counted.
func (r *Router) Skipped(_ context.Context, busID string, at time.Time, why Skip) error {
	if why == Own || why == "" {
		return nil
	}
	_, err := r.save(store.WorkDecisionRow{EventID: fitID(busID), BusID: busID, At: at.Unix(), Placed: r.o.Now().UnixMilli(), Applied: 1},
		Decision{How: NotRouted, Reason: string(why)}, false)
	return err
}

// Count is how many events were decided one way, and why.
type Count struct {
	How    string `json:"how"`
	Reason string `json:"reason,omitempty"`
	N      int    `json:"n"`
}

// Counts are the outcomes of the events since a moment.
func Counts(st *store.Store, since time.Time) ([]Count, error) {
	out := []Count{}
	err := st.WorkRead(func(t *store.WorkTx) error {
		rows, err := t.DecisionCounts(since.Unix())
		for _, c := range rows {
			out = append(out, Count{How: c.How, Reason: c.Reason, N: c.N})
		}
		return err
	})
	return out, err
}
