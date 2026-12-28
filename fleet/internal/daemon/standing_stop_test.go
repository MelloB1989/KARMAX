package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// stopper stops a fleetd at one of its writes to the ledger, counted by the
// ledger's own commits. From then on that fleetd writes nothing and reaches no
// box, though its code runs on to its end.
type stopper struct {
	mu   sync.Mutex
	left int // commits until the stop; negative: none is planned
	// before stops as the last of them is made, which is lost; else after it.
	before bool
	dead   bool
	wrote  int
}

var stoppers sync.Map // a ledger's path → its stopper

func init() {
	sqlite.RegisterConnectionHook(func(c sqlite.ExecQuerierContext, dsn string) error {
		stoppers.Range(func(path, s any) bool {
			if strings.Contains(dsn, path.(string)) {
				c.(sqlite.HookRegisterer).RegisterCommitHook(s.(*stopper).commit)
			}
			return true
		})
		return nil
	})
}

// commit is asked at each commit; not 0 undoes it.
func (s *stopper) commit() int32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead {
		return 1
	}
	if s.left < 0 {
		return 0
	}
	if s.left--; s.left <= 0 {
		s.dead, s.left = true, -1
		if s.before {
			return 1
		}
	}
	s.wrote++
	return 0
}

// plan stops the fleetd at its n-th write from now; start begins the next one's life.
func (s *stopper) plan(n int, before bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.left, s.before, s.dead, s.wrote = n, before, false, 0
}

func (s *stopper) start() (stopped bool, wrote int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stopped, wrote = s.dead, s.wrote
	s.left, s.dead = -1, false
	return stopped, wrote
}

func (s *stopper) err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead {
		return errors.New("fleetd stopped")
	}
	return nil
}

// plan and start wait for what runs beside a tick, so that each write counted
// is one of the step under test.
func (x *stoppable) plan(n int, before bool) {
	x.f.Settle()
	x.s.plan(n, before)
}

func (x *stoppable) start() (stopped bool, wrote int) {
	x.f.Settle()
	return x.s.start()
}

// stopBox is a box whose session is the one last started in it, and that a
// stopped fleetd does not reach.
type stopBox struct {
	*box
	s     *stopper
	fresh int
}

func (b *stopBox) session(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.obs.Sessions[0].SessionID = id
	b.transcript[id] = "{}\n"
}

func (b *stopBox) running() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.obs.Sessions[0].SessionID
}

func (b *stopBox) Restart(ctx context.Context, sid string) error {
	if err := b.s.err(); err != nil {
		return err
	}
	b.session(sid)
	return b.box.Restart(ctx, sid)
}

func (b *stopBox) Fresh(ctx context.Context) error {
	if err := b.s.err(); err != nil {
		return err
	}
	b.fresh++
	b.session(fmt.Sprintf("s-fresh-%d", b.fresh))
	return b.box.Fresh(ctx)
}

func (b *stopBox) Relay(ctx context.Context, to, from, text string) error {
	if err := b.s.err(); err != nil {
		return err
	}
	return b.box.Relay(ctx, to, from, "in "+b.running()+": "+text)
}

func (b *stopBox) PushTranscript(ctx context.Context, sid string, tr *agent.Transcript) error {
	if err := b.s.err(); err != nil {
		return err
	}
	return b.box.PushTranscript(ctx, sid, tr)
}

func (b *stopBox) DeleteTranscript(ctx context.Context, sid string) error {
	if err := b.s.err(); err != nil {
		return err
	}
	return b.box.DeleteTranscript(ctx, sid)
}

// stoppable is a fleet whose T1 is reported done, on agent-03.
type stoppable struct {
	*testing.T
	f     *Fleet
	s     *stopper
	boxes map[string]*stopBox
}

func newStoppable(t *testing.T) *stoppable {
	t.Helper()
	was, plain, _ := newFleet(t)
	x := &stoppable{T: t, s: &stopper{left: -1}, boxes: map[string]*stopBox{}}
	for n, b := range plain {
		b.transcript["s-"+n] = "{}\n"
		x.boxes[n] = &stopBox{box: b, s: x.s}
	}
	path := was.cfg.StateDir + "/stop.db"
	stoppers.Store(path, x.s)
	t.Cleanup(func() { stoppers.Delete(path) })
	db, err := ledger.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	was.db = db // the next one's
	x.f = was
	if err := x.next(); err != nil {
		t.Fatal(err)
	}
	tick(x.f, 0)
	if err := x.f.Assign(context.Background(), "agent-03", "T1", "operator", "build the cart", t0); err != nil {
		t.Fatal(err)
	}
	says(t, x.f, "operator", finalReport, "", t0.Add(time.Minute))
	tick(x.f, 60*time.Minute)
	return x
}

