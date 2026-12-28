package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/memsuggest"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// suggester is one over a store with two members, whose decision model would
// share everything.
func suggester(t *testing.T, fail *error) (*memorySuggester, *store.Store, *int) {
	t.Helper()
	t.Setenv(memoryRoutingSwitch, "suggest")
	s, calls := testStore(t), new(int)
	for _, m := range []store.Member{
		{ExternalKind: "gchat", ExternalID: "ram@example.com", Member: "ram", Name: "Ram Example"},
		{ExternalKind: "gchat", ExternalID: "sita@example.com", Member: "sita", Name: "Sita Example"},
	} {
		if err := s.MapMember(m); err != nil {
			t.Fatal(err)
		}
	}
	m := newMemorySuggester(s, "main", []string{"KARMAX", "Pip"}, map[string]string{"acme": "acme-shared"}, func() *KarmaxRuntime { return nil }, zap.NewNop())
	m.ask = func() memsuggest.Asker {
		return func(context.Context, any, jev.Questions) (*jev.Result, error) {
			*calls++
			if *fail != nil {
				return nil, *fail
			}
			return &jev.Result{Answers: jev.Answers{
				"aud":     {Type: jev.TypeChoice, Choice: memsuggest.ForShared, Probabilities: map[string]float64{memsuggest.ForShared: .99}},
				"private": {Type: jev.TypeNoul, Noul: .01}}}, nil
		}
	}
	return m, s, calls
}

func spaceFact(text string) memory.MemoryEntry {
	src := memory.ChatSource("gchat", "", "spaces/x", "", "m1", time.Now())
	src.Group, src.Several = true, true
	return memory.MemoryEntry{Content: text, Tags: []string{"fennel", "gchat"}, Source: src}
}

func saidBy(who, text string) chatmemory.AudienceClaim {
	return chatmemory.AudienceClaim{Said: []chatmemory.AudienceSaid{{Writer: who, Text: text}}, Wrote: []string{who}}
}

