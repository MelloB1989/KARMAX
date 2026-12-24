package pack

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/work"
)

const (
	member   = "test:me/member"
	outsider = "test:me/outsider"
	group    = "test:me/group"
	operator = "test:me/operator"
)

// company writes facts of every kind, each naming in capitals who may see it.
func company(r *rig) {
	src := func(aud string) memory.Source { return memory.Source{Audience: aud, Boundary: "acme"} }
	mem := func(id, text string, s memory.Source) {
		r.memory("p"+id, text+" pinned.", ago(time.Hour), s, TagPinned)
		r.memory("i"+id, text+" about the item.", ago(time.Hour), s, "work:w_member", "work:w_shared", "work:w_outsider", "work:w_group", "work:w_op")
	}
	mem("1", "MEM-MEMBER", chat(member, "acme"))
	mem("2", "MEM-OUTSIDER", chat(outsider, "acme"))
	mem("3", "MEM-GROUP", chat(group, "acme"))
	mem("4", "MEM-OPERATOR", src(memory.AudienceOperator))
	mem("5", "MEM-EVERYONE", src(memory.AudienceBoundary))
	mem("6", "MEM-UNKNOWN", memory.Source{})
	mem("7", "MEM-GLOBEX", memory.Source{Audience: memory.AudienceBoundary, Boundary: "globex"})
	for i, c := range []struct{ id, audience, name string }{
		{"w_member", member, "MEMBER"}, {"w_outsider", outsider, "OUTSIDER"}, {"w_group", group, "GROUP"},
		{"w_op", work.AudienceOperator, "OPERATOR"}, {"w_shared", outsider, "SHARED"},
	} {
		r.item(work.Item{ID: c.id, Boundary: "acme", Audience: c.audience, Title: "TITLE-" + c.name, NextStep: "NEXT-" + c.name, WaitingFor: "WAIT-" + c.name,
			Summary: "SUMMARY-" + c.name, Owner: work.Owner{Kind: work.Task, Sessions: []string{"SESSION-" + c.name}}, LastEvent: work.LastEvent{At: ago(time.Duration(i) * time.Hour)}, Count: 1,
			Refs: []work.Ref{{Kind: work.RefTask, Key: "t-" + strings.ToLower(c.name)}}})
		r.event(c.id, "ev-"+c.id, c.audience, "EVENT-"+c.name, ago(0))
		r.note(work.Note{ID: "n_i" + c.id, Boundary: "acme", Audience: c.audience, Item: c.id, Text: "INOTE-" + c.name, CreatedAt: ago(0), ExpiresAt: ago(-time.Hour)})
		if c.id != "w_shared" {
			r.note(work.Note{ID: "n_b" + c.id, Boundary: "acme", Audience: c.audience, Text: "BNOTE-" + c.name, CreatedAt: ago(0), ExpiresAt: ago(-time.Hour)})
		}
	}
	// Two chats fed the shared item.
	r.event("w_shared", "ev-shared-member", member, "EVENT-MEMBER-SHARED", ago(0))
	r.item(work.Item{ID: "w_globex", Boundary: "globex", Audience: work.AudienceOperator, Title: "TITLE-GLOBEX", LastEvent: work.LastEvent{At: ago(0)}})
}

var marked = []string{"MEM-MEMBER", "MEM-OUTSIDER", "MEM-GROUP", "MEM-OPERATOR", "MEM-EVERYONE", "MEM-UNKNOWN", "MEM-GLOBEX",
	"TITLE-MEMBER", "TITLE-OUTSIDER", "TITLE-GROUP", "TITLE-OPERATOR", "TITLE-SHARED", "TITLE-GLOBEX",
	"NEXT-MEMBER", "NEXT-OUTSIDER", "NEXT-GROUP", "NEXT-OPERATOR", "NEXT-SHARED",
	"SUMMARY-MEMBER", "SUMMARY-OUTSIDER", "SUMMARY-GROUP", "SUMMARY-OPERATOR", "SUMMARY-SHARED",
	"EVENT-MEMBER", "EVENT-OUTSIDER", "EVENT-GROUP", "EVENT-OPERATOR", "EVENT-SHARED", "EVENT-MEMBER-SHARED",
	"INOTE-MEMBER", "INOTE-OUTSIDER", "INOTE-GROUP", "INOTE-OPERATOR", "INOTE-SHARED",
	"BNOTE-MEMBER", "BNOTE-OUTSIDER", "BNOTE-GROUP", "BNOTE-OPERATOR",
	"SESSION-MEMBER", "SESSION-OUTSIDER", "SESSION-GROUP", "SESSION-OPERATOR", "SESSION-SHARED",
	"Never deploy", "small studio"}

// says reports a mark as a word of its own.
func says(text, mark string) bool {
	for {
		i := strings.Index(text, mark)
		if i < 0 {
			return false
		}
		text = text[i+len(mark):]
		if text == "" || text[0] != '-' {
			return true
		}
	}
}

