package agent

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// "A turn that has acted is never run again", looked at from every way a turn
// can act. The tests named WhatHolds pass; the others show what does not hold.

// billTool sends an invoice, and notes what the journal said as it began.
type billTool struct {
	st    *store.Store
	event string
	runs  atomic.Int32
	acted atomic.Value
}

func (b *billTool) Manifest() tools.ToolManifest { return tools.ToolManifest{Name: "billing.send"} }
func (b *billTool) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	b.runs.Add(1)
	if b.st != nil {
		what, _, err := b.st.TurnMayHaveActed(store.AgentTurn{EventID: b.event}, false)
		b.acted.Store(fmt.Sprintf("%s%v", what, map[bool]any{true: "", false: err}[err == nil]))
	}
	return tools.SuccessResult("sent"), nil
}

func (b *billTool) marked() string { s, _ := b.acted.Load().(string); return s }

// callAs calls a tool as a model under ctx does: past the guard of ctx.
func callAs(ctx context.Context, tl tools.Tool) []karmahelper.ToolCallRecord {
	token, done := karmahelper.OpenTurn(ctx, []tools.Tool{tl})
	defer done()
	res, err := karmahelper.CallTurnTool(ctx, token, tl.Manifest().Name, map[string]any{})
	return []karmahelper.ToolCallRecord{{Name: tl.Manifest().Name, Result: res, Error: err}}
}

type callsBrain struct {
	fakeBrain
	f func(ctx context.Context, p string) (string, []karmahelper.ToolCallRecord, error)
}

func (b *callsBrain) ProcessMessageWithheld(ctx context.Context, p string, _ []tools.Tool, _ map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	return b.f(ctx, p)
}

func (r *r10Rig) start() {
	r.t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	r.t.Cleanup(stop)
	if err := r.a.Start(ctx); err != nil {
		r.t.Fatal(err)
	}
}

func (r *r10Rig) stoppedNotes() (bodies []string) {
	r.t.Helper()
	ns, err := r.st.ListNotifications(100)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, n := range ns {
		if strings.Contains(n.Title, "Stopped in the middle") {
			bodies = append(bodies, n.Body)
		}
	}
	return bodies
}

// The first call of a turn is marked before its tool runs.
func TestWhatHoldsAToolOfTheFirstCallIsMarked(t *testing.T) {
	r := newR10(t, "openai", nil)
	t.Setenv("KARMAX_COALESCE", "1ns") // after newR10, which sets it off: the rule is the lanes' (actsOnce)
	bill := &billTool{st: r.st, event: "e"}
	r.a.SetHarnessBrain(&callsBrain{f: func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		return "The invoice went out at four.", callAs(ctx, bill), nil
	}})
	r.start()
	if err := r.say("op-1", "e", "send the invoice"); err != nil {
		t.Fatal(err)
	}
	if !r10Wait(10*time.Second, func() bool { return r.row("e") == store.TurnOK }) || bill.marked() != "billing.send" {
		t.Errorf("as the tool ran the journal said %q", bill.marked())
	}
}

// The model says "on it" and does nothing; it is asked once more, and then it
// acts. A crash there finds a row that says nothing was begun.
func TestAToolOfTheSecondAskingIsMarked(t *testing.T) {
	r := newR10(t, "openai", nil)
	t.Setenv("KARMAX_COALESCE", "1ns") // after newR10, which sets it off: the rule is the lanes' (actsOnce)
	bill := &billTool{st: r.st, event: "e"}
	r.a.SetHarnessBrain(&callsBrain{f: func(ctx context.Context, p string) (string, []karmahelper.ToolCallRecord, error) {
		if !strings.Contains(p, "you called NO tool") {
			return "on it", nil, nil
		}
		return "The invoice went out at four.", callAs(ctx, bill), nil
	}})
	r.start()
	if err := r.say("op-1", "e", "send the invoice"); err != nil {
		t.Fatal(err)
	}
	if !r10Wait(10*time.Second, func() bool { return r.row("e") == store.TurnOK }) || bill.runs.Load() != 1 {
		t.Fatalf("the rig: row %q, %d runs", r.row("e"), bill.runs.Load())
	}
	if bill.marked() != "billing.send" {
		t.Errorf("the invoice tool ran while the journal said the turn had begun %q: a crash here sends it twice", bill.marked())
	}
}

