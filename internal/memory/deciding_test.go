package memory

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// asking is a Reconciler that says what it is told to, after during ran.
type asking struct {
	during func()
	say    func(fact MemoryEntry, held []Candidate) Decision
}

func (a asking) Reconcile(_ context.Context, fact MemoryEntry, held []Candidate) (Decision, error) {
	a.during()
	return a.say(fact, held), nil
}

// Judge and BothTrue are for the marks, which ask of every fact held.
func (a asking) Judge(_ context.Context, fact MemoryEntry, held []Candidate) ([]Decision, error) {
	a.during()
	return []Decision{a.say(fact, held)}, nil
}

func (a asking) BothTrue(context.Context, Candidate, Candidate) (bool, float64, error) {
	a.during()
	return false, 1, nil
}

// updates takes the first held fact for an older state of the new one.
func updates(_ MemoryEntry, held []Candidate) Decision {
	return Decision{Verdict: VerdictUpdates, Of: held[0].ID, P: 1}
}

func judges(t *testing.T, run func(t *testing.T, r *endRig)) {
	for _, on := range []string{"RECONCILE", "mark"} {
		t.Run(on, func(t *testing.T) {
			r := newEndRig(t, true, "RECONCILE")
			if on == "mark" {
				t.Setenv("KARMAX_MEMORY_RECONCILE", "")
				t.Setenv("KARMAX_MEMORY_FACTS", "mark")
				r.f.UseFacts(FactsConfig{Mode: FactsMark})
				r.m = r.f.For("agent", "agent")
			}
			run(t, r)
		})
	}
}

// Nobody waits for a model that another fact is put to.
func TestNoLockWhileTheModelIsAsked(t *testing.T) {
	judges(t, func(t *testing.T, r *endRig) {
		now, asked := time.Now(), 0
		r.save(lasting("The stall in the yard is open.", now.Add(-time.Hour)))
		r.m.reconcile = asking{func() {
			asked++
			if !r.m.deciding.TryLock() {
				t.Error("the lock is held")
				return
			}
			r.m.deciding.Unlock()
		}, updates}
		r.save(lasting("The stall in the yard is shut.", now))
		if asked == 0 {
			t.Error("nobody was asked")
		}
	})
}

// Two that say the same at once are judged at once, and still kept once: the
// second to write is judged again.
func TestTwoAtOnceAreKeptOnce(t *testing.T) {
	judges(t, func(t *testing.T, r *endRig) {
		now := time.Now()
		r.save(lasting("The stall in the yard is open.", now.Add(-time.Hour)))
		var both sync.WaitGroup
		both.Add(2)
		var mu sync.Mutex
		calls := 0
		r.m.reconcile = asking{func() {
			mu.Lock()
			calls++
			first := calls <= 2
			mu.Unlock()
			if first {
				both.Done()
				both.Wait()
			}
		}, func(MemoryEntry, []Candidate) Decision { return Decision{Verdict: VerdictNew, P: 1} }}
		got := make([]Saved, 2)
		var done sync.WaitGroup
		for i := range got {
			done.Add(1)
			go func() {
				defer done.Done()
				var err error
				if got[i], err = r.m.Save(context.Background(), lasting("The stall in the yard is shut.", now)); err != nil {
					t.Error(err)
				}
			}()
		}
		done.Wait()
		if (got[0].State == SaveSame) == (got[1].State == SaveSame) {
			t.Errorf("saved %+v", got)
		}
	})
}

// Two facts that end on one day share a document. An end that comes sooner for
// one of them does not take the other with it.
func TestASoonerEndLeavesItsNeighbour(t *testing.T) {
	bothWays(t, "CAPTURE", func(t *testing.T, r *endRig) {
		const other = "The yard gate is shut."
		now := time.Now()
		day := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Add(5 * 24 * time.Hour)
		r.save(withEnd(other, now.Add(-2*time.Hour), day.Add(20*time.Hour)))
		r.save(withEnd(stall, now.Add(-time.Hour), day.Add(2*time.Hour)))
		r.ends("the neighbour", other, day.Add(20*time.Hour))
		if len(r.live(stall)) != 1 {
			t.Errorf("the stall is held as %v", r.live(stall))
		}
	})
}

// With the memory rules a fact that is over marks what is held, which is then
// told as what was. Later news in the same words holds it again, and older news
// does not.
func TestWhatIsOverIsMarkedAndMayComeBack(t *testing.T) {
	r := newEndRig(t, true, "RECONCILE")
	t.Setenv("KARMAX_MEMORY_RECONCILE", "")
	t.Setenv("KARMAX_MEMORY_FACTS", "mark")
	r.f.UseFacts(FactsConfig{Mode: FactsMark})
	r.m = r.f.For("agent", "agent")
	r.m.reconcile = &decider{verdict: VerdictNew, p: 1}
	now := time.Now()
	at := func(h int) time.Time { return now.Add(time.Duration(h) * time.Hour) }
	told := func(want bool, when string) {
		t.Helper()
		got, err := r.m.Recall(context.Background(), Query{Text: stall}, Asker{Operator: true})
		if err != nil {
			t.Fatal(err)
		}
		is, was := false, false
		for _, x := range got.Results {
			for _, l := range strings.Split(x.Entry.Content, "\n") {
				is = is || strings.HasPrefix(l, stall)
				was = was || strings.HasPrefix(l, noLonger) && strings.Contains(l, stall)
			}
		}
		if is != want || was == want {
			t.Errorf("%s: told as so %v, as what was %v: %+v", when, is, was, got.Results)
		}
	}
	r.save(lasting(stall, at(-50)))
	told(true, "held")
	if got := r.save(withEnd(stall, at(-40), at(-30))); got.State != SaveOver {
		t.Errorf("over: %+v", got)
	}
	told(false, "over")
	r.save(lasting(stall, at(-45)))
	told(false, "older news")
	r.save(lasting(stall, at(-20)))
	told(true, "later news")
}
