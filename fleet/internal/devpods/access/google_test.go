package access

import (
	"maps"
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

// Two windows on one chat: the request says the last offer's Set to both.
func TestTheRequestSaysTheLastSet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		defer f.Connect("a", "ann", "pc1")()
		defer f.Connect("a", "ann", "pc2")()
		wide, narrow := reads("drive", "mail"), reads("drive")
		for _, c := range [][2][]devpods.Offered{{wide, narrow}, {narrow, wide}} {
			for _, o := range c {
				if err := f.Offer("a", "ann", o); err != nil {
					t.Fatal(err)
				}
			}
			got := f.start(t.Context(), "a", "google", "")
			f.mu.Lock()
			told, _ := f.events[len(f.events)-1].data.(devpods.Ask)
			f.mu.Unlock()
			if want := c[1][0].Set; !maps.Equal(told.Set, want) || !maps.Equal(f.Access("a").Open[0].Set, want) {
				t.Errorf("the request says %v, want %v", told.Set, want)
			}
			if err := f.Answer("a", "ann", told.ID, devpods.Answer{Refuse: "not today"}); err != nil {
				t.Fatal(err)
			}
			<-got
		}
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
