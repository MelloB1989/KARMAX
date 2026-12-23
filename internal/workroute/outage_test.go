package workroute

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/work"
)

var noCredits = &jev.APIError{StatusCode: 402, Message: "insufficient credits"}

func (g *rig) faults() []work.Item {
	g.t.Helper()
	items, err := g.svc.List(context.Background(), work.Query{Kind: work.KindFault})
	if err != nil {
		g.t.Fatal(err)
	}
	return items
}

// outage is a chat that goes on while the model is away, one message every two
// and a half minutes so that no message is "just before" another.
func outage(n int) []*step {
	steps := []*step{say("wa:acme/ops", "Asha", "the lift is broken again", 0)}
	for i := 1; i < n; i++ {
		steps = append(steps, say("wa:acme/ops", "Asha", "more about the lift, part "+string(rune('a'+i%26))+string(rune('a'+i/26)), 150*time.Second).chose(0, .95))
	}
	return steps
}

func TestAnHourWithoutCredits(t *testing.T) {
	g := newRig(t)
	g.fail = noCredits
	steps := append(outage(25), say("gh:acme/web#7", "one", "Fix it", minute), say("gh:acme/web#7", "two", "Fix it", minute).fact(25))
	for i := range steps {
		res := g.route(steps, i)
		if i > 0 && i < 25 && (!res.Placed.Created || res.Decision.Reason != ReasonNoAnswer) {
			t.Fatalf("step %d: %+v", i, res.Decision)
		}
	}
	if g.itemOf("src:github:one:e025") != g.itemOf("src:github:two:e026") {
		t.Error("facts must still join")
	}
	// 62 minutes at one probe every 5.
	if g.asked < 2 || g.asked > 14 {
		t.Errorf("%d calls to an account without credits", g.asked)
	}
	if f := g.faults(); len(f) != 1 || f[0].Count != 1 {
		t.Fatalf("faults: %+v", f)
	}
	g.restart(Tuned) // the same outage, seen by a new process
	g.send(steps[1], g.event(append(steps, say("wa:acme/ops", "Asha", "still broken", 0)), 27))
	if f := g.faults(); len(f) != 1 || f[0].Count != 1 {
		t.Fatalf("a second fault: %+v", f)
	}
	g.restart(Tuned) // mended while it was stopped
	g.fail = nil
	g.clock.Add(minute)
	g.send(steps[1], g.event(append(steps, nil, say("wa:acme/ops", "Asha", "and now?", 0)), 28))
	if f := g.faults(); len(f) != 1 || f[0].Count != 2 {
		t.Fatalf("the fault does not say it is over: %+v", f)
	}
}

// An hour of timeouts: no fault, few calls, and the events are asked about once
// it is back.
func TestAnHourWithoutAnAnswer(t *testing.T) {
	g := newRig(t)
	steps := outage(25)
	g.route(steps, 0)
	g.fail = context.DeadlineExceeded
	for i := 1; i < len(steps); i++ {
		if res := g.route(steps, i); !res.Placed.Created {
			t.Fatalf("step %d: %+v", i, res.Decision)
		}
	}
	if g.asked > 60 || len(g.faults()) != 0 {
		t.Fatalf("%d calls, faults %+v", g.asked, g.faults())
	}
	g.fail = nil
	g.clock.Add(2 * minute)
	for i := 1; i < len(steps); i++ {
		g.cur = steps[i]
		if again, err := g.r.Reask(context.Background()); !again || err != nil {
			t.Fatalf("event %d: %v %v", i, again, err)
		}
		if g.itemOf(g.id(i)) != g.itemOf(g.id(0)) {
			t.Errorf("event %d did not join", i)
		}
	}
}

// brokenJoin fails a late join before or after the record made it.
type brokenJoin struct {
	*work.Engine
	after bool
	err   error
	stop  func()
}

func (b brokenJoin) Join(ctx context.Context, from, into string, by work.Actor) (work.Item, error) {
	if b.after {
		if it, err := b.Engine.Join(ctx, from, into, by); err != nil {
			return it, err
		}
	}
	if b.stop != nil {
		b.stop()
	}
	return work.Item{}, b.err
}

