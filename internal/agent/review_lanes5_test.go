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
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// reviewAgent is an agent with the switch off, an operator chat, and a record
// of what it tells the operator about its own turns.
func reviewAgent(t *testing.T) (a *Agent, s *store.Store, told func() []string) {
	t.Helper()
	t.Setenv("KARMAX_COALESCE", "")
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	a = NewAgent(AgentDef{ID: "a", Provider: "openai", Model: "gpt-4o"}, bus.NewLog(s, "", zap.NewNop()), s,
		memory.NewManager("a", "a", t.TempDir(), s, zap.NewNop()), nil, nil, zap.NewNop())
	a.SetOperatorChats([]string{"op-1"})
	a.SetCommsSend(func(string, string, string) error { return nil })
	var mu sync.Mutex
	var notices []string
	a.SetStatusSend(func(_, _, text string) error {
		mu.Lock()
		defer mu.Unlock()
		notices = append(notices, text)
		return nil
	})
	return a, s, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), notices...) }
}

func reviewOperatorSays(t *testing.T, a *Agent, s *store.Store, id, text string) bus.Event {
	t.Helper()
	e := bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "op-1", "channel_type": "whatsapp",
		"karmax_channel_id": "wa", "sender_id": "p-op", "content": text, "message_id": id})
	e.ID = id
	if _, err := s.StartAgentTurn(store.AgentTurn{ID: "turn-" + id, AgentID: "a", EventID: id, EventKind: string(e.Kind),
		EventJSON: "{}", Attempt: 1, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := a.Send(e); err != nil {
		t.Fatal(err)
	}
	return e
}

// Switch off. An operator's turn that is still running when the agent
// restarts, and fails once the new run is in place, is told once, by the new
// run, and closed as failed, so it is not taken up again.
func TestATurnThatOutlivesARestartAndFailsIsToldOnce(t *testing.T) {
	a, s, told := reviewAgent(t)
	entered, release := make(chan string, 4), make(chan struct{})
	var calls atomic.Int32
	a.SetHarnessBrain(&brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
		calls.Add(1)
		switch {
		case strings.Contains(p, "control message"):
			return "", nil, errors.New("the model exploded")
		case strings.Contains(p, "send the invoice"):
			entered <- p
			<-release // a turn that does not stop when told to
			return "", nil, errors.New("the model exploded")
		}
		return "fine", nil, nil
	}})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}

	reviewOperatorSays(t, a, s, "control", "control message")
	eventually(t, "the control failure is told", func() bool { return len(told()) == 1 })

	reviewOperatorSays(t, a, s, "invoice", "send the invoice")
	<-entered
	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	close(release)
	eventually(t, "the cut turn is closed", func() bool {
		row, _, err := s.AgentTurnByEvent("invoice")
		return err == nil && row.Status != store.TurnRunning
	})
	time.Sleep(100 * time.Millisecond)
	row, _, _ := s.AgentTurnByEvent("invoice")
	if got := told(); len(got) != 2 {
		t.Errorf("the operator's \"send the invoice\" failed after the restart and the operator was told %d thing(s) about it (row %s %q): %q",
			len(got)-1, row.Status, row.Error, got)
	}
}

// Switch off. A Stop while the models are built leaves the agent stopped, and
// Start says it was cut.
func TestAStopDuringTheStartLeavesItStopped(t *testing.T) {
	a, _, _ := reviewAgent(t)
	a.SetHarnessBrain(&brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) { return "fine", nil, nil }})
	building, build := make(chan struct{}), make(chan struct{})
	a.building = func() { building <- struct{}{}; <-build }
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	started := make(chan error, 1)
	go func() { started <- a.Start(ctx) }()
	<-building
	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}
	close(build)
	err := <-started
	if st := a.Status(); st != StatusStopped || err == nil {
		t.Errorf("stopped during its start: status %s, Start returned %v", st, err)
	}
}

// Switch off. Two starts overlap (a Stop between them): the one that began
// first and ends last leaves the newer run's models in place.
func TestAnOlderStartDoesNotReplaceTheNewerRunsModels(t *testing.T) {
	a, _, _ := reviewAgent(t)
	a.SetHarnessBrain(&brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) { return "fine", nil, nil }})
	var n atomic.Int32
	gates := []chan struct{}{make(chan struct{}), make(chan struct{})}
	building := make(chan int, 2)
	a.building = func() { i := int(n.Add(1)) - 1; building <- i; <-gates[i] }
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- a.Start(ctx) }()
	<-building
	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}
	go func() { second <- a.Start(ctx) }()
	<-building
	close(gates[1])
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	newer := a.runSet()
	close(gates[0])
	<-first
	if now := a.runSet(); now.main != newer.main || now.tools[0] != newer.tools[0] || now.ctx != newer.ctx {
		t.Errorf("the newer run's models were replaced by the older start's after it returned (ctx kept: %v)", now.ctx == newer.ctx)
	}
}

// Switch on. News nobody has screened yet is never folded into a count, though
// it is over the bound: screening may find it urgent.
func TestUnscreenedUrgentNewsIsNotFolded(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "3")
	gate := make(chan struct{})
	r := laneAgent(t, "0s", func(a *Agent) {
		a.SetScreener(func(_ context.Context, e bus.Event) (bus.Event, bool) {
			<-gate // the screener is slow, or the model is down
			if strings.Contains(fmt.Sprint(e.Payload), "server is down") {
				e.Meta = map[string]string{bus.MetaReflexAction: "handle", bus.MetaReflexUrgency: "1"}
			}
			return e, true
		})
	})
	r.send(posted("ops room", "news 0."), posted("ops room", "the payment server is down, customers cannot pay"))
	for i := 1; i < 9; i++ {
		r.send(posted("ops room", fmt.Sprintf("news %d.", i)))
	}
	close(gate)
	r.waitIdle()
	if all := strings.Join(r.session.turns(), "\n"); !strings.Contains(all, "server is down") {
		t.Errorf("the outage was counted, not read; the turns saw:\n%s", all)
	}
}

