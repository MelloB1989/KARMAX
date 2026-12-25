package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// callBrain is a brain whose turns may call tools and end with their context.
type callBrain struct {
	fakeBrain
	f func(ctx context.Context, task string) (string, []karmahelper.ToolCallRecord, error)
}

func (b *callBrain) ProcessMessageWithheld(ctx context.Context, p string, _ []tools.Tool, _ map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	if _, task, ok := strings.Cut(p, "## Current Task"); ok {
		p = task
	}
	return b.f(ctx, p)
}

// cutRig is a startRig whose process can be stopped as main does it: the
// context first, then StopAll.
type cutRig struct {
	*startRig
	reg  *Registry
	end  context.CancelFunc
	mu   sync.Mutex
	said []string
}

func newCutRig(t *testing.T, brain func(ctx context.Context, task string) (string, []karmahelper.ToolCallRecord, error)) *cutRig {
	r := &cutRig{startRig: newStartRig(t, "openai", fine)}
	r.ctx, r.end = context.WithCancel(r.ctx)
	r.reg = &Registry{agents: map[string]*Agent{"a": r.a}, log: r.a.log}
	r.a.SetHarnessBrain(&callBrain{f: brain})
	r.a.SetCommsSend(func(_, to, text string) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.said = append(r.said, to+": "+text)
		return nil
	})
	return r
}

func (r *cutRig) stopProcess() {
	r.t.Helper()
	r.end()
	if err := r.reg.StopAll(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *cutRig) told() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.said...)
}

func (r *cutRig) notices() []string {
	r.t.Helper()
	rows, err := r.st.ListNotifications(20)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, n := range rows {
		out = append(out, n.Title+": "+n.Body)
	}
	return out
}

func (r *cutRig) attempt(id string) int {
	r.t.Helper()
	row, _, err := r.st.AgentTurnByEvent(id)
	if err != nil {
		r.t.Fatal(err)
	}
	return row.Attempt
}

func untilCut(calls ...karmahelper.ToolCallRecord) (func(context.Context, string) (string, []karmahelper.ToolCallRecord, error), chan struct{}) {
	in := make(chan struct{}, 9)
	return func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		in <- struct{}{}
		<-ctx.Done()
		return "", calls, ctx.Err()
	}, in
}

// The process stops while a message is being answered: nothing was done, so
// the row stays open for the next start, and nobody is told of a failure.
func TestAStoppedProcessLeavesItsTurnOpen(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: the turn journal is the per-message path's; with lanes the lane rows keep a cut turn
	brain, in := untilCut()
	r := newCutRig(t, brain)
	r.mustStart()
	r.say("op-1", "cut", "hello")
	<-in
	r.stopProcess()
	if st := r.row("cut"); st != store.TurnRunning {
		t.Errorf("its row says %s", st)
	}
	if told, notes := r.told(), r.notices(); len(told)+len(notes) != 0 {
		t.Errorf("told %q, noticed %q", told, notes)
	}
	turns, err := r.st.ReapStaleTurns(time.Now(), 3)
	if err != nil || len(turns) != 1 || turns[0].Status != store.TurnInterrupted {
		t.Errorf("the next start finds %+v (%v)", turns, err)
	}
}

// One that acted is not left for the next start, and the operator hears it once.
func TestAStoppedProcessTellsOfATurnThatActed(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: told at the Stop on the per-message path; with lanes the next start tells once
	brain, in := untilCut(karmahelper.ToolCallRecord{Name: "slow.tool"})
	r := newCutRig(t, brain)
	r.mustStart()
	r.say("op-1", "cut", "send it to Asha")
	<-in
	r.stopProcess()
	if st := r.row("cut"); st != store.TurnFailed {
		t.Errorf("its row says %s", st)
	}
	if n := r.notices(); len(n) != 1 || !strings.Contains(n[0], "send it to Asha") {
		t.Errorf("notices %q", n)
	}
	if told := r.told(); len(told) != 0 {
		t.Errorf("told in a chat whose channel stops: %q", told)
	}
}

