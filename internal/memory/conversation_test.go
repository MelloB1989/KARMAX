package memory

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

// after is what a turn may save once it has read something.
func after(read func(ctx context.Context)) Source {
	ctx := InTurn(context.Background(), new(Turn))
	read(ctx)
	return aGroup().AfterTurn(ctx)
}

func TestTheIndexAndTheRowsCountAsShown(t *testing.T) {
	for name, x := range map[string]struct {
		from          Source
		apart, unsure bool
	}{"a direct chat's": {directChat(), true, false}, "not recorded": {nobodyKnows, false, true}, "a group's": {aGroup(), false, false}} {
		p := somePeople(t)
		g := p.Global()
		p.write(g, "Merlin deploys on Friday.", x.from)
		g.rebuildTree()
		r := g.As(TheOperator)
		found, err := r.Nodes(context.Background(), "Merlin", 5)
		if err != nil || len(found) != 1 {
			t.Fatalf("%+v %v", found, err)
		}
		id := found[0].NodeID
		for read, do := range map[string]func(context.Context) (int, error){
			"Rows":     func(ctx context.Context) (int, error) { got, err := r.Rows(ctx, 50); return len(got), err },
			"FindRows": func(ctx context.Context) (int, error) { got, err := r.FindRows(ctx, "Merlin", 5); return len(got), err },
			"Nodes":    func(ctx context.Context) (int, error) { got, err := r.Nodes(ctx, "Merlin", 5); return len(got), err },
			"Node": func(ctx context.Context) (int, error) {
				_, ok, err := r.Node(ctx, id)
				if !ok {
					return 0, err
				}
				return 1, err
			},
			"NodesUnder": func(ctx context.Context) (int, error) {
				got, err := r.NodesUnder(ctx, "cat:context")
				return len(got), err
			},
		} {
			s := after(func(ctx context.Context) {
				if n, err := do(ctx); n == 0 || err != nil {
					t.Fatalf("%s: %d %v", read, n, err)
				}
			})
			if x.apart && !s.Apart || x.unsure && !s.Unsure {
				t.Errorf("%s, %s: %+v", name, read, s)
			}
			// Rows and the category hold the notes of somePeople too.
			if read != "Rows" && read != "NodesUnder" && (s.Apart != x.apart || s.Unsure != x.unsure) {
				t.Errorf("%s, %s: %+v", name, read, s)
			}
		}
		if s := after(func(ctx context.Context) { _, _ = r.NodesUnder(ctx, "root") }); s.Apart || s.Unsure {
			t.Errorf("the names of the categories: %+v", s)
		}
	}
}

func TestAHowtoPutBeforeATurnCountsAsShown(t *testing.T) {
	doc := deployHowto().text("", false)
	m, _ := noteStore(t, 0.9, doc)
	m.howtos = recordedJudge{}
	s := after(func(ctx context.Context) {
		if m.HowtoNote(ctx, "deploy kestrel", TheOperator) == "" {
			t.Fatal("no note")
		}
	})
	if !s.Unsure { // noteStore says a scheduled run wrote it
		t.Errorf("%+v", s)
	}
}

func TestATurnIsShownWhatItsConversationWas(t *testing.T) {
	file := filepath.Join(t.TempDir(), "k.db")
	db, err := store.New(file, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	all := NewConversations(db)
	in := func(c *Conversations, key, id string, begun bool) context.Context {
		ctx := InTurn(context.Background(), new(Turn))
		TurnFrom(ctx).In(c.Of(key, id, begun))
		return ctx
	}
	is := func(what string, ctx context.Context, want string) {
		t.Helper()
		s, got := aGroup().AfterTurn(ctx), ""
		if s.Apart {
			got += "apart "
		}
		if s.Unsure {
			got += "unsure"
		}
		if strings.TrimSpace(got) != want {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	first := in(all, "agent:a", "one", false)
	is("a new one", first, "")
	second := in(all, "agent:a", "one", true)
	Saw(first, directChat()) // while the second waits for it
	is("the turn that read it", first, "apart")
	is("the turn after it", second, "apart")
	is("another session", in(all, "agent:b", "x", false), "")

	again := NewConversations(db)
	is("after a restart", in(again, "agent:a", "one", true), "apart")
	is("under a new name of the session's own", in(again, "agent:a", "two", true), "apart")
	Saw(in(again, "agent:a", "one", true), Source{})
	own := in(again, "agent:d", "x", false)
	Saw(own, aGroup())
	is("its own chat, read by a tool", in(NewConversations(db), "agent:d", "x", true), "")
	Saw(own, ChatSource("whatsapp", "", "2@g.us", "", "", time.Now()))
	is("another group", in(NewConversations(db), "agent:d", "x", true), "unsure")
	Saw(own, directChat())
	is("a direct chat, read by a tool", in(NewConversations(db), "agent:d", "x", true), "apart unsure")
	is("both", in(NewConversations(db), "agent:a", "one", true), "apart unsure")
	is("started over", in(again, "agent:a", "three", false), "")
	is("started over, after a restart", in(NewConversations(db), "agent:a", "three", true), "")
	is("begun before any of this was kept", in(again, "agent:old", "x", true), "unsure")

	early := InTurn(context.Background(), new(Turn))
	Saw(early, directChat())
	TurnFrom(early).In(again.Of("agent:c", "x", false))
	is("what stood in the prompt", in(again, "agent:c", "x", true), "apart")

	db.Close()
	is("a store that does not answer", in(NewConversations(db), "agent:a", "one", true), "apart unsure")
}
