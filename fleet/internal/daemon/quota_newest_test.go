package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/observe"
	"github.com/MelloB1989/karmax/fleet/internal/quotaprobe"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// line is a session's status line after a turn: its windows and what the
// session has cost so far, which every answer adds to.
func line(t *testing.T, session string, five, seven, cost float64) *observe.Status {
	t.Helper()
	s := windows(t, session, five, t0.Add(3*time.Hour), seven, t0.Add(72*time.Hour))
	s.Cost.TotalCostUSD = cost
	return s
}

func reading(five, seven float64) quotaprobe.Reading {
	return quotaprobe.Reading{FiveHour: five, FiveResets: t0.Add(3 * time.Hour), SevenDay: seven, SevenResets: t0.Add(72 * time.Hour)}
}

// probeOn reads agent-01's account through r on every tick 30 s apart.
func probeOn(f *Fleet, r fakeReader) {
	w, _ := f.cfg.Worker("agent-01")
	f.ProbeQuota(r, map[string]func() string{w.Account: func() string { return "tok" }}, 20*time.Second)
}

// tickAt is one tick, with the reading it started in.
func tickAt(f *Fleet, at time.Time) {
	f.Tick(context.Background(), at)
	if f.qprobe != nil {
		f.probeWait()
	}
}

// samples are agent-01's rows in the ledger since a time.
func samples(t *testing.T, f *Fleet, since time.Time) []ledger.Quota {
	t.Helper()
	all, err := f.db.QuotaSince(since)
	if err != nil {
		t.Fatal(err)
	}
	var out []ledger.Quota
	for _, q := range all {
		if q.Account == "agent-01" {
			out = append(out, q)
		}
	}
	return out
}

func wantQuota(t *testing.T, f *Fleet, when string, five, seven float64, names ...string) {
	t.Helper()
	for _, n := range names {
		if q := f.State(n).Quota; q.FiveHour != five || q.SevenDay != seven {
			t.Errorf("%s: %s has %.0f/%.0f, want %.0f/%.0f", when, n, q.FiveHour, q.SevenDay, five, seven)
		}
	}
}

// The weekly limit was raised: the live reading says 57 % while a session idle
// for days still shows the 94 % of its last turn, with the same resets.
func TestAnIdleStatusLineNeverStandsOverTheLiveReading(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	boxes["agent-01"].obs.Status = line(t, "s-agent-01", 88, 94, 3)
	boxes["agent-02"].obs.Status = line(t, "s-agent-02", 95, 95, 3)
	boxes["agent-03"].obs.Status = line(t, "s-agent-03", 95, 95, 3)
	tickAt(f, t0)
	probeOn(f, fakeReader{"tok": reading(31, 57)})
	tickAt(f, t0.Add(30*time.Second))
	from := t0.Add(time.Minute)
	for i := range 10 {
		at := from.Add(time.Duration(i) * 30 * time.Second)
		tickAt(f, at)
		wantQuota(t, f, "idle", 31, 57, "agent-01")
		if st := f.State("agent-01"); st.Reserved || st.Low {
			t.Errorf("tick %d: reserved %v low %v with room to spare", i, st.Reserved, st.Low)
		}
		if got := f.Pick("", at); got.Agent != "agent-01" {
			t.Errorf("tick %d: picked %q (%s), want agent-01", i, got.Agent, got.Why)
		}
	}
	rows := samples(t, f, from)
	if len(rows) != 10 {
		t.Errorf("%d rows for 10 ticks, want one a tick", len(rows))
	}
	for _, q := range rows {
		if q.FiveHour != 31 || q.SevenDay != 57 || q.Source != "probe" {
			t.Errorf("row %+v, want 31/57 from the probe", q)
		}
	}
}

func TestATurnAfterTheLiveReadingStandsOverIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		five, seven float64
	}{{"higher", 32, 58}, {"lower", 5, 20}} {
		f, boxes := newPool(t)
		boxes["agent-01"].obs.Status = line(t, "s-agent-01", 88, 94, 3)
		tickAt(f, t0)
		r := fakeReader{"tok": reading(31, 57)}
		probeOn(f, r)
		tickAt(f, t0.Add(30*time.Second))
		delete(r, "tok") // no newer live reading
		boxes["agent-01"].obs.Status = line(t, "s-agent-01", c.five, c.seven, 4)
		at := t0.Add(time.Minute)
		tickAt(f, at)
		tickAt(f, at.Add(30*time.Second))
		wantQuota(t, f, c.name, c.five, c.seven, "agent-01")
		for _, q := range samples(t, f, at) {
			if q.SevenDay != c.seven || q.Source != "statusline" {
				t.Errorf("%s: row %+v, want %.0f from the status line", c.name, q, c.seven)
			}
		}
	}
}