// Most tools are only named to the model, which loads them (tools.load) and is
// then called again with them.
func TestAToolTheTurnLoadedIsMarked(t *testing.T) {
	r := newR10(t, karmahelper.ProviderClaudeCode, nil)
	t.Setenv("KARMAX_COALESCE", "1ns") // after newR10, which sets it off: the rule is the lanes' (actsOnce)
	bill := &billTool{st: r.st, event: "e"}
	karmahelper.SetClaudeCodeRunner(func(ctx context.Context, turn karmahelper.ClaudeCodeTurn) (string, error) {
		_, rest, ok := strings.Cut(turn.Prompt, "--turn ")
		if !ok || !strings.Contains(turn.Prompt, "The tools you requested are now available") {
			return "NONE", nil
		}
		if _, err := karmahelper.CallTurnTool(ctx, strings.Fields(rest)[0], "billing.send", map[string]any{}); err != nil {
			return "", err
		}
		return "The invoice went out at four.", nil
	})
	t.Cleanup(func() { karmahelper.SetClaudeCodeRunner(nil) })
	r.a.SetHarnessBrain(&callsBrain{f: func(context.Context, string) (string, []karmahelper.ToolCallRecord, error) {
		return "", []karmahelper.ToolCallRecord{{Name: "tools.load", Input: map[string]any{"names": []any{"billing.send"}}}}, nil
	}})
	r.start()
	r.a.mu.Lock()
	r.a.allTools = append(r.a.allTools, bill)
	r.a.mu.Unlock()
	if err := r.say("op-1", "e", "send the invoice"); err != nil {
		t.Fatal(err)
	}
	if !r10Wait(10*time.Second, func() bool { return bill.runs.Load() > 0 && r.row("e") == store.TurnOK }) {
		t.Fatalf("the rig: row %q, %d runs", r.row("e"), bill.runs.Load())
	}
	if bill.marked() != "billing.send" {
		t.Errorf("the invoice tool ran while the journal said the turn had begun %q: a crash here sends it twice", bill.marked())
	}
}

// blockedSender is the harness session: it runs a shell command and is cut.
type blockedSender struct{ entered chan struct{} }

func (s *blockedSender) Send(ctx context.Context, _, _, _ string) (HarnessTurn, error) {
	s.entered <- struct{}{}
	<-ctx.Done()
	return HarnessTurn{ToolCalls: shellCalls(2)}, ctx.Err()
}

// A stop cuts a turn of the harness session after two shell commands. The
// failure carries them; the row must not stay one the next process runs again.
func TestShellCommandsOfASessionCutByAStopCountAsActing(t *testing.T) {
	r := newR10(t, "openai", nil)
	t.Setenv("KARMAX_COALESCE", "1ns") // after newR10, which sets it off: the rule is the lanes' (actsOnce)
	s := &blockedSender{entered: make(chan struct{}, 4)}
	r.a.SetHarnessBrain(withFallback(s))
	r.start()
	if err := r.say("op-1", "deploy", "deploy the site"); err != nil {
		t.Fatal(err)
	}
	<-s.entered
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	r.start()
	if !r10Wait(5*time.Second, func() bool { return len(r.stoppedNotes()) > 0 }) {
		t.Error("the next start says nothing of the cut deploy")
	}
	select {
	case <-s.entered:
		t.Error("two shell commands ran, known to the failed turn, and the next start runs \"deploy the site\" again")
	case <-time.After(500 * time.Millisecond):
	}
}

// toolSender is the harness session calling a KARMAX tool from its shell
// (karmax tool call), which reaches the agent as ExecuteTool.
type toolSender struct{ call func(context.Context) }

func (s *toolSender) Send(ctx context.Context, _, _, _ string) (HarnessTurn, error) {
	s.call(ctx)
	return HarnessTurn{Available: true, Text: "It went out at four."}, nil
}

