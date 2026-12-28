package memory

import (
	"context"
	"testing"
	"time"
)

// That a chat is of several people is not stored, so its own notes, read again,
// are known by who asks.
func TestAGroupKnowsItsOwnNotesWhenTheyAreReadAgain(t *testing.T) {
	marked := func(channel, chat string) Source {
		s := ChatSource(channel, "ops@example.com", chat, "u", "m", time.Now())
		s.Group = true
		return s
	}
	const said = "Merlin deploys on Friday."
	for channel, chat := range map[string]string{"gchat": "spaces/A", "mail": "thread-1"} {
		group := marked(channel, chat)
		alone := group
		alone.Group = false
		washed := group
		washed.Apart = true
		for name, x := range map[string]struct {
			records []Source
			asks    Source
			own     bool
		}{
			"its own":                       {[]Source{group}, group, true},
			"its own, after a direct chat":  {[]Source{washed}, group, false},
			"another group's":               {[]Source{marked(channel, "other")}, group, false},
			"a direct chat's":               {[]Source{directChat()}, group, false},
			"no known conversation":         {[]Source{nobodyKnows}, group, false},
			"asked by one not known as one": {[]Source{group}, alone, false},
		} {
			g := somePeople(t).Global()
			for _, r := range x.records {
				if err := g.Write(MemoryEntry{Content: said, Category: "context", Source: r}); err != nil {
					t.Fatal(err)
				}
			}
			rows, err := g.As(TheOperator).FindRows(context.Background(), "Merlin", 5)
			if err != nil || len(rows) != 1 {
				t.Fatalf("%s: %+v %v", name, rows, err)
			}
			id := rows[0].ID
			ok := func(s Source) bool { return !s.apart() && !s.Unsure }

			// Saved again or corrected by the chat, asked with and without its context.
			for _, ctx := range []context.Context{context.Background(), WithSource(context.Background(), x.asks)} {
				old, err := g.SourceOfFactsIn(ctx, []string{id})
				if err != nil {
					t.Fatal(err)
				}
				if got := ok(x.asks.AfterFact(old)); got != x.own {
					t.Errorf("%s, %s: its own when saved again: %v, want %v", channel, name, got, x.own)
				}
			}
			// Shown to a turn of the chat.
			ctx := InTurn(WithSource(context.Background(), x.asks), new(Turn))
			g.shown(ctx, []MemoryEntry{{ID: id, Content: said}})
			if got := ok(x.asks.AfterTurn(ctx)); got != x.own {
				t.Errorf("%s, %s: its own after it was shown: %v, want %v", channel, name, got, x.own)
			}
			// Recalled by the rule.
			who := x.asks.Asker()
			who.Strict = true
			got, err := g.Recall(context.Background(), Query{Text: "Merlin", TopK: 5, Exact: true}, who)
			if err != nil {
				t.Fatal(err)
			}
			if x.own && (len(got.Results) != 1 || !ok(got.Results[0].Entry.Source)) {
				t.Errorf("%s, %s: recalled %+v", channel, name, got.Results)
			}
			for _, r := range got.Results {
				if !x.own && ok(x.asks.AfterFact(r.Entry.Source)) {
					t.Errorf("%s, %s: recalled as its own: %+v", channel, name, r.Entry.Source)
				}
			}
		}
	}
}

// A note of two facts, or one said twice, has several records of the same chat.
func TestSeveralRecordsOfOneGroupAreItsOwn(t *testing.T) {
	group := ChatSource("gchat", "ops@example.com", "spaces/A", "u", "m", time.Now())
	group.Group = true
	g := somePeople(t).Global()
	const both = "Merlin deploys on Friday.\n\n## Then\n\nMerlin deploys twice."
	if err := g.Write(MemoryEntry{Content: both, Category: "context", Source: group}); err != nil {
		t.Fatal(err)
	}
	rows, err := g.As(TheOperator).FindRows(context.Background(), "Merlin", 5)
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	for _, ctx := range []context.Context{context.Background(), WithSource(context.Background(), group)} {
		old, err := g.SourceOfFactsIn(ctx, []string{rows[0].ID})
		if s := group.AfterFact(old); err != nil || s.apart() || s.Unsure {
			t.Errorf("%+v %v", s, err)
		}
	}
	other := group
	other.Conversation, other.Audience, other.Chat = "conv:gchat:other", "conv:gchat:other", "spaces/B"
	old, _ := g.SourceOfFactsIn(WithSource(context.Background(), other), []string{rows[0].ID})
	if s := other.AfterFact(old); !s.apart() {
		t.Errorf("another space: %+v", s)
	}
}
