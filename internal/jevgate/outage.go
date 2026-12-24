package jevgate

import (
	"context"
	"encoding/json"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// What an outage says of itself. It is read by a person, so it is not the
// provider's raw answer.
const (
	NoCredits = "the account has no credits left"
	BadKey    = "the key is not accepted"
	NoAnswers = "it has not answered for an hour"
)

// silentFor is how long the model may go without answering before a person is
// told. A refused account is told at once: waiting does not mend it.
const silentFor = time.Hour

// Outage is a time without the model. Until is zero while it lasts.
type Outage struct {
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until,omitzero"`
	Reason string    `json:"reason"`
}

// record is an outage as stored, with whether its start was told.
type record struct {
	Outage
	Told bool
}

const (
	outageGroup = "jevgate"
	outageKey   = "outage"
)

func (g *Gate) stored() (o record, err error) {
	if g.st == nil {
		return o, nil
	}
	v, found, err := g.st.KVGet(outageGroup, outageKey)
	if err == nil && found {
		err = json.Unmarshal([]byte(v), &o)
	}
	return o, err
}

// keep stores the outage, or that there is none.
func (g *Gate) keep(o record) error {
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	return g.tx(func(t *store.WorkTx) error {
		if _, _, err := t.KVGet(outageGroup, outageKey); err != nil {
			return err
		}
		if o.Since.IsZero() {
			return t.KVDelete(outageGroup, outageKey)
		}
		return t.KVSet(outageGroup, outageKey, string(b), 0)
	})
}

// changed notes that an outage began (reason) or ended (""), and tells.
func (g *Gate) changed(ctx context.Context, reason string, since time.Time) {
	if g.st == nil {
		return
	}
	g.outage.Lock()
	defer g.outage.Unlock()
	o, err := g.stored()
	if err == nil {
		switch {
		case reason == "" && !o.Told:
			o = record{} // nobody heard of it, so nobody waits to hear that it is over
		case reason == "":
			o.Until = g.o.Now()
		case o.Reason == reason:
			o.Until = time.Time{} // back before its end was told
		default:
			o = record{Outage: Outage{Since: since, Reason: reason}}
		}
		if err = g.keep(o); err == nil {
			err = g.tell(ctx)
		}
	}
	if err != nil {
		g.o.Log.Warn("an outage of the decision model could not be told yet", zap.Error(err))
	}
}

// Notify tells of an outage what could not be told before, or is due by now.
func (g *Gate) Notify(ctx context.Context) error {
	g.outage.Lock()
	defer g.outage.Unlock()
	return g.tell(ctx)
}

func (g *Gate) tell(ctx context.Context) error {
	o, err := g.stored()
	switch {
	case err != nil || o.Since.IsZero() || o.Told && o.Until.IsZero():
		return err
	case !o.Told && o.Reason == NoAnswers && g.o.Now().Sub(o.Since) < silentFor:
		return nil
	}
	if g.o.Tell != nil {
		if err := g.o.Tell(ctx, o.Outage); err != nil {
			return err
		}
	}
	if !o.Until.IsZero() {
		return g.keep(record{})
	}
	o.Told = true
	return g.keep(o)
}

// Run tells what is due until ctx ends.
func (g *Gate) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := g.Notify(ctx); err != nil && ctx.Err() == nil {
				g.o.Log.Debug("an outage of the decision model is still to be told", zap.Error(err))
			}
		}
	}
}
