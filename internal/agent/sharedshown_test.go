package agent

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// A chat's turn on the API session is apart from the shared conversation, so
// what either was shown of memory is not before the other.
func TestATurnApartIsNoPartOfTheSharedConversation(t *testing.T) {
	a, _ := apiAgent(t, memory.ScopesOn)
	direct := func(chat string) memory.Source {
		return memory.ChatSource("slack", "work", chat, "U1", "m", time.Now())
	}
	run := func(ctx context.Context, read *memory.Source) (after memory.Source) {
		t.Helper()
		ctx = memory.InTurn(ctx, new(memory.Turn))
		if read != nil {
			memory.Saw(ctx, *read)
		}
		if _, _, err := a.MainBrain().ProcessMessageWithheld(ctx, "hello", nil, nil); err != nil {
			t.Fatal(err)
		}
		return memory.SourceFrom(ctx).AfterTurn(ctx)
	}
	group := ofChat("1@g.us", "m1")
	secret := direct("D1")
	own := direct("D2")
	own.Operator = true
	operators := memory.WithSource(context.Background(), own)
	run(group, &secret)
	if s := run(operators, nil); s.Apart || s.Unsure {
		t.Errorf("the operator's turn is said to have what a chat's was shown: %+v", s)
	}
	run(operators, &secret)
	if s := run(group, nil); s.Apart || s.Unsure {
		t.Errorf("a chat's turn is said to have what the operator's was shown: %+v", s)
	}
	if s := run(operators, nil); !s.Apart {
		t.Errorf("the operator's conversation forgot what it was shown: %+v", s)
	}
}
