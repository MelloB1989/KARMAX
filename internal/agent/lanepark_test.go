package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/sources"
)

// stuckScreener holds what is posted in the ops room until open is closed, and
// marks the outage urgent; anything else it lets through at once.
type stuckScreener struct {
	open chan struct{}
	once sync.Once
}

func newStuckScreener() *stuckScreener { return &stuckScreener{open: make(chan struct{})} }

func (s *stuckScreener) release() { s.once.Do(func() { close(s.open) }) }

func (s *stuckScreener) screen(ctx context.Context, e bus.Event) (bus.Event, bool) {
	if strings.Contains(fmt.Sprint(e.Payload), "ops room") {
		select {
		case <-s.open:
		case <-ctx.Done():
			return e, true
		}
	}
	if strings.Contains(fmt.Sprint(e.Payload), "server is down") {
		e.Meta = map[string]string{bus.MetaReflexAction: "handle", bus.MetaReflexUrgency: "1"}
	}
	return e, true
}

func (r *laneRig) parked() int {
	r.t.Helper()
	n, _, err := r.st.ParkedLanes("a")
	if err != nil {
		r.t.Fatal(err)
	}
	return n
}

// sendQuickly is send, failing when the agent takes longer than a moment to
// take one event.
func (r *laneRig) sendQuickly(evs ...bus.Event) {
	r.t.Helper()
	for _, e := range evs {
		start := time.Now()
		r.send(e)
		if d := time.Since(start); d > 2*time.Second {
			r.t.Fatalf("taking one event took %s", d)
		}
	}
}

// While nothing is screened, news over the bound is parked, not refused and
// not folded: the sender never waits, a person's message is read at once, and
// the urgent item among the parked is read in full once screening works.
func TestParkedNewsNeitherStallsAPersonNorIsCountedUnread(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "3")
	t.Setenv("KARMAX_COALESCE_MAX", "6")
	s := newStuckScreener()
	defer s.release()
	r := laneAgent(t, "0s", func(a *Agent) { a.SetScreener(s.screen) })
	for i := 0; i < 12; i++ {
		r.sendQuickly(posted("ops room", fmt.Sprintf("news %d.", i)))
	}
	r.sendQuickly(posted("ops room", "the payment server is down, customers cannot pay"))
	for i := 12; i < 20; i++ {
		r.sendQuickly(posted("ops room", fmt.Sprintf("news %d.", i)))
	}
	if r.parked() == 0 {
		t.Fatal("nothing was parked over the bound")
	}
	dm := sources.Event{Source: "gchat", Account: "acct", Key: "dm-1", Title: "Dana", Summary: "are you there?", At: time.Now(),
		Data:         map[string]any{"space_type": "DIRECT_MESSAGE"},
		Conversation: bus.Conversation{Channel: "gchat", ID: "dm", Person: "dana"}}.BusEvent("a")
	if dm.ID == "" {
		dm.ID = "dm-1"
	}
	r.sendQuickly(dm)
	eventually(t, "the person's message is read while news is parked", func() bool {
		return strings.Contains(strings.Join(r.session.turns(), "\n"), "are you there?")
	})

	s.release()
	eventually(t, "everything parked is taken back", func() bool { return r.parked() == 0 })
	r.waitIdle()
	all := strings.Join(r.session.turns(), "\n")
	// Its own turn once; a turn of the news before it may also show it under
	// "What came after", which is not a reading of it.
	if n := strings.Count(all, "Detail: the payment server is down"); n != 1 {
		t.Errorf("the outage, parked unscreened, was read %d times:\n%s", n, all)
	}
	if !strings.Contains(all, "news 19.") {
		t.Errorf("the newest news was never read:\n%s", all)
	}
}

// What is parked is on disk: a restart finds it, once each. Screening works
// again after the restart, or just before it: then the process that stops may
// have read some of it already, and what it read is not read again.
func TestParkedNewsOutlivesARestartOnce(t *testing.T) {
	for name, before := range map[string]time.Duration{
		"screened after the restart": -1, "as it stops": 0, "a moment before": 20 * time.Millisecond, "well before": 200 * time.Millisecond,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("KARMAX_COALESCE_MAX_LANE", "3")
			s := newStuckScreener()
			defer s.release()
			r := laneAgent(t, "0s", func(a *Agent) { a.SetScreener(s.screen) })
			for i := 0; i < 6; i++ {
				r.sendQuickly(posted("ops room", fmt.Sprintf("news %d.", i)))
			}
			r.sendQuickly(posted("ops room", "the payment server is down, customers cannot pay"))
			if r.parked() == 0 {
				t.Fatal("nothing was parked")
			}
			stopped := r.session
			if before >= 0 {
				s.release()
				time.Sleep(before)
			}
			r.rebootStopped()
			if before < 0 {
				if r.parked() == 0 {
					t.Fatal("nothing is parked after the restart")
				}
				s.release()
			}
			eventually(t, "the parked news is taken back after the restart", func() bool { return r.parked() == 0 })
			r.waitIdle()
			// A turn of the news before it may also show it under "What came after".
			const itself = "Detail: the payment server is down"
			first, second := strings.Join(stopped.turns(), "\n"), strings.Join(r.session.turns(), "\n")
			old, now := strings.Count(first, itself), strings.Count(second, itself)
			if old+now != 1 || (before < 0 && old != 0) {
				t.Errorf("the parked outage was read %d times before the restart and %d after:\n%s\n--- after:\n%s", old, now, first, second)
			}
		})
	}
}

