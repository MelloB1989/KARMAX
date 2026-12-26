package runtime

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
)

// startWithGap is startInOrder with gap between the agents' start and the
// announcement of what is unread: in KarmaxRuntime.Start the agents start
// one after another (StartAll), so the first agent's lanes start their 15s
// hold while the others still start.
func (b *burst) startWithGap(t *testing.T, gap time.Duration) {
	t.Helper()
	ctx, end := context.WithCancel(t.Context())
	b.end = end
	b.rt.arrivals.mu.Lock()
	b.rt.arrivals.decided, b.rt.arrivals.done, b.rt.arrivals.failed = nil, nil, nil
	b.rt.arrivals.mu.Unlock()
	b.rt.bus.Reserve(bus.SubAgentRouter)
	b.rt.agents = agent.NewRegistry(b.rt.bus, b.rt.store, zap.NewNop())
	a, err := b.rt.agents.Register(agent.AgentDef{ID: "a", Name: "a", Provider: "none", Model: "none",
		Triggers: agent.AgentTriggers{RunOnStart: true}},
		memory.NewManager("a", "a", filepath.Join(t.TempDir(), "memory"), b.rt.store, zap.NewNop()), nil, nil)
	must(t, err)
	b.a = a
	t.Cleanup(func() { _ = a.Stop() })
	must(t, b.rt.agents.StartAll(ctx))
	time.Sleep(gap) // the agents after "a" take this long to start
	b.rt.announceAtStart()
	a.SetHarnessBrain(agent.NewHarnessBrain(b.s, "agent:a", "orchestrator", nil))
	b.rt.startRouting(ctx)
}

// Review 2: a burst split over a restart, where the agents after the first
// take longer than the lanes' 15s hold to start. The hold ends before what is
// unread is announced; the person should still get one answer.
func TestReview2AHoldThatEndsBeforeTheUnreadAreAnnouncedSplitsNoBurst(t *testing.T) {
	for _, mode := range []string{"", "on"} {
		t.Run("KARMAX_WORK="+mode, func(t *testing.T) {
			b := newBurstOf(t, mode, "no key")
			b.say(t, "p1", "p1", "the alpha part")
			within(t, 5*time.Second, "alpha routed", func() bool { return b.rt.reviewRouted(bus.SubAgentRouter) >= b.seqOf(t, "the alpha part") })
			b.stop(t)
			b.leave(t, "the bravo part")
			b.startWithGap(t, 16*time.Second)
			b.heldAs(t, b.turns(t, 6*time.Second), []string{"the alpha part", "the bravo part"})
		})
	}
}

// Review 2: how long people wait for their first answer after a restart, with
// nothing, 1 or 50 messages (of 50 people) unread. A new person writes as the
// routers start. Logged; it fails only past the lanes' longest wait.
func TestReview2FirstAnswerAfterARestart(t *testing.T) {
	for _, mode := range []string{"shadow", "on"} {
		for _, unread := range []int{0, 1, 50} {
			t.Run(fmt.Sprintf("KARMAX_WORK=%s/unread=%d", mode, unread), func(t *testing.T) {
				b := newBurstOf(t, mode, "no key")
				b.say(t, "p0", "p0", "the warm part")
				b.turns(t, 4*time.Second)
				b.stop(t)
				b.rt.bus.OnPublish(nil)
				for i := range unread {
					who := fmt.Sprintf("u%d", i)
					b.say(t, who, who, "left by "+who)
				}
				b.startInOrder(t, 0)
				start := time.Now()
				b.say(t, "fresh", "fresh", "the fresh part")
				var firstAny, fresh, lastUnread time.Duration
				for end := start.Add(60 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
					b.s.mu.Lock()
					turns := append([]string(nil), b.s.turns...)
					b.s.mu.Unlock()
					seen := 0
					for _, p := range turns {
						if strings.Contains(p, "left by") || strings.Contains(p, "the fresh part") {
							if firstAny == 0 {
								firstAny = time.Since(start)
							}
						}
						if fresh == 0 && strings.Contains(p, "the fresh part") {
							fresh = time.Since(start)
						}
						seen += strings.Count(p, "left by")
					}
					if lastUnread == 0 && seen >= unread {
						lastUnread = time.Since(start)
					}
					if fresh != 0 && lastUnread != 0 {
						break
					}
				}
				t.Logf("first answer %v, the fresh person's %v, the last unread person's %v", firstAny, fresh, lastUnread)
				if fresh == 0 || fresh > 22*time.Second {
					t.Errorf("the fresh person waited %v", fresh)
				}
			})
		}
	}
}
