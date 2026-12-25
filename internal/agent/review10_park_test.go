package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
)

func (r *laneRig) notesTitled(title string) (c int) {
	r.t.Helper()
	ns, err := r.st.ListNotifications(100)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, n := range ns {
		if n.Title == title {
			c++
		}
	}
	return c
}

// The screener is down and the operator was told. The operator's own message
// needs no screening, so it says nothing of the screener: it is not "back".
func TestAMessageOfTheOperatorsDoesNotSayTheScreenerIsBack(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "3")
	t.Setenv("KARMAX_COALESCE_SCREEN_DOWN", "10m")
	s := newStuckScreener()
	defer s.release()
	r := laneAgent(t, "0s", func(a *Agent) { a.SetScreener(s.screen) })
	for i := 0; i < 6; i++ {
		r.sendQuickly(posted("ops room", fmt.Sprintf("news %d.", i)))
	}
	r.clock.advance(time.Hour)
	if n := r.notesTitled("News waits unscreened"); n != 1 {
		t.Fatalf("told %d times that the screener is down", n)
	}
	for i := 0; i < 3; i++ {
		r.send(says(operatorChat, fmt.Sprintf("hello %d", i)))
		r.waitTurns(i + 1)
		r.clock.advance(time.Hour)
	}
	if n := r.notesTitled("News is screened again"); n != 0 {
		t.Errorf("told %d times that news is screened again, with %d still parked and nothing screened", n, r.parked())
	}
	if n := r.notesTitled("News waits unscreened"); n != 1 {
		t.Errorf("told %d times that the screener is down, in one outage", n)
	}
}

// One outage that a restart falls into is told once, and its end is told.
func TestAnOutageOfTheScreenerIsToldOnceAcrossARestart(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "3")
	t.Setenv("KARMAX_COALESCE_SCREEN_DOWN", "10m")
	s := newStuckScreener()
	defer s.release()
	r := laneAgent(t, "0s", func(a *Agent) { a.SetScreener(s.screen) })
	for i := 0; i < 6; i++ {
		r.sendQuickly(posted("ops room", fmt.Sprintf("news %d.", i)))
	}
	r.clock.advance(time.Hour)
	if n := r.notesTitled("News waits unscreened"); n != 1 {
		t.Fatalf("told %d times before the restart", n)
	}
	r.rebootStopped()
	s.release()
	eventually(t, "all taken back", func() bool { return r.parked() == 0 })
	r.waitIdle()
	if n := r.notesTitled("News is screened again"); n != 1 {
		t.Errorf("told %d times that news is screened again, want once: the operator still believes it is down", n)
	}
}

// News of a quiet chat is not kept parked because another chat has much parked.
func TestParkedNewsOfOneChatDoesNotHoldAnotherChats(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "3")
	s := newStuckScreener()
	defer s.release()
	r := laneAgent(t, "0s", func(a *Agent) { a.SetScreener(s.screen) })
	for i := 0; i < 40; i++ {
		r.sendQuickly(posted("ops room", fmt.Sprintf("news %d.", i)))
	}
	r.sendQuickly(posted("quiet room", "the quiet one"))
	seen := waitFor(5*time.Second, func() bool {
		return strings.Contains(strings.Join(r.session.turns(), "\n"), "the quiet one")
	})
	if !seen {
		t.Errorf("only \"ops room\" is not screened, yet the news of \"quiet room\" waits behind its %d parked", r.parked())
	}
}

// slowPark holds the writing of parked news until told.
type slowPark struct {
	*store.Store
	at, on chan struct{}
	once   sync.Once
}

func (s *slowPark) AddLaneEvent(e store.LaneEvent) (string, error) {
	if e.Status == store.LaneParkedStatus {
		s.once.Do(func() { s.at <- struct{}{}; <-s.on })
	}
	return s.Store.AddLaneEvent(e)
}

// News is being written as parked while everything ahead of it is worked. It
// must be taken up then, and not wait for some other event to come.
func TestNewsParkedAsTheLanesEmptyIsTakenUp(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "3")
	s := newStuckScreener()
	defer s.release()
	slow := &slowPark{at: make(chan struct{}), on: make(chan struct{})}
	r := laneAgent(t, "0s", func(a *Agent) { slow.Store = a.store; a.laneDeps.store = slow; a.SetScreener(s.screen) })
	r.clock.advance(time.Hour) // past the hold that follows a start
	for i := 0; i < 3; i++ {
		r.send(posted("ops room", fmt.Sprintf("news %d.", i)))
	}
	sent := make(chan struct{})
	go func() { defer close(sent); r.send(posted("ops room", "the late one")) }()
	select {
	case <-slow.at:
	case <-time.After(5 * time.Second):
		t.Fatal("the fourth was not parked")
	}
	s.release()
	r.waitTurns(1)
	eventually(t, "the lanes are empty", func() bool {
		l := r.a.laneSet()
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.queues) == 0 && !l.busy
	})
	close(slow.on)
	<-sent
	if !waitFor(3*time.Second, func() bool { return r.parked() == 0 }) {
		waited := time.Duration(0)
		for ; waited < 48*time.Hour && r.parked() > 0; waited += 5 * time.Minute {
			r.clock.advance(5 * time.Minute)
			time.Sleep(20 * time.Millisecond)
		}
		t.Errorf("parked with nothing ahead of it, it waited %s with no other event (%d parked, %d notices that nothing is screened)",
			waited, r.parked(), r.notesTitled("News waits unscreened"))
	}
}

