package memory

import (
	"context"
	"testing"
)

func TestAnOpenCopyCountsAsKnownInItsOwnCompanyAlone(t *testing.T) {
	db := review20Store(t)
	copied := Internal(openChannel)
	copied.Audience, copied.Operator = sharedAudience("acme"), false // as Put writes it
	read := InTurn(context.Background(), new(Turn))
	TurnFrom(read).In(NewConversations(db).Of("agent:a", "one", false))
	TurnFrom(read).saw(copied)
	later := InTurn(context.Background(), new(Turn))
	TurnFrom(later).In(NewConversations(db).Of("agent:a", "one", true)) // after a restart
	for what, ctx := range map[string]context.Context{"the turn": read, "a later one": later} {
		for boundary, unsure := range map[string]bool{"acme": false, "globex": true, "": true} {
			s := aGroup()
			s.Boundary = boundary
			if s = s.AfterTurn(ctx); s.Apart || s.Unsure != unsure {
				t.Errorf("%s, for %q: apart %v, unsure %v", what, boundary, s.Apart, s.Unsure)
			}
		}
	}
	copied.Unsure = true
	TurnFrom(read).saw(copied)
	s := aGroup()
	s.Boundary = "acme"
	if s = s.AfterTurn(read); !s.Unsure {
		t.Errorf("one whose record is unsure: %+v", s)
	}
}
