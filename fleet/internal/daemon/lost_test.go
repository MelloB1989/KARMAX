package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// A message that no relay's model copies has an end: you are alerted once, its sender is told, and what is behind it goes on.
func TestALostMessageEndsAndItsSenderIsTold(t *testing.T) {
	t.Parallel()
	for _, hooked := range []bool{true, false} {
		f, boxes, out := newFleet(t)
		f.cfg.Notifications.AgentQuestions = "people"
		m := miscopying(f, "odd words", hooked)
		ctx := context.Background()
		// At once: the send says it.
		if err := f.send(ctx, "agent-03", "karmax", "odd words now", "", t0); !errors.Is(err, agent.ErrOtherWords) {
			t.Errorf("hooked %v: the send says %v", hooked, err)
		}
		if len(out.alerts) != 1 || !strings.Contains(out.alerts[0], "agent-03 to karmax") {
			t.Errorf("hooked %v: alerts %q", hooked, out.alerts)
		}
		if n := len(relaysTo(boxes["agent-03"])); n != 0 {
			t.Errorf("hooked %v: told twice", hooked)
		}
		// Held first, and queued by an agent while fleetd was away.
		m.set(similar)
		_ = f.send(ctx, "agent-03", "karmax", "odd words held", "", t0)
		_ = f.send(ctx, "agent-03", "karmax", "behind it", "", t0.Add(time.Second))
		m.set("karmax")
		at := t0
		for i := range 6 {
			if i == 3 {
				boxes["agent-03"].obs.Outbox = []reconcile.Outboxed{{File: "1-1.json", From: "agent-03", To: "karmax", Text: "odd words queued", At: at}}
			}
			at = at.Add(10 * time.Minute)
			f.Tick(ctx, at)
			if slices.Contains(boxes["agent-03"].snapshotCalls(), "ackoutbox 1-1.json") {
				boxes["agent-03"].obs.Outbox = nil
			}
		}
		if got := m.machine.landed("behind it"); len(got) != 1 {
			t.Errorf("hooked %v: what was behind it arrived %d times", hooked, len(got))
		}
		if len(out.alerts) != 3 {
			t.Errorf("hooked %v: alerts %q", hooked, out.alerts)
		}
		told := 0
		for _, text := range relaysTo(boxes["agent-03"]) {
			if strings.Contains(text, "[fleetd] Your message to karmax could not be delivered") {
				told++
			}
		}
		if told != 2 {
			t.Errorf("hooked %v: its sender was told %d times, want 2: %q", hooked, told, relaysTo(boxes["agent-03"]))
		}
		if p, err := f.db.Pending("karmax", time.Time{}); err != nil || len(p) != 0 {
			t.Errorf("hooked %v: still pending: %v %v", hooked, p, err)
		}
	}
}