func routes(t *testing.T, s *store.Store) []store.MemoryRouteRow {
	t.Helper()
	rows, err := s.MemoryRoutesSince(0)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestSuggestingIsOffUnlessItIsAskedFor(t *testing.T) {
	for _, v := range []string{"", "off", "shadow", "nonsense"} {
		t.Setenv(memoryRoutingSwitch, v)
		m := newMemorySuggester(testStore(t), "main", nil, nil, nil, zap.NewNop())
		var cfg chatmemory.Config
		m.tune(&cfg, nil)
		if m != nil || cfg.Audience != nil {
			t.Errorf("%q turns it on", v)
		}
	}
}

func TestAFactIsRecordedWithoutItsWords(t *testing.T) {
	var fail error
	m, s, calls := suggester(t, &fail)
	var cfg chatmemory.Config
	m.tune(&cfg, func(chatmemory.Chat) string { return "acme" })
	text := "The Fennel project ships on Monday."
	cfg.Audience(context.Background(), spaceFact(text), saidBy("ram@example.com", text))
	rows := routes(t, s)
	if len(rows) != 1 || *calls != 1 {
		t.Fatalf("%d rows, %d calls", len(rows), *calls)
	}
	r := rows[0]
	if r.Mode != "suggest" || r.Namespace != "main" || r.Audience != memsuggest.ForShared || r.Fact != memory.FactHash(text) || !strings.Contains(r.Decision, `"boundary":"acme"`) {
		t.Errorf("%+v", r)
	}
	if strings.Contains(r.Decision+r.Source+r.Handle, "Fennel") {
		t.Errorf("the record holds the words: %+v", r)
	}
}

func TestWhatIsNotForEverybodyCostsNoCall(t *testing.T) {
	var fail error
	m, s, calls := suggester(t, &fail)
	ctx, text := context.Background(), "The Fennel project ships on Monday."
	direct := spaceFact(text)
	direct.Source.Group = false
	narrowed := saidBy("ram@example.com", text)
	narrowed.Narrowed = true
	m.filed(ctx, direct, saidBy("ram@example.com", text), "acme")
	few := spaceFact(text)
	few.Source.Several = false
	m.filed(ctx, few, saidBy("ram@example.com", text), "acme")
	m.filed(ctx, spaceFact(text), narrowed, "acme")
	m.filed(ctx, spaceFact(text), saidBy("ram@example.com", text), "")      // nobody said whose the chat is
	m.filed(ctx, spaceFact(text), saidBy("ram@example.com", text), "other") // no shared section
	m.filed(ctx, spaceFact(text), saidBy("ram@example.com", "Between us: "+text), "acme")
	m.filed(ctx, spaceFact("Pip keeps the Fennel invoices for a year."), saidBy("ram@example.com", ""), "acme")
	rows := routes(t, s)
	if len(rows) != 7 || *calls != 0 {
		t.Fatalf("%d rows, %d calls", len(rows), *calls)
	}
	for _, r := range rows {
		if r.Audience == memsuggest.ForShared || strings.Contains(r.Decision, "suggested") {
			t.Errorf("%+v", r)
		}
	}
}

func TestTheReadersWordNarrows(t *testing.T) {
	var fail error
	m, s, _ := suggester(t, &fail)
	text, yes := "The Fennel budget is settled.", true
	c := saidBy("ram@example.com", text)
	c.Audience, c.For, c.Private = "people", []string{"Sita Example", "Nobody Known"}, new(bool)
	m.filed(context.Background(), spaceFact(text), c, "acme")
	c.Audience, c.Private = "unsure", &yes
	m.filed(context.Background(), spaceFact(text), c, "acme")
	rows := routes(t, s)
	if len(rows) != 2 {
		t.Fatalf("%+v", rows)
	}
	got := rows[0].Decision + rows[1].Decision
	if rows[0].Audience != memsuggest.ForPeople || rows[1].Audience != memsuggest.ForPeople || !strings.Contains(got, `"members":["sita"]`) || !strings.Contains(got, `"members":["ram"]`) {
		t.Errorf("%s", got)
	}
}

func TestWithoutTheDecisionModelNothingIsRecordedAndItIsLeftAlone(t *testing.T) {
	fail := errors.New("away")
	m, s, calls := suggester(t, &fail)
	text := "The Fennel project ships on Monday."
	for range 3 {
		m.filed(context.Background(), spaceFact(text), saidBy("ram@example.com", text), "acme")
	}
	if n := len(routes(t, s)); n != 0 || *calls != 1 {
		t.Errorf("%d rows, %d calls", n, *calls)
	}
	fail = nil
	m.rest = time.Time{}
	m.filed(context.Background(), spaceFact(text), saidBy("ram@example.com", text), "acme")
	if n := len(routes(t, s)); n != 1 {
		t.Errorf("%d rows once it answers again", n)
	}
}

type membersOf comms.Members

func (m membersOf) Members(context.Context, string) (comms.Members, bool, error) {
	return comms.Members(m), true, nil
}

type noChats struct{ chatmemory.Source }

func TestTheSuggesterKnowsThePersonsInAChat(t *testing.T) {
	var fail error
	m, _, _ := suggester(t, &fail)
	m.setRoster("gchat", nil)
	if src := m.withRoster("gchat", noChats{}); src != (noChats{}) {
		t.Errorf("a roster nobody has: %T", src)
	}
	place(t, m, "gchat", "users/1", "one", "", "users/2", "two", "", "users/app", "app", "")
	m.setRoster("gchat", func(chatmemory.Chat) comms.Roster {
		return membersOf{People: []string{"users/1", "users/2", "users/app"}, Apps: []string{"users/app"}}
	})
	r, ok := m.withRoster("gchat", noChats{}).(chatmemory.Roster)
	if !ok {
		t.Fatal("no roster")
	}
	room, ok := r.Readers(context.Background(), chatmemory.Chat{ID: "spaces/x"})
	if !ok || strings.Join(room.Members, " ") != "users/1 users/2" {
		t.Errorf("%+v %v", room, ok)
	}
	var off *memorySuggester
	off.setRoster("gchat", nil)
	if src := off.withRoster("gchat", noChats{}); src != (noChats{}) {
		t.Errorf("wrapped while off: %T", src)
	}
}

// Whom only the reader of the chat named is not told to the decision model.
func TestWhoIsOnlyInTheMessagesIsNotSent(t *testing.T) {
	var fail error
	m, _, _ := suggester(t, &fail)
	c := saidBy("ram@example.com", "Tell Sita: Fennel ships on Monday.")
	c.Audience, c.For = "people", []string{"Sita Example"}
	set, asked, err := m.asked(spaceFact("Fennel ships on Monday."), c, "acme")
	if err != nil || len(set.Candidates) != 2 || set.Candidates[0].Unsaid || !set.Candidates[1].Unsaid || len(asked.Reader.For) != 1 {
		t.Fatalf("%+v %+v %v", set, asked, err)
	}
	set, _, err = m.asked(spaceFact("Sita Example ships Fennel on Monday."), c, "acme")
	if err != nil || len(set.Candidates) != 2 || set.Candidates[1].Unsaid {
		t.Errorf("%+v %v", set, err)
	}
}

type ownChats struct {
	chatmemory.Source
	users []string
	known bool
}

func (o ownChats) Own(context.Context) ([]string, bool) { return o.users, o.known }

// The operator in a space with two logins and one colleague is not three.
func TestTheOperatorsLoginsAreOnePerson(t *testing.T) {
	var fail error
	m, _, _ := suggester(t, &fail)
	place(t, m, "gchat", "users/100", "quinn", "", "users/300", "asha", "")
	m.setRoster("gchat", func(chatmemory.Chat) comms.Roster {
		return membersOf{People: []string{"users/100", "users/200", "users/300"}}
	})
	r := m.withRoster("gchat", ownChats{users: []string{"users/100", "users/200"}, known: true}).(chatmemory.Roster)
	if room, ok := r.Readers(context.Background(), chatmemory.Chat{}); !ok || strings.Join(room.Members, " ") != "users/300 users/200" {
		t.Errorf("%+v %v", room, ok)
	}
}

// A login of the operator that is not read for Chat stops nothing: it counts
// for nobody, or for the operator when the directory says so.
func TestAnUnreadLoginOfTheOperatorIsNobodyElse(t *testing.T) {
	for name, c := range map[string]struct {
		unread []string // how the directory places it
		room   string
		want   int
	}{
		"not placed, one colleague":     {nil, "users/100 users/200 users/300", 2},
		"not placed, two colleagues":    {nil, "users/100 users/200 users/300 users/400", 3},
		"the operator's, one colleague": {[]string{"users/200", "quinn", ""}, "users/100 users/200 users/300", 2},
		"the operator's, in it alone":   {[]string{"users/200", "quinn", ""}, "users/200 users/300 users/400", 3},
	} {
		t.Run(name, func(t *testing.T) {
			var fail error
			m, _, _ := suggester(t, &fail)
			place(t, m, "gchat", append([]string{"users/100", "quinn", "", "users/300", "asha", "", "users/400", "ravi", ""}, c.unread...)...)
			m.setRoster("gchat", func(chatmemory.Chat) comms.Roster { return membersOf{People: strings.Fields(c.room)} })
			r := m.withRoster("gchat", ownChats{users: []string{"users/100"}}).(chatmemory.Roster)
			if room, ok := r.Readers(context.Background(), chatmemory.Chat{}); !ok || len(room.Members) != c.want {
				t.Errorf("%+v %v, want %d", room, ok, c.want)
			}
		})
	}
}

// place maps accounts of a service to members: account, member, name, ...
func place(t *testing.T, m *memorySuggester, service string, rows ...string) {
	t.Helper()
	for i := 0; i+2 < len(rows); i += 3 {
		if err := m.store.MapMember(store.Member{ExternalKind: service, ExternalID: rows[i], Member: rows[i+1], Name: rows[i+2]}); err != nil {
			t.Fatal(err)
		}
	}
}

// Who is in a chat are different persons only where that is known.
func TestOnlyKnownAndDifferentPersonsCount(t *testing.T) {
	const op, op2, linked, asha, asha2, ravi, bot, guest = "15550001111", "15550001112", "15550002222", "15550003333", "15550003334", "15550004444", "15550005555", "15550006666"
	everybody := []string{
		op + "@s.whatsapp.net", "quinn", "Quinn Example",
		linked, "line", "",
		asha + "@s.whatsapp.net", "asha", "Asha Example",
		asha2, "asha", "Asha Example",
		ravi, "ravi", "Ravi Example",
		bot, "ci", "CI",
	}
	for name, c := range map[string]struct {
		rows, room []string
		want       int
	}{
		"three persons":                          {everybody, []string{op, asha, ravi}, 3},
		"KARMAX's own number":                    {everybody, []string{op, linked, asha}, 2},
		"one person with two numbers":            {everybody, []string{op, asha, asha2}, 2},
		"a bot of the people list":               {everybody, []string{op, asha, bot}, 2},
		"a guest nobody has placed":              {everybody, []string{op, asha, guest}, 2},
		"the operator's other number":            {append([]string{op2, "quinn", "Quinn Example"}, everybody...), []string{op, op2, asha}, 2},
		"the operator's number under a new name": {append([]string{op2, "q2", "Quinn Example"}, everybody...), []string{op, op2, asha}, 2},
		"one name twice":                         {append([]string{guest, "asha-2", "Asha  example"}, everybody...), []string{op, asha, guest}, 2},
		"the assistant as a member":              {append([]string{guest, "pip", "Pip"}, everybody...), []string{op, asha, guest}, 2},
		"an operator nobody has placed":          {everybody[3:], []string{op, asha, ravi}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			var fail error
			m, s, _ := suggester(t, &fail)
			who := identity.New("Quinn", []string{op + "@s.whatsapp.net"})
			who.SetLinked(linked + "@s.whatsapp.net")
			m.setIdentity(who)
			place(t, m, "whatsapp", c.rows...)
			if _, err := s.CreatePerson(store.Person{ID: "ci", Name: "CI", Role: string(identity.RoleBot), Member: "ci"}); err != nil {
				t.Fatal(err)
			}
			got, ok := m.persons(context.Background(), "whatsapp", noChats{}, comms.Members{People: c.room})
			if !ok || len(got) != c.want {
				t.Errorf("%v %v, want %d", got, ok, c.want)
			}
		})
	}
}

// With KARMAX_COMMS_REVISIONS the source is wrapped once more; the operator's
// logins are known all the same.
func TestTheOperatorsLoginsAreKnownBehindAnotherRoster(t *testing.T) {
	var fail error
	m, _, _ := suggester(t, &fail)
	place(t, m, "gchat", "users/100", "quinn", "")
	m.setRoster("gchat", func(chatmemory.Chat) comms.Roster {
		return membersOf{People: []string{"users/100", "users/200"}}
	})
	r := m.withRoster("gchat", rosterSource{Source: ownChats{users: []string{"users/100", "users/200"}}}).(chatmemory.Roster)
	if room, ok := r.Readers(context.Background(), chatmemory.Chat{}); !ok || strings.Join(room.Members, " ") != "users/200" {
		t.Errorf("%+v %v, want the operator once", room, ok)
	}
}
