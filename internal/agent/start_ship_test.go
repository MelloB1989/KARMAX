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

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// slowTool holds the building of the models, which asks every tool what it is,
// for as long as a test wants.
type slowTool struct {
	mu   sync.Mutex
	hold chan struct{}
	in   chan struct{}
}

func (s *slowTool) Manifest() tools.ToolManifest {
	s.mu.Lock()
	hold := s.hold
	s.mu.Unlock()
	if hold != nil {
		select {
		case s.in <- struct{}{}:
		default:
		}
		<-hold
	}
	return tools.ToolManifest{Name: "slow.tool", Description: "slow"}
}

func (s *slowTool) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	return tools.ToolResult{}, nil
}

// next makes the builds from now on wait until release is called.
func (s *slowTool) next() (release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hold := make(chan struct{})
	s.hold, s.in = hold, make(chan struct{}, 1)
	return func() {
		s.mu.Lock()
		s.hold = nil
		s.mu.Unlock()
		close(hold)
	}
}

type scriptedBrain struct {
	fakeBrain
	f func(prompt string) (string, error)
}

func (b *scriptedBrain) ProcessMessageWithheld(_ context.Context, p string, _ []tools.Tool, _ map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	s, err := b.f(p)
	return s, nil, err
}

type startRig struct {
	t    *testing.T
	a    *Agent
	st   *store.Store
	slow *slowTool
	ctx  context.Context

	mu      sync.Mutex
	turns   []string
	started int
}

func newStartRig(t *testing.T, provider string, brain func(string) (string, error)) *startRig {
	t.Helper()
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(func() { stop(); time.Sleep(50 * time.Millisecond); s.Close() })
	r := &startRig{t: t, st: s, slow: &slowTool{}, ctx: ctx}
	b := bus.NewLog(s, "", zap.NewNop())
	b.Consume(ctx, "test-started", []bus.EventKind{bus.EventAgentStarted}, func(context.Context, bus.Event) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.started++
		return nil
	})
	r.a = NewAgent(AgentDef{ID: "a", Provider: provider, Model: "gpt-4o", RestartPolicy: RestartAlways}, b, s,
		memory.NewManager("a", "a", t.TempDir(), s, zap.NewNop()), []tools.Tool{r.slow}, nil, zap.NewNop())
	r.a.SetOperatorChats([]string{"op-1", "op-2"})
	r.a.SetCommsSend(func(string, string, string) error { return nil })
	r.a.SetHarnessBrain(&scriptedBrain{f: func(p string) (string, error) {
		r.mu.Lock()
		r.turns = append(r.turns, p)
		r.mu.Unlock()
		return brain(p)
	}})
	return r
}

func fine(string) (string, error) { return "fine", nil }

func (r *startRig) say(chat, id, text string) {
	r.t.Helper()
	e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": chat, "channel_type": "whatsapp",
		"karmax_channel_id": "wa", "sender_id": "p-op", "content": text, "message_id": id})
	e.ID = id
	if _, err := r.st.StartAgentTurn(store.AgentTurn{ID: "turn-" + id, AgentID: "a", EventID: id, EventKind: string(e.Kind),
		EventJSON: "{}", Attempt: 1, StartedAt: time.Now()}); err != nil {
		r.t.Error(err)
	}
	if err := r.a.Send(e); err != nil {
		r.t.Error(err)
	}
}

func (r *startRig) row(id string) string {
	row, _, err := r.st.AgentTurnByEvent(id)
	if err != nil {
		r.t.Error(err)
	}
	return row.Status
}

func (r *startRig) until(what string, ok func() bool) {
	r.t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatalf("never: %s", what)
		}
	}
}

func (r *startRig) startedEvents() int {
	time.Sleep(300 * time.Millisecond) // one too many would come late
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.started
}

func (r *startRig) mustStart() {
	r.t.Helper()
	if err := r.a.Start(r.ctx); err != nil {
		r.t.Fatal(err)
	}
}

