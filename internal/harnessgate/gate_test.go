package harnessgate

import (
	"strings"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type inbox struct {
	mu  sync.Mutex
	got []Notice
}

func (i *inbox) notify(n Notice) { i.mu.Lock(); i.got = append(i.got, n); i.mu.Unlock() }
func (i *inbox) kinds() []NoticeKind {
	i.mu.Lock()
	defer i.mu.Unlock()
	var out []NoticeKind
	for _, n := range i.got {
		out = append(out, n.Kind)
	}
	return out
}

func newGate(fallback time.Duration, have bool) (*Gate, *clock, *inbox) {
	c := &clock{t: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)}
	in := &inbox{}
	g := New(Config{FallbackAfter: fallback, AlertAfter: 10 * time.Minute, HaveFallback: have,
		Now: c.now, Notify: in.notify, Location: time.UTC})
	return g, c, in
}

func TestDeclineUnderThresholdParks(t *testing.T) {
	g, c, in := newGate(30*time.Minute, true)
	v := g.Failed("quota", time.Time{})
	if v.UseAPI || v.RetryAt.IsZero() {
		t.Fatalf("first decline must park, got %+v", v)
	}
	c.add(29 * time.Minute)
	if v := g.Failed("quota", time.Time{}); v.UseAPI {
		t.Fatalf("29m into a 30m threshold must still park")
	}
	if g.FallbackActive() {
		t.Fatal("no fallback period before the threshold")
	}
	if k := in.kinds(); len(k) != 1 || k[0] != NoticeOutage {
		t.Fatalf("only the outage alert by now, got %v", k)
	}
}

func TestFallbackAfterThresholdThenRecovery(t *testing.T) {
	g, c, in := newGate(30*time.Minute, true)
	g.SetWaiting(3)
	g.Failed("login expired", time.Time{})
	c.add(31 * time.Minute)
	v := g.Failed("login expired", time.Time{})
	if !v.UseAPI || !g.FallbackActive() {
		t.Fatalf("past the threshold the API may be used, got %+v", v)
	}
	g.ServedByAPI()
	g.ServedByAPI()
	// Further failures do not re-announce.
	g.Failed("login expired", time.Time{})
	g.Tick()
	g.Succeeded()
	if g.FallbackActive() {
		t.Fatal("recovery ends the fallback period")
	}
	want := []NoticeKind{NoticeOutage, NoticeFallback, NoticeRecovered}
	got := in.kinds()
	if len(got) != len(want) {
		t.Fatalf("notices: got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("notices: got %v want %v", got, want)
		}
	}
	rec := in.got[2]
	if rec.APITurns != 2 || rec.Duration != 31*time.Minute || !strings.Contains(rec.Text, "2") {
		t.Fatalf("recovery notice: %+v", rec)
	}
	if !strings.Contains(in.got[0].Text, "since 10:00") || !strings.Contains(in.got[0].Text, "3 turn(s) waiting") {
		t.Fatalf("outage notice: %q", in.got[0].Text)
	}
	// A second recovery with nothing down says nothing.
	g.Succeeded()
	if len(in.kinds()) != 3 {
		t.Fatal("recovery announced twice")
	}
}

func TestTickAlertsOnce(t *testing.T) {
	g, c, in := newGate(0, false)
	g.Failed("binary missing", time.Time{})
	g.Tick()
	if len(in.kinds()) != 0 {
		t.Fatal("no alert before alert_after")
	}
	c.add(10 * time.Minute)
	g.Tick()
	g.Tick()
	c.add(time.Hour)
	g.Tick()
	if k := in.kinds(); len(k) != 1 || k[0] != NoticeOutage {
		t.Fatalf("exactly one outage alert, got %v", k)
	}
}

func TestShortBlipIsNotAnnounced(t *testing.T) {
	g, c, in := newGate(30*time.Minute, true)
	g.Failed("overloaded", time.Time{})
	c.add(2 * time.Minute)
	g.Succeeded()
	if len(in.kinds()) != 0 {
		t.Fatalf("an unannounced blip has no recovery notice, got %v", in.kinds())
	}
}

func TestNeverWithoutFallback(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after time.Duration
		have  bool
	}{{"zero threshold", 0, true}, {"no key", 30 * time.Minute, false}} {
		g, c, _ := newGate(tc.after, tc.have)
		g.Failed("down", time.Time{})
		c.add(48 * time.Hour)
		if v := g.Failed("down", time.Time{}); v.UseAPI || g.FallbackActive() {
			t.Fatalf("%s: must never use the API", tc.name)
		}
	}
}

func TestQuotaResettingSoonIsWaitedOut(t *testing.T) {
	g, c, _ := newGate(30*time.Minute, true)
	start := c.now()
	g.Failed("quota", start.Add(50*time.Minute))
	c.add(35 * time.Minute) // past the threshold, but the window resets in 15m
	v := g.Failed("quota", start.Add(50*time.Minute))
	if v.UseAPI {
		t.Fatal("a reset sooner than the threshold is waited for")
	}
	if want := start.Add(50*time.Minute + 5*time.Second); !v.RetryAt.Equal(want) {
		t.Fatalf("retry at the reset: got %v want %v", v.RetryAt, want)
	}
	// A reset far away does not hold the fallback back.
	g2, c2, _ := newGate(30*time.Minute, true)
	far := c2.now().Add(4 * time.Hour)
	g2.Failed("quota", far)
	c2.add(31 * time.Minute)
	if v := g2.Failed("quota", far); !v.UseAPI {
		t.Fatal("a reset hours away should not block the fallback")
	}
}

func TestRetryNoLaterThanEngagement(t *testing.T) {
	g, c, _ := newGate(30*time.Minute, true)
	start := c.now()
	v := g.Failed("quota", start.Add(4*time.Hour))
	if want := start.Add(30 * time.Minute); !v.RetryAt.Equal(want) {
		t.Fatalf("a parked turn retries when the fallback engages: got %v want %v", v.RetryAt, want)
	}
}
