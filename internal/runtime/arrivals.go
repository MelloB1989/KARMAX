package runtime

import (
	"slices"
	"sync"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
)

// Messages are announced to their agent's lanes when they are recorded, not
// when the router reaches them. With one actor (workone.go) the router places
// each event before it takes the next, and placing may take seconds: without
// this a chat's turn would not know of the messages queued behind it, and
// each of them would get a turn and an answer of its own.

// arrivals holds what announced each event that the router has not reached.
type arrivals struct {
	mu      sync.Mutex
	decided map[string]func()
}

// announce is told of each recorded event (bus.Log.OnPublish). Only people's
// messages: what an agent publishes itself may be published under its lanes'
// lock.
func (rt *KarmaxRuntime) announce(evt bus.Event) {
	if evt.AgentID == "" || evt.Kind != bus.EventCommsMessage || !slices.Contains(rt.routedKinds, evt.Kind) || !rt.oneActor() {
		return
	}
	a, ok := rt.agents.Get(evt.AgentID)
	if !ok {
		return
	}
	decided := a.Coming(evt)
	rt.arrivals.mu.Lock()
	if rt.arrivals.decided == nil {
		rt.arrivals.decided = map[string]func(){}
	}
	if rt.arrivals.decided[evt.ID] != nil {
		rt.arrivals.mu.Unlock()
		decided() // published twice: the first one stands
		return
	}
	rt.arrivals.decided[evt.ID] = decided
	rt.arrivals.mu.Unlock()
}

// arrived is what says that who acts on an event is decided: the announcement
// made when it was recorded, or one made now.
func (rt *KarmaxRuntime) arrived(a *agent.Agent, evt bus.Event) (decided func()) {
	if d := rt.takeArrival(evt.ID); d != nil {
		return d
	}
	return a.Coming(evt)
}

// letGo ends the announcement of an event the router is done with, if no turn
// took it over.
func (rt *KarmaxRuntime) letGo(id string) {
	if d := rt.takeArrival(id); d != nil {
		d()
	}
}

func (rt *KarmaxRuntime) takeArrival(id string) func() {
	rt.arrivals.mu.Lock()
	defer rt.arrivals.mu.Unlock()
	d := rt.arrivals.decided[id]
	delete(rt.arrivals.decided, id)
	return d
}
