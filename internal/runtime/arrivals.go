package runtime

import (
	"slices"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"go.uber.org/zap"
)

// Messages are announced to their agent's lanes when they are recorded, not
// when the router reaches them. With one actor (workone.go) the router places
// each event before it takes the next, and placing may take seconds: without
// this a chat's turn would not know of the messages queued behind it, and
// each of them would get a turn and an answer of its own.

// arrivals holds what announced each event that the router has not reached,
// when the router was done with one before it was announced, and how often
// it failed to hand one over.
type arrivals struct {
	mu      sync.Mutex
	decided map[string]func()
	done    map[string]time.Time
	failed  map[string]int // the router's failed tries, by event
}

// doneFor is how long the router's being done with an event that was not
// announced yet is kept for its announcement: the time between the two.
const doneFor = time.Minute

// unreadAtStart is how many messages left in the log by the process before are
// announced when the router starts.
const unreadAtStart = 256

// announces reports an event that is announced: a person's message, with one
// actor. Not what an agent publishes itself, which may be published under its
// lanes' lock.
func (rt *KarmaxRuntime) announces(evt bus.Event) bool {
	return evt.AgentID != "" && evt.Kind == bus.EventCommsMessage && slices.Contains(rt.routedKinds, evt.Kind) && rt.oneActor()
}

// announce is told of each recorded event (bus.Log.OnPublish), and of those
// the router had not read when it started. One the router is done with
// already, or reads past while it is announced, is not left announced.
func (rt *KarmaxRuntime) announce(evt bus.Event) {
	if !rt.announces(evt) {
		return
	}
	rt.announceOne(evt)
}

// announceOne announces an event to its agent.
func (rt *KarmaxRuntime) announceOne(evt bus.Event) {
	a, ok := rt.agents.Get(evt.AgentID)
	if !ok {
		return
	}
	decided := a.Coming(evt)
	rt.arrivals.mu.Lock()
	if rt.arrivals.decided == nil {
		rt.arrivals.decided = map[string]func(){}
	}
	if _, done := rt.arrivals.done[evt.ID]; done || rt.arrivals.decided[evt.ID] != nil {
		delete(rt.arrivals.done, evt.ID)
		rt.arrivals.mu.Unlock()
		decided() // routed already, or published twice: the first one stands
		return
	}
	rt.arrivals.decided[evt.ID] = decided
	rt.arrivals.mu.Unlock()
	if rt.bus.Passed(bus.SubAgentRouter, evt.Seq) { // published again after it was routed
		rt.letGo(evt)
	}
}

// announceAtStart has each recorded event announced from now on, and the
// messages the router has not read yet announced now. Called twice at a
// start, a message announced already keeps its first announcement.
//
// Only then do the agents' lane holds start to run out: an agent that started
// long before would otherwise let go of a turn before the rest of its burst
// is announced.
func (rt *KarmaxRuntime) announceAtStart() {
	rt.bus.OnPublish(rt.announce)
	rt.announceUnread()
	if rt.agents != nil {
		rt.agents.OpenLaneHolds()
	}
}

// announceUnread announces the messages the router has not read yet, as the
// process before stopped before it did: in every mode, for the lanes took up
// what was routed before it, and a turn of the same burst waits for them.
func (rt *KarmaxRuntime) announceUnread() {
	events, err := rt.bus.Unread(bus.SubAgentRouter, rt.routedKinds, unreadAtStart)
	if err != nil {
		rt.log.Warn("could not announce the messages left in the log", zap.Error(err))
	}
	for _, evt := range events {
		if evt.AgentID != "" && evt.Kind == bus.EventCommsMessage {
			rt.announceOne(evt)
		}
	}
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
// took it over. Not announced yet, it is noted, so that its announcement ends
// as it is made.
func (rt *KarmaxRuntime) letGo(evt bus.Event) {
	rt.arrivals.mu.Lock()
	delete(rt.arrivals.failed, evt.ID)
	rt.arrivals.mu.Unlock()
	if d := rt.takeArrival(evt.ID); d != nil {
		d()
		return
	}
	if !rt.announces(evt) {
		return
	}
	now := time.Now()
	rt.arrivals.mu.Lock()
	defer rt.arrivals.mu.Unlock()
	if rt.arrivals.done == nil {
		rt.arrivals.done = map[string]time.Time{}
	}
	for id, at := range rt.arrivals.done {
		if now.Sub(at) > doneFor {
			delete(rt.arrivals.done, id)
		}
	}
	rt.arrivals.done[evt.ID] = now
}

func (rt *KarmaxRuntime) takeArrival(id string) func() {
	rt.arrivals.mu.Lock()
	defer rt.arrivals.mu.Unlock()
	d := rt.arrivals.decided[id]
	delete(rt.arrivals.decided, id)
	return d
}

// keepArrival puts back the announcement of an event the router failed to
// hand over, and will again.
func (rt *KarmaxRuntime) keepArrival(id string, decided func()) {
	rt.arrivals.mu.Lock()
	if rt.arrivals.decided == nil {
		rt.arrivals.decided = map[string]func(){}
	}
	if rt.arrivals.decided[id] == nil {
		rt.arrivals.decided[id], decided = decided, nil
	}
	rt.arrivals.mu.Unlock()
	if decided != nil { // announced again meanwhile: that one stands
		decided()
	}
}

// failedOnce is told the router failed to hand an event over. Its
// announcement stands while the router tries again, and ends when it gives up.
func (rt *KarmaxRuntime) failedOnce(evt bus.Event) {
	rt.arrivals.mu.Lock()
	if rt.arrivals.failed == nil {
		rt.arrivals.failed = map[string]int{}
	}
	rt.arrivals.failed[evt.ID]++
	last := rt.arrivals.failed[evt.ID] >= bus.Attempts
	if last {
		delete(rt.arrivals.failed, evt.ID)
	}
	rt.arrivals.mu.Unlock()
	if last {
		rt.letGo(evt)
	}
}
