package memory

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// deletedWhileJudged is a decider during which something else happens, once.
type deletedWhileJudged struct {
	sameWords
	meanwhile func()
}

func (d *deletedWhileJudged) Reconcile(ctx context.Context, fact MemoryEntry, held []Candidate) (Decision, error) {
	if f := d.meanwhile; f != nil {
		d.meanwhile = nil
		f()
	}
	return d.sameWords.Reconcile(ctx, fact, held)
}

// Two processes on one database: a message deleted in one while the other
// still judges what it claims leaves nothing in memory.
func TestAMessageDeletedElsewhereWhileJudgedIsNotLearnt(t *testing.T) {
	b := newFacts(t, FactsTold, 0)
	b.say("ana", "team", host("oak", KindStated))
	judge := &deletedWhileJudged{sameWords: sameWords{"host"}}
	process := func(d Reconciler) *Manager {
		f := NewFactory(t.TempDir(), b.db, zap.NewNop())
		t.Cleanup(f.StopAll)
		f.UseReconciler(d, ReconcileConfig{})
		f.UseFacts(FactsConfig{Mode: FactsTold, People: b.who, Now: func() time.Time { return b.now }})
		return f.For("a", "ns")
	}
	learning, deleting := process(judge), process(sameWords{"host"})
	news := host("elm", KindChanged)
	news.What = "machine for staging" // another question, until it is judged
	said := b.message("ana", "team", news)
	judge.meanwhile = func() {
		if err := deleting.Unsay(context.Background(), said.Source); err != nil {
			t.Error(err)
		}
	}
	if err := learning.Learn(context.Background(), said); err != nil {
		t.Fatal(err)
	}
	if judge.meanwhile != nil {
		t.Fatal("nothing was judged")
	}
	rows, err := b.db.Tellings("ns")
	if err != nil {
		t.Fatal(err)
	}
	message := shortHash("message", said.Source.Channel, said.Source.Account, said.Source.Chat, said.Source.MessageID)
	for _, r := range rows {
		if r.Message == message {
			t.Errorf("the deleted message still claims %s", r.Telling)
		}
	}
	if len(rows) != 1 {
		t.Errorf("%d claims held, want the first message's one", len(rows))
	}
}

// A change made of facts that changed since is refused whole.
func TestAChangeOfFactsThatChangedSinceIsRefused(t *testing.T) {
	b := newFacts(t, FactsTold, 0)
	none := ""
	if err := b.db.SaveFacts(store.FactsChange{Namespace: "ns", Version: "v1", Was: &none}); err != nil {
		t.Fatal(err)
	}
	name := store.NameRow{ID: "x", Namespace: "ns", Kind: nameDeleted, Name: "m"}
	if err := b.db.SaveFacts(store.FactsChange{Namespace: "ns", Version: "v2", Was: &none, Names: []store.NameRow{name}}); !errors.Is(err, store.ErrFactsRace) {
		t.Errorf("got %v, want a race", err)
	}
	if v, _ := b.db.FactsVersion("ns"); v != "v1" {
		t.Errorf("version %q after a refused change", v)
	}
}