// next is the fleetd that starts after this one.
func (x *stoppable) next() error {
	g, err := New(x.f.cfg, x.f.db, func(n string) Box { return x.boxes[n] }, &outbox{}, &outbox{})
	if err != nil {
		return err
	}
	g.relayBackoff, g.soonEvery, g.quietWait = []time.Duration{time.Millisecond}, 0, 0
	x.Cleanup(g.Shutdown)
	x.f = g
	return nil
}

// sound looks a few times, then checks what holds after any stop.
func (x *stoppable) sound(from time.Duration) time.Duration {
	x.Helper()
	for range 4 {
		from += time.Minute
		tick(x.f, from)
	}
	st, open := x.f.State("agent-03"), taskOpen(x.T, x.f, "T1")
	switch on := st.Task == "T1"; {
	case !open && (on || st.Done):
		x.Fatalf("T1 is closed and holds its slot: %+v", st)
	case open && (!on || st.Done || x.boxes["agent-03"].running() != "s-agent-03"):
		x.Fatalf("T1 is open without its session (%s runs): %+v", x.boxes["agent-03"].running(), st)
	case !open && x.boxes["agent-03"].running() == "s-agent-03":
		x.Fatal("the slot is free and runs the session of T1")
	}
	if rs, err := x.f.db.Reopenings(); err != nil || len(rs) != 0 {
		x.Fatalf("left on the ledger: %+v, %v", rs, err)
	}
	return from
}

// arrived is how often a follow-up came to T1's session, not counting copies
// that say they are one, and how often its sender was told that it was lost.
func (x *stoppable) arrived(text string) (first, copies, told int) {
	for _, c := range x.boxes["agent-03"].snapshotCalls() {
		if !strings.HasPrefix(c, "relay ") || !strings.Contains(c, text) {
			continue
		}
		if !strings.Contains(c, "in s-agent-03: ") {
			x.Fatalf("the follow-up went to a strange session: %s", c)
		}
		if strings.Contains(c, "so it is sent again") {
			copies++
		} else {
			first++
		}
	}
	in, err := x.f.InboxOf("operator", 0)
	if err != nil {
		x.Fatal(err)
	}
	for _, m := range in {
		if strings.Contains(m.Text, "did not reach the agent") {
			told++
		}
	}
	return first, copies, told
}

// goesOn sends one more follow-up: T1 can go on whatever happened.
func (x *stoppable) goesOn(at time.Duration) {
	x.Helper()
	if err := x.f.Followup(context.Background(), "T1", "operator", "ONE MORE", t0.Add(at)); err != nil {
		x.Fatalf("T1 cannot go on: %v", err)
	}
	if first, _, _ := x.arrived("ONE MORE"); first != 1 {
		x.Fatalf("the next follow-up arrived %d times", first)
	}
	x.sound(at)
}

// eachStop runs what at every write it makes, stopping fleetd there: before
// the write is made, and after. what gets a fresh fleet each time.
func eachStop(t *testing.T, setup func(*stoppable), what func(*stoppable), check func(x *stoppable, wrote int)) {
	t.Helper()
	for _, before := range []bool{true, false} {
		t.Run(fmt.Sprintf("before=%v", before), func(t *testing.T) {
			t.Parallel()
			for n, more := 1, true; more; n++ {
				more = t.Run(fmt.Sprint("write ", n), func(t *testing.T) {
					x := newStoppable(t)
					setup(x)
					x.plan(n, before)
					what(x)
					stopped, wrote := x.start()
					if !stopped {
						more = false
						if n < 4 {
							t.Fatalf("only %d writes were counted", n-1)
						}
						t.Logf("%d writes", n-1)
						return
					}
					check(x, wrote)
				}) && more
			}
		})
	}
}

