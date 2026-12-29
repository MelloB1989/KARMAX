package daemon

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// notLoggedIn is what a relay says in a container that has no login: not the API's own words.
var notLoggedIn = fmt.Errorf("relay to x: not delivered: %w: Not logged in · Please run /login", agent.ErrSignedOut)

// noLoginBox is agent-01's container without any login, until it has one.
type noLoginBox struct{ *asked }

func (b noLoginBox) Rsh(ctx context.Context, argv []string, in io.Reader, w io.Writer) (target.Result, error) {
	b.mu.Lock()
	none := b.say == ""
	b.mu.Unlock()
	if argv[2] == askScript && none {
		return target.Result{Exit: noLogin}, nil
	}
	return b.asked.Rsh(ctx, argv, in, w)
}

func runs(t *testing.T, f *Fleet, task string, at time.Time) string {
	t.Helper()
	rep, err := f.Run(t.Context(), RunRequest{Brief: "x", Task: task}, at)
	if err != nil {
		t.Fatal(err)
	}
	return rep.Agent
}

func TestTheFirstStartADeadLoginRefusesSetsTheAgentAside(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]error{"the API's word": loginRefused, "no login": notLoggedIn} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, boxes, _ := newSlots(t)
			a := asking(f, boxes, sayRefused)
			boxes["agent-01"].relayErr = refusal
			if on := runs(t, f, "T1", t0); on == "agent-01" || f.worker(on).Agent == "agent-01" {
				t.Fatalf("T1 is on %s", on)
			}
			for _, n := range []string{"agent-01", "agent-01:2"} {
				r := signedRow(t, f, n)
				if r.SetAside.IsZero() || !r.SignedOut.IsZero() || !strings.Contains(f.ineligible(r), "set aside: a task could not start for its login") || !r.Hold().Held() {
					t.Errorf("%s: %+v, %q", n, r, f.ineligible(r))
				}
			}
			for _, c := range f.Pick("", t0).Candidates {
				if f.worker(c.Agent).Agent == "agent-01" && c.Eligible {
					t.Errorf("%s may still be chosen", c.Agent)
				}
			}
			if l := alertsOf(f); len(l) != 1 || !strings.Contains(l[0], "agent-01 is set aside") {
				t.Errorf("told %q, want once", l)
			}
			// It outlives fleetd, and ends by itself when a try works.
			g, err := New(f.cfg, f.db, f.box, f.push, f.notify)
			if err != nil {
				t.Fatal(err)
			}
			for i := range 20 {
				tries(g, t0.Add(time.Duration(i)*time.Minute))
			}
			if r := signedRow(t, g, "agent-01"); g.ineligible(r) == "" || len(alertsOf(g)) != 1 {
				t.Errorf("%q, told %q", g.ineligible(r), alertsOf(g))
			}
			a.answer(sayGood)
			tries(g, t0.Add(30*time.Minute))
			if r := signedRow(t, g, "agent-01"); !r.SetAside.IsZero() || g.ineligible(r) != "" {
				t.Errorf("still aside: %+v", r)
			}
			if l := alertsOf(g); len(l) != 2 || !strings.Contains(l[1], "works again") {
				t.Errorf("told %q", l)
			}
		})
	}
}

func TestAnAgentSetAsideWithAGoodLoginIsBackAtTheNextTick(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	asking(f, boxes, sayGood)
	boxes["agent-01"].relayErr = loginRefused
	runs(t, f, "T1", t0)
	if r := signedRow(t, f, "agent-01"); r.SetAside.IsZero() {
		t.Fatal("not set aside")
	}
	tries(f, t0.Add(30*time.Second))
	if r := signedRow(t, f, "agent-01"); f.ineligible(r) != "" {
		t.Errorf("not back: %s", f.ineligible(r))
	}
}

// A container without a login counts as signed out: the try's answer is no.
func TestAContainerWithoutALoginIsSignedOut(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	a := asking(f, boxes, "")
	inner := f.box
	f.box = func(n string) Box {
		if n == "agent-01" {
			return noLoginBox{a}
		}
		return inner(n)
	}
	f.doubtLogin("agent-01", t0)
	tries(f, t0.Add(30*time.Second))
	tries(f, t0.Add(4*time.Minute))
	if r := signedRow(t, f, "agent-01"); r.SignedOut.IsZero() {
		t.Fatalf("%+v", r)
	}
	a.answer(sayGood)
	tries(f, t0.Add(10*time.Minute))
	if r := signedRow(t, f, "agent-01"); f.ineligible(r) != "" {
		t.Errorf("not back: %s", f.ineligible(r))
	}
}

func TestWhenAllStartsAreRefusedNobodyIsSetAside(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	accounts := map[string]bool{}
	for _, w := range f.cfg.Workers() {
		if !accounts[w.Account] {
			accounts[w.Account] = true
			boxes[w.Name].relayErr = loginRefused
			set(f, w.Name, func(s *reconcile.State) { s.Phase = reconcile.Standby })
		}
	}
	var names []string
	for _, w := range f.cfg.Workers() {
		names = append(names, w.Name)
	}
	for i, n := range names {
		f.setAside(t.Context(), n, t0.Add(time.Duration(i)*time.Second))
		if i < len(names)-1 && signedRow(t, f, n).SetAside.IsZero() {
			t.Errorf("%s is not set aside while others may work", n)
		}
	}
	for _, n := range names {
		if r := signedRow(t, f, n); !r.SetAside.IsZero() {
			t.Errorf("%s is set aside though all are refused", n)
		}
	}
}

func TestEnableAndANewLoginEndSettingAside(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	a := asking(f, boxes, sayRefused)
	f.setAside(t.Context(), "agent-01", t0)
	f.tickOne(t.Context(), "agent-01", t0.Add(time.Minute))
	a.mu.Lock()
	a.hash = "bb"
	a.mu.Unlock()
	f.tickOne(t.Context(), "agent-01", t0.Add(2*time.Minute))
	if r := signedRow(t, f, "agent-01"); !r.SetAside.IsZero() {
		t.Error("another login did not end it")
	}
	f.setAside(t.Context(), "agent-01", t0.Add(3*time.Minute))
	if err := f.Enable("agent-01"); err != nil {
		t.Fatal(err)
	}
	if r := signedRow(t, f, "agent-01"); !r.SetAside.IsZero() {
		t.Error("enable did not end it")
	}
}