func missedOne(t *testing.T) (*rig, []*step) {
	g := newRig(t)
	steps := outage(2)
	g.route(steps, 0)
	g.fail = noCredits
	g.route(steps, 1)
	g.clock.Add(6 * minute)
	g.fail, g.cur = nil, steps[1]
	return g, steps
}

// A late join that keeps failing must not be paid for again and again.
func TestALateJoinThatFailsEndsTheWait(t *testing.T) {
	g, _ := missedOne(t)
	g.r = New(brokenJoin{Engine: g.svc, err: errors.New("no")}, g.st, g.options(Tuned))
	if again, err := g.r.Reask(context.Background()); !again || err != nil {
		t.Fatalf("%v %v", again, err)
	}
	asked := g.asked
	if again, _ := g.r.Reask(context.Background()); again || g.asked != asked {
		t.Fatal("asked again")
	}
}

func TestACrashAroundALateJoin(t *testing.T) {
	for _, after := range []bool{false, true} {
		g, _ := missedOne(t)
		ctx, cancel := context.WithCancel(context.Background())
		g.r = New(brokenJoin{Engine: g.svc, after: after, err: context.Canceled, stop: cancel}, g.st, g.options(Tuned))
		if _, err := g.r.Reask(ctx); err == nil {
			t.Fatal("no crash")
		}
		g.restart(Tuned)
		asked := g.asked
		if again, err := g.r.Reask(context.Background()); !again || err != nil || g.asked != asked {
			t.Fatalf("after %v: %v %v, %d more calls", after, again, err, g.asked-asked)
		}
		if g.itemOf(g.id(1)) != g.itemOf(g.id(0)) {
			t.Errorf("after %v: not joined", after)
		}
		for _, r := range g.routes() {
			if r.EventID == g.id(1) && (r.How != work.Judged || r.P != .95) {
				t.Errorf("after %v: the log says %+v", after, r)
			}
		}
	}
}

func TestOtherFailuresPauseToo(t *testing.T) {
	g := newRig(t)
	g.fail = context.DeadlineExceeded
	steps := outage(25)
	for i := range steps {
		steps[i].after = 10 * time.Second
		g.route(steps, i)
	}
	// 240 seconds: three failures, then one probe a minute.
	if g.asked < 4 || g.asked > 8 {
		t.Errorf("%d calls to a model that is down", g.asked)
	}
	if len(g.faults()) != 0 {
		t.Error("a timeout is not a refused account")
	}
}

