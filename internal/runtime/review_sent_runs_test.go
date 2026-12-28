package runtime

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// A loop that sends to one person and then always fails is one fault, however
// often its schedule comes: the notice before this change was an "alert", which
// is told once in four hours.
func TestReviewALoopThatFailsEachTurnIsNotToldEachTurn(t *testing.T) {
	rt, _ := sentRuntime(t, t.TempDir())
	l := loopkit.Loop{Name: "hourly", Run: func(ctx context.Context, k loopkit.Kit) error {
		if err := k.SendWhatsApp(ctx, sentPeople[0], fmt.Sprintf("report %d", time.Now().UnixNano())); err != nil {
			return err
		}
		return errors.New("the last part is broken")
	}}
	for range 4 {
		rt.runLoopDurable(context.Background(), l, onSchedule, 1)
	}
	notes, err := rt.store.ListNotifications(20)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 {
		t.Errorf("four turns with the same fault were told %d times", len(notes))
	}
}

// Steps for several people at once: one that finished says nothing of a send
// that was made in another, still open one.
func TestReviewASendInOneOfSeveralParallelSteps(t *testing.T) {
	dir := t.TempDir()
	rt, ch := sentRuntime(t, dir)
	ch.fail = func(to string) error {
		if to == sentPeople[1] {
			return errors.New("the connection broke") // it may have gone
		}
		return nil
	}
	l := loopkit.Loop{Name: "parallel", Run: func(ctx context.Context, k loopkit.Kit) error {
		inFirst, secondSent := make(chan struct{}), make(chan struct{})
		var first, second error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			first = k.Once("first", func() error {
				close(inFirst)
				<-secondSent
				return k.SendWhatsApp(ctx, sentPeople[0], "hello")
			})
		}()
		go func() {
			defer wg.Done()
			<-inFirst
			second = k.Once("second", func() error {
				defer close(secondSent)
				return k.SendWhatsApp(ctx, sentPeople[1], "hello")
			})
		}()
		wg.Wait()
		return errors.Join(first, second)
	}}
	rt.runLoopDurable(context.Background(), l, onSchedule, 1)
	if notes := sentNotices(t, rt); retryDue(t, rt) || len(notes) != 1 {
		t.Errorf("a send that may have gone is made again: retry %v, told %q", retryDue(t, rt), notes)
	}
}

// A run that succeeded, whose last write the store refused, was not cut off.
func TestReviewASuccessThatCouldNotBeRecorded(t *testing.T) {
	dir := t.TempDir()
	rt, _ := sentRuntime(t, dir)
	if _, err := rt.store.DB().Exec(`CREATE TRIGGER no_ok BEFORE UPDATE OF status ON loop_runs
		WHEN NEW.status = 'ok' BEGIN SELECT RAISE(ABORT, 'database is locked'); END`); err != nil {
		t.Fatal(err)
	}
	rt.runLoopDurable(context.Background(), sentLoop(rt, "steps"), onSchedule, 1)
	next, _ := sentRuntime(t, dir)
	next.resumeInterruptedRuns()
	if retryDue(t, next) {
		t.Error("it is run again")
	}
	if notes := sentNotices(t, next); len(notes) != 0 {
		t.Errorf("told that a finished run was cut off: %q", notes)
	}
}

// Closed today, run tomorrow: the next turn is a new piece of work, and a mark
// from yesterday neither stops it nor is named in its notice. The people differ
// each turn, for the same words to the same person are refused for six hours.
func TestReviewTheNextTurnRuns(t *testing.T) {
	was := sentPeople
	t.Cleanup(func() { sentPeople = was })
	for _, kind := range []string{"loop", "steps", "signed"} {
		t.Run(kind, func(t *testing.T) {
			sentPeople = was
			dir := t.TempDir()
			sentChild(t, dir, "KARMAX_SENT_KIND="+kind, "KARMAX_SENT_AT=sent:2")
			rt, _ := sentRuntime(t, dir)
			rt.resumeInterruptedRuns()
			before := len(sentTo(t, dir))
			sentPeople = []string{"15550100011", "15550100012", "15550100013"}
			rt.runLoopDurable(context.Background(), sentLoop(rt, kind), onSchedule, 1)
			if got := len(sentTo(t, dir)) - before; got != 3 {
				t.Errorf("the next turn reached %d of 3", got)
			}
			if notes := sentNotices(t, rt); len(notes) != 1 || retryDue(t, rt) {
				t.Errorf("retry %v, told %q", retryDue(t, rt), notes)
			}
			if left, _ := rt.store.LoopRunsThatSent("tell-all"); len(left) != 0 {
				t.Errorf("still on record: %+v", left)
			}
		})
	}
}

// A first send that was surely refused reached nobody: the run is tried again.
func TestReviewASurelyRefusedFirstSend(t *testing.T) {
	for _, kind := range []string{"loop", "steps", "signed"} {
		t.Run(kind, func(t *testing.T) {
			rt, ch := sentRuntime(t, t.TempDir())
			ch.fail = func(string) error { return comms.NotSent(errors.New("no such chat")) }
			rt.runLoopDurable(context.Background(), sentLoop(rt, kind), onSchedule, 1)
			if !retryDue(t, rt) {
				t.Errorf("not retried; told %q", sentNotices(t, rt))
			}
		})
	}
}

