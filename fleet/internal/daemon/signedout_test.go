package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/observe"
	"github.com/MelloB1989/karmax/fleet/internal/quotaprobe"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// answers is a reader that gives the next answer at each read; nil is a good one.
type answers struct{ errs []error }

func (a *answers) Read(context.Context, string) (quotaprobe.Reading, error) {
	err := a.errs[0]
	a.errs = a.errs[1:]
	return quotaprobe.Reading{FiveHour: 5, SevenDay: 6}, err
}

var (
	loginDenied  = fmt.Errorf("%w (HTTP 401)", quotaprobe.ErrDenied)
	loginRefused = fmt.Errorf("relay to x: not delivered: %w: Please run /login", agent.ErrSignedOut)
)

// probes makes agent-01's account answer so, a minute apart from t0 on.
func probes(f *Fleet, errs ...error) {
	w := f.worker("agent-01")
	r := &answers{}
	if f.qprobe == nil {
		f.ProbeQuota(r, map[string]func() string{w.Account: func() string { return "tok" }}, time.Minute)
	} else {
		f.qprobe.read = r
	}
	for i, err := range errs {
		r.errs = []error{err}
		f.probeAll(context.Background(), t0.Add(time.Duration(i)*time.Minute))
	}
}

func alertsOf(f *Fleet) []string {
	o := f.notify.(*outbox)
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.alerts)
}

func signedRow(t *testing.T, f *Fleet, name string) Row {
	t.Helper()
	for _, r := range f.Status(t0) {
		if r.Agent == name {
			return r
		}
	}
	t.Fatalf("no row of %s", name)
	return Row{}
}

func TestTwoRefusedProbesInARowHoldTheAccountUntilAGoodOne(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	if err := f.db.AddQuota(ledger.Quota{Account: f.worker("agent-01").Account, At: t0.Add(-24 * time.Hour), SevenDay: 3}); err != nil {
		t.Fatal(err)
	}
	down := errors.New("no rate limits in the answer (HTTP 503)")
	probes(f, loginDenied, down, loginDenied, errors.New("unreachable"), down, down)
	if r := signedRow(t, f, "agent-01"); !r.SignedOut.IsZero() || len(alertsOf(f)) != 0 {
		t.Fatalf("held without two refusals in a row: %+v, told %q", r, alertsOf(f))
	}
	probes(f, loginDenied, loginDenied, loginDenied, down)
	r := signedRow(t, f, "agent-01")
	if want := t0.Add(time.Minute); !r.SignedOut.Equal(want) || !strings.Contains(strings.Join(r.Hold().Why, ""), "signed out, needs a login (since ") {
		t.Fatalf("row %+v, hold %+v", r, r.Hold())
	}
	if a := alertsOf(f); len(a) != 1 || !strings.Contains(a[0], "agent-01") {
		t.Fatalf("told %q, want once", a)
	}
	for range 3 {
		if p := f.Pick("", t0); p.Agent == "agent-01" || p.Agent == "" {
			t.Fatalf("picked %q", p.Agent)
		}
	}
	if _, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-01"}, t0); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "signed out, needs a login") {
		t.Errorf("run --agent: %v", err)
	}
	f.recordQuota(t0.Add(3 * time.Minute))
	qs, err := f.Quota()
	if q := qs[r.Account]; err != nil || q.SignedOut.IsZero() || !q.At.Equal(t0.Add(-24*time.Hour)) {
		t.Errorf("quota %+v, %v: want the old sample, dated then", q, err)
	}
	for _, a := range f.accounts(t0) {
		if (a.Name == r.Account) == a.SignedOut.IsZero() {
			t.Errorf("account %+v", a)
		}
	}

	probes(f, nil, nil)
	if r := signedRow(t, f, "agent-01"); !r.SignedOut.IsZero() || f.ineligible(r) != "" {
		t.Errorf("still held: %+v", r)
	}
	if a := alertsOf(f); len(a) != 2 || !strings.Contains(a[1], "works again") {
		t.Errorf("told %q, want its end once", a)
	}
}

func TestASessionsAuthErrorHoldsAllItsAccount(t *testing.T) {
	t.Parallel()
	f, boxes, _ := newSlots(t)
	boxes["agent-01"].obs.Events = []observe.Event{{T: t0.Unix(), Event: "StopFailure", Session: "s-agent-01", Raw: json.RawMessage(`{"error_type":"authentication_failed"}`)}}
	f.Tick(context.Background(), t0)
	boxes["agent-01"].obs.Events = nil
	for _, n := range []string{"agent-01", "agent-01:2"} {
		if r := signedRow(t, f, n); r.SignedOut.IsZero() || !strings.Contains(f.ineligible(r), "signed out") {
			t.Errorf("%s: %+v", n, r)
		}
	}
	if r := signedRow(t, f, "agent-02"); !r.SignedOut.IsZero() {
		t.Errorf("another account's agent is held: %+v", r)
	}
	if a := alertsOf(f); len(a) != 1 {
		t.Errorf("told %q, want once", a)
	}
	probes(f, nil)
	if st := f.State("agent-01"); st.Phase == reconcile.Disabled || !st.SignedOut.IsZero() {
		t.Errorf("not let go: %+v", st)
	}
}

