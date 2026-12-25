package agent

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// These use nothing main does not have, so they run there too: with the switch
// off, what differs is what the branch changed.

type r10Brain struct {
	fakeBrain
	f func(prompt string) (string, error)
}

func (b *r10Brain) ProcessMessageWithheld(_ context.Context, p string, _ []tools.Tool, _ map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	s, err := b.f(p)
	return s, nil, err
}

type r10Rig struct {
	t    *testing.T
	a    *Agent
	st   *store.Store
	mu   sync.Mutex
	told []string
	sent []string
}

func newR10(t *testing.T, provider string, brain func(string) (string, error)) *r10Rig {
	t.Helper()
	t.Setenv("KARMAX_COALESCE", "")
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	r := &r10Rig{t: t, st: s}
	r.a = NewAgent(AgentDef{ID: "a", Provider: provider, Model: "gpt-4o", RestartPolicy: RestartAlways}, bus.NewLog(s, "", zap.NewNop()), s,
		memory.NewManager("a", "a", t.TempDir(), s, zap.NewNop()), nil, nil, zap.NewNop())
	r.a.SetOperatorChats([]string{"op-1", "op-2"})
	r.a.SetCommsSend(func(_, _, c string) error { r.mu.Lock(); defer r.mu.Unlock(); r.sent = append(r.sent, c); return nil })
	r.a.SetStatusSend(func(_, _, c string) error { r.mu.Lock(); defer r.mu.Unlock(); r.told = append(r.told, c); return nil })
	r.a.SetHarnessBrain(&r10Brain{f: brain})
	return r
}

func (r *r10Rig) say(chat, id, text string) error {
	e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": chat, "channel_type": "whatsapp",
		"karmax_channel_id": "wa", "sender_id": "p-op", "content": text, "message_id": id})
	e.ID = id
	if _, err := r.st.StartAgentTurn(store.AgentTurn{ID: "turn-" + id, AgentID: "a", EventID: id, EventKind: string(e.Kind),
		EventJSON: "{}", Attempt: 1, StartedAt: time.Now()}); err != nil {
		r.t.Fatal(err)
	}
	return r.a.Send(e)
}

func (r *r10Rig) row(id string) string {
	row, _, err := r.st.AgentTurnByEvent(id)
	if err != nil {
		r.t.Fatal(err)
	}
	return row.Status
}

func r10Wait(d time.Duration, ok func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return ok()
}

// Starts, stops and messages in every overlap: whatever they leave, an agent
// that is then stopped and started once says it runs and answers, and nothing
// is left in between.
func TestStartsAndStopsInAnyOverlapLeaveAnAgentThatAnswers(t *testing.T) {
	r := newR10(t, "openai", func(string) (string, error) { return "fine", nil })
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var n atomic.Int32
	for round := 0; round < 6; round++ {
		var wg sync.WaitGroup
		for i := 0; i < 3; i++ {
			wg.Add(3)
			go func() { defer wg.Done(); time.Sleep(time.Duration(i*20) * time.Millisecond); _ = r.a.Start(ctx) }()
			go func() { defer wg.Done(); time.Sleep(time.Duration(i*31) * time.Millisecond); _ = r.a.Stop() }()
			go func() { defer wg.Done(); _ = r.say("op-1", fmt.Sprintf("x%d", n.Add(1)), "during") }()
		}
		wg.Wait()
		_ = r.a.Stop()
		if err := r.a.Start(ctx); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if st := r.a.Status(); st != StatusRunning {
			t.Fatalf("round %d: started and says %s", round, st)
		}
		id := fmt.Sprintf("after-%d", round)
		if err := r.say("op-2", id, "still there?"); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if !r10Wait(10*time.Second, func() bool { return r.row(id) != store.TurnRunning }) {
			t.Fatalf("round %d: says it runs and never answers", round)
		}
	}
}

