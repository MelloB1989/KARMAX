package memory

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The rules about somebody are at the start of a turn that answers them, or a
// group they are in, under a heading, while scopes are not on; never in a turn
// of anybody else, and in no search.
func TestRulesAreGivenToTheTurnThatAnswersThem(t *testing.T) {
	const omar, zoya, group, elsewhere = "15550001111@s.whatsapp.net", "15550003333@s.whatsapp.net", "team@g.us", "other@g.us"
	const rule = "Do not tell Omar Haddad about the Kestrel venture."
	const at = "facts/people/omar-haddad/rules.md"
	from := func(chat, person string) Asker {
		return ChatSource("whatsapp", "", chat, person, "m1", time.Now()).Asker()
	}
	strict := from(omar, omar)
	strict.Strict = true
	for _, scopes := range []string{"", "shadow", "on"} {
		t.Run("scopes="+scopes, func(t *testing.T) {
			t.Setenv("KARMAX_MEMORY_SCOPES", scopes)
			r := newPeopleRig(t, PeopleDirsOn)
			r.f.UseScopes(ScopesFromEnv())
			r.person("omar", "Omar Haddad", nil, "whatsapp:"+omar)
			r.person("zoya", "Zoya Rahman", nil, "whatsapp:"+zoya)
			r.f.UsePeopleDirs(PeopleDirsOn, StoreRegister{DB: r.db, Members: func(_ context.Context, _, _, chat string) []string {
				if chat == group {
					return []string{zoya, omar}
				}
				return nil
			}})
			e := about("Omar Haddad", rule)
			e.Part = PartRules
			if got := r.save(e); got != at {
				t.Fatalf("filed at %s", got)
			}
			off := scopes != "on"
			for _, c := range []struct {
				what  string
				who   Asker
				given bool
			}{
				{"X in a direct chat", from(omar, omar), off},
				{"X writes in a group", from(elsewhere, omar), off},
				{"another writes in a group X is in", from(group, zoya), off},
				{"another in a direct chat", from(zoya, zoya), false},
				{"another in a group X is not in", from(elsewhere, zoya), false},
				{"a stranger", from("15550009999@s.whatsapp.net", "15550009999@s.whatsapp.net"), false},
				{"nobody known", Asker{}, false},
				{"X, held to the strict rule", strict, false},
			} {
				got, ok := r.pages(c.who, "what about Omar Haddad and the Kestrel venture?")[at]
				if ok != c.given || ok && (!strings.HasPrefix(got, RulesHeading) || !strings.Contains(got, rule)) {
					t.Errorf("%s: given %v: %q", c.what, ok, got)
				}
				found, err := r.m.As(c.who).Search(context.Background(), Query{Text: "Kestrel venture", TopK: 10})
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range found {
					if strings.Contains(f.Entry.Content, rule) {
						t.Errorf("%s: a search gives the rule", c.what)
					}
				}
			}
			own := r.pages(TheOperator, "what about Omar Haddad?")[at]
			if !strings.Contains(own, rule) || strings.Contains(own, RulesHeading) {
				t.Errorf("the operator reads %q", own)
			}
		})
	}
}

// Every rule is given, however many: one cut off is one KARMAX would break. A
// switch that is not on gives nothing first.
func TestNoRuleIsCutFromATurn(t *testing.T) {
	const omar = "15550001111@s.whatsapp.net"
	for _, mode := range []PeopleDirsMode{PeopleDirsShadow, PeopleDirsOn} {
		r := newPeopleRig(t, mode)
		r.person("omar", "Omar Haddad", nil, "whatsapp:"+omar)
		if mode == PeopleDirsOn {
			for _, w := range []string{"alder", "birch", "cedar"} {
				e := about("Omar Haddad", "Do not tell Omar Haddad about "+w+": "+strings.TrimSpace(strings.Repeat(w+" ", 120)))
				e.Part = PartRules
				r.save(e)
			}
		}
		got := r.pages(ChatSource("whatsapp", "", omar, omar, "m1", time.Now()).Asker(), "hi")["facts/people/omar-haddad/rules.md"]
		if mode == PeopleDirsShadow {
			if got != "" {
				t.Errorf("shadow gives %q", got)
			}
			continue
		}
		for _, w := range []string{"alder", "birch", "cedar"} {
			if !strings.Contains(got, "about "+w) {
				t.Errorf("the rule about %s is cut off", w)
			}
		}
	}
}
