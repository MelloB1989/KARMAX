package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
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

// A try without an answer proves nothing: it does not keep an agent aside for ever.
func TestSetAsideEndsWhenTheTriesGetNoAnswer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		say    string
		proof  func(f *Fleet, account string, at time.Time)
		backAt int // minutes; -1 for never
	}{
		"no answer":                      {sayProxy, nil, 31},
		"no answer, then a quota probe":  {sayProxy, func(f *Fleet, a string, at time.Time) { f.probeWorked(context.Background(), a, at) }, 10},
		"no answer, then a relay":        {sayProxy, func(f *Fleet, _ string, at time.Time) { f.relayLogin(context.Background(), "agent-01", nil, at) }, 10},
		"the answer is no, and a probe":  {sayRefused, func(f *Fleet, a string, at time.Time) { f.probeWorked(context.Background(), a, at) }, -1},
		"the answer is no, then a relay": {sayRefused, func(f *Fleet, _ string, at time.Time) { f.relayLogin(context.Background(), "agent-01", nil, at) }, 10},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, boxes := newPool(t)
			asking(f, boxes, c.say)
			f.setAside(t.Context(), "agent-01", t0)
			account, back := f.worker("agent-01").Account, -1
			for m := 1; m <= 90 && back < 0; m++ {
				if m == 10 && c.proof != nil {
					c.proof(f, account, after(m))
				}
				tries(f, after(m))
				if f.ineligible(signedRow(t, f, "agent-01")) == "" {
					back = m
				}
			}
			if back != c.backAt {
				t.Errorf("back after %d minutes, want %d", back, c.backAt)
			}
			if l := alertsOf(f); c.backAt == 10 && (len(l) == 0 || !strings.Contains(l[len(l)-1], "works again")) || c.backAt == 31 && len(l) != 1 {
				t.Errorf("told %q", l)
			}
		})
	}
}

// A probe that worked between the start and the first try counts once that try gets no answer.
func TestAProbeBeforeTheFirstTryCounts(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	asking(f, boxes, sayProxy)
	f.setAside(t.Context(), "agent-01", t0)
	f.probeWorked(t.Context(), f.worker("agent-01").Account, t0.Add(10*time.Second))
	if signedRow(t, f, "agent-01").SetAside.IsZero() {
		t.Error("back before its own login was tried")
	}
	tries(f, t0.Add(30*time.Second))
	if r := signedRow(t, f, "agent-01"); f.ineligible(r) != "" {
		t.Errorf("not back: %s", f.ineligible(r))
	}
}

// At night an agent is set aside all the same, and a person hears of it in the morning, if it still is.
func TestASetAsideAtNightIsToldInTheMorning(t *testing.T) {
	t.Parallel()
	night, morning := t0.Add(12*time.Hour), t0.Add(20*time.Hour) // midnight, 8:00
	for name, c := range map[string]struct {
		toldAt, backAt time.Time
		want           []string
	}{
		"back before the morning": {night, night.Add(time.Hour), nil},
		"back later":              {night, morning.Add(time.Hour), []string{"is set aside", "works again"}},
		"told in the evening":     {t0, night, []string{"is set aside", "works again"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, boxes := newPool(t)
			a := asking(f, boxes, sayRefused)
			a.answer(sayProxy)
			f.setAside(t.Context(), "agent-01", c.toldAt)
			if signedRow(t, f, "agent-01").SetAside.IsZero() {
				t.Fatal("not set aside")
			}
			before := len(alertsOf(f))
			quiet := func(at time.Time) {
				if n := len(alertsOf(f)); !f.cfg.Requests.Awake(at) && n != before {
					t.Errorf("told at %s: %q", at, alertsOf(f))
				}
			}
			quiet(c.toldAt)
			for at := c.toldAt.Add(time.Minute); at.Before(morning.Add(2 * time.Hour)); at = at.Add(10 * time.Minute) {
				if !at.Before(c.backAt) {
					f.loginWorked(t.Context(), "agent-01", at)
				} else {
					f.setAside(t.Context(), "agent-01", at)
				}
				f.checkLogins(at)
				f.loginWG.Wait()
				quiet(at)
			}
			l := alertsOf(f)
			if len(l) != len(c.want) {
				t.Fatalf("told %q, want %q", l, c.want)
			}
			for i, w := range c.want {
				if !strings.Contains(l[i], w) {
					t.Errorf("told %q, want %q", l[i], w)
				}
			}
		})
	}
}

// deafNotify is a way to the operator that fails while it is down; during runs while a notice is on its way.
type deafNotify struct {
	*outbox
	down   bool
	during func()
}

func (d *deafNotify) Notify(ctx context.Context, text string) error {
	if d.during != nil {
		d.during()
	}
	if d.down {
		return errors.New("no way out")
	}
	return d.outbox.Notify(ctx, text)
}