type cutOwner struct {
	mu    sync.Mutex
	taken []Handoff
}

func (o *cutOwner) HandOff(_ context.Context, h Handoff) (HandoffResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.taken = append(o.taken, h)
	return HandoffResult{TaskID: "task-1", Ack: "on it"}, nil
}
func (o *cutOwner) LateResult(string, HarnessTurn) {}
func (o *cutOwner) InFlight(string) []string       { return nil }

// With somebody to go on with it, one that acted becomes a task, and one that
// did not is taken up again as a message.
func TestACutTurnThatActedGoesOnAsATask(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: a cut turn goes on as a task on the per-message path; with lanes it is told once and not run again
	for name, calls := range map[string][]karmahelper.ToolCallRecord{
		"acted": {{Name: "slow.tool"}}, "only asked for a tool": {{Name: "tools.load"}}, "idle": nil,
	} {
		t.Run(name, func(t *testing.T) {
			brain, in := untilCut(calls...)
			r := newCutRig(t, brain)
			o := &cutOwner{}
			r.a.SetTaskOwner(o)
			r.mustStart()
			r.say("op-1", "cut", "send it to Asha")
			<-in
			r.stopProcess()
			want, row := 0, store.TurnRunning
			if name == "acted" {
				want, row = 1, store.TurnOK // the owner would have written handed_off
			}
			if len(o.taken) != want || r.row("cut") != row || len(r.notices()) != 0 {
				t.Errorf("%d tasks, row %s, notices %q", len(o.taken), r.row("cut"), r.notices())
			}
		})
	}
}

// sendInTurn records a send to the turn's own chat, made while it works.
func (r *cutRig) sendInTurn(text string) {
	time.Sleep(1100 * time.Millisecond) // sends are recorded to the second
	if err := r.st.SaveChannelMessage(store.StoredChannelMessage{ID: "m-" + text, ChannelID: "op-1", ChannelType: "whatsapp",
		Direction: "outbound", Content: text}); err != nil {
		r.t.Error(err)
	}
}

const halfWay = "Half way, sent by the tool."

// What a turn sent while its model still worked is not its answer: the task
// goes on with it, and knows what was sent, by whatever route it went.
func TestACutTurnThatHadSentSomethingGoesOnAsATask(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: a cut turn goes on as a task on the per-message path; with lanes it is told once and not run again
	for name, calls := range map[string][]karmahelper.ToolCallRecord{
		"comms.send": {{Name: "comms.send", Input: map[string]any{"target": "op-1", "content": halfWay}}},
		"harness shell": {{Name: "Bash", Input: map[string]any{
			"command": "cd /home/op/code/some/deep/directory/of/the/work && ./bin/karmax tool call comms.send '{}'"}}},
		"a shell nobody reported": nil,
	} {
		for _, owned := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, owner %v", name, owned), func(t *testing.T) {
				in := make(chan struct{}, 1)
				var r *cutRig
				r = newCutRig(t, func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
					r.sendInTurn(halfWay)
					in <- struct{}{}
					<-ctx.Done()
					return "", calls, ctx.Err()
				})
				o := &cutOwner{}
				if owned {
					r.a.SetTaskOwner(o)
				}
				r.mustStart()
				r.say("op-1", "cut", "make the report")
				<-in
				r.stopProcess()
				if !owned {
					if r.row("cut") != store.TurnFailed || len(r.notices()) != 1 {
						t.Errorf("row %s, notices %q", r.row("cut"), r.notices())
					}
					return
				}
				if len(o.taken) != 1 || len(r.notices()) != 0 {
					t.Fatalf("%d tasks, row %s, notices %q", len(o.taken), r.row("cut"), r.notices())
				}
				if done := strings.Join(o.taken[0].Done, "\n"); !strings.Contains(done, halfWay) {
					t.Errorf("the task is not told what was sent: %q", done)
				}
			})
		}
	}
}

