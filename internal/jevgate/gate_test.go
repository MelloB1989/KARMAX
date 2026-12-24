package jevgate

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

type rig struct {
	*Gate
	t     *testing.T
	st    *store.Store
	clock *worktest.Clock
	told  []Outage
	heard int
	fail  error // of Tell
}

func newRig(t *testing.T, l Limits) *rig {
	r := &rig{t: t, st: worktest.Store(t, ":memory:"), clock: worktest.NewClock()}
	r.restart(l)
	return r
}

func (r *rig) restart(l Limits) {
	r.Gate = New(r.st, Options{Limits: l, Now: r.clock.Now, Heard: func(error) { r.heard++ },
		Tell: func(_ context.Context, o Outage) error {
			if r.fail == nil {
				r.told = append(r.told, o)
			}
			return r.fail
		}})
}

// call is one request that ends with err.
func (r *rig) call(use Use, ceiling int64, err error) error {
	p, no := r.Enter(For(r.t.Context(), use, ceiling), 100)
	if no != nil {
		return no
	}
	var u *jev.Usage
	if err == nil {
		u = &jev.Usage{InputTokens: 80}
	}
	p.Done(r.t.Context(), u, err, false)
	return nil
}

func (r *rig) made(use Use, n int) (made int64) {
	for range n {
		if r.call(use, 0, nil) == nil {
			made++
		}
	}
	return made
}

func (r *rig) spent(use Use) (out store.JevSpend) {
	st, err := r.Status(1)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, s := range st.Spend {
		if s.Use == string(use) {
			out = s
		}
	}
	return out
}

var refused = &jev.APIError{StatusCode: 402, Message: "no credits"}

func TestTwoProcessesShareOneLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	c := worktest.NewClock()
	var ok atomic.Int64
	var wg sync.WaitGroup
	var gates []*Gate
	for range 2 {
		gates = append(gates, New(worktest.Store(t, path), Options{Now: c.Now, Limits: Limits{Calls: 100}}))
	}
	for _, g := range gates {
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 150 {
					if p, err := g.Enter(For(t.Context(), Approval, 0), 1); err == nil {
						ok.Add(1)
						p.Done(t.Context(), &jev.Usage{InputTokens: 1}, nil, false)
					}
				}
			}()
		}
	}
	wg.Wait()
	if n := ok.Load(); n > 100 || n < 90 {
		t.Errorf("%d calls let through, limit 100", n)
	}
	st, err := gates[0].Status(1)
	if err != nil || len(st.Spend) != 1 || st.Spend[0].Calls != ok.Load() {
		t.Errorf("%+v, %d were let through, %v", st.Spend, ok.Load(), err)
	}
}

func TestTheDayIsShared(t *testing.T) {
	r := newRig(t, Limits{Calls: 1000})
	for _, tc := range []struct {
		use  Use
		want int64
	}{
		{Capture, 150},   // its own share
		{Routing, 250},   // its own share
		{Decision, 400},  // all together at 800
		{Capture, 0},     // had it
		{Screening, 100}, // all together at 900
		{Approval, 100},  // the rest of the day is theirs
		{Approval, 0},
	} {
		if n := r.made(tc.use, 1200); n != tc.want {
			t.Errorf("%s: %d calls, want %d", tc.use, n, tc.want)
		}
	}
	r.clock.Add(24 * time.Hour)
	if n := r.made(Routing, 3); n != 3 {
		t.Errorf("a new day gave %d calls", n)
	}
	// Whatever the others do, screening has more to come than they had.
	r = newRig(t, Limits{Calls: 1000})
	r.made(Decision, 1200)
	r.made(Routing, 1200)
	if n := r.made(Screening, 1200); n != 300 {
		t.Errorf("screening after the others: %d", n)
	}
}

func TestTokensAreLimitedAsWell(t *testing.T) {
	r := newRig(t, Limits{Tokens: 1000})
	if n := r.made(Approval, 100); n != 12 { // 80 each, and 100 are set aside
		t.Errorf("%d calls", n)
	}
	if s := r.spent(Approval); s.Tokens != 960 || s.Calls != 12 {
		t.Errorf("%+v", s)
	}
}

