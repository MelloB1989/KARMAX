// Package clock fires durable timers into the event log, so "wait three days,
// then continue" survives a restart instead of dying with the process.
package clock

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// resolution bounds lateness. Timers here measure hours, so seconds cost
// nothing and a tight tick would wake the disk for no one.
const resolution = 10 * time.Second

// batch caps one sweep, so a backlog is worked through rather than burst.
const batch = 64

type Clock struct {
	// Hold reports a timer that stays armed and does not fire. Set before Start.
	Hold func(store.Timer) bool

	store     *store.Store
	bus       *bus.Log
	workspace string
	log       *zap.Logger
	tick      time.Duration
}

func New(s *store.Store, b *bus.Log, workspace string, log *zap.Logger) *Clock {
	if workspace == "" {
		workspace = store.DefaultWorkspace
	}
	return &Clock{store: s, bus: b, workspace: workspace, log: log, tick: resolution}
}

// Arm schedules a timer. Re-arming the same id moves its deadline.
func (c *Clock) Arm(t store.Timer) error {
	if t.Workspace == "" {
		t.Workspace = c.workspace
	}
	if t.Kind == "" {
		t.Kind = string(bus.EventTimerFired)
	}
	if t.FireAt.IsZero() {
		return fmt.Errorf("clock: timer %q has no deadline", t.ID)
	}
	return c.store.SetTimer(t)
}

// After is Arm with the deadline expressed as a delay.
func (c *Clock) After(t store.Timer, d time.Duration) error {
	t.FireAt = time.Now().Add(d)
	return c.Arm(t)
}

// Cancel disarms a timer.
func (c *Clock) Cancel(id string) error { return c.store.CancelTimer(id) }

// Pending lists armed timers, earliest first.
func (c *Clock) Pending(limit int) ([]store.Timer, error) {
	return c.store.PendingTimers(c.workspace, limit)
}

func (c *Clock) Start(ctx context.Context) {
	go func() {
		c.sweep() // immediately: timers due during downtime matter most
		t := time.NewTicker(c.tick)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				c.sweep()
			}
		}
	}()
}

// due are the due timers that are not held. What is held must not fill up the
// batch, or nothing behind it would ever fire.
func (c *Clock) due() ([]store.Timer, error) {
	for limit := batch; ; limit *= 2 {
		all, err := c.store.DueTimers(c.workspace, time.Now(), limit)
		if err != nil || c.Hold == nil {
			return all, err
		}
		free := slices.DeleteFunc(slices.Clone(all), c.Hold)
		if len(free) > 0 || len(all) < limit {
			return free, nil
		}
	}
}

func (c *Clock) sweep() {
	due, err := c.due()
	if err != nil {
		c.log.Warn("could not read due timers", zap.Error(err))
		return
	}
	for _, t := range due {
		if err := c.bus.Publish(EventFor(t)); err != nil {
			// Left armed: the next sweep retries rather than losing it.
			c.log.Error("timer could not be published; it stays armed",
				zap.String("timer", t.ID), zap.Error(err))
			continue
		}
		if _, err := c.store.MarkTimerFired(t.ID, time.Now()); err != nil {
			c.log.Warn("could not mark a timer fired", zap.String("timer", t.ID), zap.Error(err))
		}
	}
}

// EventFor builds the event a timer publishes. The id is derived, not random,
// so a republish after a crash appends once — exactly-once firing.
func EventFor(t store.Timer) bus.Event {
	payload := map[string]any{}
	for k, v := range t.Payload {
		payload[k] = v
	}
	payload["timer_id"] = t.ID
	payload["fire_at"] = t.FireAt.Format(time.RFC3339)
	if t.Loop != "" {
		payload["loop"] = t.Loop
	}
	return bus.Event{
		ID:        fmt.Sprintf("timer:%s:%d", t.ID, t.FireAt.Unix()),
		Kind:      bus.EventKind(t.Kind),
		AgentID:   t.AgentID,
		Timestamp: time.Now(),
		Payload:   payload,
	}.By(bus.CauseSetter)
}