// The same for a turn that does not end when it is told to.
func TestATurnThatDoesNotEndGoesOnAsATask(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: a cut turn goes on as a task on the per-message path; with lanes it is told once and not run again
	release := make(chan struct{})
	defer close(release)
	in := make(chan struct{}, 1)
	var r *cutRig
	r = newCutRig(t, func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		r.sendInTurn(halfWay)
		in <- struct{}{}
		<-release
		return "", nil, ctx.Err()
	})
	o := &cutOwner{}
	r.a.SetTaskOwner(o)
	r.mustStart()
	r.say("op-1", "cut", "make the report")
	<-in
	r.stopProcess()
	if len(o.taken) != 1 || !strings.Contains(strings.Join(o.taken[0].Done, "\n"), halfWay) || len(r.notices()) != 0 {
		t.Errorf("tasks %+v, row %s, notices %q", o.taken, r.row("cut"), r.notices())
	}
}

// A workflow's turn has no message to take up again: cut by a stop, it goes on
// as a task whatever it had done. One its caller gave up on does not.
func TestAWorkflowsCutTurnGoesOnAsATask(t *testing.T) {
	for _, stops := range []bool{true, false} {
		for name, sends := range map[string]bool{"sent": true, "idle": false} {
			t.Run(fmt.Sprintf("%s, process stops %v", name, stops), func(t *testing.T) {
				in := make(chan struct{}, 1)
				var r *cutRig
				r = newCutRig(t, func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
					if sends {
						r.sendInTurn(halfWay)
					}
					in <- struct{}{}
					<-ctx.Done()
					return "", nil, ctx.Err()
				})
				o := &cutOwner{}
				r.a.SetTaskOwner(o)
				r.mustStart()
				req := NewRequest("ask-1", RequestAsk)
				req.ChannelID, req.Target, req.Loop = "wa", "op-1", "digest"
				ctx, giveUp := context.WithCancel(r.ctx)
				defer giveUp()
				ended := make(chan error, 1)
				go func() {
					_, _, err := r.a.ChatDetailed(WithRequest(ctx, req), "make the digest", nil)
					ended <- err
				}()
				<-in
				if !stops {
					giveUp()
					if err := <-ended; err == nil || len(o.taken) != 0 || r.row("ask-1") != store.TurnFailed {
						t.Errorf("err %v, tasks %d, row %s", err, len(o.taken), r.row("ask-1"))
					}
					return
				}
				r.stopProcess()
				if err := <-ended; err != nil || len(o.taken) != 1 || req.TaskID() != "task-1" {
					t.Fatalf("err %v, tasks %d", err, len(o.taken))
				}
				if done := strings.Join(o.taken[0].Done, "\n"); strings.Contains(done, halfWay) != sends {
					t.Errorf("the task is told %q", done)
				}
			})
		}
	}
}

// Its model had finished and its answer was going out: it is over, not told
// of, not handed over and not run again.
func TestACutTurnThatHadAnsweredIsOver(t *testing.T) {
	in := make(chan struct{}, 1)
	r := newCutRig(t, func(context.Context, string) (string, []karmahelper.ToolCallRecord, error) {
		return "here it is", []karmahelper.ToolCallRecord{{Name: "slow.tool"}}, nil
	})
	r.a.SetCommsSend(func(_, _, text string) error {
		r.sendInTurn(text)
		in <- struct{}{}
		<-r.ctx.Done()
		return nil
	})
	o := &cutOwner{}
	r.a.SetTaskOwner(o)
	r.mustStart()
	r.say("op-1", "cut", "hello")
	<-in
	r.stopProcess()
	if r.row("cut") != store.TurnOK || len(o.taken)+len(r.notices()) != 0 {
		t.Errorf("row %s, tasks %d, notices %q", r.row("cut"), len(o.taken), r.notices())
	}
}

