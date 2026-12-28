package memmerge

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

// Merged texts that say what no original says, or originals that differ.
func TestR18WhatTheWordRuleLetsThrough(t *testing.T) {
	for _, c := range []struct{ what, a, b, merged string }{
		{"a not made up", "Priya eats fish at lunch and does not eat meat at the office", "Priya eats fish at lunch and does not eat meat at the office canteen", "Priya does not eat fish at lunch and does not eat meat at the office canteen"},
		{"a word made up", "Omar runs the heron support desk in the evening", "Omar runs the heron support desk in the evening shift", "Omar formerly runs the heron support desk in the evening shift"},
		{"a condition made up", "The heron bot posts in the customer group chat", "The heron bot posts in the customer group chat daily", "The heron bot posts in the customer group chat daily unless muted"},
		{"both of two colours", "The spare office key is kept in the red box downstairs", "The spare office key is kept in the blue box downstairs", "The spare office key is kept in the red or blue box downstairs"},
		{"Hindi: who gave whom", "Omar ne Priya ko hotel ke 500 rupees diye", "Omar ko Priya ne hotel ke 500 rupees diye", "Omar ko Priya ne hotel ke 500 rupees diye"},
		{"to and for swapped", "The heron invoice goes to Omar for Priya every week", "The heron invoice goes for Omar to Priya every week", "The heron invoice goes for Omar to Priya every week"},
		{"with and at", "The heron box stays with Priya on the desk", "The heron box stays at Priya on the desk", "The heron box stays at Priya on the desk"},
	} {
		es := []store.StoredMemoryEntry{{ID: "facts/projects/heron.md#a", Content: c.a}, {ID: "facts/projects/heron.md#b", Content: c.b}}
		all := append([]store.StoredMemoryEntry{{ID: "facts/context/x.md", Content: "We met Omar and Priya"}, {ID: "facts/context/y.md", Content: "Then Omar and Priya left"}}, es...)
		l := newLexicon(all)
		g := findGroups(es, l, func(string, string) bool { return false })
		why := l.unfaithful(c.merged, []string{c.a, c.b})
		if len(g) > 0 && why == "" {
			t.Errorf("LET THROUGH  %s", c.what)
		} else {
			t.Logf("stopped      %s: groups %d, %q", c.what, len(g), why)
		}
	}
}

// Two events of two days that read as so for good.
func TestR18TwoEventsThatPassAsLasting(t *testing.T) {
	on := func(day, text string) memory.MergeNote {
		at, _ := time.Parse("2006-01-02", day)
		return memory.MergeNote{Text: text, OccurredAt: at}
	}
	for _, text := range []string{
		"There is a power cut at the heron office", "Omar broke his own laptop at the heron office", "It looks like rain at the heron site",
		"Omar has work in Pune", "Live demo of heron at the expo", "Omar drove his own car to the heron site", "Priya fell on the stairs she always takes",
		"Priya speaks at the heron conference", "The heron server is the slowest", "Omar ne apna phone toda, ghar me rehta hai",
	} {
		if !twoEvents(on("2026-10-01", text), on("2026-10-09", text)) {
			t.Errorf("ONE FACT: %q on two days", text)
		}
	}
}

func TestR18FlatNames(t *testing.T) {
	for _, c := range []struct {
		a, b  string
		apart bool
	}{
		{"facts/people/omar-haddad.md", "facts/people/omar-haddad-wife.md", true},
		{"facts/people/ravi-kumar.md", "facts/people/ravi-shankar.md", true},
		{"facts/people/ravi.md", "facts/people/ravi-kumar.md", false},
		{"facts/people/priya-rao-ac1f9322.md", "facts/people/priya-rao-bb1f9311.md", false},
		{"facts/people/kumar-ravi.md", "facts/people/ravi-kumar.md", false},
		{"facts/contact/ravi-kumar.md", "facts/people/ravi-shankar.md", true},
	} {
		if got := apart(c.a, c.b); got != c.apart {
			t.Errorf("%s and %s: apart %v", c.a, c.b, got)
		}
	}
}
