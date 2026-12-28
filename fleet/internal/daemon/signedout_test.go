package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/observe"
	"github.com/MelloB1989/karmax/fleet/internal/quotaprobe"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// answers is a reader that gives the next answer at each read; nil, and any after the last, is a good one.
type answers struct {
	mu   sync.Mutex
	errs []error
}

func (a *answers) Read(context.Context, string) (quotaprobe.Reading, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var err error
	if len(a.errs) > 0 {
		err, a.errs = a.errs[0], a.errs[1:]
	}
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
		r.mu.Lock()
		r.errs = []error{err}
		r.mu.Unlock()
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
	f.Tick(context.Background(), t0.Add(time.Minute))
	if st := f.State("agent-01"); st.Phase != reconcile.Disabled || st.SignedOut.IsZero() {
		t.Fatalf("a good probe let it go: %+v", st)
	}
	boxes["agent-01"].obs.Events = []observe.Event{{T: t0.Add(2 * time.Minute).Unix(), Event: "Stop", Session: "s-agent-01"}}
	f.Tick(context.Background(), t0.Add(2*time.Minute))
	if st := f.State("agent-01"); st.Phase == reconcile.Disabled || !st.SignedOut.IsZero() {
		t.Errorf("not let go after a good turn: %+v", st)
	}
	if a := alertsOf(f); len(a) != 2 || !strings.Contains(a[1], "works again") {
		t.Errorf("told %q, want its end once", a)
	}
}

