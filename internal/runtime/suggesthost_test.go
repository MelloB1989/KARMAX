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
	m.setRoster("gchat", func(chatmemory.Chat) comms.Roster {
		return membersOf{People: []string{"users/100", "users/200", "users/300"}}
	})
	r := m.withRoster("gchat", ownChats{users: []string{"users/100", "users/200"}, known: true}).(chatmemory.Roster)
	if room, ok := r.Readers(context.Background(), chatmemory.Chat{}); !ok || strings.Join(room.Members, " ") != "users/100 users/300" {
		t.Errorf("%+v %v", room, ok)
	}
	r = m.withRoster("gchat", ownChats{users: []string{"users/100"}}).(chatmemory.Roster)
	if room, ok := r.Readers(context.Background(), chatmemory.Chat{}); ok {
		t.Errorf("a login nobody can place, and yet %+v", room)
	}
}
