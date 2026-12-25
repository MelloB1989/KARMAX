package runtime

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
	"go.uber.org/zap"
)

// A turn or a loop run dies on an item twice, and nothing is joined to it:
// each death asks for a new owner once, and nobody is told to stop, least of
// all whoever is asked to take it.
func TestASecondDeadTurnOnlyAsksForANewOwner(t *testing.T) {
	for _, kind := range []work.OwnerKind{work.Orchestrator, work.Loop} {
		t.Run(string(kind), func(t *testing.T) {
			e, clock := worktest.New(t)
			p, err := e.Create(t.Context(), work.Event{ID: "e1", Title: "the lift", Arrival: work.Arrival{Chats: []string{"chat:a"}}, At: clock.Now()}, nil)
			if err != nil {
				t.Fatal(err)
			}
			var woken, stopped, told []string
			s := &workSweeper{svc: e, log: zap.NewNop(), alive: func(context.Context, work.Item) work.Liveness { return work.Dead },
				hands: &workHands{told: e.MarkTold,
					wake: func(id, _, _, about string) error { woken = append(woken, id+": "+about); return nil },
					tell: func(title, _ string) error { told = append(told, title); return nil },
					stop: func(_ context.Context, it work.Item) error { stopped = append(stopped, it.ID); return nil }}}
			s.sweep(t.Context())
			for n := 1; n <= 2; n++ {
				got, err := e.Claim(t.Context(), work.Claim{Item: p.Item.ID, By: work.Actor{Kind: kind, Session: fmt.Sprint("run", n)}})
				if err != nil || !got.Won {
					t.Fatalf("claim %d: %+v %v", n, got, err)
				}
				for range 3 * 60 { // past every lease, without a gap that looks like sleep
					clock.Add(time.Minute)
					s.sweep(t.Context())
				}
				if len(woken) != n || len(stopped) != 0 || len(told) != 0 {
					t.Fatalf("after death %d: woken %q, stopped %q, told %q", n, woken, stopped, told)
				}
			}
		})
	}
}