// A notice that does not go out is kept until it does, over a restart too, and goes out once.
func TestTheNoticesOfASetAsideAgentAreKeptUntilTheyAreOut(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	a := asking(f, boxes, sayRefused)
	out := &deafNotify{outbox: &outbox{}, down: true}
	f.notify = out
	told := func(want ...string) {
		t.Helper()
		if len(out.alerts) != len(want) {
			t.Fatalf("told %q, want %q", out.alerts, want)
		}
		for i, w := range want {
			if !strings.Contains(out.alerts[i], w) {
				t.Fatalf("told %q, want %q", out.alerts, want)
			}
		}
	}
	f.setAside(t.Context(), "agent-01", t0)
	f.checkLogins(after(1))
	f.loginWG.Wait()
	told()
	g, err := New(f.cfg, f.db, f.box, f.push, out)
	if err != nil {
		t.Fatal(err)
	}
	out.down = false
	for m := 2; m < 4; m++ {
		g.checkLogins(after(m).Add(-30 * time.Second))
		g.loginWG.Wait()
	}
	told("is set aside")
	out.down = true
	a.answer(sayGood)
	g.loginWorked(t.Context(), "agent-01", after(5))
	told("is set aside")
	out.down = false
	for m := 6; m < 9; m++ {
		g.checkLogins(after(m))
		g.loginWG.Wait()
	}
	told("is set aside", "works again")
}

func TestAnAgentBackWhileItsNoticeIsOnItsWay(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		down bool
		want int
	}{"it goes out, and the word that it is back": {false, 2}, "it does not, and there is nothing to say": {true, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, boxes := newPool(t)
			asking(f, boxes, sayGood)
			out := &deafNotify{outbox: &outbox{}, down: c.down}
			out.during = func() {
				out.during = nil
				f.loginWorked(t.Context(), "agent-01", t0)
			}
			f.notify = out
			f.setAside(t.Context(), "agent-01", t0)
			out.down = false
			for m := 1; m < 4; m++ {
				f.checkLogins(after(m))
				f.loginWG.Wait()
			}
			if len(out.alerts) != c.want {
				t.Errorf("told %q", out.alerts)
			}
		})
	}
}

// The notice that an account is signed out is kept until it is out, and one that never went out needs no word at the end.
func TestTheNoticeOfASignedOutAccountIsKeptUntilItIsOut(t *testing.T) {
	t.Parallel()
	for name, heard := range map[string]bool{"it goes out later": true, "the login is back first": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, boxes := newPool(t)
			a := asking(f, boxes, sayRefused)
			out := &deafNotify{outbox: &outbox{}, down: true}
			f.notify = out
			account := f.worker("agent-01").Account
			f.signOut(t.Context(), account, "agent-01", t0)
			if signedRow(t, f, "agent-01").SignedOut.IsZero() || len(out.alerts) != 0 {
				t.Fatalf("told %q", out.alerts)
			}
			g, err := New(f.cfg, f.db, f.box, f.push, out)
			if err != nil {
				t.Fatal(err)
			}
			look := func(from, to int) {
				for m := from; m <= to; m++ {
					g.checkLogins(after(m))
					g.loginWG.Wait()
				}
			}
			if heard {
				out.down = false
				look(1, 6)
				if len(out.alerts) != 1 || !strings.Contains(out.alerts[0], "is signed out") {
					t.Fatalf("told %q", out.alerts)
				}
			}
			out.down = false
			a.answer(sayGood)
			g.loginWorked(t.Context(), "agent-01", after(10))
			look(11, 20)
			if n := len(out.alerts); heard && (n != 2 || !strings.Contains(out.alerts[1], "works again")) || !heard && n != 0 {
				t.Errorf("told %q", out.alerts)
			}
		})
	}
}

// A notice that arrives although the way there answers with an error does not come again and again.
func TestANoticeThatFailsIsTriedLessOftenAndGivenUp(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	var at []int
	m := 0
	f.notify = &deafNotify{outbox: &outbox{}, down: true, during: func() { at = append(at, m) }}
	for ; m < 24*60; m++ {
		if m == 10 { // over a restart too
			g, err := New(f.cfg, f.db, f.box, f.push, f.notify)
			if err != nil {
				t.Fatal(err)
			}
			f = g
		}
		if f.alertOut(t.Context(), "agent-01", "k", after(m), "look") {
			break
		}
	}
	if want := []int{0, 2, 4, 34, 154, 274, 394, 514}; !slices.Equal(at, want) || m != 514 {
		t.Errorf("tried at %v, given up at %d; want %v", at, m, want)
	}
	if tries, _, err := f.db.AlertTries("k"); err != nil || tries != 0 {
		t.Errorf("%d tries are left, %v", tries, err)
	}
}
