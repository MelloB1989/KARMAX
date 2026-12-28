package memory

import (
	"context"
	"strings"
	"testing"
)

// The record of a reworded note is under the words from before, and the next
// change to its document drops it: a direct chat's note is then only one of
// which nothing is recorded.
func TestReview17ARewordedDirectNoteStaysApartWhenItsDocumentChanges(t *testing.T) {
	p := somePeople(t)
	g := p.Global()
	p.write(g, "Merlin deploys on Friday.", directChat())
	all, err := g.As(TheOperator).Survey(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	id := ""
	for _, e := range all {
		if strings.Contains(e.Content, "Merlin") {
			id = e.ID
		}
	}
	if err := p.db.UpdateMemoryEntry(id, "Merlin ships at the end of the week."); err != nil {
		t.Fatal(err)
	}
	if s := g.SourceOfFacts([]string{id}); !s.Apart {
		t.Fatalf("before: %+v", s)
	}
	g.factsLeft(id) // as after any fact of the document is replaced or forgotten
	if s := g.SourceOfFacts([]string{id}); !s.Apart {
		t.Errorf("after: %+v", s)
	}
	for _, l := range p.withUnknown().Lines {
		if strings.Contains(l.Text, "Merlin") {
			t.Errorf("listed: %+v", l)
		}
	}
}

// A fact with two records, a group's and a direct chat's, is told to the group.
// A group's extraction hides what SourceOfFacts calls Apart, so it cannot
// correct what the group goes on being told.
func TestReview17WhatAGroupIsToldItsExtractionMaySee(t *testing.T) {
	p := somePeople(t)
	g := p.Global()
	const said = "Merlin deploys on Friday."
	group := aGroup()
	group.Group = true
	p.write(g, said, group)
	who := group.Asker()
	who.Strict = true
	find := func() string {
		got, err := g.Recall(context.Background(), Query{Text: "Merlin", TopK: 5}, who)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range got.Results {
			if strings.Contains(r.Entry.Content, "Merlin") {
				return r.Entry.ID
			}
		}
		return ""
	}
	id := find()
	if id == "" {
		t.Fatal("the group is not told its own fact")
	}
	g.recordSource(id, said, directChat()) // as when a direct chat says it too
	if find() == "" {
		return // told no more: then it need not see it
	}
	if group.AfterFact(g.SourceOfFacts([]string{id})).Apart {
		t.Error("the group is still told the fact, and its extraction is not shown it")
	}
}
