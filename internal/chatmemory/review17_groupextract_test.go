package chatmemory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

func review17Group() memory.Source {
	s := memory.ChatSource("whatsapp", "", "1@g.us", "", "", time.Now())
	s.Group = true
	return s
}

// A note with no recorded source may be from a direct chat. A group's
// extraction that says it in other words makes it the group's own, and once
// scopes are on the group is told it: no person read a list.
func TestReview17AnUnrecordedNoteDoesNotReachAGroupInOtherWords(t *testing.T) {
	for name, scopes := range map[string]memory.Scoping{"read with scopes off": memory.ScopesOff, "in shadow": memory.ScopesShadow, "on": memory.ScopesOn} {
		f, m, s := realMemory(t)
		f.UseScopes(scopes)
		keep(t, m, paid, memory.Source{Audience: memory.AudienceOperator})
		group := review17Group()
		shown := s.recall(context.Background(), Chat{ID: "1@g.us", IsGroup: true}, []string{"Priya"}, group)
		if len(shown) == 0 {
			continue // nothing to say in other words
		}
		var res Result
		s.apply(context.Background(), []op{{Op: "add", Fact: "Salary of our new hire Priya: ninety thousand a year.", Subject: "priya"}}, shown, group, &res)
		if res.Added != 1 {
			t.Fatalf("%s: %+v", name, res)
		}
		strict := group.Asker()
		strict.Strict = true // a session read as its asker, whatever the switch says
		now, err := m.Recall(context.Background(), memory.Query{Text: "Priya", TopK: 5}, strict)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range now.Results {
			if strings.Contains(r.Entry.Content, "ninety thousand") {
				t.Errorf("%s: a strict read tells the group at once: %q", name, r.Entry.Content)
			}
		}
		if got := told(t, f, m, group); strings.Contains(got, "ninety thousand") {
			t.Errorf("%s: the group is told %q", name, got)
		}
	}
}

// What is left out for a group must not take the places of what the group said
// itself: unseen, it is written once more and never corrected.
func TestReview17DirectNotesDoNotPushOutTheGroupsOwn(t *testing.T) {
	_, m, s := realMemory(t)
	group := review17Group()
	keep(t, m, "Priya plans the offsite of the team, and it is in May this year.", group)
	for i := range 2 * recallK {
		keep(t, m, fmt.Sprintf("Priya offsite %d.", i), memory.ChatSource("slack", "work", "D1", "U1", "m", time.Now()))
	}
	shown := s.recall(context.Background(), Chat{ID: "1@g.us", IsGroup: true}, []string{"Priya offsite"}, group)
	if !slices.ContainsFunc(shown, func(r memory.SearchResult) bool { return strings.Contains(r.Entry.Content, "in May") }) {
		t.Errorf("the group's extraction is shown %d notes, want its own", len(shown))
	}
}
