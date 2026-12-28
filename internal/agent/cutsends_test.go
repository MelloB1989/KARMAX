package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

func (r *r10Rig) wentOut(id, chat, text string, at time.Time) {
	r.t.Helper()
	if err := r.st.SaveChannelMessage(store.StoredChannelMessage{ID: id, ChannelID: chat, ChannelType: "whatsapp",
		Direction: "outbound", Content: text, CreatedAt: at}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *r10Rig) inLedger(key string, s comms.SendRecord) {
	r.t.Helper()
	raw, _ := json.Marshal(s)
	if err := r.st.KVSet("comms.sends", key, string(raw), time.Hour); err != nil {
		r.t.Fatal(err)
	}
}

// cutWork is a turn that a stop cut while its model was at work.
func (r *r10Rig) cutWork(e bus.Event) *turnWork {
	run, stop := context.WithCancel(context.Background())
	stop()
	w := &turnWork{run: run, evt: e, started: time.Now(), older: map[string]bool{}}
	r.t.Cleanup(r.a.atWork(w))
	w.modelAsked()
	return w
}

func saysFine(string) (string, error) { return "fine", nil }

// Whose a send is goes by the ledger where that has it, and by who was at work
// where it has not. Only what is shown to be the turn's own is told of as done;
// what may be is named as in doubt.
func TestWhoseASendIsWhenAStopCutsATurn(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		turn    string // the ledger's; "-" is not in the ledger
		repeat  string
		at      time.Time
		beside  bool
		counts  bool
		done    bool
		inDoubt bool
	}{
		"its own":                           {turn: "mine", at: now, beside: true, counts: true, done: true},
		"another turn's":                    {turn: "other", at: now},
		"another turn's, beside it":         {turn: "other", at: now, beside: true},
		"a shell's":                         {turn: "", at: now, counts: true, inDoubt: true},
		"a shell's, beside another":         {turn: "", at: now, beside: true, inDoubt: true},
		"said again, beside another":        {turn: "other", repeat: "asked for", at: now, beside: true, inDoubt: true},
		"its own said again, beside one":    {turn: "mine", repeat: "asked for", at: now, beside: true, counts: true, inDoubt: true},
		"said again":                        {turn: "other", repeat: "asked for", at: now, counts: true, inDoubt: true},
		"the same words long ago":           {turn: "other", at: now.Add(-time.Hour), counts: true, done: true},
		"on no record, alone":               {turn: "-", counts: true, done: true},
		"on no record, with another beside": {turn: "-", beside: true, inDoubt: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newR10(t, "openai", saysFine)
			if c.beside {
				other := &turnWork{run: context.Background(), evt: says("op-2", "two"), started: time.Now()}
				t.Cleanup(r.a.atWork(other))
				other.modelAsked()
			}
			e := says("op-1", "one")
			e.ID = "mine"
			w := r.cutWork(e)
			r.wentOut("o", "client-1", "the invoice", time.Now())
			if c.turn != "-" {
				r.inLedger("k", comms.SendRecord{Target: "client-1", Text: "the invoice", Turn: c.turn, Repeat: c.repeat, State: comms.SendSent, At: c.at})
			}
			if got := r.a.cutAfterActing(w, nil, errors.New("cut")); got != c.counts {
				t.Errorf("it counts as having acted: %v, want %v", got, c.counts)
			}
			r.a.tellCut(w, nil, true)
			told := strings.Join(r.told, "\n")
			if told == "" {
				t.Fatal("nobody is told of the cut turn")
			}
			if got := strings.Contains(told, "Already done"); got != c.done {
				t.Errorf("told of as done: %v, want %v: %q", got, c.done, told)
			}
			if got := strings.Contains(told, "can't tell whether it was part"); got != c.inDoubt || strings.Contains(told, "the invoice") != (c.done || c.inDoubt) {
				t.Errorf("named as in doubt: %v, want %v: %q", got, c.inDoubt, told)
			}
			if strings.Contains(told, "safe to send") {
				t.Errorf("it is called safe to send again: %q", told)
			}
		})
	}
}

