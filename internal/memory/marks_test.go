package memory

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

// slotJudge knows where Kite stages, and nothing else. sure is what it answers
// the second question with, 0 for as sure as the first.
type slotJudge struct {
	hide  string // a held sentence with this in it is not answered for
	down  bool
	both  bool
	sure  float64
	pairs int
	calls int
}

func kiteHost(s string) string {
	for _, h := range []string{"alder", "birch", "cedar"} {
		if strings.Contains(s, "Kite") && strings.Contains(s, h) {
			return h
		}
	}
	return ""
}

func (j *slotJudge) Judge(_ context.Context, e MemoryEntry, held []Candidate) (out []Decision, err error) {
	j.calls++
	if j.down {
		return nil, errors.New("down")
	}
	mine := kiteHost(e.Content)
	for _, h := range held {
		switch x := kiteHost(h.Text); {
		case mine == "" || x == "" || j.hide != "" && strings.Contains(h.Text, j.hide):
		case x == mine:
			out = append(out, Decision{Verdict: VerdictSame, Of: h.ID, P: 0.95})
		default:
			out = append(out, Decision{Verdict: VerdictUpdates, Of: h.ID, P: 0.95})
		}
	}
	return out, nil
}

func (j *slotJudge) Reconcile(ctx context.Context, e MemoryEntry, held []Candidate) (Decision, error) {
	all, err := j.Judge(ctx, e, held)
	if len(all) == 0 {
		return Decision{Verdict: VerdictNew}, err
	}
	return all[0], err
}

func (j *slotJudge) BothTrue(context.Context, Candidate, Candidate) (bool, float64, error) {
	j.pairs++
	if j.sure == 0 {
		return j.both, 0.95, nil
	}
	return j.both, j.sure, nil
}

type markBench struct {
	factsRig
	j *slotJudge
}

func newMarks(t *testing.T) markBench {
	b := markBench{newFactsRig(t), &slotJudge{}}
	b.m.facts.Mode, b.m.reconcile = FactsMark, b.j
	return b
}

func (b markBench) note(id, text string, at time.Time) MemoryEntry {
	return MemoryEntry{Role: "system", Content: text, Category: "context", Importance: 3, OccurredAt: at,
		Source: ChatSource("chat", "acct", "team", "ana", id, at)}
}

func (b markBench) say(id, text string, at time.Time) Saved { return b.keep(b.note(id, text, at)) }

const (
	onAlder = "Kite stages its release candidates on alder."
	onBirch = "From now on Kite stages on birch."
	onCedar = "Kite stages on cedar these days."
	kiteAsk = "Where does Kite stage?"
)

// tells fails unless what is shown has now unmarked and was only as what was.
func (b markBench) tells(now string, was ...string) {
	b.t.Helper()
	got := b.recall(kiteAsk, TheOperator)
	current := ""
	for _, l := range strings.Split(got, "\n") {
		if !strings.Contains(l, earlierUntil) {
			current += l + "\n"
		}
	}
	if !strings.Contains(current, now) {
		b.t.Errorf("%q is not shown as current:\n%s", now, got)
	}
	for _, w := range was {
		if strings.Contains(current, w) || !strings.Contains(got, w) {
			b.t.Errorf("%q is not shown as what was:\n%s", w, got)
		}
	}
}

