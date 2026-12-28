package memory

import (
	"context"
	"testing"
)

func TestATaskStartsFromWhatItsWordsAreFrom(t *testing.T) {
	turn := func(s Source, saw ...Source) context.Context {
		ctx := InTurn(WithSource(context.Background(), s), new(Turn))
		for _, one := range saw {
			Saw(ctx, one)
		}
		return ctx
	}
	none := context.Background()
	for what, x := range map[string]struct {
		told          string
		apart, unsure bool
	}{
		"its own group":                {Told(turn(aGroup())), false, false},
		"its own group, and a note":    {AddTold(Told(turn(aGroup())), turn(aGroup())), false, false},
		"its own group, after a chat":  {Told(turn(aGroup(), directChat())), true, false},
		"a direct chat":                {Told(turn(directChat())), true, false},
		"a note from a direct chat":    {AddTold(Told(turn(aGroup())), turn(directChat())), true, false},
		"the app":                      {Told(turn(Internal("app"))), true, false},
		"a loop":                       {Told(turn(Internal("loop:x"))), false, false},
		"a turn without a source":      {Told(none), false, true},
		"a task from before":           {"", false, true},
		"a note on a task from before": {AddTold("", turn(aGroup())), false, true},
		"what cannot be read":          {"{", false, true},
		"a list of nothing":            {"[]", false, true},
	} {
		shown := new(Turn)
		shown.StartFrom(x.told)
		if s := aGroup().AfterTurn(InTurn(none, shown)); s.Apart != x.apart || s.Unsure != x.unsure {
			t.Errorf("%s: apart %v, unsure %v: %s", what, s.Apart, s.Unsure, x.told)
		}
	}
	same := turn(aGroup())
	once := Told(same)
	if twice := AddTold(once, same); twice != once {
		t.Errorf("the same source twice: %s", twice)
	}
}
