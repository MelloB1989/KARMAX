package circle

import (
	"strings"
	"sync/atomic"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/tracker"
)

// A delivery stored with KARMAX_PEOPLE off says no cause. Whose it is is decided
// again from what KARMAX itself wrote or holds, never from what a body can say.

var recheck atomic.Pointer[func(bus.Event) bus.Cause]

// SetRecheck sets who decides the cause of a stored delivery to a custom webhook
// or a connector: "" when nothing kept tells whether it was checked. Such a
// payload may hold the body's own fields, so its marks are not read here.
func SetRecheck(f func(evt bus.Event) bus.Cause) {
	if f == nil {
		recheck.Store(nil)
		return
	}
	recheck.Store(&f)
}

// CauseOf is the cause evt says, or for a delivery from before causes the one
// that what is stored proves; "" when nothing does.
func CauseOf(evt bus.Event) bus.Cause {
	if c := evt.Cause(); c != "" {
		return c
	}
	checked, said := evt.Payload[bus.PayloadSenderVerified].(bool)
	_, posted := evt.Payload["_webhook"]
	_, connected := evt.Payload["connector"]
	_, route := evt.Payload["webhook_id"]
	if named, _ := evt.Payload["source"].(string); evt.Kind == bus.EventWebhookFired {
		route = strings.TrimSpace(named) == "" // else a source's own event
	}
	if ownKind(evt.Kind) {
		if posted {
			return bus.CauseNobody
		}
		return ""
	}
	switch f := recheck.Load(); {
	case (posted || connected) && f != nil:
		return (*f)(evt)
	case posted:
		return bus.Signed(checked)
	case connected:
		return ""
	case (route || evt.Kind == tracker.EventKind) && said:
		// These payloads are KARMAX's own fields, with the body inside one of them.
		return bus.Signed(checked)
	}
	return ""
}

// Unproven reports a delivery from before causes of which nothing stored tells
// whether it was checked: the operator is asked.
func Unproven(evt bus.Event) bool {
	if CauseOf(evt) != "" {
		return false
	}
	for _, k := range []string{"_webhook", "connector", "webhook_id"} {
		if _, ok := evt.Payload[k]; ok {
			return !ownKind(evt.Kind)
		}
	}
	return evt.Kind == tracker.EventKind
}

// ownKind is a kind into whose payload a model or a sender writes, so no field
// of it names a webhook.
func ownKind(k bus.EventKind) bool {
	switch k {
	case bus.EventCommsMessage, bus.EventDelegationDone, bus.EventTimerFired, bus.EventScheduledJob, bus.EventAgentMessage:
		return true
	}
	return false
}
