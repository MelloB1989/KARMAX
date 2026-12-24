package runtime

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// quietClock is the pending queue's time, moved by hand.
type quietClock struct {
	mu     sync.Mutex
	now    time.Time
	timers map[int]quietTimer
	n      int
}

type quietTimer struct {
	at time.Time
	f  func()
}

func (c *quietClock) install(p *pendingTriggers) {
	c.now, c.timers = time.Now(), map[int]quietTimer{}
	p.clock = func() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
	p.after = func(d time.Duration, f func()) func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.n++
		id := c.n
		c.timers[id] = quietTimer{c.now.Add(d), f}
		return func() { c.mu.Lock(); delete(c.timers, id); c.mu.Unlock() }
	}
}

func (c *quietClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []func()
	for id, t := range c.timers {
		if !t.at.After(c.now) {
			due = append(due, t.f)
			delete(c.timers, id)
		}
	}
	c.mu.Unlock()
	for _, f := range due {
		go f()
	}
}

func (c *quietClock) waiting() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.timers) }

func quietLoop(t *testing.T, setting string) (*KarmaxRuntime, *recordingLoop, *quietClock, func(id, chat string, more map[string]any)) {
	t.Helper()
	t.Setenv("KARMAX_COALESCE_LOOPS", setting)
	rt := loopRuntime(t)
	rt.agents, rt.loopDefaultAgent = agent.NewRegistry(nil, rt.store, zap.NewNop()), "a"
	a, err := rt.agents.Register(agent.AgentDef{ID: "a"}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.SetOperatorChats([]string{"op"})
	rec := &recordingLoop{}
	l := rec.loop("chat-monitor")
	rt.loopkitLoops = map[string]loopkit.Loop{l.Name: l}
	c := &quietClock{}
	c.install(rt.pending)
	return rt, rec, c, func(id, chat string, more map[string]any) {
		t.Helper()
		p := map[string]any{"event_id": id, "event_kind": "comms.message", "channel_id": chat, "channel_type": "whatsapp", "content": id}
		for k, v := range more {
			p[k] = v
		}
		if err := rt.deliverToLoops(context.Background(), []string{l.Name}, loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: p}); err != nil {
			t.Fatal(err)
		}
	}
}

func ranFor(rec *recordingLoop) []string {
	var out []string
	for _, t := range rec.got() {
		id, _ := t.Payload["event_id"].(string)
		out = append(out, id)
	}
	return out
}

func TestWithoutTheSettingALoopStartsAtOnce(t *testing.T) {
	for _, setting := range []string{"", "soon", "-3s"} {
		_, rec, c, deliver := quietLoop(t, setting)
		deliver("e1", "room", nil)
		waitUntil(t, "the run", func() bool { return len(rec.got()) == 1 })
		if c.waiting() != 0 {
			t.Fatalf("%q: something waited", setting)
		}
	}
}

func TestAChatsBurstIsOneLoopRun(t *testing.T) {
	rt, rec, c, deliver := quietLoop(t, "15s")
	deliver("e1", "room", nil)
	c.advance(14 * time.Second)
	deliver("e2", "room", nil)
	deliver("x1", "elsewhere", nil)
	c.advance(14 * time.Second)
	if got := ranFor(rec); len(got) != 0 {
		t.Fatalf("ran before it was quiet: %v", got)
	}
	// A crash here would replay both: they are on disk, and not begun.
	if open, err := rt.store.OpenLoopTriggers("chat-monitor", store.LoopTriggerPending); err != nil || len(open) != 3 {
		t.Fatalf("pending on disk: %d %v", len(open), err)
	}
	c.advance(time.Second)
	waitUntil(t, "both chats' runs", func() bool { return len(rec.got()) == 2 })
	waitUntil(t, "every trigger closed", func() bool {
		open, err := rt.store.OpenLoopTriggers("chat-monitor")
		return err == nil && len(open) == 0
	})
	for _, id := range ranFor(rec) {
		if id == "e1" {
			t.Fatal("the message before the last had a run of its own")
		}
	}
}

func TestAChatThatIsNeverQuietWaitsAMinute(t *testing.T) {
	_, rec, c, deliver := quietLoop(t, "15s")
	for i := range 6 {
		deliver(fmt.Sprintf("e%d", i), "room", nil)
		c.advance(10 * time.Second)
	}
	waitUntil(t, "the run", func() bool { return len(rec.got()) == 1 })
	if got := ranFor(rec); got[0] != "e5" {
		t.Fatalf("ran for %v", got)
	}
}

func TestTheOperatorAndUrgentEventsDoNotWaitForALoop(t *testing.T) {
	_, rec, c, deliver := quietLoop(t, "15s")
	deliver("o1", "op", nil)
	waitUntil(t, "the operator's", func() bool { return len(rec.got()) == 1 })
	deliver("r1", "room", nil)
	deliver("r2", "room", map[string]any{"urgent": true})
	waitUntil(t, "the urgent one", func() bool { return len(rec.got()) == 2 })
	if got := ranFor(rec); got[1] != "r2" || c.waiting() != 0 {
		t.Fatalf("ran %v, %d still waiting", got, c.waiting())
	}
}

// Only what the operator wrote in their own chat goes ahead of the rest. While
// KARMAX_PEOPLE leaves it to the chat, a listed group's messages all do, as
// before; on, a colleague's there waits.
func TestAColleagueInAListedGroupWaitsForALoop(t *testing.T) {
	rt, _, _, _ := quietLoop(t, "15s")
	a, _ := rt.agents.Get("a")
	a.SetOperatorChats([]string{testOperatorDM, testGroup})
	for mode, byChat := range map[string]bool{"": true, "on": false} {
		p, err := newPeople(func(string) string { return mode }, identity.New("", []string{testOperatorDM}), rt.store, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		rt.people = p
		a.SetPeople(p)
		for _, c := range []struct {
			name, chat, sender string
			unverified, want   bool
		}{
			{"a colleague in a listed group", testGroup, testOutsider, false, byChat},
			{"the operator there", testGroup, testOperatorDM, false, true},
			{"nobody vouches for them", testGroup, testOperatorDM, true, false},
			{"the operator in their own chat", testOperatorDM, testOperatorDM, false, true},
			{"the operator in somebody else's", testOutsider, testOperatorDM, false, false},
		} {
			got := rt.neverWaits(loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{"event_kind": "comms.message",
				"channel_type": "whatsapp", "karmax_channel_id": "wa", "channel_id": c.chat, "sender_id": identity.Bare(c.sender), "sender_jid": c.sender,
				"sender_is_operator": c.sender == testOperatorDM && !c.unverified, "sender_unverified": c.unverified, "addressed_to_us": true, "content": "hi"}})
			if got != c.want {
				t.Errorf("KARMAX_PEOPLE=%q, %s: never waits = %v", mode, c.name, got)
			}
		}
	}
}
