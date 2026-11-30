package runtime

import (
	"context"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/store"
)

// storeWhereabouts is the phone-location store as an agent reads it: the
// latest point any paired phone reported.
type storeWhereabouts struct{ s *store.Store }

func (w storeWhereabouts) LatestLocation(ctx context.Context) (agent.Location, bool, error) {
	l, ok, err := w.s.LatestLocation(ctx)
	if err != nil || !ok {
		return agent.Location{}, false, err
	}
	return agent.Location{Lat: l.Lat, Lon: l.Lon, AccuracyM: l.AccuracyM, Label: l.Label, At: l.At, Device: l.Device}, true, nil
}

// whereabouts is where the operator's phone says it is, or nil on an
// instance with no store to ask.
func whereabouts(s *store.Store) agent.LocationSource {
	if s == nil {
		return nil
	}
	return storeWhereabouts{s}
}
