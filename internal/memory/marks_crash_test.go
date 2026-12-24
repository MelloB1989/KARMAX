package memory

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// again starts the manager anew on what is stored, as after a crash. direct
// has no queue at all.
func (b *markBench) again(direct bool) {
	b.t.Helper()
	was := b.m.facts
	b.restart(false) // KARMAX_MEMORY_OUTBOX is not set
	b.m.facts = &facts{FactsConfig: was.FactsConfig, db: b.db, log: was.log, spaces: map[string]*space{}}
	b.m.reconcile = b.j
	if direct {
		b.m.remote.out = nil
	}
}

func (b *markBench) pass() {
	b.t.Helper()
	if err := b.m.SettleFacts(context.Background()); err != nil {
		b.t.Fatal(err)
	}
}

// A crash between a note and its marks leaves both or neither.
func TestACrashBetweenANoteAndItsMarks(t *testing.T) {
	ctx := context.Background()
	t.Run("queued though the queue is not set", func(t *testing.T) {
		b := newMarks(t)
		b.again(false)
		at := b.clock.now()
		b.say("m1", onAlder, at.Add(-day))
		b.st.set(func() { b.st.down = true }) // it is queued, and never sent
		if _, err := b.m.Save(ctx, b.note("m2", onBirch, at)); err != nil {
			t.Fatal(err)
		}
		b.st.set(func() { b.st.down = false })
		b.again(false)
		b.settle()
		b.pass() // the store was away, so it was not compared
		b.tells("birch", "alder")
	})
	for name, arrives := range map[string]bool{"sent, and arrived": true, "sent, and lost": false} {
		t.Run(name, func(t *testing.T) {
			b := newMarks(t)
			b.again(true)
			at := b.clock.now()
			b.say("m1", onAlder, at.Add(-day))
			b.st.set(func() {
				b.st.refuse = func(string) int {
					if arrives {
						b.st.files[PathFor(b.note("m2", onBirch, at), nil)] = onBirch
					}
					return http.StatusBadRequest // the answer that never came
				}
			})
			if _, err := b.m.Save(ctx, b.note("m2", onBirch, at)); err == nil {
				t.Fatal("the note is said to be kept")
			}
			b.st.set(func() { b.st.refuse = nil })
			b.again(true)
			b.tells("alder") // nothing is over on the word of a note nobody has seen
			b.pass()
			way, err := b.db.SaidOnTheirWay(b.m.namespace)
			if err != nil || (len(way) == 0) != arrives {
				t.Errorf("on their way %+v, %v", way, err)
			}
			if arrives {
				b.tells("birch", "alder")
				return
			}
			b.clock.advance(2 * pendingCap)
			b.pass()
			if way, err := b.db.SaidOnTheirWay(b.m.namespace); err != nil || len(way) != 0 {
				t.Errorf("a note that never came is still awaited: %+v, %v", way, err)
			}
			b.tells("alder")
			b.say("m3", onBirch, at.Add(time.Minute)) // told once more
			b.tells("birch", "alder")
		})
	}
	t.Run("sent, and nothing went wrong", func(t *testing.T) {
		b := newMarks(t)
		b.again(true)
		at := b.clock.now()
		b.say("m1", onAlder, at.Add(-day))
		b.say("m2", onBirch, at)
		if way, err := b.db.SaidOnTheirWay(b.m.namespace); err != nil || len(way) != 0 {
			t.Errorf("on their way %+v, %v", way, err)
		}
		b.tells("birch", "alder")
	})
}

// slowJudge has all who ask wait until as many ask as there are writers.
type slowJudge struct {
	*slotJudge
	mu   sync.Mutex
	left int
	all  chan struct{}
}

func (s *slowJudge) Judge(ctx context.Context, e MemoryEntry, held []Candidate) ([]Decision, error) {
	s.mu.Lock()
	if s.left--; s.left == 0 {
		close(s.all)
	}
	s.mu.Unlock()
	<-s.all
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.slotJudge.Judge(ctx, e, held)
}

func (s *slowJudge) BothTrue(ctx context.Context, a, b Candidate) (bool, float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.slotJudge.BothTrue(ctx, a, b)
}

// Notes that are judged at once are judged again only when they are alike.
func TestWritersAtOnceAreJudgedAgain(t *testing.T) {
	for name, c := range map[string]struct {
		notes []string
		again int64
	}{
		"alike":  {[]string{onBirch, onCedar}, 1},
		"unlike": {[]string{onBirch, "Invoices of the bakery are paid by Omar."}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			b := newMarks(t)
			at := b.clock.now()
			b.say("m0", onAlder, at.Add(-9*day))
			b.say("m1", "Invoices are paid by Nia.", at.Add(-9*day))
			b.m.reconcile = &slowJudge{slotJudge: b.j, left: len(c.notes), all: make(chan struct{})}
			var wg sync.WaitGroup
			for i, text := range c.notes {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if _, err := b.m.Save(context.Background(), b.note(fmt.Sprint("w", i), text, at.Add(time.Duration(i-5)*time.Hour))); err != nil {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
			if n := b.m.rejudged.Load(); n != c.again {
				t.Errorf("judged again %d times, want %d", n, c.again)
			}
			b.settle()
			if c.again > 0 {
				b.tells("cedar", "alder", "birch")
			}
		})
	}
}

// The marks of a note that is filed in a further part of a full document name
// that part.
func TestMarksNameThePartANoteIsFiledIn(t *testing.T) {
	b := newMarks(t)
	at := b.clock.now()
	b.say("m1", onAlder, at.Add(-day))
	e := b.note("m2", onBirch, at)
	path := PathFor(e, nil)
	b.m.remote.logPartFull(path, 1)
	b.keep(e)
	rows, err := b.db.MarksSince(b.m.namespace, 0, 10)
	if err != nil || len(rows) != 1 || rows[0].New.Path != logPart(path, 2) {
		t.Fatalf("marks %+v, %v", rows, err)
	}
	b.tells("birch", "alder")
}

// With the switch set as in the daemon, where ends are exact: the same words
// again date the note, and take off what said that it was over.
func TestMarksWithExactEnds(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_FACTS", "mark")
	b := newMarks(t)
	at := b.clock.now()
	b.say("m1", onAlder, at.Add(-9*day))
	b.say("m2", onBirch, at.Add(-5*day))
	b.tells("birch", "alder")
	if got := b.say("m3", onAlder, at.Add(-2*day)); got.State != SaveSame {
		t.Errorf("told again: %+v", got)
	}
	b.tells("alder", "birch")
	over, end := b.note("m4", onAlder, at.Add(-day)), at.Add(-time.Hour)
	over.ExpiresAt, over.EndsApart = &end, true
	if got := b.keep(over); got.State != SaveOver {
		t.Errorf("over: %+v", got)
	}
	is := func() bool {
		return slices.ContainsFunc(strings.Split(b.recall(kiteAsk, TheOperator), "\n"), func(l string) bool { return strings.HasPrefix(l, onAlder) })
	}
	if is() {
		t.Error("what is over is told as if it were so")
	}
	b.say("m5", onAlder, at)
	if !is() {
		t.Error("told again, it is not so")
	}
}
