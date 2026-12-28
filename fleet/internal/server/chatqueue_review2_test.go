package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// Twice, with a long time between them in which nobody asked, tailscaled does not know the device. That is not a
// device that has been gone all that time: the second look is the first of a new minute.
func TestReviewDeviceGoneTwiceForAMoment(t *testing.T) {
	t.Parallel()
	at := &whoNow{fakeWho: fakeWho{}, ip: "100.64.0.101"}
	at.set(&tailnet.Who{})
	q := &ChatQueue{here: at}
	x := ledger.Queued{ID: "w-1", Addr: "100.64.0.101:4000", Who: tailnet.Who{Login: "w1@example.com", StableID: "nW1"}}
	if err := q.deviceThere(context.Background(), x); !isUnreadable(err) {
		t.Fatal(err)
	}
	time.Sleep(queueAway + 100*time.Millisecond) // the session asked something meanwhile: the queue looks at no writer then
	if err := q.deviceThere(context.Background(), x); errors.Is(err, errDeviceGone) && !isUnreadable(err) {
		t.Errorf("refused at the second look: %v", err)
	}
}
