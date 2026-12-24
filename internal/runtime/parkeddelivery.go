package runtime

import (
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/connectors"
	"github.com/MelloB1989/karmax/internal/store"
)

// A webhook delivery stored with KARMAX_PEOPLE off and read with it on.

const (
	parkedDeliveryGroup = "parked-delivery" // the KV group: an event's id, and its line on the list
	// parkedDeliveryFor is as long as the event log keeps the event itself.
	parkedDeliveryFor = 14 * 24 * time.Hour
)

// recheckDelivery decides the cause of a stored delivery to a custom webhook or
// a connector. A custom endpoint lets nothing in that its secret does not check,
// so one that had its secret before the delivery came proves it. Saved since,
// the row says nothing of what was checked then.
func recheckDelivery(s *store.Store, conns *connectors.Host) func(bus.Event) bus.Cause {
	return func(evt bus.Event) bus.Cause {
		posted, is := evt.Payload["_webhook"]
		if !is {
			return conns.CauseOf(evt)
		}
		slug, _ := posted.(string)
		ep, err := s.WebhookEndpointBySlug(slug)
		// The row's time has whole seconds: one of the same second may be later.
		if err != nil || ep == nil || !ep.UpdatedAt.Before(evt.Timestamp.Truncate(time.Second)) {
			return ""
		}
		return bus.Signed(ep.Secret != "")
	}
}

// parkDelivery puts an event nobody can be named for on the operator's list.
func (rt *KarmaxRuntime) parkDelivery(evt bus.Event) error {
	from := "a webhook"
	for _, k := range []string{"_webhook", "connector", "route", "source"} {
		if s, _ := evt.Payload[k].(string); s != "" {
			from = s
			break
		}
	}
	said := ""
	for _, k := range []string{"summary", "title", "message", "text", "body"} {
		if s, _ := evt.Payload[k].(string); strings.TrimSpace(s) != "" {
			said = ": " + s
			break
		}
	}
	line := "delivery of " + evt.Timestamp.Local().Format("2 Jan 2006 15:04") + " that nothing proves was signed, " +
		parkedLine(from+" ("+string(evt.Kind)+")"+said)
	return rt.store.KVSet(parkedDeliveryGroup, evt.ID, line, parkedDeliveryFor)
}

func parkedDeliveries(s *store.Store) ([]Parked, error) {
	held, err := s.KVList(parkedDeliveryGroup)
	if err != nil {
		return nil, err
	}
	var out []Parked
	for _, e := range held {
		if _, found, err := s.LogEventByID(e.Key); err != nil {
			return nil, err
		} else if found {
			out = append(out, Parked{parkedDelivery, e.Key, e.Value})
		}
	}
	return out, nil
}

// unparkDelivery gives the event to its agent as the operator's, however old it
// is by now: they just said yes to it.
func (rt *KarmaxRuntime) unparkDelivery(id string) error {
	rec, found, err := rt.store.LogEventByID(id)
	if err != nil {
		return err
	}
	a, ok := rt.agents.Get(rec.AgentID)
	if !found || !ok {
		return errParkedGone
	}
	if err := rt.giveToAgent(a, loggedEvent(rec).By(bus.CauseOperator)); err != nil {
		return err // still on the list
	}
	return rt.store.KVDelete(parkedDeliveryGroup, id)
}