// A Start while the Stop before it is still on its way: when both have
// returned, status and run agree.
func TestAStartWhileAStopEndsAgreesWithItsStatus(t *testing.T) {
	r := newR10(t, "openai", func(string) (string, error) { return "fine", nil })
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := r.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = r.a.Stop() }()
	if !r10Wait(time.Second, func() bool { return r.a.Status() == StatusStopping }) {
		t.Skip("the stop was over at once")
	}
	err := r.a.Start(ctx)
	<-stopped
	r.a.mu.RLock()
	st, live := r.a.status, r.a.ctx.Err() == nil
	r.a.mu.RUnlock()
	if live != (st == StatusRunning) {
		t.Errorf("Start returned %v; the agent says %s and its run is alive: %v", err, st, live)
	}
}

// The models cannot be built: what comes is still taken to an end, at the
// first start and after a restart, and the agent does not say it runs while
// messages wait.
func TestMessagesDoNotWaitWhenTheModelsCannotBeBuilt(t *testing.T) {
	r := newR10(t, "no-such-provider", func(string) (string, error) { return "fine", nil })
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	for run := 0; run < 2; run++ {
		if err := r.a.Start(ctx); err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("m%d", run)
		if err := r.say("op-1", id, "hello"); err != nil {
			t.Fatal(err)
		}
		if !r10Wait(20*time.Second, func() bool { return r.row(id) != store.TurnRunning }) {
			t.Fatalf("run %d: the message waits for ever", run)
		}
		_ = r.a.Stop()
	}
}

// Three failures restart the agent. What waited behind them in the same chat,
// and what was in a turn, is answered or told of, without a new process.
func TestWhatWaitedBehindFailuresIsAnsweredOrToldAfterTheRestart(t *testing.T) {
	hold := make(chan struct{})
	r := newR10(t, "openai", func(p string) (string, error) {
		if strings.Contains(p, "break it") {
			<-hold
			return "", errors.New("no answer from the model")
		}
		return "fine", nil
	})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := r.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := r.say("op-1", fmt.Sprintf("bad%d", i), "break it"); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 5; i++ {
		if err := r.say("op-1", fmt.Sprintf("w%d", i), "the question that waits"); err != nil {
			t.Fatal(err)
		}
	}
	close(hold)
	if !r10Wait(5*time.Second, func() bool { return r.a.Status() != StatusRunning }) {
		t.Fatal("it did not restart")
	}
	if !r10Wait(15*time.Second, func() bool { return r.a.Status() == StatusRunning }) {
		t.Fatal("it did not come back")
	}
	time.Sleep(2 * time.Second)
	open := 0
	for i := 0; i < 5; i++ {
		if r.row(fmt.Sprintf("w%d", i)) == store.TurnRunning {
			open++
		}
	}
	if open > 0 {
		t.Errorf("%d of 5 messages that waited are neither answered nor told of until the daemon starts again", open)
	}
}

// The daemon stops while an operator's turn, which has already written to
// somebody, is cut and fails. What the next process does with it is decided by
// its journal row: one still open is run again from the start.
func TestATurnThatActedAndIsCutByTheStopIsNotRunAgain(t *testing.T) {
	t.Skip("off is next12's, which keeps the row running when the turn's own records show nothing done: offStillMissing")
	var r *r10Rig
	entered, release := make(chan struct{}, 1), make(chan struct{})
	r = newR10(t, "openai", func(p string) (string, error) {
		if !strings.Contains(p, "send the invoice") {
			return "fine", nil
		}
		_ = r.a.commsSend("wa", "client-1", "the invoice")
		_ = r.st.SaveChannelMessage(store.StoredChannelMessage{ID: "out-1", ChannelID: "client-1", ChannelType: "whatsapp",
			Direction: "outbound", Content: "the invoice"})
		entered <- struct{}{}
		<-release
		return "", context.Canceled
	})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := r.a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.say("op-1", "invoice", "send the invoice"); err != nil {
		t.Fatal(err)
	}
	<-entered
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = r.a.Stop() }()
	r10Wait(time.Second, func() bool { return r.a.Status() != StatusRunning })
	close(release)
	<-stopped
	time.Sleep(300 * time.Millisecond)
	if st := r.row("invoice"); st == store.TurnRunning {
		t.Errorf("the invoice went out, the row stays %q, and the next process runs \"send the invoice\" again", st)
	}
}