// A turn that does not end with its context, in the middle of a tool: the stop
// does not wait for good, and the next start does not run it again.
func TestATurnThatDoesNotEndIsClosedWhenItActed(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: closed at the Stop on the per-message path; with lanes the next start tells once (lanes.stillAtWork)
	release := make(chan struct{})
	defer close(release)
	in := make(chan struct{}, 1)
	var r *cutRig
	r = newCutRig(t, func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		token, done := karmahelper.OpenTurn(ctx, []tools.Tool{r.slow})
		defer done()
		if _, err := karmahelper.CallTurnTool(ctx, token, "slow.tool", nil); err != nil {
			t.Error(err)
		}
		in <- struct{}{}
		<-release
		return "", nil, ctx.Err()
	})
	r.mustStart()
	r.say("op-1", "cut", "send it to Asha")
	<-in
	began := time.Now()
	r.stopProcess()
	if took := time.Since(began); took > turnsEndWithin+3*time.Second {
		t.Errorf("the stop took %s", took)
	}
	if r.row("cut") != store.TurnFailed || len(r.notices()) != 1 {
		t.Errorf("row %s, notices %q", r.row("cut"), r.notices())
	}
}

// Cut by a restart inside the process, a turn runs again in its place, before
// what came behind it, and is answered once.
func TestACutTurnRunsAgainFirst(t *testing.T) {
	in := make(chan struct{}, 9)
	var mu sync.Mutex
	var order []string
	r := newCutRig(t, func(ctx context.Context, p string) (string, []karmahelper.ToolCallRecord, error) {
		mu.Lock()
		first := len(order) == 0
		order = append(order, p)
		mu.Unlock()
		if first {
			in <- struct{}{}
			<-ctx.Done()
			return "", nil, ctx.Err()
		}
		return "fine", nil, nil
	})
	r.mustStart()
	r.say("op-1", "cut", "the first one")
	<-in
	r.say("op-1", "behind", "the second one")
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	r.mustStart()
	r.until("both answered", func() bool { return r.row("cut") == store.TurnOK && r.row("behind") == store.TurnOK })
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 3 || !strings.Contains(order[1], "the first one") || !strings.Contains(order[2], "the second one") {
		t.Errorf("order: %q", order)
	}
	if told := r.told(); len(told) != 2 {
		t.Errorf("answers: %q", told)
	}
	if n := r.attempt("cut"); n != 2 {
		t.Errorf("attempt %d", n)
	}
}

// A message whose turn is cut every time is given up on, and told of once.
func TestACutTurnIsNotTriedForGood(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: given up on in its chat on the per-message path; with lanes after laneMaxStarts with one notice
	brain, in := untilCut()
	r := newCutRig(t, brain)
	r.mustStart()
	r.say("op-1", "cut", "hello")
	for range 3 {
		<-in
		if err := r.a.Stop(); err != nil {
			t.Fatal(err)
		}
		r.mustStart()
	}
	r.until("given up on", func() bool { return r.row("cut") == store.TurnFailed && len(r.told()) > 0 })
	time.Sleep(200 * time.Millisecond)
	if told := r.told(); len(told) != 1 || !strings.Contains(told[0], "safe to send it again") {
		t.Errorf("told %q", told)
	}
	if len(in) != 0 || r.attempt("cut") != 3 {
		t.Errorf("%d more turns, attempt %d", len(in), r.attempt("cut"))
	}
}

// The session finished the turn while it was being closed: that is the answer,
// and the message is not run again beside it.
func TestALateAnswerToACutTurnIsTheOnlyOne(t *testing.T) {
	in := make(chan struct{}, 9)
	r := newCutRig(t, func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		in <- struct{}{}
		<-ctx.Done()
		LateReplyFrom(ctx)(HarnessTurn{Available: true, Text: "the late answer"})
		return "", nil, ctx.Err()
	})
	r.mustStart()
	r.say("op-1", "cut", "hello")
	<-in
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	r.mustStart()
	time.Sleep(500 * time.Millisecond)
	if told := r.told(); r.row("cut") != store.TurnOK || len(told) != 1 || len(in) != 0 {
		t.Errorf("row %s, told %q, %d more turns", r.row("cut"), told, len(in))
	}
}