// What arrives while the models are built waits for them, at the first start
// and at a restart, and is answered also when they cannot be built.
func TestWhatArrivesDuringAStartWaitsForTheModels(t *testing.T) {
	for _, provider := range []string{"openai", "no-such-provider"} {
		t.Run(provider, func(t *testing.T) {
			r := newStartRig(t, provider, fine)
			for run := 0; run < 2; run++ {
				release := r.slow.next()
				done := make(chan error, 1)
				go func() { done <- r.a.Start(r.ctx) }()
				<-r.slow.in
				id := fmt.Sprintf("m%d", run)
				r.say("op-1", id, "hello")
				time.Sleep(100 * time.Millisecond)
				if st := r.row(id); st != store.TurnRunning {
					t.Fatalf("run %d: %s before the models were there", run, st)
				}
				release()
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				r.until("it is taken to an end", func() bool { return r.row(id) != store.TurnRunning })
				if provider == "openai" && r.row(id) != store.TurnOK {
					t.Fatalf("run %d: %s", run, r.row(id))
				}
				if err := r.a.Stop(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// A Stop while the models are built leaves the agent stopped, tells nobody that
// it started, and keeps what came for the next start.
func TestAStopDuringAStartCutsIt(t *testing.T) {
	r := newStartRig(t, "openai", fine)
	release := r.slow.next()
	done := make(chan error, 1)
	go func() { done <- r.a.Start(r.ctx) }()
	<-r.slow.in
	r.say("op-1", "early", "hello")
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	release()
	if err := <-done; err == nil {
		t.Error("the cut start reported success")
	}
	if st := r.a.Status(); st != StatusStopped {
		t.Errorf("status %s", st)
	}
	if n := r.startedEvents(); n != 0 {
		t.Errorf("%d started events for a start that was cut", n)
	}
	r.mustStart()
	r.until("the early message is answered", func() bool { return r.row("early") == store.TurnOK })
}

// Stop and Start while the first Start still builds: the newer run stays, with
// its own models, whichever is ready first.
func TestTheNewerOfTwoStartsWins(t *testing.T) {
	r := newStartRig(t, "openai", fine)
	release := r.slow.next()
	first := make(chan error, 1)
	go func() { first <- r.a.Start(r.ctx) }()
	<-r.slow.in
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	r.slow.mu.Lock()
	r.slow.hold = nil // the second builds at once
	r.slow.mu.Unlock()
	r.mustStart()
	main := r.a.MainBrain()
	release()
	if err := <-first; err == nil {
		t.Error("the older start reported success")
	}
	if r.a.MainBrain() != main || r.a.Status() != StatusRunning {
		t.Errorf("the older start changed the newer run (status %s)", r.a.Status())
	}
	if n := r.startedEvents(); n != 1 {
		t.Errorf("%d started events, want 1", n)
	}
	r.say("op-1", "after", "hello")
	r.until("the newer run answers", func() bool { return r.row("after") == store.TurnOK })
}

// A Start while the Stop before it is still on its way: when both have
// returned, status and run agree.
func TestAStartDuringAStopIsNotCalledStopped(t *testing.T) {
	r := newStartRig(t, "openai", fine)
	r.mustStart()
	stopped := make(chan error, 1)
	go func() { stopped <- r.a.Stop() }()
	r.until("it is stopping", func() bool { return r.a.Status() == StatusStopping })
	r.mustStart()
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if st := r.a.Status(); st != StatusRunning {
		t.Errorf("its run is alive and it says %s", st)
	}
	r.say("op-1", "after", "hello")
	r.until("it answers", func() bool { return r.row("after") == store.TurnOK })
}

// What waited behind the failures that restart the agent, and what comes while
// it is down, is worked on by the next run, in order.
func TestWhatWaitedBehindARestartIsTakenUpInOrder(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: failures restart the agent on the per-message path; with lanes they wait for the model
	hold := make(chan struct{})
	r := newStartRig(t, "openai", func(p string) (string, error) {
		if strings.Contains(p, "break it") {
			<-hold
			return "", errors.New("no answer from the model")
		}
		return "fine", nil
	})
	r.mustStart()
	for i := range 3 {
		r.say("op-1", fmt.Sprintf("bad%d", i), "break it")
	}
	var want []string
	for i := range 5 {
		want = append(want, fmt.Sprintf("waited-%d.", i))
		r.say("op-1", fmt.Sprintf("w%d", i), want[i])
	}
	close(hold)
	r.until("it is down", func() bool { return r.a.Status() == StatusStopped })
	want = append(want, "waited-5.")
	r.say("op-1", "w5", want[5])
	r.say("op-2", "other", "a chat that was not open")
	for _, id := range []string{"w0", "w1", "w2", "w3", "w4", "w5", "other"} {
		r.until(id+" is over", func() bool { return r.row(id) != store.TurnRunning })
		if st := r.row(id); st != store.TurnOK {
			t.Errorf("%s: %s", id, st)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	next := 0
	for _, p := range r.turns {
		_, task, _ := strings.Cut(p, "## Current Task")
		if task == "" {
			task = p
		}
		if next < len(want) && strings.Contains(task, want[next]) {
			next++
		}
	}
	if next != len(want) {
		t.Errorf("only the first %d of %d were read in order", next, len(want))
	}
}

// A turn may outlive its run and end while the next is put in place. For -race.
func TestATurnThatOutlivesARestartSharesNothingUnlocked(t *testing.T) {
	in := make(chan struct{}, 1)
	r := newStartRig(t, "openai", func(p string) (string, error) {
		if strings.Contains(p, "take long") {
			in <- struct{}{}
			time.Sleep(150 * time.Millisecond)
		}
		return "fine", nil
	})
	for run := range 4 {
		r.mustStart()
		id := fmt.Sprintf("long%d", run)
		r.say("op-1", id, "take long")
		<-in
		if err := r.a.Stop(); err != nil {
			t.Fatal(err)
		}
		r.mustStart()
		r.until("the long turn is over", func() bool { return r.row(id) != store.TurnRunning })
		if err := r.a.Stop(); err != nil {
			t.Fatal(err)
		}
	}
}

// Starts, stops and messages in every overlap leave an agent that, stopped and
// started once more, runs and answers.
func TestAnyOverlapOfStartsAndStopsLeavesAnAgentThatAnswers(t *testing.T) {
	r := newStartRig(t, "openai", fine)
	for round := range 4 {
		var wg sync.WaitGroup
		for i := range 3 {
			wg.Add(3)
			go func() { defer wg.Done(); time.Sleep(time.Duration(i*20) * time.Millisecond); _ = r.a.Start(r.ctx) }()
			go func() { defer wg.Done(); time.Sleep(time.Duration(i*31) * time.Millisecond); _ = r.a.Stop() }()
			go func() {
				defer wg.Done()
				time.Sleep(10 * time.Millisecond)
				_ = r.a.Send(bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"webhook_id": fmt.Sprint(i)}))
			}()
		}
		wg.Wait()
		_ = r.a.Stop()
		r.mustStart()
		if st := r.a.Status(); st != StatusRunning {
			t.Fatalf("round %d: started and says %s", round, st)
		}
		id := fmt.Sprintf("after%d", round)
		r.say("op-2", id, "still there?")
		r.until("it answers", func() bool { return r.row(id) == store.TurnOK })
	}
}
