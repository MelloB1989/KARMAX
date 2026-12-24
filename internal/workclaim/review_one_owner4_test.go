package workclaim

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
)

// comms.send takes a contact's name, and WhatsApp resolves it after the door.
// The owner answers dana by name: that is the answer to her question, so
// today's route may not answer it as well.
func TestReview4AnAnswerByNameIsTheAnswer(t *testing.T) {
	for name, target := range map[string]string{"by number": "15550100002", "by name": "Dana"} {
		t.Run(name, func(t *testing.T) {
			r := reviewRig(t)
			// WhatsApp resolves a name to its JID before a send; the fake
			// stands in for wacli so SameChat resolves it the same way.
			comms.SetNameResolver(func(_ context.Context, service, _, target string) (string, bool) {
				if service == "whatsapp" && strings.EqualFold(strings.TrimSpace(target), "Dana") {
					return "15550100002@s.whatsapp.net", true
				}
				return "", false
			})
			t.Cleanup(func() { comms.SetNameResolver(nil) })
			r.arrive(r.owned("e0", task), "q1", Arrival{Person: true, Chat: "wa/15550100002@s.whatsapp.net"})
			went := 0
			send := func(who, turn, to, text string) error {
				return comms.Door(review3Turn(t, who, turn, "q1"), comms.Exit{Way: comms.WayMessage, Service: "whatsapp",
					Account: "wa", Target: to, Text: text}, func(context.Context) error { went++; return nil })
			}
			if err := send(WhoOwner, "turn:o", target, "yes, at five"); err != nil {
				t.Fatal(err)
			}
			r.tick(time.Minute)
			r.tick(time.Hour)
			_ = send(WhoRoute, "turn:r", "15550100002@s.whatsapp.net", "yes, it is at five")
			if went != 1 || len(r.routed) != 0 {
				t.Errorf("dana is answered %d times; given to today's route: %q", went, r.routed)
			}
		})
	}
}
