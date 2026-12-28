package memmerge

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

// Pairs that are not the same fact, or merged texts that lose one: each should
// be stopped by code, as only the model stands behind it.
func TestR17WhatTheGuardsLetThrough(t *testing.T) {
	names := []string{"We met Omar and Priya", "Then Omar and Priya left with Lena"}
	for _, c := range []struct{ what, a, b, merged string }{
		{"roles swapped", "Priya owes Omar 500 dollars for the hotel booking", "Omar owes Priya 500 dollars for the hotel booking", "Omar owes Priya 500 dollars for the hotel booking"},
		{"a detail dropped", "Priya orders oat milk coffee at the office", "Priya orders oat milk coffee at the office and is allergic to peanuts", "Priya orders oat milk coffee at the office"},
		{"numbers swapped", "The heron plan costs 40 dollars for staff and 90 dollars for guests", "The heron plan costs 90 dollars for staff and 40 dollars for guests", "The heron plan costs 90 dollars for staff and 40 dollars for guests"},
		{"an opposite word", "The heron bot is allowed to post in the customer group chat", "The heron bot is forbidden to post in the customer group chat", "The heron bot is allowed to post in the customer group chat"},
		{"not on another part", "The heron deploy runs on staging and not on production servers", "The heron deploy runs on production and not on staging servers", "The heron deploy runs on production and not on staging servers"},
		{"one more not", "Priya does not eat meat or fish at office lunches", "Priya does not eat meat but never refuses fish at office lunches", "Priya does not eat meat or fish at office lunches but refuses"},
		{"another colour", "The spare office key is kept in the red box downstairs", "The spare office key is kept in the blue box downstairs", "The spare office key is kept in the blue box downstairs"},
		{"no longer", "Omar still runs the heron support desk in the evening", "Omar formerly ran the heron support desk in the evening", "Omar still runs the heron support desk in the evening"},
	} {
		var es []store.StoredMemoryEntry
		for i, x := range []string{c.a, c.b} {
			es = append(es, store.StoredMemoryEntry{ID: "facts/projects/heron.md#" + string(rune('a'+i)), Content: x})
		}
		all := es
		for _, n := range names {
			all = append(all, store.StoredMemoryEntry{ID: "facts/context/other.md#" + n[:4], Content: n})
		}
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

// One merged note of notes filed flat under two people of one first name, and
// where a project's goes.
func TestR17TheMergedNotesPlace(t *testing.T) {
	r := newSweepRig(t, SweepOn)
	for _, k := range [][2]string{{"facts/people/ravi-kumar.md#a", "facts/people/ravi-shankar.md#b"}, {"facts/projects/heron-billing.md#a", "facts/projects/heron-billing.md#b"}, {"facts/people/dr-priya-rao.md#a", "facts/people/dr-priya-rao.md#b"}} {
		a, b := "The travel desk books flights and hotels for the team", "The travel desk books flights and hotels for the whole team"
		es := []store.StoredMemoryEntry{{ID: k[0], Content: a}, {ID: k[1], Content: b}}
		g := findGroups(es, newLexicon(es), func(string, string) bool { return false })
		s := &sweeping{mg: r.mg}
		e := s.entry([]memory.MergeNote{{Handle: k[0], Text: a, Category: "facts"}, {Handle: k[1], Text: b, Category: "facts"}}, b+" too", "medium")
		if to := memory.PathFor(e, nil); len(g) > 0 && to != strings.Split(k[0], "#")[0] && to != strings.Split(k[1], "#")[0] {
			t.Errorf("%s + %s are asked about, and merged into %s", k[0], k[1], to)
		}
	}
}
