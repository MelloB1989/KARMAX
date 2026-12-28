package memory

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
)

func TestAnAPISessionThatWentOnWithoutBeingNotedIsUnknown(t *testing.T) {
	db := review20Store(t)
	say := func(id string) {
		if err := db.AppendChatMessage(store.StoredChatMessage{ID: id, AgentID: "a", Role: "user", Content: id}); err != nil {
			t.Fatal(err)
		}
	}
	next := func(all *Conversations) Source {
		ctx := InTurn(context.Background(), new(Turn))
		TurnFrom(ctx).In(all.Of(APISession("a"), "", true))
		return aGroup().AfterTurn(ctx)
	}
	all := NewConversations(db)
	all.Of(APISession("a"), "", false)
	say("one")
	all.Went(APISession("a"))
	if s := next(NewConversations(db)); s.Unsure || s.Apart {
		t.Errorf("after a restart: %+v", s)
	}
	say("two") // by a KARMAX that notes nothing
	if s := next(NewConversations(db)); !s.Unsure {
		t.Errorf("after a turn that nobody noted: %+v", s)
	}
}
