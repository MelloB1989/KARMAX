package scheduler

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

type armed struct {
	delay time.Duration
	run   func()
}

// harness is one daemon lifetime over a shared store: a fake clock and a
// record of every catch-up armed instead of real timers.
type harness struct {
	s     *Scheduler
	armed []armed
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "s.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// boot starts a scheduler at `now` and re-registers the given jobs the way
// the runtime's loops do after Start: with no LastRun of their own.
func boot(t *testing.T, db *store.Store, now time.Time, jobs ...ScheduledJob) *harness {
	t.Helper()
	h := &harness{s: New(db, nil, zap.NewNop())}
	h.s.now = func() time.Time { return now }
	h.s.jitter = func() time.Duration { return 0 }
	h.s.afterFunc = func(d time.Duration, f func()) { h.armed = append(h.armed, armed{d, f}) }
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := h.s.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if err := h.s.AddJob(j); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func loopJob(name, spec string) ScheduledJob {
	return ScheduledJob{ID: "loopkit:" + name, Name: "loopkit:" + name, Cron: spec,
		Payload: map[string]any{"loopkit": name}, Enabled: true}
}

func seed(t *testing.T, db *store.Store, j ScheduledJob, lastRun time.Time, runs int64) {
	t.Helper()
	payload, _ := json.Marshal(j.Payload)
	if err := db.SaveJob(store.StoredJob{ID: j.ID, Name: j.Name, Cron: j.Cron, AgentID: j.AgentID, Payload: string(payload),
		Enabled: true, LastRun: &lastRun, RunCount: runs}); err != nil {
		t.Fatal(err)
	}
}

// memory-organise is @every 24h. The daemon was down past its slot: the
// restart makes it up exactly once, persists the run, and a second restart
// inside the interval does not run it again.
func TestRestartAfterMissedEverySlotCatchesUpOnce(t *testing.T) {
	db := openStore(t)
	base := time.Now()
	j := loopJob("memory-organise", "@every 24h")
	seed(t, db, j, base.Add(-25*time.Hour), 3)

	h := boot(t, db, base, j)
	if len(h.armed) != 1 {
		t.Fatalf("armed %d catch-ups, want exactly 1", len(h.armed))
	}
	if d := h.armed[0].delay; d < 30*time.Second || d > 60*time.Second {
		t.Errorf("catch-up delay %v, want 30-60s after start", d)
	}
	// Re-registration at boot must not have erased the history.
	if got, _ := db.GetJob(j.ID); got.LastRun == nil || got.RunCount != 3 {
		t.Fatalf("re-adding the job lost its history: %+v", got)
	}
	h.armed[0].run()
	got, _ := db.GetJob(j.ID)
	if got.LastRun == nil || !got.LastRun.Equal(base) || got.RunCount != 4 {
		t.Fatalf("catch-up run not persisted: last=%v count=%d", got.LastRun, got.RunCount)
	}

	h2 := boot(t, db, base.Add(time.Hour), j)
	if len(h2.armed) != 0 {
		t.Fatalf("restart within the interval armed %d catch-ups, want 0", len(h2.armed))
	}
}

func TestRestartWithinIntervalDoesNotCatchUp(t *testing.T) {
	db := openStore(t)
	base := time.Now()
	j := loopJob("memory-organise", "@every 24h")
	seed(t, db, j, base.Add(-time.Hour), 1)
	if h := boot(t, db, base, j); len(h.armed) != 0 {
		t.Fatalf("armed %d catch-ups, want 0", len(h.armed))
	}
}

// A daily cron that was down at its minute gets one run, however many days
// it missed; one that was up for its last slot gets none.
func TestMissedDailyCronCatchesUpOnce(t *testing.T) {
	spec := "0 0 8 * * *"
	sched, _ := cronParser.Parse(spec)
	slot := sched.Next(time.Now())
	j := ScheduledJob{ID: "recipe:digest", Name: "recipe:digest", Cron: spec,
		Payload: map[string]any{"recipe": "digest"}, Enabled: true}

	db := openStore(t)
	seed(t, db, j, slot.Add(-72*time.Hour), 5) // three slots missed
	h := boot(t, db, slot.Add(10*time.Minute), j)
	if len(h.armed) != 1 {
		t.Fatalf("missed daily slot armed %d catch-ups, want 1", len(h.armed))
	}
	h.armed[0].run()
	if got, _ := db.GetJob(j.ID); got.RunCount != 6 {
		t.Fatalf("run count %d, want 6 (one catch-up, not one per slot)", got.RunCount)
	}

	db2 := openStore(t)
	seed(t, db2, j, slot.Add(-24*time.Hour), 5) // ran at yesterday's slot
	if h := boot(t, db2, slot.Add(-time.Hour), j); len(h.armed) != 0 {
		t.Fatalf("daily cron before its slot armed %d catch-ups, want 0", len(h.armed))
	}
}

// A fresh install registers every loop with no history: nothing fires early.
func TestNewJobNeverRunDoesNotStampede(t *testing.T) {
	db := openStore(t)
	base := time.Now()
	jobs := []ScheduledJob{
		loopJob("memory-organise", "@every 24h"),
		loopJob("inbox", "@every 30m"),
		loopJob("digest", "0 0 8 * * *"),
	}
	if h := boot(t, db, base.Add(time.Minute), jobs...); len(h.armed) != 0 {
		t.Fatalf("new jobs armed %d catch-ups, want 0", len(h.armed))
	}
}

// A job registered long ago that has never run (it kept being restarted out
// of its first slot) runs once, not never.
func TestNeverRunJobOlderThanIntervalRunsOnce(t *testing.T) {
	db := openStore(t)
	j := loopJob("memory-organise", "@every 24h")
	boot(t, db, time.Now(), j) // first install: registered, never fires
	h := boot(t, db, time.Now().Add(25*time.Hour), j)
	if len(h.armed) != 1 {
		t.Fatalf("armed %d catch-ups, want 1", len(h.armed))
	}
}

// Several due jobs are spread out, not fired together.
func TestCatchUpsAreStaggered(t *testing.T) {
	db := openStore(t)
	base := time.Now()
	a, b := loopJob("a", "@every 24h"), loopJob("b", "@every 24h")
	seed(t, db, a, base.Add(-48*time.Hour), 1)
	seed(t, db, b, base.Add(-48*time.Hour), 1)
	h := boot(t, db, base, a, b)
	if len(h.armed) != 2 {
		t.Fatalf("armed %d, want 2", len(h.armed))
	}
	if gap := h.armed[1].delay - h.armed[0].delay; gap < catchUpStagger {
		t.Errorf("catch-ups %v apart, want at least %v", gap, catchUpStagger)
	}
}

// Opt-outs: a loop with catch_up:false, and an ad-hoc job without CatchUp.
// A job that already ran before its catch-up went off is not run twice.
func TestCatchUpOptOutAndRecheck(t *testing.T) {
	db := openStore(t)
	base := time.Now()
	off := loopJob("off", "@every 24h")
	off.Payload["catch_up"] = false
	adhoc := ScheduledJob{ID: "7f1c", Name: "nudge", Cron: "@every 24h", AgentID: "nexus", Enabled: true}
	ran := loopJob("ran", "@every 24h")
	for _, j := range []ScheduledJob{off, adhoc, ran} {
		seed(t, db, j, base.Add(-48*time.Hour), 1)
	}
	h := boot(t, db, base, off, adhoc, ran)
	if len(h.armed) != 1 {
		t.Fatalf("armed %d catch-ups, want 1 (only the loop that did not opt out)", len(h.armed))
	}
	h.s.fireJob(ran.ID) // the job ran on its own first
	h.armed[0].run()
	if got, _ := db.GetJob(ran.ID); got.RunCount != 2 {
		t.Fatalf("run count %d, want 2: the catch-up must not double a run", got.RunCount)
	}
}