func TestAToolTheHarnessSessionCallsIsMarked(t *testing.T) {
	r := newR10(t, "openai", nil)
	t.Setenv("KARMAX_COALESCE", "1ns") // after newR10, which sets it off: the rule is the lanes' (actsOnce)
	bill := &billTool{st: r.st, event: "e"}
	r.a.SetHarnessBrain(withFallback(&toolSender{call: func(ctx context.Context) {
		if _, err := r.a.ExecuteTool(FromSession(context.Background(), ctx), "billing.send", map[string]any{}); err != nil {
			t.Error(err)
		}
	}}))
	r.start()
	r.a.mu.Lock()
	r.a.allTools = append(r.a.allTools, bill)
	r.a.mu.Unlock()
	if err := r.say("op-1", "e", "send the invoice"); err != nil {
		t.Fatal(err)
	}
	if !r10Wait(10*time.Second, func() bool { return r.row("e") == store.TurnOK }) || bill.runs.Load() != 1 {
		t.Fatalf("the rig: row %q, %d runs", r.row("e"), bill.runs.Load())
	}
	if bill.marked() != "billing.send" {
		t.Errorf("the session's invoice tool ran while the journal said the turn had begun %q: a crash here sends it twice", bill.marked())
	}
}

// One stop cuts the turns of two chats. The operator must hear of both. With
// lanes one turn holds the session at a time: the one that began to act is
// told of, the one that waited is taken up again; neither is silent.
func TestEachTurnCutByOneStopIsToldOf(t *testing.T) {
	r := newR10(t, "openai", nil)
	t.Setenv("KARMAX_COALESCE", "1ns") // after newR10, which sets it off: the rule is the lanes' (actsOnce)
	entered := make(chan string, 4)
	var restarted atomic.Bool
	bill := &billTool{}
	r.a.SetHarnessBrain(&callsBrain{f: func(ctx context.Context, p string) (string, []karmahelper.ToolCallRecord, error) {
		if restarted.Load() {
			entered <- p
			return "Done.", nil, nil
		}
		calls := callAs(ctx, bill)
		entered <- p
		<-ctx.Done()
		return "", calls, ctx.Err()
	}})
	r.start()
	for chat, id := range map[string]string{"op-1": "north", "op-2": "south"} {
		if err := r.say(chat, id, "send the invoice to "+id); err != nil {
			t.Fatal(err)
		}
	}
	first := <-entered
	if err := r.a.Stop(); err != nil {
		t.Fatal(err)
	}
	restarted.Store(true)
	r.start()
	r10Wait(5*time.Second, func() bool { return len(r.stoppedNotes()) > 0 })
	var again []string
	for done := false; !done; {
		select {
		case p := <-entered:
			again = append(again, p)
		case <-time.After(time.Second):
			done = true
		}
	}
	notes := r.stoppedNotes()
	told, ran := strings.Join(notes, "\n"), strings.Join(again, "\n")
	for _, id := range []string{"north", "south"} {
		began := strings.Contains(first, "invoice to "+id)
		switch {
		case began && strings.Contains(ran, "invoice to "+id):
			t.Errorf("the turn about %q began to act and is run again", id)
		case began && !strings.Contains(told, id):
			t.Errorf("the turn about %q began to act, is closed for ever and the operator is never told; told:\n%s", id, told)
		case !began && !strings.Contains(ran, "invoice to "+id) && !strings.Contains(told, id):
			t.Errorf("the turn about %q waited, and is neither taken up nor told of", id)
		}
	}
	if len(notes) > 1 {
		t.Errorf("one restart, %d messages: %q", len(notes), notes)
	}
}

// With the switch on: a lane's turn sent the invoice and the process died.
func TestALaneTurnThatBeganToActIsNotRunAgainAfterACrash(t *testing.T) {
	r, proc := mortalAgent(t, "0s")
	m := proc()
	bill := &billTool{}
	r.a.SetHarnessBrain(&callsBrain{f: func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		callAs(ctx, bill)
		m.dead.Store(true)
		m.park()
		return "", nil, nil
	}})
	r.send(says(operatorChat, "send the invoice"))
	eventually(t, "it died", m.dead.Load)
	if bill.runs.Load() != 1 {
		t.Fatalf("the rig: %d runs", bill.runs.Load())
	}
	r.reboot()
	r.waitIdle()
	if got := r.session.turns(); len(got) != 0 {
		t.Errorf("the invoice went out, and the next process runs \"send the invoice\" again; is it told of billing.send: %v",
			strings.Contains(got[0], "billing.send"))
	}
}

