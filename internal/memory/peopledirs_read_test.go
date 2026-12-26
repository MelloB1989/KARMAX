package memory

import (
	"context"
	"strings"
	"testing"
	"time"
)

// pages is what a turn of who reads first, by path, as one text.
func (r *peopleRig) pages(who Asker, text string) map[string]string {
	r.t.Helper()
	out := map[string]string{}
	for _, p := range r.m.As(who).PersonPages(context.Background(), text) {
		out[p.Entry.ID] = p.Entry.Content
	}
	return out
}

func readRig(t *testing.T) *peopleRig {
	r := newPeopleRig(t, PeopleDirsOn)
	r.f.UseScopes(ScopesOn)
	r.person("omar", "Omar Haddad", []string{"contoso", "fabrikam"}, "whatsapp:15550001111@s.whatsapp.net")
	r.person("priya", "Priya Raman", []string{"contoso"}, "whatsapp:15550002222@s.whatsapp.net")
	r.alias("omar", "Omar bhai")
	// What the operator told about Omar, in their own chat.
	profile := about("Omar Haddad", "Omar Haddad heads delivery at Fabrikam.")
	profile.Part = KindProfile
	rule := about("Omar Haddad", "Never promise Omar Haddad a date without asking first.")
	rule.Part, rule.Source = KindRule, Internal("t")
	for _, e := range []MemoryEntry{profile, rule} {
		if got := r.save(e); !strings.HasPrefix(got, "facts/people/omar-haddad/") {
			t.Fatalf("filed at %s", got)
		}
	}
	// What Omar said himself, in his own chat.
	own := fromChat(about("Omar Haddad", "Omar Haddad goes by Omar bhai at work."), "whatsapp", "15550001111@s.whatsapp.net")
	own.Part = KindProfile
	if got := r.save(own); got != "facts/people/omar-haddad/profile.md" {
		t.Fatalf("filed at %s", got)
	}
	return r
}

// A turn for the operator that names a person reads their profile and their
// rules first.
func TestTheOperatorReadsProfileAndRulesFirst(t *testing.T) {
	r := readRig(t)
	got := r.pages(TheOperator, "what did Omar bhai say about the launch?")
	if !strings.Contains(got["facts/people/omar-haddad/profile.md"], "heads delivery at Fabrikam") ||
		!strings.Contains(got["facts/people/omar-haddad/rules.md"], "Never promise") {
		t.Fatalf("%v", got)
	}
	if len(r.pages(TheOperator, "what about Omar?")) != 0 {
		t.Fatal("a first name that is no alias named somebody")
	}
}

// The person themselves never sees the operator's rules about them, and of
// the profile only what they may be told.
func TestAPersonNeverReadsTheRulesAboutThem(t *testing.T) {
	r := readRig(t)
	omar := ChatSource("whatsapp", "", "15550001111@s.whatsapp.net", "15550001111@s.whatsapp.net", "m9", time.Now()).Asker()
	got := r.pages(omar, "hi")
	if _, ok := got["facts/people/omar-haddad/rules.md"]; ok {
		t.Fatalf("rules shown to the person: %v", got)
	}
	if p := got["facts/people/omar-haddad/profile.md"]; !strings.Contains(p, "goes by Omar bhai") || strings.Contains(p, "heads delivery") {
		t.Fatalf("profile as the person reads it: %q", p)
	}
}

// A colleague asking about another person reads none of the rules and none
// of what was said elsewhere.
func TestAColleagueAskingAboutAnotherSeesNoRules(t *testing.T) {
	r := readRig(t)
	priya := ChatSource("whatsapp", "", "15550002222@s.whatsapp.net", "15550002222@s.whatsapp.net", "m8", time.Now()).Asker()
	got := r.pages(priya, "is Omar Haddad around today?")
	if _, ok := got["facts/people/omar-haddad/rules.md"]; ok {
		t.Fatalf("rules shown to a colleague: %v", got)
	}
	for _, c := range got {
		if strings.Contains(c, "heads delivery") || strings.Contains(c, "goes by") {
			t.Fatalf("a colleague read what was not said to them: %v", got)
		}
	}
}

// Nothing is read first with the switch in shadow, and a long profile is cut
// at a section's edge, newest kept.
func TestPagesAreSmallAndOnlyWhenOn(t *testing.T) {
	doc := "Opening.\n\n## a\n\n" + strings.Repeat("x", 900) + "\n\n## b\n\n" + strings.Repeat("y", 900) + "\n\n## c\n\nnewest"
	got := capSections(doc, 1000)
	if len(got) > 1000 || !strings.HasPrefix(got, "Opening.") || !strings.Contains(got, "## c") || strings.Contains(got, "## a") {
		t.Fatalf("%d %q", len(got), got[:min(80, len(got))])
	}
	r := newPeopleRig(t, PeopleDirsShadow)
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	if got := r.m.As(TheOperator).PersonPages(context.Background(), "Omar Haddad"); got != nil {
		t.Fatalf("%v", got)
	}
}

// One page, asked in a group: only what was said in that group shows, and no
// rules; a fact told to one company does not cross to a member of another.
func TestAPageInAGroupAndAcrossCompanies(t *testing.T) {
	r := readRig(t)
	group := ChatSource("whatsapp", "", "team@g.us", "15550002222@s.whatsapp.net", "g1", time.Now())
	said := about("Omar Haddad", "Omar Haddad runs the Friday standup.")
	said.Part, said.Source = KindProfile, group
	r.save(said)
	contoso := about("Omar Haddad", "Omar Haddad is the Contoso escalation contact.")
	contoso.Part, contoso.Source = KindProfile, Source{Channel: "slack", Audience: AudienceBoundary, Boundary: "contoso"}
	r.save(contoso)
	fabrikam := about("Omar Haddad", "Omar Haddad signs Fabrikam purchase orders.")
	fabrikam.Part, fabrikam.Source = KindProfile, Source{Channel: "slack", Audience: AudienceBoundary, Boundary: "fabrikam"}
	r.save(fabrikam)

	inGroup := r.pages(group.Asker(), "is Omar Haddad joining?")
	p := inGroup["facts/people/omar-haddad/profile.md"]
	if _, ok := inGroup["facts/people/omar-haddad/rules.md"]; ok || !strings.Contains(p, "Friday standup") ||
		strings.Contains(p, "heads delivery") || strings.Contains(p, "goes by") || strings.Contains(p, "Contoso escalation") {
		t.Fatalf("in the group: %v", inGroup)
	}

	member := Source{Channel: "slack", Chat: "D1", Person: "U1", Conversation: "slack:D1", Audience: "slack:D1", Boundary: "contoso", Direct: true}
	at := r.pages(member.Asker(), "who is Omar Haddad?")
	p = at["facts/people/omar-haddad/profile.md"]
	if !strings.Contains(p, "Contoso escalation") || strings.Contains(p, "Fabrikam purchase") || strings.Contains(p, "Friday standup") {
		t.Fatalf("a Contoso member: %v", at)
	}
	// The operator reads it all.
	all := r.pages(TheOperator, "Omar Haddad")["facts/people/omar-haddad/profile.md"]
	for _, s := range []string{"heads delivery", "goes by", "Friday standup", "Contoso escalation", "Fabrikam purchase"} {
		if !strings.Contains(all, s) {
			t.Errorf("the operator does not read %q", s)
		}
	}
}