func TestAPackHoldsOnlyWhatItsAskerMaySee(t *testing.T) {
	with := func(s Session, f func(*Session)) Session { f(&s); return s }
	item := func(id string) func(*Session) { return func(s *Session) { s.Item = id } }
	op := Session{ID: "agent", Kind: work.Orchestrator, Asker: memory.Asker{Operator: true, Conversation: operator}}
	mine := func(who string) string {
		return "TITLE-" + who + " NEXT-" + who + " SUMMARY-" + who + " EVENT-" + who + " INOTE-" + who
	}
	for name, c := range map[string]struct {
		s Session
		// want is all a session with this asker is told; mem what memory adds
		// where the rule for memories is on, or needs no rule.
		want, mem string
	}{
		"the operator, in the company": {with(desk("acme"), item("w_op")),
			"TITLE-MEMBER TITLE-OUTSIDER TITLE-GROUP TITLE-SHARED SESSION-MEMBER SESSION-OUTSIDER SESSION-GROUP SESSION-OPERATOR SESSION-SHARED " + mine("OPERATOR") + " BNOTE-OPERATOR BNOTE-MEMBER BNOTE-OUTSIDER BNOTE-GROUP INOTE-MEMBER INOTE-OUTSIDER INOTE-GROUP INOTE-SHARED", ""},
		"a member":                                {with(asks(member), item("w_member")), mine("MEMBER"), "MEM-MEMBER"},
		"one of the company's people":             {with(asks(member), func(s *Session) { s.Asker.Boundary, s.Item = "acme", "w_member" }), mine("MEMBER") + " BNOTE-MEMBER", "MEM-MEMBER MEM-EVERYONE"},
		"a member, of nothing known":              {asks(member), "", "MEM-MEMBER"},
		"a member, by the item's task":            {with(asks(member), func(s *Session) { s.Refs = []work.Ref{{Kind: work.RefTask, Key: "t-member"}} }), mine("MEMBER"), "MEM-MEMBER"},
		"a member, by another chat's task":        {with(asks(member), func(s *Session) { s.Refs = []work.Ref{{Kind: work.RefTask, Key: "t-outsider"}} }), "", "MEM-MEMBER"},
		"a member, said to ask about all":         {with(asks(member), func(s *Session) { s.AllCompanies = true }), "", "MEM-MEMBER"},
		"an outsider":                             {with(asks(outsider), item("w_outsider")), mine("OUTSIDER"), "MEM-OUTSIDER"},
		"a group":                                 {with(asks(group), item("w_group")), mine("GROUP"), "MEM-GROUP"},
		"a member asking about another chat's":    {with(asks(member), item("w_outsider")), "", "MEM-MEMBER"},
		"a member asking about the operator's":    {with(asks(member), item("w_op")), "", "MEM-MEMBER"},
		"a member asking about one two chats fed": {with(asks(member), item("w_shared")), "EVENT-MEMBER-SHARED", "MEM-MEMBER"},
		"its first chat asking about it":          {with(asks(outsider), item("w_shared")), "EVENT-SHARED INOTE-SHARED", "MEM-OUTSIDER"},
		"nobody known":                            {asks(""), "", ""},
		"nobody known, asking by name":            {with(asks(""), item("w_member")), "", ""},
		"a chat called operator":                  {with(asks(work.AudienceOperator), item("w_op")), "", ""},
		"a chat called boundary":                  {with(asks(memory.AudienceBoundary), item("w_op")), "", ""},
		"a stranger's chat":                       {asks("test:me/new"), "", ""},
	} {
		for scopes, on := range map[memory.Scoping]bool{memory.ScopesOff: false, memory.ScopesShadow: false, memory.ScopesOn: true} {
			r := newRig(t, scopes)
			company(r)
			p := r.build(c.s)
			want := map[string]bool{}
			for _, w := range strings.Fields(c.want) {
				want[w] = true
			}
			if on {
				for _, w := range strings.Fields(c.mem) {
					want[w] = true
				}
			}
			if c.s.Asker.Operator {
				for _, w := range []string{"Never deploy", "small studio", "MEM-MEMBER", "MEM-OUTSIDER", "MEM-GROUP", "MEM-OPERATOR", "MEM-EVERYONE", "MEM-UNKNOWN"} {
					want[w] = true
				}
				if !on {
					want["MEM-GLOBEX"] = says(p.Text, "MEM-GLOBEX") // it does not say whose it is until scopes are on
				}
			}
			for _, m := range marked {
				if got := says(p.Text, m); got != want[m] {
					t.Errorf("%s, scopes %v: %s told = %v, want %v\n%s", name, scopes, m, got, want[m], p.Text)
				}
			}
		}
	}
	r := newRig(t, memory.ScopesOn)
	company(r)
	text := r.build(op).Text
	for _, w := range []string{"TITLE-GLOBEX", "(globex)", "TITLE-MEMBER", "MEM-OPERATOR", "MEM-GLOBEX"} {
		if !strings.Contains(text, w) {
			t.Errorf("the operator's own chat is not told %s:\n%s", w, text)
		}
	}
}

// How many others there are is itself something to keep from a chat.
func TestSomebodyElseIsNotToldHowMuchThereIs(t *testing.T) {
	r := newRig(t, memory.ScopesOn)
	company(r)
	for _, who := range []string{member, outsider, group} {
		if text := r.build(asks(who)).Text; strings.Contains(text, "more not shown") || strings.Contains(text, "Latest 1 of") {
			t.Errorf("%s: %s", who, text)
		}
	}
}
