package access

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

func reads(services ...string) []devpods.Offered {
	o := devpods.Offered{Kind: devpods.Google, Set: map[string]string{}}
	for _, s := range services {
		o.Set[s] = "read"
	}
	return []devpods.Offered{o}
}

func TestANewSetEndsTheRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		defer f.Connect("a", "ann", "pc1")()
		_ = f.Offer("a", "ann", reads("drive", "mail"))
		for _, next := range [][]devpods.Offered{reads("drive"), reads("drive", "chat")} {
			got := f.start(t.Context(), "a", "google", "")
			id := f.openID(t, "a")
			if err := f.Offer("a", "ann", next); err != nil {
				t.Fatal(err)
			}
			refused(t, <-got, "changed what they offer")
			in := time.Now().Add(time.Hour)
			is(t, f.Answer("a", "ann", id, devpods.Answer{Expires: &in, Values: map[string]string{"token": "made-up-wide-token"}}), ErrOver)
		}
		got := f.start(t.Context(), "a", "google", "")
		_ = f.Offer("a", "ann", reads("chat", "drive")) // the same: it goes on
		if err := f.Answer("a", "ann", f.openID(t, "a"), devpods.Answer{Refuse: "not today"}); err != nil {
			t.Fatal(err)
		}
		refused(t, <-got, "not today")
	})
}

// An answer that was taken, but is not yet on its way to the devpod.
func TestANewSetAfterTheAnswer(t *testing.T) {
	c := &chat{offer: reads("drive")}
	a := &ask{Ask: devpods.Ask{Kind: devpods.Google}, set: reads("drive", "mail")[0].Set}
	if !c.outdated(a) {
		t.Error("a wide token goes out under a narrow offer")
	}
	c.offer = reads("mail", "drive")
	if c.outdated(a) {
		t.Error("the same Set")
	}
	c.offer = []devpods.Offered{}
	if !c.outdated(a) {
		t.Error("google is offered no more")
	}
	c.offer = nil
	if c.outdated(a) {
		t.Error("no client says nothing of the offer")
	}
}