// startedEvents counts the AgentStarted events the agent published.
func startedEvents(t *testing.T, a *Agent) func() int {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	var n atomic.Int32
	a.bus.Consume(ctx, "test-started", []bus.EventKind{bus.EventAgentStarted}, func(_ context.Context, e bus.Event) error {
		n.Add(1)
		return nil
	})
	return func() int { return int(n.Load()) }
}

// Switch off. A restart whose Start a Stop cuts reports that the agent does not
// run, and publishes no AgentStarted.
func TestACutRestartSaysItDoesNotRun(t *testing.T) {
	a, _, _ := reviewAgent(t)
	a.def.RestartPolicy = RestartAlways
	a.SetHarnessBrain(&brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) { return "fine", nil, nil }})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	starts := startedEvents(t, a)
	building, build := make(chan struct{}), make(chan struct{})
	a.building = func() { building <- struct{}{}; <-build }
	again := make(chan bool, 1)
	go func() { again <- a.handleRestart(ctx) }()
	eventually(t, "waiting to restart", func() bool { a.mu.RLock(); defer a.mu.RUnlock(); return a.wakeRestart != nil })
	a.ModelBack()
	<-building
	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}
	close(build)
	if <-again {
		t.Error("handleRestart reported a running agent after a Stop cut its start")
	}
	time.Sleep(50 * time.Millisecond)
	if st, n := a.Status(), starts(); st != StatusStopped || n != 0 {
		t.Errorf("status %s, %d AgentStarted", st, n)
	}
}

// Switch off. Stop, then Start while the first Start still builds: the newer
// run is the one in place, and the older returns an error.
func TestAStartAfterAStopDuringTheFirstWins(t *testing.T) {
	a, _, _ := reviewAgent(t)
	a.SetHarnessBrain(&brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) { return "fine", nil, nil }})
	var n atomic.Int32
	gate := make(chan struct{})
	building := make(chan struct{}, 2)
	a.building = func() {
		if n.Add(1) == 1 {
			building <- struct{}{}
			<-gate
		}
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	first := make(chan error, 1)
	go func() { first <- a.Start(ctx) }()
	<-building
	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	newer := a.runSet()
	close(gate)
	if err := <-first; err == nil {
		t.Error("the overtaken Start returned nil")
	}
	if now := a.runSet(); a.Status() != StatusRunning || now.main != newer.main || now.ctx.Err() != nil {
		t.Errorf("status %s; the newer run was disturbed", a.Status())
	}
	if _, _, err := a.ChatDetailed(ctx, "hello", nil); err != nil {
		t.Errorf("the run in place does not answer: %v", err)
	}
}

// Switch off. Two restarts at once: one restarts, the other does not; the agent
// runs once, and answers.
func TestTwoRestartsAtOnceRunOnce(t *testing.T) {
	a, _, _ := reviewAgent(t)
	a.def.RestartPolicy = RestartAlways
	a.SetHarnessBrain(&brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) { return "fine", nil, nil }})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	starts := startedEvents(t, a)
	var wg sync.WaitGroup
	var won atomic.Int32
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if a.triggerCleanRestart(errors.New("boom")) {
				won.Add(1)
			}
		}()
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Errorf("%d restarts started", won.Load())
	}
	eventually(t, "waiting to restart", func() bool { a.mu.RLock(); defer a.mu.RUnlock(); return a.wakeRestart != nil })
	a.ModelBack()
	eventually(t, "running again", func() bool {
		a.mu.RLock()
		defer a.mu.RUnlock()
		return !a.restartPending && a.status == StatusRunning
	})
	if _, _, err := a.ChatDetailed(ctx, "hello", nil); err != nil {
		t.Errorf("after two restarts at once: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := starts(); n != 1 {
		t.Errorf("%d AgentStarted for one restart", n)
	}
}

// Switch off. A turn that fails after its run is stopped, with no run after
// it yet, is not closed: its journal row stays open for the next process to
// take up, and when this process starts the agent again instead, it is told
// there, once, and closed.
func TestATurnThatFailsBetweenRunsIsToldByTheNextOrLeftOpen(t *testing.T) {
	t.Skip("off is main's restart path (actsOnce); what a Stop leaves of a cut turn off is fleet/agent-10/stop-hotfix's")
	a, s, told := reviewAgent(t)
	entered, release := make(chan string, 4), make(chan struct{})
	a.SetHarnessBrain(&brainFunc{f: func(p string) (string, []karmahelper.ToolCallRecord, error) {
		if strings.Contains(p, "send the invoice") {
			entered <- p
			<-release
			return "", nil, errors.New("the model exploded")
		}
		return "fine", nil, nil
	}})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	reviewOperatorSays(t, a, s, "invoice", "send the invoice")
	<-entered
	if err := a.Stop(); err != nil {
		t.Fatal(err)
	}
	close(release)
	time.Sleep(100 * time.Millisecond)
	if row, _, _ := s.AgentTurnByEvent("invoice"); row.Status != store.TurnRunning || len(told()) != 0 {
		t.Fatalf("between runs: row %s, told %q; want it left open, untold, for whoever runs next", row.Status, told())
	}
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}
	eventually(t, "told by the next run", func() bool { return len(told()) == 1 })
	time.Sleep(50 * time.Millisecond)
	if row, _, _ := s.AgentTurnByEvent("invoice"); row.Status != store.TurnFailed || len(told()) != 1 {
		t.Errorf("after the start: row %s, told %d times", row.Status, len(told()))
	}
}