// A turn that ends on the percentage its last one had is a new measurement:
// the session's cost tells it from a line nobody has touched.
func TestATurnThatLeavesThePercentageAsItWasIsStillNew(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	boxes["agent-01"].obs.Status = line(t, "s-agent-01", 40, 60, 3)
	tickAt(f, t0)
	r := fakeReader{"tok": reading(39, 59)}
	probeOn(f, r)
	tickAt(f, t0.Add(30*time.Second))
	tickAt(f, t0.Add(time.Minute))
	wantQuota(t, f, "before the turn", 39, 59, "agent-01")
	delete(r, "tok")
	boxes["agent-01"].obs.Status = line(t, "s-agent-01", 40, 60, 3.2)
	tickAt(f, t0.Add(90*time.Second))
	wantQuota(t, f, "after the turn", 40, 60, "agent-01")
}

// The provider is out of reach for longer than a live reading counts as live:
// the idle line's old turn is still older than the last reading.
func TestAFailingProbeDoesNotBringTheOldLineBack(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	boxes["agent-01"].obs.Status = line(t, "s-agent-01", 88, 94, 3)
	tickAt(f, t0)
	r := fakeReader{"tok": reading(31, 57)}
	probeOn(f, r)
	tickAt(f, t0.Add(30*time.Second))
	delete(r, "tok")
	at := t0.Add(time.Minute)
	for ; at.Before(t0.Add(22 * time.Minute)); at = at.Add(30 * time.Second) {
		tickAt(f, at)
		wantQuota(t, f, at.Sub(t0).String(), 31, 57, "agent-01")
	}
	boxes["agent-01"].obs.Status = line(t, "s-agent-01", 33, 55, 4) // lower, from a later turn
	tickAt(f, at)
	wantQuota(t, f, "a turn while the probe fails", 33, 55, "agent-01")
}

// Two slots of one account, no probe: the slot that works speaks for both,
// up or down, whichever ticks last.
func TestTheWorkingSlotSpeaksForTheAccount(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newSlots(t)
	boxes["agent-01"].obs.Status = line(t, "s-agent-01", 88, 94, 3)
	boxes["agent-01:2"].obs.Status = line(t, "s-agent-01:2", 88, 94, 1)
	tickAt(f, t0)
	for i, seven := range []float64{57, 58, 59} {
		at := t0.Add(time.Duration(i+1) * 30 * time.Second)
		boxes["agent-01:2"].obs.Status = line(t, "s-agent-01:2", 30, seven, float64(i+2))
		tickAt(f, at)
		wantQuota(t, f, "working", 30, seven, "agent-01", "agent-01:2")
		if f.State("agent-01").Reserved || f.State("agent-01:2").Reserved {
			t.Error("reserved for what an idle slot last saw")
		}
		if rows := samples(t, f, at); len(rows) != 1 || rows[0].SevenDay != seven {
			t.Errorf("rows %+v, want one of %.0f", rows, seven)
		}
	}
}

// The idle line's windows are over and the live reading has the new ones,
// or none open at all.
func TestTheLiveReadingOfANewWindowStands(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		r    quotaprobe.Reading
	}{
		{"open", quotaprobe.Reading{FiveHour: 2, FiveResets: t0.Add(8 * time.Hour), SevenDay: 57, SevenResets: t0.Add(72 * time.Hour)}},
		{"none open", quotaprobe.Reading{SevenDay: 57, SevenResets: t0.Add(72 * time.Hour)}},
	} {
		f, boxes := newPool(t)
		boxes["agent-01"].obs.Status = line(t, "s-agent-01", 88, 94, 3) // resets in 3 h
		tickAt(f, t0)
		probeOn(f, fakeReader{"tok": c.r})
		for i := range 4 {
			at := t0.Add(3*time.Hour - 45*time.Second + time.Duration(i)*30*time.Second)
			tickAt(f, at)
			if i > 0 {
				wantQuota(t, f, c.name, c.r.FiveHour, 57, "agent-01")
			}
		}
	}
}

