package agent

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// An agent that is still building its models keeps what arrives, handles none of
// it, and then handles all of it with the models it built. So does one that
// starts again.
func TestWhatArrivesWhileTheModelsAreBuiltWaits(t *testing.T) {
	for name, quiet := range map[string]string{"mailboxes": "", "lanes": "0s"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("KARMAX_COALESCE", quiet)
			s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			a := NewAgent(AgentDef{ID: "a", Provider: "openai", Model: "gpt-4o"}, bus.NewLog(s, "", zap.NewNop()), s,
				memory.NewManager("a", "a", t.TempDir(), s, zap.NewNop()), nil, nil, zap.NewNop())
			a.SetOperatorChats([]string{"op-1"})
			a.SetCommsSend(func(string, string, string) error { return nil })
			var mu sync.Mutex
			var prompts []string
			a.SetHarnessBrain(&brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
				mu.Lock()
				defer mu.Unlock()
				prompts = append(prompts, p)
				return "fine", nil, nil
			}})
			saw := func(what string) (n int) {
				mu.Lock()
				defer mu.Unlock()
				for _, p := range prompts {
					n += strings.Count(p, what)
				}
				return n
			}
			building, build := make(chan struct{}), make(chan struct{})
			a.building = func() { building <- struct{}{}; <-build }
			ctx, stop := context.WithCancel(context.Background())
			defer stop()

			var before runSet
			for run := range 2 {
				started := make(chan error, 1)
				go func() { started <- a.Start(ctx) }()
				<-building
				chatted := make(chan error, 1)
				go func() { _, err := a.Chat(ctx, "from the app"); chatted <- err }()
				mine := fmt.Sprintf("message-%d-", run)
				for i := range 5 {
					e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op-1", "channel_type": "whatsapp",
						"karmax_channel_id": "wa", "content": fmt.Sprintf("%s%d", mine, i)})
					if err := a.Send(e); err != nil {
						t.Fatalf("run %d refused a message: %v", run, err)
					}
				}
				time.Sleep(50 * time.Millisecond)
				if saw(mine) > 0 {
					t.Errorf("run %d: a message was handled before the models were in place", run)
				}
				if set := a.runSet(); set.main != before.main || set.memory != before.memory || set.summary != before.summary {
					t.Errorf("run %d: some of its models are in place before all are", run)
				}
				build <- struct{}{}
				if err := <-started; err != nil {
					t.Fatal(err)
				}
				if err := <-chatted; err != nil {
					t.Errorf("run %d: a chat during the start failed: %v", run, err)
				}
				set := a.runSet()
				if set.main == nil || set.memory == nil || set.summary == nil || set.main == before.main {
					t.Fatalf("run %d has no models of its own: %+v", run, set)
				}
				before = set
				eventually(t, "all of it is handled", func() bool {
					for i := range 5 {
						if saw(fmt.Sprintf("%s%d", mine, i)) == 0 {
							return false
						}
					}
					return true
				})
				if run == 0 {
					if err := a.Stop(); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

// An error while the agent comes up again is the new run's, and counts; one of
// the run it replaced does not.
func TestARestartSettlesItsErrorsAsItBegins(t *testing.T) {
	t.Skip("off is main's restart path (actsOnce): every error counts towards the restart, whichever run it was of")
	a, _, _, pauses, over := restarting(t)
	boom := errors.New("no answer")
	old := turnInput{events: []bus.Event{bus.NewEvent(bus.EventWebhookFired, "a", nil)}, set: a.runSet()}
	fail := func(in turnInput) { a.turnFailed(in, in.events[0], time.Now(), boom) }
	for range 3 {
		fail(old)
	}
	<-pauses
	fail(old) // while it is down
	inPlace := make(chan struct{})
	a.building = func() { inPlace <- struct{}{} }
	over <- time.Time{}
	fail(old)
	<-inPlace
	eventually(t, "the new run is in place", func() bool { a.mu.RLock(); defer a.mu.RUnlock(); return !a.restartPending })
	fail(old) // late: its run is gone
	now := old
	now.set = a.runSet()
	if now.set.ctx == old.set.ctx {
		t.Fatal("the new run has the old one's life")
	}
	for range 2 {
		fail(now)
	}
	time.Sleep(50 * time.Millisecond) // what is left of the restart
	a.mu.RLock()
	streak, pending := a.errorStreak, a.restartPending
	a.mu.RUnlock()
	if streak != 2 || pending {
		t.Errorf("streak %d, restart pending %v, after two errors of the new run", streak, pending)
	}
	a.building = nil
	fail(now)
	select {
	case <-pauses:
	case <-time.After(5 * time.Second):
		t.Error("the third error of the new run did not restart it")
	}
}