func TestWithoutALimitItCounts(t *testing.T) {
	r := newRig(t, Limits{})
	if n := r.made(Routing, 500); n != 500 {
		t.Errorf("%d calls", n)
	}
	if s := r.spent(Routing); s.Calls != 500 || s.Tokens != 40000 || r.heard != 500 {
		t.Errorf("%+v, %d heard", s, r.heard)
	}
	if err := r.call(Routing, 500, nil); !errors.Is(err, ErrLimit) {
		t.Errorf("a caller's own ceiling holds without a limit: %v", err)
	}
	if err := r.call("", 0, nil); err != nil { // a use nobody listed
		t.Error(err)
	}
	p, err := r.Enter(t.Context(), 1)
	if err != nil || p.use != Decision {
		t.Errorf("unmarked: %+v %v", p, err)
	}
}

// Nothing waits for a database that another process holds: the calls are counted
// in memory, the limit holds there too, and all of it is written afterwards.
func TestCallsAreCountedAfterALock(t *testing.T) {
	for name, tc := range map[string]struct {
		limits Limits
		want   int64 // of 9 calls while it is held, after 2 before
	}{"no limit": {Limits{}, 9}, "a limit": {Limits{Calls: 10}, 7}} { // screening has nine tenths of it
		path := filepath.Join(t.TempDir(), "k.db")
		r := &rig{t: t, st: worktest.Store(t, path), clock: worktest.NewClock()}
		r.restart(tc.limits)
		r.made(Screening, 2)
		if s := r.spent(Screening); s.Calls != 2 {
			t.Fatalf("%s: %+v", name, s)
		}
		other, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		c, err := other.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		lock := func(q string) {
			if _, err := c.ExecContext(t.Context(), q); err != nil {
				t.Fatal(err)
			}
		}
		r.Close()
		lock("BEGIN IMMEDIATE")
		r.restart(tc.limits) // the limit outlives a restart meanwhile
		at := time.Now()
		if n := r.made(Screening, 9); n != tc.want {
			t.Errorf("%s: %d calls while the database is held", name, n)
		}
		if d := time.Since(at); d > time.Second {
			t.Errorf("%s: held up for %v", name, d)
		}
		lock("ROLLBACK")
		time.Sleep(time.Second) // whoever still waited has written by now
		if s := r.spent(Screening); s.Calls != 2+tc.want || s.Tokens != 80*(2+tc.want) {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

func TestARefusedAccountStopsEveryUse(t *testing.T) {
	r := newRig(t, Limits{})
	if err := r.call(Routing, 0, refused); err != nil {
		t.Fatal(err)
	}
	for _, u := range []Use{Screening, Approval, Decision} {
		if err := r.call(u, 0, nil); !errors.Is(err, ErrPaused) || r.Open() {
			t.Errorf("%s was let through: %v", u, err)
		}
	}
	if len(r.told) != 1 || r.told[0].Reason != NoCredits || !r.told[0].Until.IsZero() {
		t.Fatalf("told %+v", r.told)
	}
	r.Close()
	r.restart(Limits{})
	r.clock.Add(pauseRefused + time.Second)
	if err := r.call(Screening, 0, refused); err != nil { // the probe
		t.Fatal(err)
	}
	if err := r.call(Screening, 0, nil); !errors.Is(err, ErrPaused) {
		t.Errorf("after the probe: %v", err)
	}
	r.clock.Add(pauseRefused + time.Second)
	if err := r.call(Screening, 0, nil); err != nil {
		t.Fatal(err)
	}
	if len(r.told) != 2 || r.told[1].Until.IsZero() || !r.Open() {
		t.Errorf("told %+v", r.told)
	}
	if s := r.spent(Routing); s.Failed != 1 || s.Tokens != 0 {
		t.Errorf("a refused call is billed: %+v", s)
	}
}

// While the model is down one probe goes at a time.
func TestOneProbeAtATime(t *testing.T) {
	r := newRig(t, Limits{})
	_ = r.call(Routing, 0, refused)
	r.clock.Add(pauseRefused + time.Second)
	if _, err := r.Enter(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Enter(t.Context(), 1); !errors.Is(err, ErrPaused) {
		t.Errorf("a second probe: %v", err)
	}
	// A use without a share left is no probe, and does not take the turn.
	r = newRig(t, Limits{})
	r.made(Routing, 5)
	_ = r.call(Screening, 0, refused)
	r.clock.Add(pauseRefused + time.Second)
	if err := r.call(Routing, 5, nil); !errors.Is(err, ErrLimit) {
		t.Errorf("%v", err)
	}
	if !r.Open() {
		t.Error("it took the probe's turn")
	}
}

// Timeouts and overload are told after an hour, once, also over a restart, and
// their end as well. A shorter silence is told to nobody.
func TestSilenceIsToldAfterAnHour(t *testing.T) {
	for name, err := range map[string]error{"timeout": context.DeadlineExceeded, "429": &jev.APIError{StatusCode: 429}, "529": &jev.APIError{StatusCode: 529}} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, Limits{})
			down := func(d time.Duration) {
				for range int(d / time.Minute) {
					_ = r.call(Screening, 0, err)
					if err := r.Notify(t.Context()); err != nil {
						t.Fatal(err)
					}
					r.clock.Add(time.Minute)
				}
			}
			down(40 * time.Minute)
			_ = r.call(Screening, 0, nil)
			r.clock.Add(10 * time.Minute)
			_ = r.call(Screening, 0, nil)
			if len(r.told) != 0 || !r.Open() {
				t.Fatalf("40 minutes told %+v", r.told)
			}
			down(40 * time.Minute)
			r.restart(Limits{})
			down(30 * time.Minute)
			r.restart(Limits{})
			down(20 * time.Hour)
			if len(r.told) != 1 || r.told[0].Reason != NoAnswers {
				t.Fatalf("told %+v", r.told)
			}
			if n := r.spent(Screening).Calls; n > 300 {
				t.Errorf("%d calls in a day of silence", n)
			}
			r.clock.Add(pauseLongest)
			_ = r.call(Screening, 0, nil)
			if len(r.told) != 2 || r.told[1].Until.IsZero() {
				t.Errorf("told %+v", r.told)
			}
		})
	}
}

