package runtime

import (
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"go.uber.org/zap"
)

// arrivalsRuntime is a runtime whose router asks who acts, with one agent.
func arrivalsRuntime(t *testing.T, mode, claims string) *KarmaxRuntime {
	t.Helper()
	t.Setenv("KARMAX_COALESCE", "2s")
	c := newClaims(t, mode, claims)
	rt := c.rt
	rt.agents = agent.NewRegistry(rt.bus, rt.store, zap.NewNop())
	mem := memory.NewManager("a", "a", filepath.Join(t.TempDir(), "memory"), rt.store, zap.NewNop())
	if _, err := rt.agents.Register(agent.AgentDef{ID: "a"}, mem, nil, nil); err != nil {
		t.Fatal(err)
	}
	rt.routedKinds = []bus.EventKind{bus.EventCommsMessage}
	rt.bus.OnPublish(rt.announce)
	return rt
}

func (rt *KarmaxRuntime) announced() int {
	rt.arrivals.mu.Lock()
	defer rt.arrivals.mu.Unlock()
	return len(rt.arrivals.decided)
}

// Three messages that came within a second are each announced to their agent
// as they are recorded, not as the router, placing one after the other, gets
// to them; each announcement ends once the router is done with its event.
func TestQuickMessagesAreAnnouncedWhenTheyCome(t *testing.T) {
	rt := arrivalsRuntime(t, "on", "1")
	var evs []bus.Event
	for _, text := range []string{"one", "two", "three"} {
		e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op", "karmax_channel_id": "wa", "channel_type": "whatsapp", "content": text})
		if err := rt.bus.Publish(e); err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	if n := rt.announced(); n != 3 {
		t.Fatalf("%d announced before the router", n)
	}
	// Published again, as a retried append might: still one.
	if err := rt.bus.Publish(evs[0]); err != nil {
		t.Fatal(err)
	}
	if n := rt.announced(); n != 3 {
		t.Fatalf("%d announced", n)
	}
	a, _ := rt.agents.Get("a")
	decided := rt.arrived(a, evs[0])
	decided()
	rt.letGo(evs[0].ID) // the router's own end: nothing more
	for _, e := range evs[1:] {
		rt.letGo(e.ID) // dropped before a turn
	}
	if n := rt.announced(); n != 0 {
		t.Fatalf("%d still announced", n)
	}
}

// Without one actor, and for what is not a person's message, nothing is
// announced early: as before.
func TestNothingIsAnnouncedEarlyWithoutOneActor(t *testing.T) {
	for _, mode := range []string{"", "shadow"} {
		rt := arrivalsRuntime(t, mode, "1")
		e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op", "content": "hi"})
		if err := rt.bus.Publish(e); err != nil {
			t.Fatal(err)
		}
		if n := rt.announced(); n != 0 {
			t.Fatalf("KARMAX_WORK=%q: %d announced", mode, n)
		}
	}
	rt := arrivalsRuntime(t, "on", "1")
	if err := rt.bus.Publish(bus.NewEvent(bus.EventAgentMessage, "a", map[string]any{"content": "mine"})); err != nil {
		t.Fatal(err)
	}
	if n := rt.announced(); n != 0 {
		t.Fatalf("an agent's own event: %d announced", n)
	}
}
