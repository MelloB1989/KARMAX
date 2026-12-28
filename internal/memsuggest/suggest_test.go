package memsuggest

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

type rig struct {
	Book
	t   *testing.T
	ctx context.Context
}

func newRig(t *testing.T) *rig {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(f.StopAll)
	s := memory.NewScopes(f, db, "a", "main", zap.NewNop())
	if err := s.UseShared(map[string]string{"acme": "acme-shared"}); err != nil {
		t.Fatal(err)
	}
	return &rig{Book{Store: db, Scopes: s, Namespace: "main"}, t, context.Background()}
}

// group is a chat of several people.
func group() memory.Source {
	s := memory.ChatSource("gchat", "", "spaces/x", "", "m1", time.Now())
	s.Several = true
	return s
}

func (r *rig) keep(text string, src memory.Source) {
	r.t.Helper()
	if err := r.Scopes.Global().Write(memory.MemoryEntry{Role: "gchat", Content: text, Tags: []string{"fennel"}, Category: "project", Source: src}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) decided(text string, v Verdict) {
	r.t.Helper()
	row, err := Row("main", memory.FactHash(text), "acme", "", map[string]string{"channel": "gchat"}, v, map[string]float64{ForShared: .97, "private": .02}, time.Now())
	if err == nil {
		err = r.Store.AddMemoryRoute(row)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	if strings.Contains(row.Decision+row.Source, "Fennel") {
		r.t.Errorf("the record holds the words: %+v", row)
	}
}

func (r *rig) list(want ...string) []Suggestion {
	r.t.Helper()
	all, err := r.List(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	if len(all) != len(want) {
		r.t.Fatalf("%d suggestions, want %d: %+v", len(all), len(want), all)
	}
	for _, w := range want {
		found := false
		for _, s := range all {
			found = found || strings.Contains(s.Text, w)
		}
		if !found {
			r.t.Errorf("%q is not among %+v", w, all)
		}
	}
	return all
}

func (r *rig) shared() []store.MemoryCopy {
	r.t.Helper()
	all, err := r.Store.MemoryCopies("")
	if err != nil {
		r.t.Fatal(err)
	}
	var out []store.MemoryCopy
	for _, c := range all {
		if c.State == store.CopyThere {
			out = append(out, c)
		}
	}
	return out
}

var forAll = Verdict{Audience: ForShared, By: ByJev, Reason: "the decision model was sure enough"}

func TestAYesOpensTheNoteAndIsNotAskedAgain(t *testing.T) {
	r := newRig(t)
	r.keep("Fennel ships on Monday.", group())
	r.decided("Fennel ships on Monday.", forAll)
	s := r.list("Fennel ships on Monday.")[0]
	if s.Boundary != "acme" || !strings.Contains(s.From, "gchat") || !strings.Contains(s.Reason, "0.97") || s.Number != 1 {
		t.Errorf("%+v", s)
	}
	if c := r.shared(); len(c) != 0 {
		t.Fatalf("shared by the list alone: %+v", c)
	}
	if _, err := r.Answer(r.ctx, 1, true, " "); err == nil {
		t.Error("a yes of nobody was taken")
	}
	list, err := r.Answer(r.ctx, 1, true, "op")
	if err != nil || list != "suggestion-1" {
		t.Fatalf("%q %v", list, err)
	}
	c := r.shared()
	if len(c) != 1 || c[0].By != "person:op" || !strings.HasPrefix(c[0].List, "suggestion-1") {
		t.Fatalf("%+v", c)
	}
	r.list()
	if _, err := r.Answer(r.ctx, 1, true, "op"); !errors.Is(err, ErrNotSuggested) {
		t.Errorf("a second yes: %v", err)
	}
	if n, err := r.Scopes.Close(r.ctx, "acme", list, nil); err != nil || n != 1 {
		t.Errorf("closed %d, %v", n, err)
	}
	r.list() // taken back by the operator, so not asked again
}

func TestANoIsRememberedAndSharesNothing(t *testing.T) {
	r := newRig(t)
	r.keep("Fennel ships on Monday.", group())
	r.decided("Fennel ships on Monday.", forAll)
	n := r.list("Monday")[0].Number
	if _, err := r.Answer(r.ctx, n, false, "op"); err != nil {
		t.Fatal(err)
	}
	r.decided("Fennel ships on Monday.", forAll) // said again
	r.list()
	if c := r.shared(); len(c) != 0 {
		t.Errorf("%+v", c)
	}
	kept, err := r.Store.KVList(answerGroup)
	if err != nil || len(kept) != 1 || strings.Contains(kept[0].Key+kept[0].Value, "Monday") {
		t.Errorf("%+v %v", kept, err)
	}
	var a answer
	if json.Unmarshal([]byte(kept[0].Value), &a) != nil || a.Yes || a.By != "op" || a.At.IsZero() {
		t.Errorf("%+v", a)
	}
}

func TestOnlyWhatEveryDecisionWouldTellEverybodyIsListed(t *testing.T) {
	r := newRig(t)
	r.keep("Fennel ships on Monday.", group())
	r.keep("Fennel has a new logo.", group())
	r.decided("Fennel ships on Monday.", forAll)
	r.decided("Fennel ships on Monday.", Verdict{Audience: ForPeople, People: []string{"asha"}, By: ByRule, Reason: "discretion was asked for"})
	r.decided("Fennel has a new logo.", Verdict{Audience: ForPeople, People: []string{"asha"}, By: ByVeto})
	r.decided("Fennel was never kept.", forAll)
	r.list()
}

func TestAPrivateNoteIsNotListed(t *testing.T) {
	r := newRig(t)
	src := memory.ChatSource("gchat", "", "dm/1", "asha", "m2", time.Now())
	src.Direct = true
	r.keep("Fennel ships on Monday.", src)
	r.decided("Fennel ships on Monday.", forAll)
	r.list()
}

func TestANoteThatChangedAfterItWasListedIsRefused(t *testing.T) {
	r := newRig(t)
	r.keep("Fennel ships on Monday.", group())
	r.decided("Fennel ships on Monday.", forAll)
	n := r.list("Monday")[0].Number
	all, err := r.Scopes.Global().As(memory.TheOperator).Survey(r.ctx, 10)
	if err != nil || len(all) != 1 {
		t.Fatalf("%+v %v", all, err)
	}
	if _, _, err := r.Scopes.Global().SaveInPlaceOf(r.ctx, memory.MemoryEntry{Role: "gchat", Content: "Fennel ships on Tuesday.", Tags: []string{"fennel"}, Category: "project", Source: group()}, all[0].ID); err != nil {
		t.Fatal(err)
	}
	r.list() // the new words were not decided about yet
	if _, err := r.Answer(r.ctx, n, true, "op"); !errors.Is(err, ErrNotSuggested) || len(r.shared()) != 0 {
		t.Fatalf("%v, shared %+v", err, r.shared())
	}
	r.decided("Fennel ships on Tuesday.", forAll)
	if again := r.list("Tuesday")[0]; again.Number == n {
		t.Error("the changed note has the old number")
	}
	if _, err := r.Answer(r.ctx, n, true, "op"); !errors.Is(err, ErrNotSuggested) || len(r.shared()) != 0 {
		t.Errorf("the old number opened the new words: %v", err)
	}
}

func TestANumberKeepsItsMeaning(t *testing.T) {
	r := newRig(t)
	r.keep("Fennel ships on Monday.", group())
	r.decided("Fennel ships on Monday.", forAll)
	n := r.list("Monday")[0].Number
	r.keep("Quince pays in May.", group())
	r.decided("Quince pays in May.", forAll)
	for _, s := range r.list("Monday", "Quince") {
		if strings.Contains(s.Text, "Monday") != (s.Number == n) {
			t.Errorf("%+v, was %d", s, n)
		}
	}
	for _, bad := range []int{0, -1, 99} {
		if _, err := r.Answer(r.ctx, bad, true, "op"); !errors.Is(err, ErrNotSuggested) {
			t.Errorf("%d: %v", bad, err)
		}
	}
}
