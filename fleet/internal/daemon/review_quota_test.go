package daemon

import (
	"testing"
	"time"
)

// Findings of the review of ba77531e: each test fails until its fault is repaired.

// The clock of fleetd's host ran two hours ahead for one tick. What was measured then must not stand over what is
// measured once the clock is right, nor after a restart.
func TestReviewAReadingFromTheFutureDoesNotStand(t *testing.T) {
	f, boxes := newPool(t)
	r := fakeReader{"tok": reading(88, 94)}
	probeOn(f, r)
	tickAt(f, t0.Add(2*time.Hour))
	r["tok"] = reading(31, 57)
	for i := range 4 {
		tickAt(f, t0.Add(time.Duration(i+1)*30*time.Second))
	}
	wantQuota(t, f, "the clock is right again", 31, 57, "agent-01")
	if f.State("agent-01").Reserved {
		t.Error("held back with room to spare")
	}
	g, err := New(f.cfg, f.db, func(name string) Box { return boxes[name] }, &outbox{}, &outbox{})
	if err != nil {
		t.Fatal(err)
	}
	probeOn(g, r)
	tickAt(g, t0.Add(3*time.Minute))
	tickAt(g, t0.Add(4*time.Minute))
	wantQuota(t, g, "after a restart", 31, 57, "agent-01")
}

// The live reading fails for an hour beside an idle session: the ledger's rows go on, and say when they were measured.
func TestReviewAnOldValueIsNotRecordedAsMeasuredNow(t *testing.T) {
	f, boxes := newPool(t)
	boxes["agent-01"].obs.Status = line(t, "s-agent-01", 88, 94, 3)
	boxes["agent-01"].obs.TranscriptMTime = t0.Add(-48 * time.Hour)
	r := fakeReader{"tok": reading(31, 57)}
	probeOn(f, r)
	tickAt(f, t0)
	tickAt(f, t0.Add(30*time.Second))
	delete(r, "tok")
	end := t0.Add(time.Hour)
	tickAt(f, end)
	tickAt(f, end.Add(30*time.Second))
	for _, q := range samples(t, f, end) {
		if q.SevenDay == 57 && q.Source == "probe" {
			t.Errorf("a live reading of an hour ago is on record as one of %s", q.At.UTC().Format("15:04:05"))
		}
	}
}
