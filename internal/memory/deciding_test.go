package memory

import (
	"context"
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