// Another process holds the store while the mark is written.
func TestReviewALockedStoreWhenTheMarkIsWritten(t *testing.T) {
	dir := t.TempDir()
	rt, _ := sentRuntime(t, dir)
	core, logs := observer.New(zap.ErrorLevel)
	rt.log = zap.New(core)
	other, err := sql.Open("sqlite3", filepath.Join(dir, "k.db")+"?_busy_timeout=5000&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	l := loopkit.Loop{Name: "locked", Run: func(ctx context.Context, k loopkit.Kit) error {
		tx, err := other.Begin()
		if err != nil {
			return err
		}
		time.AfterFunc(5500*time.Millisecond, func() { tx.Rollback() })
		err = k.SendWhatsApp(ctx, sentPeople[0], "hello")
		t.Logf("send answered %v", err)
		return errors.New("broken after it")
	}}
	rt.runLoopDurable(context.Background(), l, onSchedule, 1)
	said := 0
	for _, e := range logs.All() {
		t.Log(e.Message, e.ContextMap())
		if strings.Contains(e.Message, "could not note") {
			said++
		}
	}
	t.Logf("sent to %v, said %d times, retry %v, told %q", sentTo(t, dir), said, retryDue(t, rt), sentNotices(t, rt))
	if said == 0 || retryDue(t, rt) {
		t.Error("the unmarked send was not said, or is made again")
	}
}

// A second process starts while the first is in the middle of its run.
func TestReviewASecondProcessStartsDuringARun(t *testing.T) {
	dir := t.TempDir()
	rt, _ := sentRuntime(t, dir)
	l := loopkit.Loop{Name: "live", Run: func(ctx context.Context, k loopkit.Kit) error {
		if err := k.SendWhatsApp(ctx, sentPeople[0], "hello"); err != nil {
			return err
		}
		second, _ := sentRuntime(t, dir)
		second.resumeInterruptedRuns()
		return k.SendWhatsApp(ctx, sentPeople[1], "hello")
	}}
	rt.runLoopDurable(context.Background(), l, onSchedule, 1)
	t.Logf("sent to %v, told %q", sentTo(t, dir), sentNotices(t, rt))
	if retryDue(t, rt) || len(sentTo(t, dir)) != 2 {
		t.Errorf("retry %v, sent %v", retryDue(t, rt), sentTo(t, dir))
	}
}

// With the ledger of sends on, a store that is held makes the ledger refuse the
// send ("so it was not made"): nothing went, so the run is tried again.
func TestReviewALedgerThatRefusedTheSend(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	dir := t.TempDir()
	rt, _ := sentRuntime(t, dir)
	if _, err := rt.store.DB().Exec(`CREATE TRIGGER no_claim BEFORE INSERT ON kv_memory WHEN NEW.grp = 'comms.sends'
		BEGIN SELECT RAISE(ABORT, 'database is locked'); END`); err != nil {
		t.Fatal(err)
	}
	l := loopkit.Loop{Name: "daily", Run: func(ctx context.Context, k loopkit.Kit) error {
		err := k.SendWhatsApp(ctx, sentPeople[0], "the office is closed")
		t.Logf("send answered %v (surely not sent: %v)", err, comms.DidNotSend(err))
		return err
	}}
	rt.runLoopDurable(context.Background(), l, onSchedule, 1)
	if got := sentTo(t, dir); len(got) != 0 {
		t.Fatalf("sent to %v", got)
	}
	if notes := sentNotices(t, rt); !retryDue(t, rt) || len(notes) != 0 {
		t.Errorf("nothing went, and the work is dropped: retry %v, told %q", retryDue(t, rt), notes)
	}
}

// A call the agent places for a question goes through the door, not the ledger.
func TestReviewACallTheAgentPlacedForAQuestion(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	rt, _ := sentRuntime(t, t.TempDir())
	calls := 0
	startAsker(t, t.Context(), rt, &circleSession{end: func(ctx context.Context) (agent.HarnessTurn, error) {
		err := comms.Door(ctx, comms.Exit{Way: comms.WayCall, Service: "voice:test", Target: sentPeople[0], Text: "ask about Friday"},
			func(context.Context) error { calls++; return nil })
		return agent.HarnessTurn{Text: "ok", Available: true}, err
	}})
	l := loopkit.Loop{Name: "caller", Run: func(ctx context.Context, k loopkit.Kit) error {
		if _, err := k.Ask(ctx, "call them"); err != nil {
			return err
		}
		return errors.New("broken after it")
	}}
	rt.runLoopDurable(context.Background(), l, onSchedule, 1)
	if calls != 1 {
		t.Fatalf("%d calls", calls)
	}
	if retryDue(t, rt) {
		t.Error("the person was called, and the run is to be made again")
	}
}

// A task has the question's request, and has sent nothing yet, when the run
// fails: the task finishes the work, and a second run would ask for it again.
func TestReviewARunThatFailsAfterATaskTookItsQuestion(t *testing.T) {
	f := newLongWorkFlow(t, "")
	f.rt.pending = newPendingTriggers()
	f.rt.cfg = &config.KarmaxConfig{}
	answered := ""
	l := loopkit.Loop{Name: "deck", Run: func(ctx context.Context, k loopkit.Kit) error {
		out, err := k.Ask(ctx, "make the Northwind onboarding deck")
		t.Logf("ask answered %q %v", out, err)
		answered = out
		if err != nil {
			return err
		}
		return errors.New("broken after it")
	}}
	f.rt.runLoopDurable(context.Background(), l, onSchedule, 1)
	if !strings.Contains(answered, "On it") {
		states, _ := f.rt.store.LoopStates()
		t.Fatalf("no task took it: %+v", states)
	}
	if retryDue(t, f.rt) {
		t.Error("the run is made again beside the task that has its request")
	}
}