func TestMissedEventsAreAskedAgain(t *testing.T) {
	ctx := context.Background()
	g := newRig(t)
	steps := outage(5)
	g.route(steps, 0)
	g.fail = noCredits
	for i := 1; i < 5; i++ {
		g.route(steps, i)
	}
	id := g.id
	// Somebody took one of them meanwhile, and noted something on another.
	if _, err := g.svc.Claim(ctx, work.Claim{Item: g.itemOf(id(2)), By: work.Actor{Kind: work.Operator}}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.AddNote(ctx, work.Note{Item: g.itemOf(id(3)), Text: "the technician comes at ten", ExpiresAt: g.clock.Now().Add(time.Hour).Unix()}); err != nil {
		t.Fatal(err)
	}

	asked := g.asked
	if again, err := g.r.Reask(ctx); again || err != nil || g.asked != asked {
		t.Fatalf("asked while the gate is shut: %v %v", again, err)
	}
	g.clock.Add(6 * minute)
	g.fail = nil
	for i := range 4 {
		g.cur = steps[i+1]
		if again, err := g.r.Reask(ctx); !again || err != nil {
			t.Fatalf("missed event %d: %v %v", i+1, again, err)
		}
	}
	if again, _ := g.r.Reask(ctx); again {
		t.Fatal("asked twice about an event")
	}
	home := g.itemOf(id(0))
	for i, want := range map[int]bool{1: true, 2: false, 3: false, 4: true} {
		if joined := g.itemOf(id(i)) == home; joined != want {
			t.Errorf("event %d joined: %v, want %v", i, joined, want)
		}
	}
	if len(g.routes()) != 5 {
		t.Errorf("%d lines for 5 events", len(g.routes()))
	}
	for _, r := range g.routes() {
		if r.EventID == id(1) && (r.Chosen != home || r.How != work.Judged || r.P != .95) {
			t.Errorf("the log still has the old line: %+v", r)
		}
	}
	// The late answer is the event's decision from now on.
	g.fail = errors.New("nobody may ask again")
	if res := g.send(steps[1], g.event(steps, 1)); !res.Repeat || res.Decision.P != .95 || res.Placed.Item.ID != home {
		t.Errorf("%+v", res)
	}
	if f := g.faults(); len(f) != 1 || f[0].Count != 2 {
		t.Errorf("the fault does not say it is over: %+v", f)
	}
}

// A missed event is asked about what was there when it came, not what followed.
func TestALateQuestionLooksBack(t *testing.T) {
	g := newRig(t)
	steps := outage(3)
	g.fail = noCredits
	for i := range steps {
		g.route(steps, i)
	}
	g.clock.Add(6 * minute)
	g.fail, g.cur = nil, steps[1]
	if _, err := g.r.Reask(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := g.seen[len(g.seen)-1]
	if len(st.OpenItems) != 1 || len(st.OpenItems[0].Messages) != 1 || st.OpenItems[0].Messages[0].Says != "the lift is broken again" {
		t.Fatalf("asked about %+v", st.OpenItems)
	}
}

func TestTheDaysCallsRunOut(t *testing.T) {
	g := newRig(t)
	steps := outage(3)
	g.route(steps, 0)
	spend := func(n int) {
		for range n {
			if !g.r.spend(CallsPerDay) {
				t.Fatal("ran out early")
			}
		}
	}
	spend(CallsPerDay - 1)
	if res := g.route(steps, 1); res.Decision.How != work.Judged {
		t.Fatalf("the last call of the day: %+v", res.Decision)
	}
	asked := g.asked
	g.restart(Tuned) // the count is not the process's
	if res := g.route(steps, 2); res.Decision.Reason != ReasonLimit || !res.Placed.Created || g.asked != asked {
		t.Fatalf("over the limit: %+v", res.Decision)
	}
	g.clock.Add(24 * time.Hour)
	if again, _ := g.r.Reask(context.Background()); again {
		t.Error("an event over the limit is not asked about later")
	}
	if !g.r.spend(CallsPerDay) {
		t.Error("a new day has calls again")
	}
}

func TestCatchingUpLeavesHalfTheDay(t *testing.T) {
	g := newRig(t)
	steps := outage(2)
	g.route(steps, 0)
	g.fail = noCredits
	g.route(steps, 1)
	g.fail = nil
	g.clock.Add(6 * minute)
	for range CallsPerDay / 2 {
		g.r.spend(CallsPerDay)
	}
	asked := g.asked
	if again, err := g.r.Reask(context.Background()); again || err != nil || g.asked != asked {
		t.Fatalf("catching up used the half kept for new events: %v %v", again, err)
	}
}

// A question the model cannot use would fail for ever: it is not asked again
// and does not stop the others.
func TestAnUnusableAnswer(t *testing.T) {
	g := newRig(t)
	steps := outage(6)
	g.route(steps, 0)
	g.fail = &jev.APIError{StatusCode: 422}
	for i := 1; i < 5; i++ {
		if res := g.route(steps, i); res.Decision.Reason != ReasonUnusable {
			t.Fatalf("%+v", res.Decision)
		}
	}
	g.fail = nil
	if res := g.route(steps, 5); res.Decision.How != work.Judged {
		t.Fatalf("%+v", res.Decision)
	}
	if again, _ := g.r.Reask(context.Background()); again {
		t.Fatal("asked again")
	}
}
