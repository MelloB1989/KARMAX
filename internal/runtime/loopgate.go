package runtime

import (
	"context"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Loops and one actor per event (workone.go). A loop that answers people
// (gchat-watch and the like) answers an event as today's route does, so
// what it sends is asked at the wire whether that event is still today's
// route's to answer (comms/answer.go). It still runs: what it reads, stores
// and remembers goes on. A loop that only reads, stores or keeps memory is
// never gated: it sends nobody an answer.

// loopAnswers is every loop compiled into KARMAX, with whether it answers
// people and why. The scan test holds every registered name to this list.
var loopAnswers = map[string]struct {
	answers bool
	why     string
}{
	"github-source":      {false, "reads GitHub into events; sends nothing"},
	"gcal-source":        {false, "reads the calendar into events; sends nothing"},
	"gchat-source":       {false, "reads Google Chat into events; the answer is a turn's or gchat-watch's"},
	"gmail-source":       {false, "reads mail into events; sends nothing"},
	"slack-source":       {false, "reads Slack into events; sends nothing"},
	"posthog-source":     {false, "reads PostHog into events; sends nothing"},
	"aws-alarms":         {false, "reads alarms into events; sends nothing"},
	"aws-cost":           {false, "reads costs into events; sends nothing"},
	"webhook-health":     {false, "checks webhooks; tells only the operator"},
	"integration-health": {false, "checks integrations; tells only the operator"},
	"shortmem-sweep":     {false, "memory upkeep"},
	"memory-maintenance": {false, "memory upkeep"},
	"memory-review":      {false, "memory upkeep"},
	"memory-merge":       {false, "memory upkeep"},
	"brain-monitor":      {false, "watches the model; tells only the operator"},
	"resource-monitor":   {false, "watches the host; tells only the operator"},
	"host-watch":         {false, "watches the host; tells only the operator"},
}

// answeringKinds are the events a loop answers a person on, when it is not
// on the list above (an installed workflow such as gchat-watch).
func answeringKind(k bus.EventKind) bool {
	if k == bus.EventCommsMessage {
		return true
	}
	for _, rk := range responderKinds {
		if rk == k {
			return true
		}
	}
	return false
}

// loopAnswering marks a loop run's ctx as answering its trigger's event as
// today's route, when one actor is on and the loop answers people.
func (rt *KarmaxRuntime) loopAnswering(ctx context.Context, name string, t loopkit.Trigger) context.Context {
	if !rt.oneActor() {
		return ctx
	}
	id := triggerEventID(t)
	if id == "" {
		return ctx
	}
	if c, listed := loopAnswers[name]; listed {
		if !c.answers {
			return ctx
		}
		return comms.AnsweringIn(comms.AnsweringFor(ctx, "route", id), "loop:"+name)
	}
	kind, _ := t.Payload["event_kind"].(string)
	if !answeringKind(bus.EventKind(kind)) {
		return ctx
	}
	return comms.AnsweringIn(comms.AnsweringFor(ctx, "route", id), "loop:"+name)
}