func TestANoticeThatFailedIsGivenLater(t *testing.T) {
	r := newRig(t, Limits{})
	r.fail = errors.New("the disk is full")
	_ = r.call(Routing, 0, refused)
	if err := r.Notify(t.Context()); err == nil || len(r.told) != 0 {
		t.Fatalf("%v %+v", err, r.told)
	}
	r.fail = nil
	r.restart(Limits{})
	for range 3 {
		if err := r.Notify(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.told) != 1 {
		t.Errorf("told %+v", r.told)
	}
}

func TestWhatIsNoOutage(t *testing.T) {
	r := newRig(t, Limits{})
	for range 10 {
		if err := r.call(Decision, 0, jev.ErrInvalidRequest); err != nil {
			t.Fatal(err)
		}
		p, err := r.Enter(t.Context(), 1)
		if err != nil {
			t.Fatal(err)
		}
		p.Done(t.Context(), nil, context.Canceled, true)
	}
	if !r.Open() || r.heard != 0 || len(r.told) != 0 {
		t.Errorf("open %v, %d heard, told %+v", r.Open(), r.heard, r.told)
	}
	var none *Gate
	p, err := none.Enter(t.Context(), 1)
	p.Done(t.Context(), nil, nil, false)
	if err != nil || !none.Open() {
		t.Error("no gate stops nothing")
	}
}

func TestLimitsFromEnv(t *testing.T) {
	for v, want := range map[string]Limits{"": {}, " 5000 ": {Calls: 5000}, "5_000,20000000": {Calls: 5000, Tokens: 20000000}, ",7": {Tokens: 7},
		"0": {None: true}, "5,0": {Calls: 5, None: true}} {
		t.Setenv("KARMAX_JEV_DAILY", v)
		if l, err := LimitsFromEnv(); err != nil || l != want {
			t.Errorf("%q: %+v %v", v, l, err)
		}
	}
	for _, v := range []string{"lots", "5k", "5000;100", "-5", ",", "5,x"} {
		t.Setenv("KARMAX_JEV_DAILY", v)
		// switches-same: what cannot be read is no limit, and said without the value.
		if l, err := LimitsFromEnv(); err == nil || l != (Limits{}) || len(v) > 1 && strings.Contains(err.Error(), v) {
			t.Errorf("%q: %+v %v", v, l, err)
		}
	}
}

func TestNoneAllowedIsNone(t *testing.T) {
	r := newRig(t, Limits{None: true})
	for _, u := range []Use{Approval, Screening, Capture} {
		if err := r.call(u, 0, nil); !errors.Is(err, ErrLimit) {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestAnswersCostTokensToo(t *testing.T) {
	r := newRig(t, Limits{})
	p, err := r.Enter(For(t.Context(), Approval, 0), 10)
	if err != nil {
		t.Fatal(err)
	}
	p.Done(t.Context(), &jev.Usage{InputTokens: 10, OutputTokens: 5000}, nil, false)
	if n := r.spent(Approval).Tokens; n != 5010 {
		t.Errorf("%d tokens counted of 5010", n)
	}
}

// One bad moment is one bad moment, however many calls it met.
func TestWhatFailsTogetherPausesOnce(t *testing.T) {
	r := newRig(t, Limits{})
	enter := func(n int) (ps []*Pass) {
		t.Helper()
		for range n {
			p, err := r.Enter(t.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			ps = append(ps, p)
		}
		return ps
	}
	fail := func(p *Pass) { p.Done(t.Context(), nil, &jev.APIError{StatusCode: 503}, false) }
	flight := enter(8)
	late := flight[7]
	for _, p := range flight[:7] {
		fail(p)
	}
	r.clock.Add(pauseFirst)
	probe := enter(1)[0] // the pause was no longer
	fail(late)
	fail(probe) // this one is news: the pause doubles
	r.clock.Add(2*pauseFirst - time.Second)
	if r.Open() {
		t.Error("a probe that failed did not make the pause longer")
	}
	r.clock.Add(time.Second)
	if !r.Open() {
		t.Error("a call from before the pause made it longer")
	}
	// A refusal is news whenever it comes.
	flight = enter(1)
	fail(flight[0])
	r.clock.Add(time.Hour)
	enter(1)[0].Done(t.Context(), nil, refused, false)
	if len(r.told) == 0 || r.told[len(r.told)-1].Reason != NoCredits {
		t.Errorf("told %+v", r.told)
	}
}

// held is a rig on a file that another process holds until let is called.
func held(t *testing.T, r *rig, path string) (let func()) {
	t.Helper()
	other, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	c, err := other.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := c.ExecContext(t.Context(), "ROLLBACK"); err != nil {
			t.Fatal(err)
		}
	}
}

// What is only in memory when KARMAX stops is written then.
func TestClosingWritesWhatIsMissed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	limits := Limits{Calls: 100}
	r := &rig{t: t, st: worktest.Store(t, path), clock: worktest.NewClock()}
	r.restart(limits)
	r.made(Approval, 2)
	let := held(t, r, path)
	r.made(Approval, 30)
	time.AfterFunc(200*time.Millisecond, let)
	r.Close()
	next := &rig{t: t, st: worktest.Store(t, path), clock: r.clock}
	next.restart(limits)
	if n := next.made(Approval, 200); n != 68 {
		t.Errorf("%d calls after 32 of 100, want 68", n)
	}
	(*Gate)(nil).Close()
	(&Gate{}).Close()
}

// A start after one that could not write begins at the last number written and
// a tenth of the limit, for that day only; so does one after a crash.
func TestAStartWithUnknownCountsTakesATenthForSpent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	limits := Limits{Calls: 100}
	r := &rig{t: t, st: worktest.Store(t, path), clock: worktest.NewClock()}
	r.restart(limits)
	r.made(Approval, 20)
	r.Close()
	r.restart(limits)
	r.made(Approval, 1) // from here on it is not whole
	next := &rig{t: t, st: worktest.Store(t, path), clock: r.clock}
	let := held(t, r, path)
	next.restart(limits)
	if n := next.made(Approval, 200); n != 69 {
		t.Errorf("%d calls while the database is held, want 100-21-10", n)
	}
	let()
	next.Close()
	next.restart(limits)
	if n := next.made(Approval, 200); n != 10 {
		t.Errorf("%d calls after all was written, want the 10 kept back", n)
	}
	next.restart(limits) // a crash
	next.clock.Add(24 * time.Hour)
	if n := next.made(Approval, 200); n != 100 {
		t.Errorf("%d calls the day after", n)
	}
	next.restart(Limits{})
	if err := next.call(Routing, 1, nil); !errors.Is(err, ErrLimit) {
		t.Errorf("a caller's own ceiling after a crash: %v", err)
	}
	if err := next.call(Routing, 0, nil); err != nil {
		t.Errorf("without a limit nothing is kept back: %v", err)
	}
}