func TestMarksGoByTheDayOfWhatWasSaid(t *testing.T) {
	t.Run("changed", func(t *testing.T) {
		b := newMarks(t)
		at := b.clock.now()
		b.say("m1", onAlder, at.Add(-3*day))
		b.say("m2", onBirch, at)
		b.tells("birch", "alder")
	})
	t.Run("late", func(t *testing.T) {
		b := newMarks(t)
		at := b.clock.now()
		b.say("m1", onBirch, at)
		b.say("m2", onAlder, at.Add(-20*day))
		b.tells("birch", "alder")
	})
	t.Run("back to the old", func(t *testing.T) {
		b := newMarks(t)
		at := b.clock.now()
		b.say("m1", onAlder, at.Add(-9*day))
		b.say("m2", onBirch, at.Add(-5*day))
		if got := b.say("m3", onAlder, at); got.State != SaveSame {
			t.Errorf("the same words again: %+v", got)
		}
		b.tells("alder", "birch")
	})
	t.Run("a chain", func(t *testing.T) {
		b := newMarks(t)
		at := b.clock.now()
		b.say("m1", onAlder, at.Add(-9*day))
		b.say("m2", onBirch, at.Add(-5*day))
		b.say("m3", onCedar, at)
		b.tells("cedar", "alder", "birch")
	})
	t.Run("the model was away", func(t *testing.T) {
		b := newMarks(t)
		at := b.clock.now()
		b.say("m0", onAlder, at.Add(-9*day))
		b.j.down = true
		b.say("m1", onCedar, at)
		b.say("m2", onBirch, at.Add(-2*day)) // arrives after what was said later
		b.j.down = false
		for range 4 {
			b.clock.advance(time.Hour)
			if err := b.m.SettleFacts(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		b.tells("cedar", "alder", "birch")
	})
}

func TestAMarkIsOnOneSentence(t *testing.T) {
	b := newMarks(t)
	at := b.clock.now()
	b.say("m1", "Kite stages on alder. The door code list is with Omar. Kite invoices are paid in 30 days.", at.Add(-day))
	b.say("m2", onBirch, at)
	b.tells("birch", "alder")
	for _, l := range strings.Split(b.recall("Who has the door code list?", TheOperator), "\n") {
		if strings.Contains(l, "Omar") && !strings.Contains(l, earlierUntil) {
			return
		}
	}
	t.Error("the rest of the note is not current")
}

func TestWhatEndsStandsBeside(t *testing.T) {
	b := newMarks(t)
	at := b.clock.now()
	b.say("m1", onAlder, at.Add(-day))
	e, until := b.note("m2", "Until Friday Kite stages on birch.", at), at.Add(3*day)
	e.ExpiresAt, e.EndsApart = &until, true
	b.keep(e)
	b.tells("alder")
}

func TestForgettingOrUndoingBringsItBack(t *testing.T) {
	ctx := context.Background()
	t.Run("forget", func(t *testing.T) {
		b := newMarks(t)
		at := b.clock.now()
		b.say("m1", onAlder, at.Add(-day))
		b.say("m2", onBirch, at)
		paths, _ := b.holding("birch")
		for _, p := range paths {
			if _, err := b.m.ForgetFact(WithEveryMemory(ctx), p); err != nil {
				t.Fatal(err)
			}
		}
		b.settle()
		b.tells("alder")
	})
	t.Run("correct", func(t *testing.T) {
		b := newMarks(t)
		at := b.clock.now()
		b.say("m1", onAlder, at.Add(-day))
		b.say("m2", onBirch, at)
		paths, _ := b.holding("birch")
		if _, err := b.m.Correct(WithEveryMemory(ctx), paths[0], "Heron stages on birch."); err != nil {
			t.Fatal(err)
		}
		b.compared()
		b.tells("alder")
	})
	t.Run("undo", func(t *testing.T) {
		b := newMarks(t)
		at := b.clock.now()
		b.say("m1", onAlder, at.Add(-day))
		b.say("m2", onBirch, at)
		all, err := b.m.Marks(time.Time{}, 10)
		if err != nil || len(all) != 1 || all[0].Older != onAlder || all[0].Newer != onBirch {
			t.Fatalf("marks %+v, %v", all, err)
		}
		if n, err := b.m.UndoMarks(WithEveryMemory(ctx), all[0].ID, time.Time{}); n != 1 || err != nil {
			t.Fatal(n, err)
		}
		b.tells("alder")
		b.tells("birch")
		b.say("m3", onBirch, at.Add(time.Minute))
		b.tells("alder")
		if _, err := b.m.UndoMarks(WithEveryMemory(ctx), "nothing", time.Time{}); !errors.Is(err, ErrNoMark) {
			t.Error(err)
		}
	})
	t.Run("a note not kept", func(t *testing.T) {
		b := newMarks(t)
		at := b.clock.now()
		b.say("m1", onAlder, at.Add(-day))
		b.say("m0", "The gate is blue. The van is red.", at.Add(-day))
		again := "The van is red. " + onAlder
		if got := b.say("m2", again, at); got.State != SaveSame {
			t.Fatalf("%+v", got)
		}
		if n, err := b.m.UndoMarks(WithEveryMemory(ctx), "", time.Now().Add(-time.Hour)); n != 2 || err != nil {
			t.Fatal(n, err)
		}
		b.settle()
		if p, _ := b.holding(again); len(p) != 1 {
			t.Errorf("undone, and kept in %q", p)
		}
	})
}

// compared sends what is queued and compares what waits.
func (b markBench) compared() {
	b.t.Helper()
	b.settle()
	for range 20 {
		if err := b.m.SettleFacts(context.Background()); err != nil {
			b.t.Fatal(err)
		}
		if rows, err := b.db.OpenSaid(b.m.namespace); err != nil || len(rows) == 0 {
			return
		}
	}
	b.t.Fatal("notes still wait to be compared")
}

// A note is kept as it is and never taken apart, and a repeat in the same words
// costs no question.
func TestMarkKeepsNotesAsTheyAre(t *testing.T) {
	b := newMarks(t)
	b.m.facts.Read = func(context.Context, MemoryEntry) (Reading, error) {
		t.Error("a note was taken apart")
		return Reading{}, nil
	}
	at := b.clock.now()
	b.say("m1", onAlder, at.Add(-day))
	before := b.j.calls
	if got := b.say("m2", onAlder, at); got.State != SaveSame || b.j.calls != before {
		t.Errorf("%+v after %d questions", got, b.j.calls-before)
	}
	b.say("m3", onBirch, at)
	if p, _ := b.holding(onBirch); len(p) == 0 {
		t.Error("the new note is not kept as it was written")
	}
	if err := b.m.Learn(context.Background(), b.message("ana", host("oak", KindStated))); err != ErrFactsOff {
		t.Errorf("Learn: %v", err)
	}
	if got, err := b.m.Save(context.Background(), LoopLog("watch", "Kite was looked at.")); err != nil || got.State == SaveLogged {
		t.Errorf("a loop's line is kept as without the switch: %+v, %v", got, err)
	}
}

// A document that is full goes on in a new part, and the marks go along.
func TestMarksFollowANoteToAnotherDocument(t *testing.T) {
	b := newMarks(t)
	at := b.clock.now()
	b.say("m1", onAlder, at.Add(-day))
	b.say("m2", onBirch, at)
	rows, err := b.db.MarksSince(b.m.namespace, 0, 1)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	old, next := rows[0].Old, "facts/context/kite-part-2.md"
	to := docKey(b.m.namespace, next)
	if err := b.db.MoveSaid(saidID(old.Doc, old.Fact), saidID(to, old.Fact), old.Doc, to, next, old.Fact); err != nil {
		t.Fatal(err)
	}
	got, err := b.m.endings([]string{next}, TheOperator)
	if _, ok := got[sentence{to, old.Fact, factHash(onAlder)}]; !ok || err != nil {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestUnsureMakesNoMark(t *testing.T) {
	for name, j := range map[string]*slotJudge{"both may be true": {both: true}, "not sure": {sure: 0.8}} {
		t.Run(name, func(t *testing.T) {
			b := newMarks(t)
			b.j, b.m.reconcile = j, j
			at := b.clock.now()
			b.say("m1", onAlder, at.Add(-day))
			b.say("m2", onBirch, at)
			b.tells("alder")
			b.tells("birch")
			if j.pairs != 1 {
				t.Errorf("%d second questions", j.pairs)
			}
		})
	}
}

// Only a note whose every sentence is held already, word for word, is not kept,
// whatever the model says.
func TestNothingNewIsLost(t *testing.T) {
	const held = "Kite stages on alder. The gate is blue."
	for text, kept := range map[string]bool{
		"The gate is blue. Kite stages on alder.": false,
		"The gate is BLUE!":                       false,
		"The shop's Kite is staged on alder.":     true,
		"Kite stages on alder. It is slow there.": true,
		"Kite stages on alder, slowly.":           true,
		"Kite stages on alder and birch.":         true,
	} {
		b := newMarks(t)
		at := b.clock.now()
		b.say("m1", held, at.Add(-day))
		s := b.say("m2", text, at)
		if (s.State != SaveSame) != kept {
			t.Errorf("%q: kept %v, state %s", text, !kept, s.State)
		}
		if paths, _ := b.holding(text); kept && len(paths) != 1 {
			t.Errorf("%q is held in %v", text, paths)
		}
		all, err := b.m.Marks(time.Time{}, 10)
		if err != nil {
			t.Fatal(err)
		}
		shown := slices.ContainsFunc(all, func(m Mark) bool { return m.Kind == "same" })
		if shown == kept {
			t.Errorf("%q: kept %v, and among the marks %v", text, kept, shown)
		}
	}
}

// One who may not read the newer note is not told that there is one.
func TestAMarkTellsNobodyMore(t *testing.T) {
	b := newMarks(t)
	at := b.clock.now()
	b.say("m1", onAlder, at.Add(-day))
	b.say("m2", onBirch, at)
	rows, err := b.db.MarksSince(b.m.namespace, 0, 10)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	stranger := ChatSource("chat", "acct", "elsewhere", "zed", "", at).Asker()
	for who, want := range map[string]int{"operator": 1, "stranger": 0} {
		asker := TheOperator
		if who == "stranger" {
			asker = stranger
		}
		got, err := b.m.endings([]string{rows[0].Old.Path}, asker)
		if err != nil || len(got) != want {
			t.Errorf("%s sees %d endings, want %d (%v)", who, len(got), want, err)
		}
	}
}

// Two processes keep notes in one database: no mark is missed between them.
func TestTwoWritersMissNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	var ms []*Manager
	for range 2 {
		db, err := store.New(path, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		m := NewManager("test", "ns", t.TempDir(), db, zap.NewNop())
		m.facts = &facts{FactsConfig: FactsConfig{Mode: FactsMark, People: newOffice()}, db: db, log: zap.NewNop(), spaces: map[string]*space{}}
		m.reconcile = &slotJudge{}
		ms = append(ms, m)
	}
	at := time.Now().Add(-time.Hour)
	var wg sync.WaitGroup
	for i, text := range []string{onAlder, onBirch} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			at := at.Add(time.Duration(i) * time.Minute)
			if _, err := ms[i].Save(context.Background(), MemoryEntry{Role: "system", Content: text, Category: "context", OccurredAt: at,
				Source: ChatSource("chat", "acct", "team", "ana", fmt.Sprint(i), at)}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for range 3 {
		if err := ms[0].SettleFacts(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ms[1].Marks(time.Time{}, 10)
	if err != nil || len(got) != 1 || got[0].Newer != onBirch {
		t.Errorf("marks %+v, %v", got, err)
	}
}