// The screener goes down, comes back and goes down again within four hours.
func TestASecondOutageOfTheScreenerIsToldToo(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "3")
	t.Setenv("KARMAX_COALESCE_SCREEN_DOWN", "10m")
	var down atomic.Bool
	hold := make(chan struct{})
	gate := atomic.Pointer[chan struct{}]{}
	gate.Store(&hold)
	down.Store(true)
	r := laneAgent(t, "0s", func(a *Agent) {
		a.SetScreener(func(ctx context.Context, e bus.Event) (bus.Event, bool) {
			if down.Load() {
				select {
				case <-*gate.Load():
				case <-ctx.Done():
				}
			}
			return e, true
		})
	})
	for outage := 1; outage <= 2; outage++ {
		for i := 0; i < 8; i++ {
			r.sendQuickly(posted("ops room", fmt.Sprintf("outage %d news %d.", outage, i)))
		}
		r.clock.advance(time.Hour)
		if n := r.notesTitled("News waits unscreened"); n != outage {
			t.Errorf("outage %d: told %d times in all that news waits unscreened", outage, n)
		}
		down.Store(false)
		close(*gate.Load())
		eventually(t, "all taken back", func() bool { return r.parked() == 0 })
		r.waitIdle()
		if n := r.notesTitled("News is screened again"); n != outage {
			t.Errorf("outage %d: told %d times in all that news is screened again", outage, n)
		}
		next := make(chan struct{})
		gate.Store(&next)
		down.Store(true)
	}
}

// A screener that answers "I could not judge" for hours, with much news in many
// rooms: nothing is lost or read twice, and the operator and a person are
// answered all the while.
func TestWhatHoldsHoursOfAScreenerThatFailsWithMuchNews(t *testing.T) {
	t.Setenv("KARMAX_COALESCE_MAX_LANE", "4")
	t.Setenv("KARMAX_COALESCE_MAX", "30")
	var down atomic.Bool
	down.Store(true)
	r := laneAgent(t, "0s", func(a *Agent) {
		a.SetScreener(func(_ context.Context, e bus.Event) (bus.Event, bool) {
			if down.Load() {
				e.Meta = map[string]string{bus.MetaReflexOpen: "timeout"}
			}
			return e, true
		})
	})
	release := r.session.hold()
	const rooms, each = 12, 12
	for i := 0; i < each; i++ {
		for room := 0; room < rooms; room++ {
			r.sendQuickly(posted(fmt.Sprintf("room %d", room), fmt.Sprintf("item-%d-%d.", room, i)))
		}
	}
	if r.parked() == 0 {
		t.Fatal("the rig: nothing was parked")
	}
	release()
	for h := 0; h < 6; h++ {
		n := len(r.session.turns())
		r.send(says(operatorChat, fmt.Sprintf("operator hour %d", h)))
		r.waitTurns(n + 1)
		eventually(t, "the operator is answered", func() bool {
			return strings.Contains(strings.Join(r.session.turns(), "\n"), fmt.Sprintf("operator hour %d", h))
		})
		r.clock.advance(time.Hour)
	}
	down.Store(false)
	r.sendQuickly(posted("room 0", "the last one"))
	eventually(t, "all taken back", func() bool { r.clock.advance(time.Minute); return r.parked() == 0 })
	r.waitIdle()
	all := strings.Join(r.session.turns(), "\n")
	// Shown to an earlier turn as what came after is not a reading.
	var read strings.Builder
	folded := 0
	for _, p := range r.session.turns() {
		if _, task, ok := strings.Cut(p, "## Current Task"); ok {
			read.WriteString(task)
		}
		for _, line := range strings.Split(p, "\n") {
			var n int
			if strings.Contains(line, "older item(s) from") {
				if _, err := fmt.Sscanf(line, "%d older", &n); err == nil {
					folded += n
				}
			}
		}
	}
	all = read.String()
	twice, once := 0, 0
	for room := 0; room < rooms; room++ {
		for i := 0; i < each; i++ {
			if strings.Count(all, fmt.Sprintf("item-%d-%d.", room, i)) > 1 {
				twice++
			}
			if strings.Contains(all, fmt.Sprintf("item-%d-%d.", room, i)) {
				once++
			}
		}
	}
	t.Logf("%d items read, %d counted in a line", once, folded)
	if once+folded != rooms*each {
		t.Errorf("%d items came; %d were read and %d counted", rooms*each, once, folded)
	}
	if twice > 0 {
		t.Errorf("%d items were read more than once", twice)
	}
}

