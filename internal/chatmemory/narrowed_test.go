package chatmemory

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

type factFrom struct {
	Memory
	from memory.Source
}

func (f factFrom) SourceOfFactsIn(context.Context, []string) (memory.Source, error) {
	return f.from, nil
}

// What a group's extraction makes of a fact is no better known, and no less
// apart, than that fact.
func TestAGroupDoesNotWashAFact(t *testing.T) {
	group := memory.ChatSource("whatsapp", "work", "1@g.us", "U1", "m", time.Now())
	for name, x := range map[string]struct {
		from          memory.Source
		apart, unsure bool
	}{
		"a direct chat's":   {memory.ChatSource("slack", "work", "D1", "U1", "m", time.Now()), true, false},
		"the app's":         {memory.Internal("app"), true, false},
		"not recorded":      {memory.Source{Audience: memory.AudienceOperator}, false, true},
		"a scheduled run's": {memory.Internal("digest"), false, true},
		"the group's own":   {group, false, false},
	} {
		got := (&Syncer{mem: factFrom{from: x.from}}).narrowed(context.Background(), "id", group)
		if got.Apart != x.apart || got.Unsure != x.unsure || got.Chat != group.Chat {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
