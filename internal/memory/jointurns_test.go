package memory

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestJoinedTurnsAreShownWhatAnyIsShown(t *testing.T) {
	in := func(t *Turn) context.Context { return InTurn(context.Background(), t) }
	group := ChatSource("whatsapp", "", "1@g.us", "u", "m", time.Now())
	a, b, c := new(Turn), new(Turn), new(Turn)
	ab := JoinTurns(a, nil, b)
	abc := JoinTurns(ab, c)
	if JoinTurns() != nil || JoinTurns(nil) != nil || JoinTurns(a, nil, a) != a || JoinTurns(a, ab) != ab || JoinTurns(abc, b) != abc {
		t.Error("a turn is joined with what it has")
	}
	Saw(in(b), Source{})
	if !group.AfterTurn(in(ab)).Unsure || !group.AfterTurn(in(abc)).Unsure || group.AfterTurn(in(a)).Unsure || group.AfterTurn(in(c)).Unsure {
		t.Error("what one is shown is not the joined one's alone")
	}
	SawChat(in(abc), "slack", "work", "D1")
	for name, one := range map[string]*Turn{"a": a, "b": b, "c": c, "ab": ab, "abc": abc} {
		if !group.AfterTurn(in(one)).Apart {
			t.Errorf("%s was not shown what the joined one was", name)
		}
	}
	// Joined in any order and used at once.
	ba := JoinTurns(b, a)
	var wg sync.WaitGroup
	for _, one := range []*Turn{ab, ba, a, b} {
		wg.Go(func() {
			for range 200 {
				Saw(in(one), Source{})
				group.AfterTurn(in(one))
			}
		})
	}
	wg.Wait()
}
