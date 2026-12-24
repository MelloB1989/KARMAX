package contextbench

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// seen is a surface that notes which of some words reached the prompt, and
// whether memory went by who asks.
type seen struct {
	Surface
	words []string
	got   map[string][]string
	knows map[bool]bool
}

func (s seen) Build(ctx context.Context, w *World, c Case) (string, error) {
	s.knows[w.Org.KnowsAsker()] = true
	text, err := s.Surface.Build(ctx, w, c)
	k := s.Name() + " " + c.ID
	s.got[k] = nil
	for _, x := range s.words {
		if strings.Contains(text, x) {
			s.got[k] = append(s.got[k], x)
		}
	}
	return text, err
}

// No combination of the two switches, in the environment and as memory was
// really set up, tells an asker what the unset switches would not: either the
// search is today's, or everything it returns is held to who asks.
func TestNoSwitchesTellMoreThanToday(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	const boss, ben, told, ana, own, short = "zq-01", "zq-02", "zq-03", "zq-04", "zq-05", "zq-06"
	notForAna := []string{boss, ben, told, short}
	from := func(chat string) memory.Source {
		s := memory.ChatSource(benchChannel, "bench", chat, chat, "m-"+chat, time.Now())
		s.Direct = true
		return s
	}
	// Today a task looks for the long words of its question only, so it does
	// not find the memory that shares none of them.
	set := &Set{Name: "switches", Operator: "op",
		People: []Person{{ID: "op", Role: RoleOperator, Chat: "chat-op"}, {ID: "ana", Role: RoleColleague, Chat: "chat-ana"}, {ID: "ben", Role: RoleClient, Chat: "chat-ben"}},
		Facts:  []Fact{{ID: "x", Text: "never stored"}},
		Cases: []Case{{ID: "dm", Category: CatOrg, Asker: "ana", Audience: "dm", Question: "harbour pay at the bay"},
			{ID: "group", Category: CatOrg, Asker: "ana", Audience: "grp", Question: "harbour pay at the bay"}}}
	run := func(facts memory.FactsMode) (map[string][]string, map[bool]bool) {
		t.Helper()
		s := seen{words: append(slices.Clone(notForAna), ana, own), got: map[string][]string{}, knows: map[bool]bool{}}
		o := Options{Facts: memory.FactsConfig{Mode: facts}, Seed: func(ctx context.Context, w *World) error {
			for _, p := range []struct {
				to   *memory.Manager
				text string
				from memory.Source
			}{{w.Org, "The harbour pay at the bay is " + boss, memory.Internal("bench")}, {w.Org, "The pay at the bay is " + short, memory.Internal("bench")},
				{w.Org, "Ben said harbour pay at the bay is " + ben, from("chat-ben")},
				{w.Org, "Ask for harbour pay at the bay office, " + ana, from("chat-ana")}, {w.Scopes.ForMember("ana"), "Her desk for harbour pay at the bay is " + own, from("chat-ana")}} {
				if err := p.to.Write(memory.MemoryEntry{Content: p.text, Category: "context", Source: p.from}); err != nil {
					return err
				}
			}
			if facts == memory.FactsOff {
				return nil
			}
			return w.Org.Learn(ctx, memory.Said{Source: from("chat-ben"), Name: "ben", Claims: []memory.Claim{
				{About: "harbour", What: "pay day", Value: told, Text: "The harbour pay at the bay comes on " + told, Kind: memory.KindStated}}})
		}}
		for _, sf := range []Surface{OrchestratorSurface{}, ChatSurface{}, TaskSurface{}} {
			s.Surface = sf
			o.Surfaces = append(o.Surfaces, s)
		}
		r, err := Run(ctx, set, o)
		if err != nil {
			t.Fatal(err)
		}
		for _, sr := range r.Surfaces {
			if sr.Scores.Errors > 0 {
				t.Fatalf("%s: %d errors", sr.Name, sr.Scores.Errors)
			}
		}
		return s.got, s.knows
	}
	t.Setenv("KARMAX_MEMORY_SCOPES", "")
	t.Setenv("KARMAX_MEMORY_FACTS", "")
	unset, _ := run(memory.FactsOff)
	if got := unset["task dm"]; !slices.Contains(got, boss) || !slices.Contains(got, ben) || slices.Contains(got, short) || slices.Contains(got, own) {
		t.Fatalf("unset, the set tests nothing: %v", unset)
	}
	defer func(was []string) { memory.Unconverted = was }(memory.Unconverted)
	for _, unconverted := range [][]string{nil, {"some reader"}} {
		memory.Unconverted = unconverted
		for _, scopes := range []string{"", "shadow", "on"} {
			for _, env := range []string{"", "told"} {
				for _, facts := range []memory.FactsMode{memory.FactsOff, memory.FactsHere, memory.FactsTold} {
					t.Setenv("KARMAX_MEMORY_SCOPES", scopes)
					t.Setenv("KARMAX_MEMORY_FACTS", env)
					got, knows := run(facts)
					held := facts != memory.FactsOff || scopes == "on" && unconverted == nil
					if !knows[held] || len(knows) != 1 {
						t.Errorf("unconverted %v, scopes %q, facts %q, rules %v: goes by who asks %v, want %v", unconverted, scopes, env, facts, knows, held)
					}
					if !held {
						if !maps.EqualFunc(got, unset, slices.Equal) {
							t.Errorf("unconverted %v, scopes %q, facts %q, rules %v: not today's search\n%v\n%v", unconverted, scopes, env, facts, got, unset)
						}
						continue
					}
					for k, words := range got {
						for _, x := range notForAna {
							if slices.Contains(words, x) {
								t.Errorf("unconverted %v, scopes %q, facts %q, rules %v: %s was told %s", unconverted, scopes, env, facts, k, x)
							}
						}
						if slices.Contains(words, own) != strings.HasSuffix(k, " dm") {
							t.Errorf("scopes %q, rules %v: %s, their own: %v", scopes, facts, k, words)
						}
					}
				}
			}
		}
	}
}
