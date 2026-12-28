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

func review20Store(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// The words of a direct chat are in the session because its turn was one of
// them; no tool had to read them.
func TestReview20ATurnOfADirectChatStaysBeforeTheGroupsTurn(t *testing.T) {
	all := NewConversations(review20Store(t))
	direct := InTurn(WithSource(context.Background(), directChat()), new(Turn))
	TurnFrom(direct).In(all.Of("agent:a", "one", false))
	group := InTurn(WithSource(context.Background(), aGroup()), new(Turn))
	TurnFrom(group).In(all.Of("agent:a", "one", true))
	if s := aGroup().AfterTurn(group); !s.Apart && !s.Unsure {
		t.Errorf("a note of the group's turn is the group's own: %+v", s)
	}
}

// The API session has no id, so that nothing tells a new one from the last.
func TestReview20TheAPISessionStartsOverClean(t *testing.T) {
	db := review20Store(t)
	for what, next := range map[string]func(*Conversations) *Conversations{
		"the same daemon": func(c *Conversations) *Conversations { return c },
		"a restart":       func(*Conversations) *Conversations { return NewConversations(db) },
	} {
		all := NewConversations(db)
		read := InTurn(context.Background(), new(Turn))
		TurnFrom(read).In(all.Of("main/a", "", false))
		Saw(read, directChat())
		over := InTurn(context.Background(), new(Turn))
		TurnFrom(over).In(next(all).Of("main/a", "", false)) // an empty history
		if s := aGroup().AfterTurn(over); s.Apart || s.Unsure {
			t.Errorf("%s: a session with an empty history is still marked: %+v", what, s)
		}
	}
}

// The daemon before this one goes on with a session and notes nothing. The row
// that is left says of the session what was so before that.
func TestReview20ASessionThatWentOnWithoutBeingNotedIsUnknown(t *testing.T) {
	db := review20Store(t)
	key := "agent:a"
	turns := func(n int) {
		for range n {
			if err := db.RecordHarnessTurn(key, 0, 0, 0, 0, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.SaveHarnessSession(store.HarnessSession{Key: key, HarnessSessionID: "one"}); err != nil {
		t.Fatal(err)
	}
	of := func(c *Conversations) context.Context {
		rec, err := db.GetHarnessSession(key)
		if err != nil || rec == nil {
			t.Fatal(rec, err)
		}
		ctx := InTurn(context.Background(), new(Turn))
		TurnFrom(ctx).In(c.Of(key, rec.HarnessSessionID, rec.Turns > 0)) // as runtime.conversation does
		return ctx
	}
	of(NewConversations(db))
	turns(1)
	turns(5) // of ef961c43, which reads a direct chat and does not say so
	if s := aGroup().AfterTurn(of(NewConversations(db))); !s.Unsure && !s.Apart {
		t.Errorf("after five turns that nobody noted, a note is the group's own: %+v", s)
	}
	// And a session that the old daemon began under another id.
	if err := db.SaveHarnessSession(store.HarnessSession{Key: key, HarnessSessionID: "two"}); err != nil {
		t.Fatal(err)
	}
	turns(3)
	if s := aGroup().AfterTurn(of(NewConversations(db))); !s.Unsure && !s.Apart {
		t.Errorf("a session of another id, begun by the old daemon, is known by the last one's row: %+v", s)
	}
}

// What was opened for all of a boundary was judged by a person to be for all of
// it. A group of that boundary that is shown it keeps its own notes no more.
func TestReview20ANoteThatIsOpenToAllMarksNobody(t *testing.T) {
	p, bg := somePeople(t), context.Background()
	p.write(p.Global(), "Merlin deploys on Friday.", Correction())
	list, err := p.Propose(bg, "acme", &wordJudge{}, 0, false)
	if err != nil || len(list.Lines) != 1 {
		t.Fatalf("%+v %v", list, err)
	}
	if o, err := p.Open(bg, "acme", "list-1", "op@example.com", list.Lines); err != nil || o.Opened != 1 {
		t.Fatalf("%+v %v", o, err)
	}
	ctx := InTurn(bg, new(Turn))
	got, err := p.factory.For("x", "acme-shared").As(TheOperator).Search(ctx, Query{Text: "Merlin", TopK: 1})
	if err != nil || len(got) != 1 || !strings.Contains(got[0].Entry.Content, "Friday") {
		t.Fatalf("%+v %v", got, err)
	}
	s := aGroup()
	s.Boundary = "acme"
	if s = s.AfterTurn(ctx); s.Apart || s.Unsure {
		t.Errorf("a note open to all of acme: apart %v, unsure %v", s.Apart, s.Unsure)
	}
}