// A turn that had ended before the send, or whose model was asked after it, did
// not make it.
func TestATurnThatWasNotAtWorkMadeNoSend(t *testing.T) {
	for name, asked := range map[string]bool{"ended before": true, "not asked yet": false} {
		t.Run(name, func(t *testing.T) {
			r := newR10(t, "openai", saysFine)
			other := &turnWork{run: context.Background(), evt: says("op-2", "two"), started: time.Now()}
			over := r.a.atWork(other)
			w := r.cutWork(says("op-1", "one"))
			if asked {
				other.modelAsked()
			}
			over()
			r.wentOut("o", "client-1", "the invoice", time.Now().Add(2*time.Second))
			if !r.a.cutAfterActing(w, nil, errors.New("cut")) {
				t.Error("nothing else was at work, and the turn that sent it would be run again")
			}
		})
	}
}

// The ledger cannot be read: the send may be the turn's, and is told of so.
func TestAnUnreadableLedgerOfSendsLeavesItInDoubt(t *testing.T) {
	r := newR10(t, "openai", saysFine)
	w := r.cutWork(says("op-1", "one"))
	r.wentOut("o", "client-1", "the invoice", time.Now())
	if _, err := r.st.DB().Exec(`ALTER TABLE kv_memory RENAME TO kv_gone`); err != nil {
		t.Fatal(err)
	}
	if !r.a.cutAfterActing(w, nil, errors.New("cut")) {
		t.Error("nobody can say whose it is, and the turn would be run again")
	}
	r.a.tellCut(w, nil, true)
	if told := strings.Join(r.told, "\n"); strings.Contains(told, "Already done") || !strings.Contains(told, "can't tell whether it was part") {
		t.Errorf("told %q", told)
	}
}

// What went out between a turn's start and its model being asked is not its own,
// nor does the notice of it say so.
func TestASendBeforeTheModelWasAskedIsNotTheTurns(t *testing.T) {
	r := newR10(t, "openai", saysFine)
	w := r.cutWork(says("op-1", "one"))
	w.started = w.started.Add(-5 * time.Second)
	r.wentOut("o", "client-1", "the invoice", w.started.Add(2*time.Second))
	if r.a.cutAfterActing(w, nil, errors.New("cut")) {
		t.Error("it counts as the turn's")
	}
	r.a.tellCut(w, nil, true)
	if told := strings.Join(r.told, "\n"); told == "" || strings.Contains(told, "the invoice") {
		t.Errorf("told %q", told)
	}
}

// Both looks at what was on record stand, in the notice as in the decision.
func TestTheNoticeKeepsWhatWasOnRecordAtTheStart(t *testing.T) {
	r := newR10(t, "openai", saysFine)
	w := r.cutWork(says("op-1", "one"))
	r.wentOut("o", "client-1", "the invoice", time.Now())
	// Looked for from the turn's start, as a turn does: the clock may be in the
	// next second by now, and a look from there would not see it.
	w.sentBefore(r.a.sentInSecond(w.started))
	w.sentBefore(map[string]bool{})
	r.a.tellCut(w, nil, true)
	if told := strings.Join(r.told, "\n"); told == "" || strings.Contains(told, "the invoice") {
		t.Errorf("told %q", told)
	}
}

// A task that goes on with a cut turn is told of a send to another of the
// operator's chats, which is why the turn is not run again, and of one that may
// be another turn's in words that say so.
func TestATaskIsToldWhatACutTurnMayHaveSent(t *testing.T) {
	r := newR10(t, "openai", saysFine)
	o := &cutOwner{}
	r.a.SetTaskOwner(o)
	e := says("op-1", "remind me in the other chat")
	e.ID = "mine"
	w := r.cutWork(e)
	req := r.a.messageRequest(e)
	req.older, req.work = map[string]bool{}, w
	r.wentOut("a", "op-2", "The roof is due today.", time.Now())
	r.wentOut("b", "client-1", "the invoice", time.Now())
	r.wentOut("c", "client-2", "the plan", time.Now())
	r.inLedger("b", comms.SendRecord{Target: "client-1", Text: "the invoice", At: time.Now()})
	r.inLedger("c", comms.SendRecord{Target: "client-2", Text: "the plan", Turn: "other", At: time.Now()})
	if _, ok := r.a.goOnAsTask(context.Background(), req, "", nil, errTurnCut); !ok {
		t.Fatal("no task took it")
	}
	got := o.taken
	if len(got) != 1 {
		t.Fatalf("%d hand-offs", len(got))
	}
	var roof, invoice string
	for _, d := range got[0].Done {
		if strings.Contains(d, "The roof is due") {
			roof = d
		}
		if strings.Contains(d, "the invoice") {
			invoice = d
		}
		if strings.Contains(d, "the plan") {
			t.Errorf("it is told of another turn's send: %q", d)
		}
	}
	if roof == "" || strings.Contains(roof, "perhaps") {
		t.Errorf("the reminder is told of as %q", roof)
	}
	if !strings.HasPrefix(invoice, "perhaps this") {
		t.Errorf("the shell's send is told of as %q", invoice)
	}
}

