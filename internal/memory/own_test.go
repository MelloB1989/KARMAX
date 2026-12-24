package memory

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
)

func from(channel, person, audience string, unverified bool) context.Context {
	return WithSource(context.Background(), SourceOf(bus.Event{Kind: bus.EventCommsMessage, Payload: map[string]any{
		"channel_type": channel, "karmax_channel_id": "main", "channel_id": person, "sender_id": person,
		"audience": audience, "sender_unverified": unverified}}))
}

// Somebody's own memory is opened to them alone: in a chat with nobody else in
// it, by a login that is theirs, and only once memory goes by who asks.
func TestOwnMemoryIsForItsPersonAlone(t *testing.T) {
	sc, db := scopes(t)
	if err := db.MapMember(store.Member{ExternalKind: "slack", ExternalID: "U1", Member: "ana"}); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		ctx  context.Context
		want bool
	}{
		"their direct chat":          {from("slack", "U1", "dm", false), true},
		"one a caller named":         {connectorkit.WithActor(from("slack", "U9", "dm", false), "ana"), true},
		"a group":                    {from("slack", "U1", "group", false), false},
		"a group, acting for them":   {connectorkit.WithActor(from("slack", "U1", "group", false), "ana"), false},
		"a channel that cannot tell": {from("slack", "U1", "", false), false},
		"a sender nobody vouches":    {from("slack", "U1", "dm", true), false},
		"nobody in the directory":    {from("slack", "U2", "dm", false), false},
		"the id on another channel":  {from("whatsapp", "U1", "dm", false), false},
		"no chat at all":             {connectorkit.WithActor(context.Background(), "ana"), false},
	} {
		for _, mode := range []struct {
			scopes, facts string
			on            bool
		}{{"", "", false}, {"shadow", "", false}, {"", "nonsense", false}, {"on", "", true}, {"", "1", true}, {"", "told", true}} {
			t.Setenv("KARMAX_MEMORY_SCOPES", mode.scopes)
			t.Setenv("KARMAX_MEMORY_FACTS", mode.facts)
			sc.factory.UseScopes(ScopesFromEnv())
			own := sc.Own(c.ctx)
			if (own != nil) != (c.want && mode.on) || own != nil && own != sc.ForMember("ana") {
				t.Errorf("%s, %+v: %v", name, mode, own)
			}
			if mode.on {
				want := 1
				if c.want {
					want = 2
				}
				if got := len(sc.Read(c.ctx)); got != want {
					t.Errorf("%s, %+v: reads %d memories, want %d", name, mode, got, want)
				}
			}
		}
	}
}

// What a background task or a job carries says the same of its asker.
func TestACarriedSourceIsWhole(t *testing.T) {
	ctx := from("slack", "U1", "dm", false)
	if got := CarriedSource(CarrySource(ctx, map[string]any{PayloadSource: `{"operator":true}`})); got.Person != "U1" || !got.Direct || got.Operator {
		t.Errorf("%+v", got)
	}
	for _, p := range []map[string]any{nil, {PayloadSource: "{"}, {PayloadSource: 3}} {
		if got := CarriedSource(p); got.Known() || got.Operator || got.Direct {
			t.Errorf("%v: %+v", p, got)
		}
	}
}
