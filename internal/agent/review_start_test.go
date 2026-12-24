package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// ctxBrain is a brain that, like a real one, may end with its context.
type ctxBrain struct {
	fakeBrain
	f func(ctx context.Context, task string) (string, error)
}

func (b *ctxBrain) ProcessMessageWithheld(ctx context.Context, p string, _ []tools.Tool, _ map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	if _, task, ok := strings.Cut(p, "## Current Task"); ok {
		p = task
	}
	s, err := b.f(ctx, p)
	return s, nil, err
}

var errReview = errors.New("no answer from the model")

func answerAfter(ctx context.Context, d time.Duration) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(d):
		return "fine", nil
	}
}

// The message right behind the third failure may be taken up by the run that is
// about to be stopped. It must not be lost with that run.
func TestReviewTheMessageBehindTheThirdFailureIsNotLost(t *testing.T) {
	for i := range 5 {
		r := newStartRig(t, "openai", fine)
		hold := make(chan struct{})
		r.a.SetHarnessBrain(&ctxBrain{f: func(ctx context.Context, p string) (string, error) {
			if strings.Contains(p, "break it") {
				<-hold
				return "", errReview
			}
			return answerAfter(ctx, 200*time.Millisecond)
		}})
		r.mustStart()
		for n := range 3 {
			r.say("op-1", fmt.Sprintf("bad%d", n), "break it")
		}
		r.say("op-1", "next", "the one behind")
		close(hold)
		r.until("it is over", func() bool { return r.row("next") != store.TurnRunning })
		if st := r.row("next"); st != store.TurnOK {
			t.Errorf("try %d: the message behind the failures: %s", i, st)
		}
	}
}

// Another chat's turn, at work when failures elsewhere restart the agent.
func TestReviewATurnCutByARestartIsAnsweredOrToldOf(t *testing.T) {
	r := newStartRig(t, "openai", fine)
	var mu sync.Mutex
	told := ""
	r.a.SetCommsSend(func(_, to, text string) error {
		mu.Lock()
		defer mu.Unlock()
		told += to + ": " + text + "\n"
		return nil
	})
	busy := make(chan struct{}, 9)
	r.a.SetHarnessBrain(&ctxBrain{f: func(ctx context.Context, p string) (string, error) {
		if strings.Contains(p, "break it") {
			return "", errReview
		}
		busy <- struct{}{}
		return answerAfter(ctx, 3*time.Second)
	}})
	r.mustStart()
	r.say("op-2", "cut", "a long one")
	<-busy
	for n := range 3 {
		r.say("op-1", fmt.Sprintf("bad%d", n), "break it")
	}
	r.until("it is over", func() bool { return r.row("cut") != store.TurnRunning })
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if st := r.row("cut"); st != store.TurnOK && !strings.Contains(told, "op-2: ") {
		t.Errorf("its journal says %s and its chat heard nothing", st)
	}
}

// A turn the Stop did not end in time, and the message taken over behind it:
// one chat is worked on by one turn at a time.
func TestReviewOneChatIsNeverWorkedOnTwiceAtOnce(t *testing.T) {
	r := newStartRig(t, "openai", fine)
	in, end := make(chan struct{}, 1), make(chan struct{})
	var mu sync.Mutex
	at, most := 0, 0
	r.a.SetHarnessBrain(&ctxBrain{f: func(_ context.Context, p string) (string, error) {
		mu.Lock()
		at++
		most = max(most, at)
		mu.Unlock()
		defer func() { mu.Lock(); at--; mu.Unlock() }()
		if strings.Contains(p, "take long") {
			in <- struct{}{}
			<-end
		}
		return "fine", nil
	}})
	r.mustStart()
	r.say("op-1", "long", "take long")
	<-in
	r.say("op-1", "behind", "the one behind")
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	r.mustStart()
	time.Sleep(500 * time.Millisecond)
	close(end)
	r.until("the long one is over", func() bool { return r.row("long") != store.TurnRunning })
	mu.Lock()
	defer mu.Unlock()
	if most > 1 {
		t.Errorf("%d turns of one chat at once", most)
	}
}

// Stopped for good: what is unread stays open in the journal, for the next
// start of the daemon.
func TestReviewShutdownLeavesTheUnreadOpen(t *testing.T) {
	r := newStartRig(t, "openai", fine)
	in := make(chan struct{}, 99)
	r.a.SetHarnessBrain(&ctxBrain{f: func(ctx context.Context, _ string) (string, error) {
		in <- struct{}{}
		return answerAfter(ctx, time.Minute)
	}})
	r.mustStart()
	r.say("op-1", "first", "hello")
	<-in
	for n := range 10 {
		r.say("op-1", fmt.Sprintf("u%d", n), "unread")
	}
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	r.say("op-1", "late", "after the stop")
	time.Sleep(200 * time.Millisecond)
	for _, id := range []string{"u0", "u5", "u9", "late"} {
		if st := r.row(id); st != store.TurnRunning {
			t.Errorf("%s: %s", id, st)
		}
	}
}

// Stopped while paused: the message held by the pause is not lost.
func TestReviewAPausedMessageSurvivesARestart(t *testing.T) {
	r := newStartRig(t, "openai", fine)
	r.mustStart()
	if err := r.a.Pause(); err != nil {
		t.Fatal(err)
	}
	r.say("op-1", "held", "hello")
	time.Sleep(100 * time.Millisecond)
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	r.mustStart()
	time.Sleep(time.Second)
	if st := r.row("held"); st != store.TurnOK {
		t.Errorf("the held message: %s", st)
	}
}

// Readers, senders and restarts all at once: nobody waits for good.
func TestReviewNoLockIsHeldForGood(t *testing.T) {
	r := newStartRig(t, "openai", fine)
	r.mustStart()
	stop, done := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				_ = r.a.Send(chatEvent(fmt.Sprintf("c%d", g), n)) // a full mailbox included
				r.a.ToolManifests()
				r.a.Snapshot()
				_, _ = r.a.ExecuteTool(r.ctx, "slow.tool", nil)
			}
		}()
	}
	go func() {
		for range 5 {
			_ = r.a.Stop()
			_ = r.a.Start(r.ctx)
		}
		close(stop)
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("somebody waits for a lock for good")
	}
}