// calledBrain answers at once, having called what it is given.
type calledBrain struct {
	fakeBrain
	calls []karmahelper.ToolCallRecord
}

func (b *calledBrain) ProcessMessageWithheld(context.Context, string, []tools.Tool, map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	return "Noted.", b.calls, nil
}

// While the record of sends cannot be read, the report of a turn that ran no
// tool says nothing of it: it sent nothing. One that ran a tool says so.
func TestATurnThatRanNoToolDoesNotReportUnreadSends(t *testing.T) {
	for _, lanes := range []string{"", "0s"} {
		for _, ran := range []bool{false, true} {
			t.Run(fmt.Sprintf("lanes %q, ran a tool %v", lanes, ran), func(t *testing.T) {
				b := &calledBrain{}
				if ran {
					b.calls = []karmahelper.ToolCallRecord{{Name: "Bash", Input: map[string]any{"command": "true"}}}
				}
				var mu sync.Mutex
				var got []string
				r := laneAgent(t, lanes, func(a *Agent) {
					a.SetPolicy(policy.Default())
					a.SetOperatorReport(func(text string) error { mu.Lock(); defer mu.Unlock(); got = append(got, text); return nil })
				})
				r.a.SetHarnessBrain(b)
				r.spoil("another-chat", "outbound")
				e := accountEvent(false)
				r.send(e)
				eventually(t, "the turn is closed", func() bool { return r.statuses([]bus.Event{e})[store.TurnOK] == 1 })
				mu.Lock()
				defer mu.Unlock()
				if said := strings.Contains(strings.Join(got, "\n"), sentUnreadLine); said != ran {
					t.Errorf("it says that the sends could not be read: %v, want %v: %q", said, ran, got)
				}
			})
		}
	}
}

// The same for the one report of a turn over several events.
func TestAnIdleTurnOverSeveralEventsDoesNotReportUnreadSends(t *testing.T) {
	a := policyAgent(t, policy.Default())
	r := &laneRig{t: t, st: a.store}
	var got []string
	a.SetOperatorReport(func(text string) error { got = append(got, text); return nil })
	r.spoil("another-chat", "outbound")
	in := turnInput{events: []bus.Event{accountEvent(false), accountEvent(false)}, idle: true}
	a.deliverReport(in, in.events[0], time.Now(), "Noted.")
	if len(got) != 0 {
		t.Errorf("it ran no tool, and reports %q", got)
	}
}

// The same goes for what went to the question's own chat, in the decision, in the
// notice and when the process gives up waiting for the turn.
func TestWhoseASendToTheQuestionsOwnChatIs(t *testing.T) {
	for name, c := range map[string]struct {
		turn   string // the ledger's; "-" is not in the ledger
		beside bool
		counts bool
	}{
		"its own":                           {turn: "mine", beside: true, counts: true},
		"another turn's":                    {turn: "other"},
		"a shell's":                         {turn: "", counts: true},
		"a shell's, beside another":         {turn: "", beside: true},
		"on no record, alone":               {turn: "-", counts: true},
		"on no record, with another beside": {turn: "-", beside: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newR10(t, "openai", saysFine)
			if c.beside {
				other := &turnWork{run: context.Background(), evt: accountEvent(false), started: time.Now()}
				t.Cleanup(r.a.atWork(other))
				other.modelAsked()
			}
			e := says("op-1", "one")
			e.ID = "mine"
			w := r.cutWork(e)
			r.wentOut("o", "op-1", "Dana wants a review.", time.Now())
			if c.turn != "-" {
				r.inLedger("k", comms.SendRecord{Target: "op-1", Text: "Dana wants a review.", Turn: c.turn, State: comms.SendSent, At: time.Now()})
			}
			if got := r.a.mayHaveSpoken(w); got != c.counts {
				t.Errorf("it counts as having spoken: %v, want %v", got, c.counts)
			}
			if got := r.a.spokeInChat(w); got != c.counts {
				t.Errorf("it counts as its answer: %v, want %v", got, c.counts)
			}
			r.a.tellCut(w, nil, true)
			if told := len(r.told) > 0; told == c.counts {
				t.Errorf("told in the chat: %v, though its own send is there: %v", told, c.counts)
			}
		})
	}
}

