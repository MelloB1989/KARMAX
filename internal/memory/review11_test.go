package memory

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

func review11DM() Asker {
	return SourceOf(bus.WithConversation(bus.Event{Kind: bus.EventWebhookFired, Payload: map[string]any{"source": "gchat", "account": "work",
		"data": map[string]any{"space": "spaces/D", "space_type": "DIRECT_MESSAGE", "sender": "users/9"}}},
		bus.Conversation{Channel: "gchat", ID: "work/spaces/D", Person: "users/9"})).Asker()
}

// The numbers of count are read to decide what groups should know, so a direct
// chat of Google Chat must not be among the groups.
func TestReview11ADirectChatIsNotCountedAsAGroup(t *testing.T) {
	if got := review11DM().kind(); got != "gchat direct" {
		t.Errorf("counted as %q", got)
	}
}

// Count holds nothing back from a session whose own server KARMAX's stands in
// for. Every other reader is refused a rules.md with the scopes off too, so
// counting must not give it to them.
func TestReview11CountHoldsNoRulesBack(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOff)
	const p = "facts/people/dana/rules.md"
	r.st.mu.Lock()
	r.st.docs[p] = endDoc{content: "## 2026-12-01 — note\n\nThe launch is Dana's.\n\n", from: time.Now()}
	r.st.mu.Unlock()
	r.f.UseScopes(ScopesCount)
	for name, who := range map[string]Asker{"operator": TheOperator, "direct chat": review11DM()} {
		got, err := r.m.As(who).Search(InPlaceOfRaw(context.Background()), Query{Text: "launch", TopK: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 {
			t.Errorf("%s: %d notes, want 1", name, len(got))
		}
		if got, err = r.m.As(who).Search(context.Background(), Query{Text: "launch", TopK: 10}); err != nil || (len(got) == 1) != who.Operator {
			t.Errorf("%s, by another way: %d notes, %v", name, len(got), err)
		}
	}
}
