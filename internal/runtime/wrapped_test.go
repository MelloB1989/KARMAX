package runtime

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Only an event that KARMAX wrapped is unpacked for a loop, whatever names its
// sender uses, and only with people told apart.
func TestOnlyWhatKarmaxWrappedIsUnpacked(t *testing.T) {
	gateOn(t)
	reads := func(evt bus.Event) map[string]any {
		payload := map[string]any{}
		for k, v := range evt.Payload {
			payload[k] = v
		}
		markTriggerCause(evt, payload)
		return (&loopKit{trigger: loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: payload}}).Trigger().Payload
	}
	evt := bus.NewEvent("form.sent", "", map[string]any{"name": "ana", bus.PayloadWrapped: true,
		bus.PayloadPosted: map[string]any{"name": "ben", "order": "7"}})
	if got := reads(evt); got["order"] != nil || got["name"] != "ana" || got[bus.PayloadPosted] == nil {
		t.Errorf("a sender's own field was unpacked: %v", got)
	}
	if got := reads(evt.Wrap()); got["order"] != "7" || got[bus.PayloadPosted] != nil {
		t.Errorf("a wrapped body was not unpacked: %v", got)
	}
	circle.SetGate(false, nil)
	if got := reads(evt.Wrap()); got["order"] != nil {
		t.Errorf("unpacked with people off: %v", got)
	}
}