func TestTheHoldOutlivesFleetdAndEnableEndsIt(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	f.signOut(context.Background(), f.worker("agent-01").Account, "agent-01", t0)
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

func TestABriefADeadLoginRefusesGoesToAnotherAgent(t *testing.T) {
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
	for _, b := range boxes {
		b.relayErr = loginRefused
	}
	_, err = g.Run(context.Background(), RunRequest{Brief: "x", Task: "T2"}, t0)
	if !errors.Is(err, agent.ErrSignedOut) || !strings.Contains(err.Error(), "agent-01 was passed over") || !strings.Contains(err.Error(), "agent-02 was passed over") {
		t.Errorf("err %v", err)
	}
	if tk, _ := g.db.Task("T2"); tk.Outcome != "undelivered" || tk.Agent != "agent-03" {
		t.Errorf("task %+v", tk)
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
	f.signOut(context.Background(), f.worker("agent-01").Account, "agent-01", t0)
	var held *Held
	if err := f.Tell(context.Background(), "operator", "agent-01", "hello", t0); !errors.As(err, &held) {
		t.Fatalf("err %v, want held", err)
	}
	f.resend(context.Background(), "agent-01", boxes["agent-01"], t0.Add(time.Hour))
	if c := boxes["agent-01"].calls; len(c) != 0 {
		t.Fatalf("tried while signed out: %q", c)
	}
	if err := f.Enable("agent-01"); err != nil {
		t.Fatal(err)
	}
	f.resend(context.Background(), "agent-01", boxes["agent-01"], t0.Add(2*time.Hour))
	if c := boxes["agent-01"].calls; len(c) != 1 || !strings.Contains(c[0], "hello") {
		t.Errorf("calls %q", c)
	}
}

// loginBox is a box whose container has a login to hash.
type loginBox struct {
	*box
	print *string
}

func (b loginBox) Rsh(_ context.Context, _ []string, _ io.Reader, w io.Writer) (target.Result, error) {
	_, err := io.WriteString(w, *b.print+"  -\n")
	return target.Result{}, err
}

// Whatever ends and starts the hold of one dead login, you are told once, and
// again only once it has worked.
func TestOneDeadLoginIsToldOnceUntilItWorked(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	print, inner := "aa", f.box
	f.box = func(n string) Box {
		if n == "agent-01" {
			return loginBox{boxes[n], &print}
		}
		return inner(n)
	}
	ctx, account := context.Background(), f.worker("agent-01").Account
	held := func(want bool, when string) {
		t.Helper()
		if got := !signedRow(t, f, "agent-01").SignedOut.IsZero(); got != want {
			t.Fatalf("%s: held %v, want %v", when, got, want)
		}
	}
	refuse := func() { f.relayLogin(ctx, "agent-01", loginRefused, t0) }
	refuse()
	f.tickOne(ctx, "agent-01", t0)
	f.tickOne(ctx, "agent-01", t0.Add(time.Minute))
	probes(f, nil)
	held(true, "the same login, and a good probe")
	print = "bb"
	f.tickOne(ctx, "agent-01", t0.Add(2*time.Minute))
	held(false, "another login")
	refuse()
	held(true, "refused again")
	if err := f.Enable("agent-01"); err != nil {
		t.Fatal(err)
	}
	held(false, "enabled")
	refuse()
	probes(f, loginDenied, loginDenied, nil)
	held(true, "the probe's own trouble came and went")
	if a := alertsOf(f); len(a) != 1 {
		t.Fatalf("told %q, want once", a)
	}
	f.relayLogin(ctx, "agent-02", nil, t0)
	held(true, "another agent's relay got through")
	f.relayLogin(ctx, "agent-01", nil, t0)
	held(false, "a relay got through")
	refuse()
	if a := alertsOf(f); len(a) != 3 || !strings.Contains(a[1], "works again") || !strings.Contains(a[2], "is signed out") {
		t.Errorf("told %q", a)
	}
	if d := f.deadLogin(account); d.On != "agent-01" {
		t.Errorf("%+v", d)
	}
}

func TestANamedAgentsBriefWaitsForItsLoginAndTheGiverIsTold(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	boxes["agent-01"].relayErr = loginRefused
	rep, err := f.Run(context.Background(), RunRequest{Brief: "do it", Agent: "agent-01", Task: "T1"}, t0)
	if err != nil || rep.Agent != "agent-01" || !strings.Contains(rep.Why, "signed out, needs a login") {
		t.Fatalf("%+v, %v", rep, err)
	}
	if tk, err := f.db.Task("T1"); err != nil || !tk.Closed.IsZero() || f.State("agent-01").Task != "T1" {
		t.Fatalf("task %+v, %v", tk, err)
	}
	boxes["agent-01"].relayErr = nil
	if err := f.Enable("agent-01"); err != nil {
		t.Fatal(err)
	}
	f.resend(context.Background(), "agent-01", boxes["agent-01"], t0.Add(time.Hour))
	if c := boxes["agent-01"].calls; len(c) != 2 || !strings.Contains(c[1], "Task T1 from operator. do it") {
		t.Errorf("calls %q", c)
	}
}

func TestATaskWithFilesGoesOnWithThem(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		agent     string // the run's --agent
		dead      []string
		wantAgent string
		wantOpen  bool
	}{
		"to another agent": {dead: []string{"agent-01"}, wantAgent: "agent-02", wantOpen: true},
		"to the next one":  {dead: []string{"agent-01", "agent-02"}, wantAgent: "agent-03", wantOpen: true},
		"all are dead":     {dead: []string{"agent-01", "agent-02", "agent-03"}, wantAgent: "agent-03"},
		"named, it stays":  {agent: "agent-01", dead: []string{"agent-01"}, wantAgent: "agent-01", wantOpen: true},
	} {
		t.Run(name, func(t *testing.T) {
			f, boxes := newPool(t)
			set(f, "agent-02", func(s *reconcile.State) { s.Quota.FiveHour = 10 })
			set(f, "agent-03", func(s *reconcile.State) { s.Quota.FiveHour = 20 })
			roots, inner := map[string]*fakeExec{}, f.box
			for _, n := range []string{"agent-01", "agent-02", "agent-03"} {
				roots[n] = &fakeExec{root: t.TempDir()}
				if err := os.Mkdir(filepath.Join(roots[n].root, "work"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			f.box = func(n string) Box {
				if x := roots[n]; x != nil {
					return &fileBox{box: boxes[n], a: &agent.Agent{Name: n, C: target.Container{Exec: []string{"docker"}, Name: n, Runner: x}}}
				}
				return inner(n)
			}
			for _, n := range tc.dead {
				boxes[n].relayErr = loginRefused
			}
			ctx := context.Background()
			rep, err := f.Run(ctx, RunRequest{Brief: "read them", Agent: tc.agent, Task: "T-f", Attach: true}, t0)
			if err != nil || rep.Agent != "agent-01" {
				t.Fatalf("%+v, %v", rep, err)
			}
			if _, err := f.PutFiles(ctx, "agent-01", "/work/inbox/T-f", packTar(t, tree(t, t.TempDir()))); err != nil {
				t.Fatal(err)
			}
			rep, err = f.Brief(ctx, "T-f", "", "", "read them", t0)
			switch {
			case tc.agent != "" && (err != nil || !strings.Contains(rep.Why, "signed out, needs a login")),
				!tc.wantOpen && !errors.Is(err, agent.ErrSignedOut),
				tc.agent == "" && tc.wantOpen && (err != nil || rep.Agent != tc.wantAgent || !strings.Contains(rep.Why, "agent-01 was passed over")):
				t.Fatalf("brief: %+v, %v", rep, err)
			}
			tk, err := f.db.Task("T-f")
			if err != nil || tk.Agent != tc.wantAgent || tk.Closed.IsZero() != tc.wantOpen {
				t.Fatalf("task %+v, %v", tk, err)
			}
			if b, err := os.ReadFile(filepath.Join(roots[tc.wantAgent].root, "work/inbox/T-f/proj/keep.txt")); err != nil || string(b) != "body keep.txt" {
				t.Errorf("its files: %q, %v", b, err)
			}
		})
	}
}

// fourOnSonnet is a fleet of four that a run for opus tries in the order
// agent-03, agent-05, agent-01, agent-02, each with a filesystem of its own;
// agent-03 has a switch dialog that nothing gets past.
func fourOnSonnet(t *testing.T) (*Fleet, map[string]*box, map[string]*fakeExec) {
	t.Helper()
	cfg, err := config.Parse([]byte(poolYAML + "  agent-05: {host: pc2, token_env: T5}\n"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.StateDir = t.TempDir()
	boxes := map[string]*box{}
	for _, n := range append(cfg.AgentNames(), "karmax") {
		boxes[n] = &box{transcript: map[string]string{}, obs: healthy(n)}
	}
	f, err := New(cfg, openLedger(t, filepath.Join(cfg.StateDir, "fleet.db")), func(name string) Box { return boxes[name] }, &outbox{}, &outbox{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
	f.waitEvery, f.relayBackoff, f.soonEvery = 5*time.Millisecond, nil, 0
	f.modelPoll, f.modelWait = time.Millisecond, 100*time.Millisecond
	roots := map[string]*fakeExec{}
	order := []string{"agent-03", "agent-05", "agent-01", "agent-02"}
	for _, n := range order {
		a := f.cfg.Agents[n]
		a.Models, a.Model = []string{"sonnet", "opus"}, "sonnet"
		f.cfg.Agents[n] = a
		live(boxes[n], n, "claude-sonnet-5-6", "Sonnet 5.6")
		boxes[n].model = "Sonnet 5.6"
		roots[n] = &fakeExec{root: t.TempDir()}
		if err := os.Mkdir(filepath.Join(roots[n].root, "work"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.Tick(context.Background(), t0)
	f.Tick(context.Background(), t0)
	for i, n := range order {
		set(f, n, func(s *reconcile.State) { s.Quota.FiveHour = float64(10 * i) })
	}
	inner, stuck := f.box, &dialogOn{box: boxes["agent-03"], screen: live2356}
	f.box = func(n string) Box {
		switch x := roots[n]; {
		case n == "agent-03":
			return stuck
		case x != nil:
			return &fileBox{box: boxes[n], a: &agent.Agent{Name: n, C: target.Container{Exec: []string{"docker"}, Name: n, Runner: x}}}
		}
		return inner(n)
	}
	return f, boxes, roots
}

// A dialog that stays, then a dead login: one count for both, at most two
// other agents, no agent twice, and the giver hears of each.
func TestBothCausesOneAfterTheOtherAreCountedTogether(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		files bool
		dead  []string
		want  string
		open  bool
	}{
		"to the third":             {dead: []string{"agent-05"}, want: "agent-01", open: true},
		"with files, to the third": {files: true, dead: []string{"agent-05"}, want: "agent-01", open: true},
		"no fourth":                {dead: []string{"agent-05", "agent-01"}, want: "agent-01"},
		"with files, no fourth":    {files: true, dead: []string{"agent-05", "agent-01"}, want: "agent-01"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, boxes, roots := fourOnSonnet(t)
			for _, n := range tc.dead {
				boxes[n].relayErr = loginRefused
			}
			ctx := context.Background()
			rep, err := f.Run(ctx, RunRequest{Brief: "do a thing", Model: "opus", Task: "T-b", Attach: tc.files}, t0)
			if tc.files {
				if err != nil || rep.Agent != "agent-05" {
					t.Fatalf("placed: %+v, %v", rep, err)
				}
				if _, err := f.PutFiles(ctx, rep.Agent, "/work/inbox/T-b", packTar(t, tree(t, t.TempDir()))); err != nil {
					t.Fatal(err)
				}
				rep, err = f.Brief(ctx, "T-b", "", "", "do a thing", t0)
			}
			said := rep.Why
			if err != nil {
				said = err.Error()
			}
			if (err == nil) != tc.open || strings.Count(said, "agent-03 was passed over") != 1 || strings.Count(said, "agent-05 was passed over") != 1 {
				t.Fatalf("%+v, %v", rep, err)
			}
			if tk, err := f.db.Task("T-b"); err != nil || tk.Agent != tc.want || tk.Closed.IsZero() != tc.open {
				t.Errorf("task %+v, %v", tk, err)
			}
			for n, want := range map[string]int{"agent-03": 0, "agent-05": 1, "agent-01": 1, "agent-02": 0} {
				if got := calls(boxes[n], "relay"); len(got) != want {
					t.Errorf("%s got %q, want %d", n, got, want)
				}
			}
			if tc.files {
				if b, err := os.ReadFile(filepath.Join(roots["agent-01"].root, "work/inbox/T-b/proj/keep.txt")); err != nil || string(b) != "body keep.txt" {
					t.Errorf("its files: %q, %v", b, err)
				}
			}
		})
	}
}