func TestAStopAtAnyWriteOfAReopening(t *testing.T) {
	t.Parallel()
	followup := func(x *stoppable) {
		_ = x.f.Followup(context.Background(), "T1", "operator", "FIRST", t0.Add(3*time.Hour))
	}
	for name, last := range map[string]time.Duration{
		"in place":         61 * time.Minute, // closed in this look, not yet rotated
		"session restored": 63 * time.Minute,
	} {
		setup := func(x *stoppable) {
			for at := 61 * time.Minute; at <= last; at += time.Minute {
				tick(x.f, at)
			}
			if st := x.f.State("agent-03"); taskOpen(x.T, x.f, "T1") || st.Done != (last == 61*time.Minute) {
				x.Fatalf("setup: %+v", st)
			}
		}
		check := func(x *stoppable, wrote int) {
			first, copies, told := x.arrived("FIRST")
			switch {
			case first+min(copies, 1)+told == 0 && wrote > 0:
				x.Fatal("the follow-up is gone, and nobody was told")
			case first > 1 || copies > 1 || told > 1 || told > 0 && first+copies > 0:
				x.Fatalf("arrived %d times, %d copies, told %d times", first, copies, told)
			}
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachStop(t, setup, followup, func(x *stoppable, wrote int) {
				if err := x.next(); err != nil {
					x.Fatal(err)
				}
				at := x.sound(3 * time.Hour)
				check(x, wrote)
				x.goesOn(at + time.Hour)
			})
		})
		t.Run(name+", and one at any write of the next start", func(t *testing.T) {
			t.Parallel()
			for n := 1; ; n++ { // the reopening's
				x := newStoppable(t)
				setup(x)
				x.plan(n, false)
				followup(x)
				if stopped, _ := x.start(); !stopped {
					break
				}
				for m := 1; ; m++ { // the start's
					x.plan(m, false)
					_ = x.next()
					if stopped, _ := x.start(); !stopped {
						break
					}
				}
				at := x.sound(3 * time.Hour)
				check(x, 1)
				x.goesOn(at + time.Hour)
			}
		})
	}
}

func TestAStopAtAnyWriteOfAClose(t *testing.T) {
	t.Parallel()
	eachStop(t, func(*stoppable) {}, func(x *stoppable) { tick(x.f, 61*time.Minute) }, func(x *stoppable, _ int) {
		if err := x.next(); err != nil {
			x.Fatal(err)
		}
		at := x.sound(61 * time.Minute)
		x.goesOn(at + 10*time.Minute)
	})
}

// With one slot, a follow-up waits for the session that was just written to:
// what comes meanwhile is held, so a busy inbox does not keep it waiting.
func TestAFollowupWaitsForASessionJustWrittenTo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, boxes, _ := closedAndRotated(t)
	f.quietWait, f.waitEvery = time.Minute, time.Millisecond
	if err := f.Tell(ctx, "agent-05", "agent-03", "BEFORE", t0.Add(179*time.Minute)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- f.Followup(ctx, "T1", "operator", "FOLLOW", t0.Add(3*time.Hour)) }()
	for f.reopeningOn("agent-03") == "" {
		time.Sleep(time.Millisecond)
	}
	var held *Held
	if err := f.Tell(ctx, "agent-05", "agent-03", "MEANWHILE", t0.Add(181*time.Minute)); !errors.As(err, &held) {
		t.Fatalf("not held: %v", err)
	}
	tick(f, 182*time.Minute)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(boxes["agent-03"].snapshotCalls(), "\n")
	was := -1
	for _, s := range []string{"BEFORE", "restart s-agent-03", "MEANWHILE", "FOLLOW"} {
		i := strings.LastIndex(calls, s)
		if i <= was {
			t.Fatalf("%s is missing or out of order:\n%s", s, calls)
		}
		was = i
	}
}

// A project's lead learns the name of no secret, in its task's thread or in
// the answer to its follow-up.
func TestALeadIsNotToldTheNameOfASecret(t *testing.T) {
	t.Parallel()
	f, _ := given(t, "operator")
	if !f.namesSecrets("operator") || !f.namesSecrets("cc-0a1b2c3d") || !f.namesSecrets("karmax") {
		t.Error("the operator's side is not told")
	}
	for _, who := range []string{"lead-shop", "ram@example.com", "ram@example.com/cc-0a1b2c3d", ""} {
		if f.namesSecrets(who) {
			t.Errorf("%q is told", who)
		}
	}
}