// Two people write in one group while a turn there is cut off: each has their
// own turn, and neither is shown as the other's.
func TestWhatHoldsTwoPeopleOfOneLaneDoNotShareATurn(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	release := r.busyWith()
	for i, who := range []string{"dana", "lee", "dana"} {
		e := says(operatorChat, fmt.Sprintf("words %d of %s", i, who))
		e.Payload["sender_id"], e.Payload["sender_name"] = who, who
		r.send(e)
	}
	r.waitScreened(3)
	release()
	r.waitIdle()
	for _, p := range r.session.turns() {
		if strings.Contains(p, "of dana") && strings.Contains(p, "of lee") {
			t.Errorf("one turn has the words of both:\n%s", p)
		}
	}
}

// offStillMissing is what the tests above show with the switch on and the off
// path still lacks with the stop hotfix (stop-hotfix-2, via next12) in, which
// settles a turn a Stop cuts but not one a crash cuts. Off is main's
// restart path (actsOnce); whether any of these goes into it is for
// stop-hotfix's owner to judge.
//   - A crash (not a Stop) after a tool that acts: the row is 'running' and
//     the next process runs the turn again (first call, second asking, a tool
//     loaded by tools.load, a harness session's ExecuteTool).
//   - A crash after a harness session's shell commands: run again.
//   - Several turns cut by one crash: each taken up again, none told of.
//   - A Stop that cuts an API-session turn after it sent a message, when the
//     turn's own records show no tool call: the row stays 'running' and the
//     next process runs it again (TestATurnThatActedAndIsCutByTheStopIsNotRunAgain).
var offStillMissing = []string{
	"crash after a tool that acts",
	"crash after a session's shell commands",
	"several turns cut by one crash are told of",
	"a Stop after a send its records do not show",
}

// With the switch off nothing is written down while a turn runs: the restart
// path is main's.
func TestWithTheSwitchOffNothingIsMarked(t *testing.T) {
	_ = offStillMissing
	r := newR10(t, "openai", nil)
	bill := &billTool{st: r.st, event: "e"}
	r.a.SetHarnessBrain(&callsBrain{f: func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		return "The invoice went out at four.", callAs(ctx, bill), nil
	}})
	r.start()
	if err := r.say("op-1", "e", "send the invoice"); err != nil {
		t.Fatal(err)
	}
	if !r10Wait(10*time.Second, func() bool { return r.row("e") == store.TurnOK }) || bill.runs.Load() != 1 {
		t.Fatalf("the rig: row %q, %d runs", r.row("e"), bill.runs.Load())
	}
	if m := bill.marked(); m != "" {
		t.Errorf("off, the journal says the turn had begun %q", m)
	}
}

// With lanes on, a session that has not returned when the process ends may
// have done anything: the next start tells of its turn once and does not run
// it again (lanes.stillAtWork).
func TestALaneTurnStillAtWorkAtTheEndIsNotRunAgain(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "1ns")
	in, end := make(chan struct{}, 9), make(chan struct{})
	r := newCutRig(t, func(ctx context.Context, _ string) (string, []karmahelper.ToolCallRecord, error) {
		in <- struct{}{}
		<-ctx.Done()
		<-end
		return "", []karmahelper.ToolCallRecord{{Name: "Bash"}}, ctx.Err()
	})
	r.mustStart()
	r.say("op-1", "acted", "send the letter")
	<-in
	r.end()
	_ = r.reg.StopAll()
	r.mustStart()
	// The next start takes up nothing until the old session returns.
	close(end)
	eventually(t, "told", func() bool { return len(r.notices()) > 0 })
	time.Sleep(500 * time.Millisecond)
	if len(in) != 0 {
		t.Error("the next start ran again a turn whose session was still at work")
	}
	if n := r.notices(); len(n) != 1 || !strings.Contains(n[0], "Stopped in the middle") {
		t.Errorf("notices %q", n)
	}
}