// Before the first live reading of a new fleetd, the last value known stands:
// the idle line was older than it before the restart, and still is.
func TestAfterARestartTheLedgersLastValueStands(t *testing.T) {
	t.Parallel()
	for _, kept := range []bool{true, false} { // false: a state saved before readings were dated
		f, boxes := newPool(t)
		idle := line(t, "s-agent-01", 88, 94, 3)
		boxes["agent-01"].obs.Status = idle
		tickAt(f, t0)
		probeOn(f, fakeReader{"tok": reading(31, 57)})
		tickAt(f, t0.Add(30*time.Second))
		tickAt(f, t0.Add(time.Minute))
		if !kept {
			f.setState(reconcile.State{Name: "agent-01", Phase: reconcile.Standby, SessionID: "s-agent-01",
				Quota: reconcile.Quota{FiveHour: 88, FiveHourResets: t0.Add(3 * time.Hour), SevenDay: 94, SevenDayResets: t0.Add(72 * time.Hour), At: t0.Add(time.Minute)}})
			boxes["agent-01"].obs.TranscriptMTime = t0.Add(-48 * time.Hour)
		}
		g, err := New(f.cfg, f.db, func(name string) Box { return boxes[name] }, &outbox{}, &outbox{})
		if err != nil {
			t.Fatal(err)
		}
		wantQuota(t, g, "at the start", 31, 57, "agent-01")
		if g.State("agent-01").Reserved {
			t.Error("reserved at the start")
		}
		tickAt(g, t0.Add(2*time.Minute))
		wantQuota(t, g, "the first tick", 31, 57, "agent-01")
		boxes["agent-01"].obs.Status = line(t, "s-agent-01", 34, 60, 4)
		tickAt(g, t0.Add(3*time.Minute))
		wantQuota(t, g, "a turn since", 34, 60, "agent-01")
	}
}

// An answer that leaves a window out says nothing of it: not 0 %.
func TestALiveReadingWithoutAWindowLeavesItAsKnown(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	boxes["agent-01"].obs.Status = line(t, "s-agent-01", 40, 94, 3)
	tickAt(f, t0)
	probeOn(f, fakeReader{"tok": {FiveHour: 41, FiveResets: t0.Add(3 * time.Hour), NoSeven: true}})
	tickAt(f, t0.Add(30*time.Second))
	tickAt(f, t0.Add(time.Minute))
	wantQuota(t, f, "no weekly window told", 41, 94, "agent-01")
	if !f.State("agent-01").Reserved {
		t.Error("no longer reserved")
	}
}

// The orchestrator's account has no worker: its live reading is recorded, once
// a tick, for as long as it is live.
func TestAnAccountWithoutAWorkerIsRecordedWhileLive(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	r := fakeReader{"tok": reading(12, 30)}
	f.ProbeQuota(r, map[string]func() string{"karmax": func() string { return "tok" }}, 20*time.Second)
	for i := range 4 {
		tickAt(f, t0.Add(time.Duration(i)*30*time.Second))
	}
	delete(r, "tok")
	tickAt(f, t0.Add(time.Hour))
	all, err := f.db.QuotaSince(t0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, q := range all {
		if q.Account == "karmax" {
			if n++; q.SevenDay != 30 || q.Source != "probe" {
				t.Errorf("row %+v", q)
			}
		}
	}
	// The first tick starts the first reading, which may or may not be in by its end; the last tick is an hour on.
	if n != 3 && n != 4 {
		t.Errorf("%d rows, want one for each tick with a live reading", n)
	}
}

// Slot 1 speaks for its slots. A hold that slot 2's turn brings is told once,
// though slot 1 has the account's value before its own next tick.
func TestAHoldASiblingsTurnBringsIsToldOnce(t *testing.T) {
	t.Parallel()
	f, boxes, out := newSlots(t)
	boxes["agent-01"].obs.Status = line(t, "s-agent-01", 40, 50, 3)
	boxes["agent-01:2"].obs.Status = line(t, "s-agent-01:2", 40, 50, 1)
	tickAt(f, t0)
	boxes["agent-01:2"].obs.Status = line(t, "s-agent-01:2", 60, 95, 2)
	for i := range 4 {
		tickAt(f, t0.Add(time.Duration(i+1)*30*time.Second))
	}
	if got := quotaPushes(out); len(got) != 1 || !strings.HasPrefix(got[0], "fleet.agent.quota_held") {
		t.Errorf("pushes %q, want the hold told once", got)
	}
}