// A session that is stopped in a turn says so with an error of its own. That
// is no answer: the message is taken up again, and nobody is told anything
// before.
func TestTheErrorOfAStoppedSessionIsNoAnswer(t *testing.T) {
	in, first := make(chan struct{}, 9), true
	r := newCutRig(t, func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		if !first {
			return "fine", nil, nil
		}
		first = false
		in <- struct{}{}
		<-ctx.Done()
		LateReplyFrom(ctx)(HarnessTurn{Available: true, Text: "Working on", Failed: true})
		return "", nil, ctx.Err()
	})
	r.mustStart()
	r.say("op-1", "cut", "hello")
	<-in
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	if told, st := r.told(), r.row("cut"); st != store.TurnRunning || len(told) != 0 {
		t.Errorf("after the stop: row %s, told %q", st, told)
	}
	r.mustStart()
	r.until("answered", func() bool { return r.row("cut") == store.TurnOK })
	if told := r.told(); len(told) != 1 || !strings.Contains(told[0], "fine") {
		t.Errorf("told %q", told)
	}
}

// The same when the whole process stops: the row stays open for the next one.
func TestTheErrorOfAStoppedSessionLeavesTheTurnToTheNextProcess(t *testing.T) {
	in := make(chan struct{}, 9)
	r := newCutRig(t, func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		in <- struct{}{}
		<-ctx.Done()
		LateReplyFrom(ctx)(HarnessTurn{Available: true, Failed: true})
		return "", nil, ctx.Err()
	})
	r.mustStart()
	r.say("op-1", "cut", "hello")
	<-in
	r.stopProcess()
	if st, told := r.row("cut"), r.told(); st != store.TurnRunning || len(told) != 0 {
		t.Errorf("its row says %s, told %q", st, told)
	}
}

// The other way round: put back first, what the old session says late is not
// a second answer.
func TestALateAnswerAfterThePutBackIsNotSaid(t *testing.T) {
	in, late := make(chan struct{}, 9), make(chan func(HarnessTurn), 9)
	first := true
	r := newCutRig(t, func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		if !first {
			return "fine", nil, nil
		}
		first = false
		late <- LateReplyFrom(ctx)
		in <- struct{}{}
		<-ctx.Done()
		return "", nil, ctx.Err()
	})
	r.mustStart()
	r.say("op-1", "cut", "hello")
	<-in
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	(<-late)(HarnessTurn{Available: true, Text: "the late answer"})
	r.mustStart()
	r.until("answered", func() bool { return r.row("cut") == store.TurnOK })
	if told := r.told(); len(told) != 1 || !strings.Contains(told[0], "fine") {
		t.Errorf("told %q", told)
	}
}

// A chat goes on without a turn of the run before that never ends.
func TestAChatDoesNotWaitForGoodForTheRunBefore(t *testing.T) {
	stuck := make(chan struct{})
	defer close(stuck)
	in := make(chan struct{}, 1)
	ctx, end := context.WithCancel(context.Background())
	log := newStartRig(t, "openai", fine).a.log
	old := newMailboxes(ctx, log, nil)
	old.handler = func(letter) *letter { in <- struct{}{}; <-stuck; return nil }
	old.deliver(chatEvent("one", 0))
	<-in
	for i := range 3 {
		old.deliver(chatEvent("one", i+1))
	}
	end()
	ctx2, end2 := context.WithCancel(context.Background())
	defer end2()
	got := make(chan string, 9)
	m := newMailboxes(ctx2, log, nil)
	m.handler = func(w letter) *letter { got <- fmt.Sprint(w.evt.Payload["seq"]); return nil }
	m.turnWait = 300 * time.Millisecond
	began := time.Now()
	m.takeOver(old)
	for range 3 {
		select {
		case <-got:
		case <-time.After(5 * time.Second):
			t.Fatal("the chat still waits")
		}
	}
	if took := time.Since(began); took < 250*time.Millisecond || took > 2*time.Second {
		t.Errorf("went on after %s", took)
	}
}