func TestTheHoldOutlivesFleetdAndEnableEndsIt(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	f.signOut(context.Background(), f.worker("agent-01").Account, t0)
	f.setState(f.State("agent-01"))
	g, err := New(f.cfg, f.db, f.box, f.push, f.notify)
	if err != nil {
		t.Fatal(err)
	}
	if r := signedRow(t, g, "agent-01"); !r.SignedOut.Equal(t0) {
		t.Fatalf("after a restart: %+v", r)
	}
	if err := g.Enable("agent-01"); err != nil || g.ineligible(signedRow(t, g, "agent-01")) != "" {
		t.Errorf("after enable: %v, %+v", err, signedRow(t, g, "agent-01"))
	}
}

func TestABriefADeadLoginRefusesGoesToAnotherAgentOnce(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	set(f, "agent-02", func(s *reconcile.State) { s.Quota.FiveHour = 10 })
	set(f, "agent-03", func(s *reconcile.State) { s.Quota.FiveHour = 20 })
	boxes["agent-01"].relayErr = loginRefused
	rep, err := f.Run(context.Background(), RunRequest{Brief: "x", Task: "T1"}, t0)
	if err != nil || rep.Agent != "agent-02" || rep.Task != "T1" {
		t.Fatalf("%+v, %v", rep, err)
	}
	if tk, err := f.db.Task("T1"); err != nil || !tk.Closed.IsZero() || tk.Agent != "agent-02" {
		t.Errorf("task %+v, %v", tk, err)
	}
	if st := f.State("agent-01"); st.Task != "" || st.SignedOut.IsZero() {
		t.Errorf("agent-01 %+v", st)
	}
	if n := len(boxes["agent-01"].calls); n != 1 {
		t.Errorf("%d tries at a dead login: %q", n, boxes["agent-01"].calls)
	}

	g, boxes := newPool(t)
	set(g, "agent-02", func(s *reconcile.State) { s.Quota.FiveHour = 10 })
	set(g, "agent-03", func(s *reconcile.State) { s.Quota.FiveHour = 20 })
	boxes["agent-01"].relayErr, boxes["agent-02"].relayErr = loginRefused, loginRefused
	if _, err := g.Run(context.Background(), RunRequest{Brief: "x", Task: "T2"}, t0); !errors.Is(err, agent.ErrSignedOut) {
		t.Errorf("err %v", err)
	}
	if tk, _ := g.db.Task("T2"); tk.Outcome != "undelivered" || tk.Agent != "agent-02" || len(boxes["agent-03"].calls) != 0 {
		t.Errorf("task %+v, agent-03 %q", tk, boxes["agent-03"].calls)
	}
}

// With no other agent free, a queued run waits for one.
func TestAReroutedRunWaitsInTheQueue(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	for _, n := range []string{"agent-02", "agent-03"} {
		set(f, n, func(s *reconcile.State) { s.Phase = reconcile.Working })
	}
	boxes["agent-01"].relayErr = loginRefused
	go func() {
		time.Sleep(50 * time.Millisecond)
		set(f, "agent-03", func(s *reconcile.State) { s.Phase = reconcile.Standby })
	}()
	if rep, err := f.Run(context.Background(), RunRequest{Brief: "x", Task: "T1", Queue: 10 * time.Second}, t0); err != nil || rep.Agent != "agent-03" {
		t.Errorf("%+v, %v", rep, err)
	}
}

// A follow-up to an agent that is signed out is kept, and goes out when its login works.
func TestAMessageToASignedOutAgentWaits(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	f.signOut(context.Background(), f.worker("agent-01").Account, t0)
	var held *Held
	if err := f.Tell(context.Background(), "operator", "agent-01", "hello", t0); !errors.As(err, &held) {
		t.Fatalf("err %v, want held", err)
	}
	f.resend(context.Background(), "agent-01", boxes["agent-01"], t0.Add(time.Hour))
	if c := boxes["agent-01"].calls; len(c) != 0 {
		t.Fatalf("tried while signed out: %q", c)
	}
	probes(f, nil)
	f.resend(context.Background(), "agent-01", boxes["agent-01"], t0.Add(2*time.Hour))
	if c := boxes["agent-01"].calls; len(c) != 1 || !strings.Contains(c[0], "hello") {
		t.Errorf("calls %q", c)
	}
}