// Who else was at work: only while it could send, only in this store, and for a
// task by its round, or by its row while that waits for no later time.
func TestWhoElseWasAtWorkWhenASendCame(t *testing.T) {
	later, now := time.Now().Add(time.Hour), time.Now()
	task := func(status string, next *time.Time) func(*r10Rig) {
		return func(r *r10Rig) {
			if _, err := r.st.CreateTask(store.Task{AgentID: "a", Goal: "send it", Status: status, NextActionAt: next}); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		before func(*r10Rig)
		counts bool
	}{
		"nobody": {func(*r10Rig) {}, true},
		"a round": {func(r *r10Rig) {
			began, ended := TaskRoundAtWork(r.st)
			began()
			r.t.Cleanup(ended)
		}, false},
		"a round not given to its session": {func(r *r10Rig) {
			_, ended := TaskRoundAtWork(r.st)
			r.t.Cleanup(ended)
		}, true},
		"a round of another store": {func(r *r10Rig) {
			began, ended := TaskRoundAtWork(newR10(r.t, "openai", saysFine).st)
			began()
			r.t.Cleanup(ended)
		}, true},
		"a round that ended": {func(r *r10Rig) {
			began, ended := TaskRoundAtWork(r.st)
			began()
			ended()
		}, true},
		"a task in hand":              {task(store.TaskWorking, nil), false},
		"a task that is due":          {task(store.TaskWorking, &now), false},
		"a task between two rounds":   {task(store.TaskWorking, &later), true},
		"a task that waits its first": {task(store.TaskOpen, nil), true},
	} {
		for _, ledger := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, ledger %v", name, ledger), func(t *testing.T) {
				r := newR10(t, "openai", saysFine)
				c.before(r)
				w := r.cutWork(says("op-1", "one"))
				at := time.Now().Add(2 * time.Second)
				r.wentOut("o", "client-1", "the invoice", at)
				if ledger {
					r.inLedger("k", comms.SendRecord{Target: "client-1", Text: "the invoice", State: comms.SendSent, At: at})
				}
				if got := r.a.cutAfterActing(w, nil, errors.New("cut")); got != c.counts {
					t.Errorf("it counts as the turn's: %v, want %v", got, c.counts)
				}
				r.a.tellCut(w, nil, true)
				if told := strings.Join(r.told, "\n"); !strings.Contains(told, "the invoice") || !c.counts && strings.Contains(told, "Already done") {
					t.Errorf("told %q", told)
				}
			})
		}
	}
}

// A round that begins while the turn is at work is beside it too, and leaves
// nothing behind when it is over.
func TestARoundThatBeginsDuringATurnIsBesideIt(t *testing.T) {
	r := newR10(t, "openai", saysFine)
	w := r.cutWork(says("op-1", "one"))
	began, ended := TaskRoundAtWork(r.st)
	began()
	r.wentOut("o", "client-1", "the invoice", time.Now())
	ended()
	ended()
	if r.a.cutAfterActing(w, nil, errors.New("cut")) {
		t.Error("the round may have sent it, and the question is given up")
	}
	workHere.mu.Lock()
	defer workHere.mu.Unlock()
	for _, at := range workHere.at {
		if at.st == r.st && at.turn == nil {
			t.Error("the round is still listed")
		}
	}
}

// A session of nobody's turn is beside the turns while it lasts. One that a turn
// asks is part of that turn.
func TestASessionIsAtWorkBesideTheTurns(t *testing.T) {
	for name, c := range map[string]struct {
		ctx    context.Context
		over   bool
		counts bool
	}{
		"a loop's":         {ctx: context.Background()},
		"one that is over": {ctx: context.Background(), over: true, counts: true},
		"a turn's own":     {ctx: comms.WithTurn(context.Background(), "mine"), counts: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newR10(t, "openai", saysFine)
			ended := SessionAtWork(c.ctx, r.st)
			t.Cleanup(ended)
			if c.over {
				ended()
			}
			w := r.cutWork(says("op-1", "one"))
			r.wentOut("o", "client-1", "the invoice", time.Now().Add(2*time.Second))
			if got := r.a.cutAfterActing(w, nil, errors.New("cut")); got != c.counts {
				t.Errorf("the send counts as the turn's: %v, want %v", got, c.counts)
			}
		})
	}
}