// Thousands parked, and a restart in the middle: each is screened to its end
// once, in order within its chat, none is lost, and the operator is answered
// meanwhile.
func TestThousandsParkedAreEachTakenUpOnceAndInOrder(t *testing.T) {
	const chats, each = 5, 400
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "20")
	t.Setenv("KARMAX_COALESCE_MAX", "60")
	var mu sync.Mutex
	seen, last, wrong := map[string]int{}, map[string]int{}, 0
	open := make(chan struct{})
	screener := func(ctx context.Context, e bus.Event) (bus.Event, bool) {
		var chat, n int
		sum := fmt.Sprint(e.Payload)
		i := strings.Index(sum, "item ")
		if i < 0 {
			return e, true
		}
		fmt.Sscanf(sum[i:], "item %d-%d.", &chat, &n)
		select {
		case <-open:
		case <-ctx.Done():
			return e, true
		}
		if ctx.Err() != nil {
			return e, true
		}
		mu.Lock()
		defer mu.Unlock()
		seen[e.ID]++
		key := fmt.Sprint(chat)
		if n < last[key] {
			wrong++
		}
		last[key] = n
		return e, true
	}
	r := laneAgent(t, "0s", func(a *Agent) { a.SetScreener(screener) })
	began := time.Now()
	for n := 1; n <= each; n++ {
		for c := 0; c < chats; c++ {
			r.send(posted(fmt.Sprintf("room %d", c), fmt.Sprintf("item %d-%d.", c, n)))
		}
	}
	took := time.Since(began)
	r.send(says(operatorChat, "are you there"))
	r.waitTurns(1)
	parked := r.parked()
	if parked < chats*each-200 {
		t.Fatalf("only %d parked", parked)
	}
	close(open)
	began = time.Now()
	drains(t, r.parked, parked/2)
	r.rebootStopped()
	drains(t, r.parked, 1)
	r.waitIdle()
	mu.Lock()
	defer mu.Unlock()
	twice := 0
	for _, n := range seen {
		if n > 1 {
			twice++
		}
	}
	t.Logf("%d parked; %s to take in, %s to work off with a restart; %d screened twice (cut by the restart)", parked, took, time.Since(began), twice)
	if len(seen) != chats*each {
		t.Errorf("%d of %d were screened", len(seen), chats*each)
	}
	if wrong > chats || twice > chats*20 {
		t.Errorf("%d out of order, %d screened twice", wrong, twice)
	}
}

// The runtime's screener does not hang when its service is down: it lets the
// event through with no verdict on it (reflex.openVerdict, runtime.annotate).
// Nobody judged such news, so it is not counted unread, or else the operator is
// told that nothing is screened.
func TestNewsLetThroughByADownScreenerIsNotCountedUnread(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "3")
	t.Setenv("KARMAX_COALESCE_SCREEN_DOWN", "10m")
	r := laneAgent(t, "0s", func(a *Agent) {
		a.SetScreener(func(_ context.Context, e bus.Event) (bus.Event, bool) {
			e.Meta = map[string]string{bus.MetaReflexOpen: "reflex breaker open"} // as runtime.annotate marks it
			return e, true
		})
	})
	release := r.busyWith()
	r.send(posted("ops room", "news."), posted("ops room", "the payment server is down"))
	for i := 0; i < 12; i++ {
		r.send(posted("ops room", fmt.Sprintf("news %d.", i)))
	}
	// What has no verdict stays unscreened: each is waiting or parked.
	eventually(t, "all waiting or parked", func() bool {
		l := r.a.laneSet()
		l.mu.Lock()
		defer l.mu.Unlock()
		n := l.parked
		for _, q := range l.queues {
			n += len(q.events)
		}
		return n == 14
	})
	r.clock.advance(time.Hour)
	release()
	r.waitIdle()
	read := strings.Contains(strings.Join(r.session.turns(), "\n"), "payment server is down")
	if told := r.notesTitled("News waits unscreened"); !read && told == 0 {
		t.Errorf("no verdict was given on \"the payment server is down\"; it was counted, not read, and the operator was not told that the screener is down")
	}
}

// drains waits until count is below under, failing only when it stops
// falling: a loaded machine is slower, not stuck. Measured with -race on the
// build host: 1940 parked are worked off in 7 to 8s, under 2ms each.
func drains(t *testing.T, count func() int, under int) {
	t.Helper()
	const still = 30 * time.Second // far beyond one step on any machine
	last, since := count(), time.Now()
	for last >= under {
		time.Sleep(10 * time.Millisecond)
		n := count()
		if n < last {
			last, since = n, time.Now()
		} else if time.Since(since) > still {
			t.Fatalf("%d still parked; none was taken back for %s", n, still)
		}
	}
}
