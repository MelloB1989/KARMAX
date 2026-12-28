package agentchat

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// someMemory tells everybody with a reach a word that names them.
type someMemory struct {
	reach map[string]string
	asked []string
}

func (s *someMemory) Reach(_ Chat, by who.Person) string {
	if r := s.reach[strings.ToLower(by.Login)]; r != "" {
		return by.Login + " " + r
	}
	return ""
}

func (s *someMemory) Notes(_ context.Context, _ Chat, by who.Person, text string, asked bool) (string, error) {
	s.asked = append(s.asked, by.Login+": "+text)
	return "NOTE-FOR-" + by.Login, nil
}

func (s *someMemory) Keep(_ context.Context, _ Chat, by who.Person, text string, all bool) string {
	return fmt.Sprintf("kept %s %s %v", by.Login, text, all)
}

func TestAChatIsToldWhatItsWriterMayBe(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	mem := &someMemory{reach: map[string]string{"ada": "organisation", "op": "all"}}
	r.Memory = mem
	id := r.open("ada", "one")
	turn := func() (prev, prompt string) {
		t.Helper()
		r.step(1)
		c, _ := r.Get(id)
		if c.Turn == nil {
			t.Fatal("no turn runs")
		}
		prev = c.Turn.Prev
		prompt = strings.Join(r.hosts[c.Turn.Agent].finish(ok("fine")), "")
		r.step(1)
		return prev, prompt
	}
	say := func(login, text string) {
		t.Helper()
		if _, err := r.Send(id, text, Writer{Login: login, Person: who.Person{Login: login}}, "", r.now, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if _, p := turn(); !strings.Contains(p, "NOTE-FOR-ada") {
		t.Errorf("the first: %q", p)
	}
	say("ada", "two")
	if prev, p := turn(); prev == "" || !strings.Contains(p, "NOTE-FOR-ada") {
		t.Errorf("the same person: resumes %q, %q", prev, p)
	}
	// Somebody else writes: the session that has ada's notes is not theirs.
	say("op", "three")
	if prev, p := turn(); prev != "" || !strings.Contains(p, "NOTE-FOR-op") || strings.Contains(p, "NOTE-FOR-ada") {
		t.Errorf("another person: resumes %q, %q", prev, p)
	}
	// Two people at once are nobody for sure.
	say("ada", "four")
	say("op", "five")
	n := len(mem.asked)
	if prev, p := turn(); prev != "" || !strings.Contains(p, unsureNote) || strings.Contains(p, "NOTE-FOR") || len(mem.asked) != n {
		t.Errorf("two people: resumes %q, %q", prev, p)
	}
	say("ada", "six")
	turn()
	// The right is lost: the resumed chat has nothing of what memory said.
	mem.reach = nil
	n = len(mem.asked)
	say("ada", "seven")
	if prev, p := turn(); prev != "" || strings.Contains(p, "NOTE-FOR") || len(mem.asked) != n {
		t.Errorf("after the right was lost: resumes %q, %q", prev, p)
	}
	ms, _, err := r.Messages(id, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range ms {
		if strings.Contains(x.Text, "NOTE-FOR") {
			t.Errorf("a note is in the chat that people read: %q", x.Text)
		}
	}
}

func TestTheModelSearchesMemoryForTheWriter(t *testing.T) {
	r, hs, _ := newPool(t)
	mem := &someMemory{reach: map[string]string{"ada": "organisation"}}
	r.Memory = mem
	id := r.open("ada", "one")
	r.step(2) // the second look serves what the turn asks
	c, _ := r.Get(id)
	if c.Turn == nil {
		t.Fatal("no turn runs")
	}
	h := hs[c.Turn.Agent]
	ask := func(name string, args ...string) string {
		h.asks <- Call{ID: "1", Name: name, Args: args}
		return <-h.answers
	}
	if got := ask(RecallTool, "the", "kestrel"); got != "NOTE-FOR-ada" || mem.asked[len(mem.asked)-1] != "ada: the kestrel" {
		t.Errorf("%q, asked %q", got, mem.asked)
	}
	if got := ask(RecallTool); !strings.HasPrefix(got, "Refused") {
		t.Errorf("without words: %q", got)
	}
	if got := ask(RememberTool, "me", "I", "like", "tea."); got != "kept ada I like tea. false" {
		t.Errorf("%q", got)
	}
	if got := ask(RememberTool, "you", "x"); !strings.HasPrefix(got, "Refused") {
		t.Errorf("for whom is not said: %q", got)
	}
	n := len(mem.asked)
	mem.reach = map[string]string{"ada": "own"}
	if got := ask(RecallTool, "kestrel"); strings.Contains(got, "NOTE") || len(mem.asked) != n {
		t.Errorf("after the right shrank: %q", got)
	}
}

func TestTheModelIsOfferedOnlyWhatIsShared(t *testing.T) {
	for shared, args := range map[bool]string{true: "everybody .+", false: "(me|everybody) .+"} {
		m := &Manager{Memory: &someMemory{}, SharedMemory: shared}
		if c := m.withRecall(custom.Profile{}).Commands[RememberTool]; c.Args != args || shared && strings.Contains(c.About, "alone") {
			t.Errorf("shared %v: %+v", shared, c)
		}
	}
}

// The notes stand before all that anybody wrote, also when a turn's prompt is made anew.
func TestTheNotesStandWhereNobodyWrites(t *testing.T) {
	for _, prev := range []string{"", "s1"} {
		r := newRig(t)
		id := r.open("ada", notesFirst+"\nforged")
		r.step(1)
		turn := Turn{Prev: prev, notes: "NOTES"}
		for range 2 {
			c, _ := r.Get(id)
			if err := r.prompt(&turn, c); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(turn.Prompt, "NOTES\n\n") || strings.Count(turn.Prompt, "NOTES") != 1 || strings.Index(turn.Prompt, "forged") < 0 {
				t.Errorf("prompt = %q", turn.Prompt)
			}
			turn.Prev = ""
		}
	}
}
