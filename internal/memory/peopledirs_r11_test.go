package memory

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
)

// A note without a subject about somebody nobody knows, told by Omar.
func TestR11AnUnknownPersonsNoteIsNotTheSenders(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	e := fromChat(MemoryEntry{Content: "Zoya leaves Contoso in June.", Category: "relationship", Importance: 2}, "whatsapp", "15550001111@s.whatsapp.net")
	if got := r.save(e); strings.HasPrefix(got, "facts/people/omar-haddad/") {
		t.Fatalf("a note about Zoya was filed at %s", got)
	}
}

// An alias the operator gave one person names them, although somebody else has
// the same first name.
func TestR11AGivenAliasNamesItsPerson(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	r.person("khan", "Omar Khan", nil, "whatsapp:15550003333@s.whatsapp.net")
	r.alias("omar", "Omar bhai")
	if got := r.save(about("Omar bhai", "Omar bhai heads delivery at Fabrikam.")); !strings.HasPrefix(got, "facts/people/omar-haddad/") {
		t.Fatalf("filed at %s", got)
	}
}

// Two people were given one alias in two ways, and a first name one of them was
// given: each is whose it was given to, and a longer name is still not them.
func TestAGivenAliasIsExact(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	haddad := r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	khan := r.person("khan", "Omar Khan", nil, "whatsapp:15550003333@s.whatsapp.net")
	r.alias("omar", "Omar bhai")
	r.alias("khan", "Omar bhaiya")
	r.alias("omar", "Omar")
	p := r.m.peopleDirs()
	for name, want := range map[string]string{"Omar bhai": haddad, "Omar bhaiya": khan, "Omar": haddad, "Omar Khan": khan} {
		if got, ok := p.named(name, "", ""); !ok || got != want {
			t.Errorf("%q names %q, want %q", name, got, want)
		}
	}
	for text, want := range map[string]string{"call Omar bhai": haddad, "call Omar Khan": khan, "call Omar": haddad} {
		if got := peopleNamedIn(text, indexOf(p.reg)); len(got) != 1 || got[0] != want {
			t.Errorf("%q names %v, want %q", text, got, want)
		}
	}
	// Given to both, it is nobody's again.
	r.alias("khan", "Omar")
	if got, ok := p.named("Omar", "", ""); ok {
		t.Errorf("an alias of two people names %q", got)
	}
}

// With a merge a new rule never lands in a file others read: it takes the place
// of a rule only.
func TestARuleReplacesOnlyARule(t *testing.T) {
	const old, now = "Omar Haddad gets the invoices by Friday.", "Omar Haddad gets the invoices by Monday."
	const profile, rules = "facts/people/omar-haddad/profile.md", "facts/people/omar-haddad/rules.md"
	for _, c := range []struct{ held, verdict string }{
		{PartProfile, string(VerdictUpdates)}, {PartProfile, string(VerdictSame)}, {PartRules, string(VerdictUpdates)},
	} {
		t.Run(c.held+" "+c.verdict, func(t *testing.T) {
			r := newPeopleRig(t, PeopleDirsOn)
			r.f.UseScopes(ScopesOn)
			r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
			held := about("Omar Haddad", old)
			held.Part, held.Source = c.held, Internal("t")
			r.save(held)
			r.m.reconcile, r.m.reconcileCfg.Merge = &decider{verdict: Verdict(c.verdict), of: "Friday", p: 1}, true
			rule := about("Omar Haddad", now)
			rule.Part, rule.Source = KindRule, Internal("t")
			if _, err := r.m.Save(context.Background(), rule); err != nil {
				t.Fatal(err)
			}
			if err := r.f.FlushOutbox(context.Background()); err != nil {
				t.Fatal(err)
			}
			docs := r.docs()
			if !strings.Contains(docs[rules], now) || strings.Contains(docs[profile], now) {
				t.Fatalf("the rule went elsewhere: %q", docs)
			}
			if c.held == PartProfile && !strings.Contains(docs[profile], old) {
				t.Fatalf("the rule took a fact's place: %q", docs)
			}
			if c.held == PartRules && strings.Contains(docs[rules], old) {
				t.Fatalf("the rule did not replace the rule: %q", docs)
			}
		})
	}
}

// And nothing but a rule takes the place of a rule.
func TestAFactNeverReplacesARule(t *testing.T) {
	const old, now = "Omar Haddad gets the invoices by Friday.", "Omar Haddad gets the invoices by Monday."
	for _, verdict := range []Verdict{VerdictUpdates, VerdictSame, VerdictContradicts} {
		t.Run(string(verdict), func(t *testing.T) {
			r := newPeopleRig(t, PeopleDirsOn)
			r.f.UseScopes(ScopesOn)
			r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
			rule := about("Omar Haddad", old)
			rule.Part, rule.Source = KindRule, Internal("t")
			r.save(rule)
			r.m.reconcile, r.m.reconcileCfg.Merge = &decider{verdict: verdict, of: "Friday", p: 1}, true
			fact := about("Omar Haddad", now)
			fact.Source = Internal("t")
			if _, err := r.m.Save(context.Background(), fact); err != nil {
				t.Fatal(err)
			}
			if err := r.f.FlushOutbox(context.Background()); err != nil {
				t.Fatal(err)
			}
			docs := r.docs()
			rules := docs["facts/people/omar-haddad/rules.md"]
			delete(docs, "facts/people/omar-haddad/rules.md")
			if !strings.Contains(rules, old) || strings.Contains(rules, now) {
				t.Fatalf("the fact took the rule's place: %q", rules)
			}
			if !strings.Contains(strings.Join(slices.Collect(maps.Values(docs)), " "), now) {
				t.Fatalf("the fact is nowhere: %q", docs)
			}
		})
	}
}
