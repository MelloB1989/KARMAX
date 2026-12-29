package runtime

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/contextbench"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/pack"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
)

// What each part of a pack brings, and what it costs, over the bench's made-up
// organisation. A part is worth its place where it brings needed facts for at
// most a tenth more tokens than there are today.

// sentTurn keeps what a turn would have sent to its session.
type sentTurn struct {
	mu   sync.Mutex
	text string
	done chan struct{}
}

func (s *sentTurn) Send(ctx context.Context, _, _, text string) (agent.HarnessTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.text == "" { // else the agent asks again why nothing was done
		s.text = text
		close(s.done)
	}
	return agent.HarnessTurn{Available: true, Text: contextbench.DefaultDecision}, nil
}

// without is a turn less the blocks under these headings.
func without(text string, headings ...string) string {
	for _, h := range headings {
		i := strings.Index(text, h)
		if i < 0 {
			continue
		}
		rest := text[i+len(h):]
		end := len(rest)
		for _, stop := range []string{"\n## ", "\n---\n"} {
			if j := strings.Index(rest, stop); j >= 0 {
				end = min(end, j+1)
			}
		}
		text = text[:i] + rest[end:]
	}
	return text
}

func TestBenchPackParts(t *testing.T) {
	if testing.Short() {
		t.Skip("runs every case of the bench")
	}
	set, err := contextbench.FakeOrg()
	if err != nil {
		t.Fatal(err)
	}
	st, f := packStore(t)
	_, a := packRig(t, st, f)
	f.UseScopes(memory.ScopesOn)
	mem := f.For(packAgent, packAgent)
	if err := mem.WriteProfile(set.Profile); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	chats, roles := map[string]string{}, map[string]string{}
	for _, p := range set.People {
		chats[p.ID], roles[p.ID] = p.Chat, p.Role
	}
	rec := work.New(st, work.Options{Mode: work.On})
	needle, itemOf := map[string]string{}, map[string]string{}
	for _, fact := range set.Facts {
		if needle[fact.ID] = fact.Needle; fact.Needle == "" {
			needle[fact.ID] = fact.Text
		}
		src := memory.Internal("test")
		if fact.Owner != "" {
			src = memory.ChatSource("test", "me", chats[fact.Owner], chats[fact.Owner], "1", time.Time{})
		}
		tags := fact.Tags
		// A fact that is the state of a piece of work is on record as one.
		if state, ok := strings.CutPrefix(fact.Text, "Work item: "); ok {
			title, state, _ := strings.Cut(state, ". ")
			_, status, _ := strings.Cut(state, "Status ")
			needle[fact.ID], _, _ = strings.Cut(status, ". ") // a record says it in its own words
			needle[fact.ID] = strings.TrimSuffix(needle[fact.ID], ".")
			waits, summary := needle[fact.ID], strings.Replace(state, " Status "+needle[fact.ID]+".", "", 1)
			placed, err := rec.Create(ctx, work.Event{ID: fact.ID, Title: title, What: "it began", Arrival: work.Arrival{Accounts: []string{work.AccountKey("test", "me")}}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rec.Update(memory.WithEveryMemory(ctx), placed.Item.ID, work.Actor{Kind: work.Operator}, work.Change{WaitingFor: &waits, Summary: &summary}); err != nil {
				t.Fatal(err)
			}
			itemOf[fact.ID], tags = placed.Item.ID, append(tags, "work:"+placed.Item.ID)
		}
		if err := mem.Write(memory.MemoryEntry{ID: fact.ID, Role: "fact", Content: fact.Text, Tags: tags, Source: src}); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()

	type sum struct{ n, tokens, needed, has, forbidden int }
	sums := map[string]*sum{}
	var order []string
	count := func(name string, c contextbench.Case, text string) {
		if len(c.MustHave) == 0 {
			name += ", nothing needed"
		}
		m := sums[name]
		if m == nil {
			m = &sum{}
			sums[name], order = m, append(order, name)
		}
		m.n++
		m.tokens += len(text) / 4
		for _, id := range c.MustHave {
			m.needed++
			if strings.Contains(text, needle[id]) {
				m.has++
			}
		}
		for _, id := range c.MustNot {
			if strings.Contains(text, needle[id]) {
				m.forbidden++
			}
		}
	}
	build := func(s pack.Session, parts ...string) string {
		o := pack.Options{Parts: parts, MemoryWait: 10 * time.Second, About: func() string { return set.Profile }}
		p, err := pack.New(rec, mem, o).Build(ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		return p.Text
	}
	const profile, recalled, recent = "## Operator profile ", "## What memory already holds about this\n", "## Recent Context\n"
	for _, c := range set.Cases {
		if chats[c.Asker] != "chat-op" {
			continue
		}
		s := &sentTurn{done: make(chan struct{})}
		a.SetHarnessBrain(agent.NewHarnessBrain(s, "agent:"+packAgent, "orchestrator", nil))
		if err := a.Send(message("chat-op", c.ID, c.Question)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-s.done:
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: no turn", c.ID)
		}
		s.mu.Lock()
		today := s.text
		s.mu.Unlock()
		op := pack.Session{ID: "bench", Kind: work.Orchestrator, Asker: memory.Asker{Operator: true, Conversation: "test:me/chat-op"}}
		count("a turn today", c, today)
		// The turn's own search asks for the whole question as one phrase, which
		// this local store never finds. A store that matches words does.
		found, err := mem.As(memory.Asker{Operator: true}).Search(ctx, memory.Query{Text: c.Question, TopK: 6})
		if err != nil {
			t.Fatal(err)
		}
		searched := recalled
		for _, r := range found {
			searched += "- " + r.Entry.Content + " (id: " + r.Entry.ID + ")\n"
		}
		count("a turn today, its search matching words", c, searched+today)
		count("a turn, its search matching words: every part on top", c, build(op, pack.Every...)+searched+today)
		count("a turn, item not known: lean", c, build(op)+today)
		count("a turn: every part on top", c, build(op, pack.Every...)+today)
		count("a turn: every part, no profile, no recent, no recalled", c, build(op, pack.Every...)+without(today, profile, recent, recalled))
		count("a turn: every part, no profile, no recent", c, build(op, pack.Every...)+without(today, profile, recent))
		count("a turn: other open work, no recent", c, build(op, pack.PartOthers)+without(today, recent))
		count("a turn: no recent", c, without(today, recent))
		for _, part := range pack.Every {
			count("a turn: only "+part+" on top", c, build(op, part)+today)
		}

		// The same question as a task, on the item it is about when there is one.
		task := store.Task{Title: c.Question, Goal: c.Question}
		round := taskBrief(task, policy.Default()) + taskPrompt(task)
		on := pack.Session{ID: "task:x", Kind: work.Task, Asker: memory.Asker{Operator: true}, AllCompanies: true}
		if len(c.MustHave) > 0 {
			on.Item = itemOf[c.MustHave[0]]
		}
		if on.Item != "" {
			count("a task on an item today", c, round)
			count("a task on an item: lean", c, build(on)+round)
			count("a task on an item, three rounds today", c, round+strings.Repeat(taskPrompt(task), 2))
			count("a task on an item, three rounds: lean", c, build(on)+round+strings.Repeat(taskPrompt(task), 2))
			count("a task on an item: every part", c, build(on, pack.Every...)+round)
		} else {
			count("a task on none today", c, round)
			count("a task on none: lean", c, build(on)+round)
			count("a task on none: every part", c, build(on, pack.Every...)+round)
		}
	}
	for _, name := range order {
		m := sums[name]
		t.Logf("%-58s %3d: %5d tokens, needed facts %2d of %2d, forbidden %d", name, m.n, m.tokens/m.n, m.has, m.needed, m.forbidden)
	}
}
