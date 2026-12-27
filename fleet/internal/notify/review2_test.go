package notify

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// The second review, of 44b63f60: an extension has two seconds for each device, and meanwhile a phone can go to another.
func TestReview2APhoneThatWentToAnotherMeanwhileIsNotPushedTo(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.Shows = func(_ context.Context, _ Device, l []ledger.Notification) (may, unsure []ledger.Notification, err error) {
		r.device(bob, "ada") // Bob signs in on Ada's phone while the extension is asked
		return l, nil, nil
	}
	r.note(ada, Note{Kind: fleetapi.NotifyChange, Title: "for Ada alone", Key: "x:a:1"})
	for _, p := range r.step(time.Minute) {
		if p.To == token("ada") {
			t.Errorf("Bob's phone now, and it shows %q", p.Title)
		}
	}
}
