package agent

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/harnessgate"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// meteredBrain is the metered fallback, counting every time it is asked.
type meteredBrain struct {
	stubBrain
	mu    sync.Mutex
	calls int
}

func (c *meteredBrain) ProcessMessageWithheld(context.Context, string, []tools.Tool, map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return "answered by the API", nil, nil
}

func (c *meteredBrain) n() int { c.mu.Lock(); defer c.mu.Unlock(); return c.calls }

// switchSender is a harness that is down until up is set.
type switchSender struct {
	mu       sync.Mutex
	up       bool
	failWith error // when down: an error (with Outage) instead of a decline
	resetsAt time.Time
	sends    int
}

func (s *switchSender) Send(context.Context, string, string, string) (HarnessTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sends++
	if s.up {
		return HarnessTurn{Available: true, Text: "answered by Claude Code"}, nil
	}
	if s.failWith != nil {
		return HarnessTurn{Available: false, Reason: s.failWith.Error(), Outage: true}, s.failWith
	}
	return HarnessTurn{Available: false, Reason: "the account refused: rejected", ResetsAt: s.resetsAt}, nil
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

type alerts struct {
	mu  sync.Mutex
	got []harnessgate.NoticeKind
}

func (a *alerts) notify(n harnessgate.Notice) {
	a.mu.Lock()
	a.got = append(a.got, n.Kind)
	a.mu.Unlock()
}
func (a *alerts) list() []harnessgate.NoticeKind {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]harnessgate.NoticeKind(nil), a.got...)
}

func exclusiveRig(fallbackAfter time.Duration, fb Brain) (*switchSender, *fakeClock, *alerts, Brain) {
	clk := &fakeClock{t: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)}
	al := &alerts{}
	g := harnessgate.New(harnessgate.Config{FallbackAfter: fallbackAfter, AlertAfter: 10 * time.Minute,
		HaveFallback: fb != nil, Now: clk.now, Notify: al.notify})
	s := &switchSender{}
	return s, clk, al, NewExclusiveHarnessBrain(s, "agent:a", "agent", g, fb)
}

func ask(b Brain) (string, error) {
	out, _, err := b.ProcessMessageWithheld(context.Background(), "hello", nil, nil)
	return out, err
}

// The rule: under the threshold a declined turn never reaches the API. It is
// parked with a retry time instead.
func TestExclusiveDeclineUnderThresholdNeverTouchesTheAPI(t *testing.T) {
	fb := &meteredBrain{}
	_, clk, _, b := exclusiveRig(30*time.Minute, fb)
	for i := 0; i < 5; i++ {
		out, err := ask(b)
		p, ok := Parked(err)
		if !ok || out != "" {
			t.Fatalf("turn %d: want a parked turn, got %q %v", i, out, err)
		}
		if !p.RetryAt.After(clk.now()) {
			t.Fatalf("retry_at %v is not in the future", p.RetryAt)
		}
		clk.add(5 * time.Minute) // 0..20m into the outage
	}
	if fb.n() != 0 {
		t.Fatalf("the API fallback was called %d time(s) under the threshold", fb.n())
	}
}

// With no fallback configured at all (zero threshold, or no key), it never does.
func TestExclusiveWithoutFallbackNeverTouchesTheAPI(t *testing.T) {
	fb := &meteredBrain{}
	_, clk, _, b := exclusiveRig(0, fb)
	ask(b)
	clk.add(72 * time.Hour)
	if _, err := ask(b); err == nil {
		t.Fatal("expected a parked turn")
	} else if _, ok := Parked(err); !ok {
		t.Fatalf("want ParkedError, got %v", err)
	}
	if fb.n() != 0 {
		t.Fatal("the API was used with api_fallback_after unset")
	}

	_, _, _, nilFallback := exclusiveRig(30*time.Minute, nil)
	if _, err := ask(nilFallback); err == nil {
		t.Fatal("expected a parked turn")
	}
}

// Past the threshold the API answers; when the harness is back, turns go to
// the harness again; and each state change is announced exactly once.
func TestExclusiveFallbackAfterThresholdAndRecovery(t *testing.T) {
	fb := &meteredBrain{}
	s, clk, al, b := exclusiveRig(30*time.Minute, fb)
	s.failWith = errors.New("claude: not logged in")

	if _, err := ask(b); err == nil {
		t.Fatal("first failure must park")
	}
	clk.add(31 * time.Minute)
	for i := 0; i < 3; i++ {
		out, err := ask(b)
		if err != nil || out != "answered by the API" {
			t.Fatalf("past the threshold: %q %v", out, err)
		}
	}
	if fb.n() != 3 {
		t.Fatalf("fallback calls = %d, want 3", fb.n())
	}

	s.mu.Lock()
	s.up = true
	s.mu.Unlock()
	out, err := ask(b)
	if err != nil || out != "answered by Claude Code" {
		t.Fatalf("after recovery: %q %v", out, err)
	}
	if fb.n() != 3 {
		t.Fatal("the API was used after the harness recovered")
	}

	want := []harnessgate.NoticeKind{harnessgate.NoticeOutage, harnessgate.NoticeFallback, harnessgate.NoticeRecovered}
	got := al.list()
	if len(got) != len(want) {
		t.Fatalf("alerts %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("alerts %v, want %v", got, want)
		}
	}
}

// A turn that acted before the harness failed is not run again anywhere,
// even in a fallback period.
func TestExclusiveActedTurnIsNotRerun(t *testing.T) {
	fb := &meteredBrain{}
	clk := &fakeClock{t: time.Now()}
	g := harnessgate.New(harnessgate.Config{FallbackAfter: time.Minute, HaveFallback: true, Now: clk.now})
	g.Failed("down", time.Time{})
	clk.add(time.Hour)
	b := NewExclusiveHarnessBrain(actedSender{}, "agent:a", "agent", g, fb)
	_, recs, err := b.ProcessMessageWithheld(context.Background(), "do it", nil, nil)
	if err == nil || len(recs) != 1 || fb.n() != 0 {
		t.Fatalf("err=%v recs=%d fallback=%d", err, len(recs), fb.n())
	}
	if _, ok := Parked(err); ok {
		t.Fatal("an acted turn is reported, not parked (parking would run it twice)")
	}
}

type actedSender struct{}

func (actedSender) Send(context.Context, string, string, string) (HarnessTurn, error) {
	return HarnessTurn{Available: false, Reason: "died", Outage: true,
		ToolCalls: []HarnessToolCall{{Name: "Bash"}}}, errors.New("session died")
}

// A quota refusal whose window resets soon parks until the reset, past the
// threshold or not.
func TestExclusiveQuotaResetSoonIsWaitedOut(t *testing.T) {
	fb := &meteredBrain{}
	s, clk, _, b := exclusiveRig(30*time.Minute, fb)
	s.resetsAt = clk.now().Add(40 * time.Minute)
	ask(b)
	clk.add(32 * time.Minute)
	_, err := ask(b)
	p, ok := Parked(err)
	if !ok || fb.n() != 0 {
		t.Fatalf("want parked until the reset, got %v (fallback %d)", err, fb.n())
	}
	if !p.RetryAt.After(s.resetsAt.Add(-time.Second)) {
		t.Fatalf("retry_at %v is before the reset %v", p.RetryAt, s.resetsAt)
	}
}