// An edit of a parked item is parked behind it, so it is read after it and not
// before.
func TestAnEditOfParkedNewsComesAfterIt(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "3")
	s := newStuckScreener()
	defer s.release()
	r := laneAgent(t, "0s", func(a *Agent) { a.SetScreener(s.screen) })
	for i := 0; i < 4; i++ {
		r.sendQuickly(posted("ops room", fmt.Sprintf("news %d.", i)))
	}
	orig := posted("ops room", "the payment server is down")
	r.sendQuickly(orig)
	edit := posted("ops room", "the payment server is back up")
	edit.Payload[payloadRevision], edit.Payload[payloadRevisionOf] = "edited", orig.ID
	r.sendQuickly(edit)
	n := r.parked()
	if n < 2 {
		t.Fatalf("%d parked; the edit was not parked behind what it edits", n)
	}
	s.release()
	eventually(t, "all taken back", func() bool { return r.parked() == 0 })
	r.waitIdle()
	all := strings.Join(r.session.turns(), "\n")
	// The turn that reads the original may already name the edit under "What came
	// after", above it, which is not a reading of it.
	const down, up = "Detail: the payment server is down", "Detail: the payment server is back up"
	if i, j := strings.Count(all, down), strings.Count(all, up); i != 1 || j != 1 {
		t.Fatalf("the original was read %d times and its edit %d times, want once each:\n%s", i, j, all)
	}
	if strings.Index(all, up) < strings.Index(all, down) {
		t.Errorf("the edit was read before what it edits:\n%s", all)
	}
}

// With the screener down for long, the operator hears it once, and once when it
// is back; nothing is dropped meanwhile.
func TestAScreenerDownForLongIsToldOnceAndBackOnce(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "3")
	t.Setenv("KARMAX_COALESCE_SCREEN_DOWN", "10m")
	s := newStuckScreener()
	defer s.release()
	var downTold atomic.Int32
	r := laneAgent(t, "0s", func(a *Agent) {
		a.SetScreener(s.screen)
		a.laneDeps.step = func(at string) {
			if at == "screen-down-told" {
				downTold.Add(1)
			}
		}
	})
	for i := 0; i < 6; i++ {
		r.sendQuickly(posted("ops room", fmt.Sprintf("news %d.", i)))
	}
	notes := func(title string) int {
		ns, _ := r.st.ListNotifications(50)
		c := 0
		for _, n := range ns {
			if n.Title == title {
				c++
			}
		}
		return c
	}
	r.clock.advance(9 * time.Minute)
	if notes("News waits unscreened") != 0 {
		t.Fatal("told before the screener was down for long")
	}
	r.clock.advance(time.Hour)
	if n, m := notes("News waits unscreened"), downTold.Load(); n != 1 || m != 1 {
		t.Fatalf("told %d times (%d notices) in an hour of no screening", m, n)
	}
	s.release()
	eventually(t, "back", func() bool { return notes("News is screened again") == 1 })
	eventually(t, "all taken back", func() bool { return r.parked() == 0 })
	r.waitIdle()
	if n := notes("News waits unscreened"); n != 1 {
		t.Errorf("told %d times", n)
	}
}

// News that waited parked past the age rule is folded once screened, never
// dropped unseen: its count reaches the turn.
func TestOldParkedNewsIsFoldedOnlyAfterScreening(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "3")
	s := newStuckScreener()
	defer s.release()
	r := laneAgent(t, "0s", func(a *Agent) { a.SetScreener(s.screen) })
	for i := 0; i < 8; i++ {
		r.sendQuickly(posted("ops room", fmt.Sprintf("news %d.", i)))
	}
	r.sendQuickly(posted("ops room", "the payment server is down"))
	r.clock.advance(48 * time.Hour)
	// Released only once stopped: news the old process screened in its last
	// moments is not news nobody saw, and this is about the latter.
	r.rebootStopped()
	s.release()
	eventually(t, "all taken back", func() bool { return r.parked() == 0 })
	r.waitIdle()
	all := strings.Join(r.session.turns(), "\n")
	if !strings.Contains(all, "server is down") {
		t.Errorf("the urgent one, old, was not read:\n%s", all)
	}
	notes, _ := r.st.ListNotifications(20)
	for _, n := range notes {
		if strings.Contains(n.Title, "waited too long") {
			t.Errorf("news nobody screened was dropped unseen: %s", n.Body)
		}
	}
}

// A lone open record from another chat is what "do it" means only in the
// operator's own direct chat, and only once the answer names it; in a group it
// is asked about.
func TestALoneOpenRecordFromElsewhereIsAskedAboutInAGroup(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	r.sentAndFailed("zebra", posted("room", "order forty widgets"), posted("room", "zebra crossing"))
	r.recovered()
	ask := func(group bool) string {
		t.Helper()
		n := len(r.session.turns())
		m := says(operatorChat, "do it")
		if group {
			m.Payload["is_group"] = true
		}
		r.send(m)
		p := r.waitTurns(n + 1)[n]
		r.waitIdle()
		return p
	}
	if p := ask(true); !inOrder(p, "## What is open", "ask which is meant") {
		t.Errorf("in a group, a lone record from elsewhere is taken for \"do it\":\n%s", p)
	}
	if p := ask(false); !inOrder(p, "## What is open", "names it and what you are about to do") || strings.Contains(p, "ask which is meant") {
		t.Errorf("in the operator's own chat:\n%s", p)
	}
}
