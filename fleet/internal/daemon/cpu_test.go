package daemon

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

func cpuReading(usageSec, upSec float64) *reconcile.CPUCounter {
	return &reconcile.CPUCounter{Usage: time.Duration(usageSec * 1e9), Uptime: time.Duration(upSec * 1e9), Cores: 2}
}

// docker stats saw the checks' own burst; the counter says what the time
// between two ticks really cost.
func TestCPUIsTheAverageBetweenTwoReadingsOfTheCounter(t *testing.T) {
	t.Parallel()
	h := newHostSeries()
	burst := func() ledger.HostSample { return ledger.HostSample{Container: "agent-03", At: t0, CPU: 160} }
	step := func(c *reconcile.CPUCounter, at time.Time) ledger.HostSample {
		h.readCPU("agent-03", c, at)
		return h.withCPU(burst(), at, time.Minute)
	}
	if s := step(cpuReading(100, 1000), t0); !s.NoCPU || s.CPU != 0 {
		t.Fatalf("one reading is no average: %+v", s)
	}
	at := t0.Add(30 * time.Second)
	if s := step(cpuReading(101.5, 1030), at); s.NoCPU || math.Abs(s.CPU-5) > 1e-9 || s.Cores != 2 {
		t.Fatalf("1.5 s in 30 s = %+v, want 5 %% of a core, of 2", s)
	}
	// Another slot's reading moments later neither replaces the average nor
	// starts a new window.
	if s := step(cpuReading(103, 1031), at); math.Abs(s.CPU-5) > 1e-9 {
		t.Fatalf("a second slot changed it: %+v", s)
	}
	if s := step(cpuReading(131.5, 1060), at.Add(30*time.Second)); math.Abs(s.CPU-100) > 1e-9 {
		t.Fatalf("30 s in 30 s = %+v, want 100", s)
	}
	// A recreated container counts from zero again.
	if s := step(cpuReading(1, 1090), at.Add(time.Minute)); !s.NoCPU {
		t.Fatalf("a counter that went back = %+v, want no figure", s)
	}
	if s := step(cpuReading(4, 1120), at.Add(90*time.Second)); math.Abs(s.CPU-10) > 1e-9 {
		t.Fatalf("after it = %+v, want 10", s)
	}
	if s := h.withCPU(burst(), at.Add(10*time.Minute), time.Minute); !s.NoCPU {
		t.Fatalf("an old average is shown as now's: %+v", s)
	}
}

func TestTheSnapshotLeavesAnUnknownCPUOut(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.containerSamples([]ledger.HostSample{{Container: "agent-03", At: t0, NoCPU: true, MemBytes: 1}})
	f.containerSamples([]ledger.HostSample{{Container: "agent-03", At: t0.Add(time.Minute), CPU: 5, Cores: 2, MemBytes: 1}})
	c := containerOf(t, f, "agent-03")
	if c.CPUUnknown || c.CPU != 5 || c.Cores != 2 || len(c.CPUHist) != 1 || len(c.MemHist) != 2 {
		t.Fatalf("container = %+v", c)
	}
	f.containerSamples([]ledger.HostSample{{Container: "agent-03", At: t0.Add(2 * time.Minute), NoCPU: true}})
	if c = containerOf(t, f, "agent-03"); !c.CPUUnknown {
		t.Fatalf("container = %+v, want cpu unknown", c)
	}
}

func containerOf(t *testing.T, f *Fleet, name string) fleetapi.Container {
	t.Helper()
	for _, h := range f.buildSnapshot(t0.Add(3*time.Minute), 0).s.Hosts {
		for _, c := range h.Containers {
			if c.Name == name {
				return c
			}
		}
	}
	t.Fatalf("no container %s", name)
	return fleetapi.Container{}
}

// A tick's looks do not all start at once, and docker's figure for a
// container gives way to the counter's.
func TestATickSpreadsItsLooksAndRecordsTheCountersAverage(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newFleet(t)
	f.Spread = 40 * time.Millisecond
	f.HostStats = func(_ context.Context, host string) ([]ledger.HostSample, error) {
		if host != f.cfg.Agents["agent-05"].Host {
			return nil, nil
		}
		return []ledger.HostSample{{Container: "agent-05", At: t0, CPU: 160, MemBytes: 7}}, nil
	}
	boxes["agent-05"].obs.CPU = cpuReading(100, 1000)
	f.Tick(context.Background(), t0)
	boxes["agent-05"].obs.CPU = cpuReading(101.5, 1030)
	f.Tick(context.Background(), t0.Add(30*time.Second))
	if at := f.hosts.cpu["agent-05"].at; !at.Equal(t0.Add(30*time.Second + 20*time.Millisecond)) {
		t.Errorf("the second of two looks was at %s, want half the spread after the first", at.Sub(t0))
	}
	c := containerOf(t, f, "agent-05")
	if len(c.CPUHist) != 1 || math.Abs(c.CPU-5) > 1e-9 || c.Mem != 7 {
		t.Errorf("container = %+v, want 5 %%", c)
	}
}
