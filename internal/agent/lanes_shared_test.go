package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// What may share a turn, how much of it, and what one failure costs the rest.

// aboutInvoices is one item for everything that says invoice.
func aboutInvoices(_ context.Context, e bus.Event) string {
	for _, k := range []string{"content", "summary", "body"} {
		if s, _ := e.Payload[k].(string); strings.Contains(s, "invoice") {
			return "item-1"
		}
	}
	return ""
}

// boundTool says in the prompt whose it is.
type boundTool struct{ name, bound string }

func (b *boundTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: b.name, Description: "bound to " + b.bound}
}
func (b *boundTool) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	return tools.SuccessResult("ok"), nil
}

func TestOneItemIsSharedOnlyWithinOneChatAccountAndRights(t *testing.T) {
	onAccount := func(e bus.Event, account string) bus.Event {
		e.Payload["account"] = account
		return e
	}
	for name, c := range map[string]struct {
		one, two bus.Event
		shared   bool
	}{
		"no chat, no account":         {hook("t1", "invoice one"), hook("t2", "invoice two"), true},
		"two accounts":                {onAccount(hook("t3", "invoice one"), "x"), onAccount(hook("t4", "invoice two"), "y"), false},
		"two chats":                   {posted("room-a", "invoice one"), posted("room-b", "invoice two"), false},
		"two of the operator's chats": {says(operatorChat, "invoice one"), says("op2", "invoice two"), false},
		"the operator and a stranger": {says(operatorChat, "invoice one"), posted("room", "invoice two"), false},
	} {
		t.Run(name, func(t *testing.T) {
			r := laneAgent(t, "0s", func(a *Agent) {
				a.SetItemResolver(aboutInvoices)
				a.SetOperatorChats([]string{operatorChat, "op2"})
			})
			release := r.busyWith()
			r.send(c.one, c.two)
			r.waitScreened(2)
			release()
			r.waitIdle()
			got := r.session.turns()[1:]
			if shared := len(got) == 1; shared != c.shared {
				t.Fatalf("shared a turn: %v, want %v\n%s", shared, c.shared, strings.Join(got, "\n====\n"))
			}
			if c.one.Kind == bus.EventCommsMessage && c.two.Kind == bus.EventCommsMessage && len(r.chats.all()) != 2 {
				t.Fatalf("answers: %q", r.chats.all())
			}
		})
	}
}

// Another person in the operator's own chat gets no share of a turn the
// operator's tools are lent to.
func TestTwoPeopleInTheOperatorsChatShareNoTurn(t *testing.T) {
	r := laneAgent(t, "0s", func(a *Agent) {
		a.lentToolsFor = func(e bus.Event) []tools.Tool {
			if who, _ := e.Payload["sender_id"].(string); who == "p-op" {
				return []tools.Tool{&boundTool{"proposal.decide", "the operator"}}
			}
			return nil
		}
	})
	release := r.busyWith()
	guest := says(operatorChat, "GUEST: approve it")
	guest.Payload["sender_id"] = "somebody-else"
	r.send(says(operatorChat, "what is waiting"), guest, says(operatorChat, "and since when"))
	r.waitScreened(3)
	release()
	r.waitIdle()
	got := r.session.turns()
	if len(got) != 4 {
		t.Fatalf("%d turns, want 4", len(got))
	}
	for _, p := range got {
		if strings.Contains(p, "GUEST") && strings.Contains(p, "proposal.decide") {
			t.Fatalf("the approval tool was lent to a turn with somebody else's words:\n%s", p)
		}
	}
}

// The tools of a turn are those of every event in it.
func TestEveryEventsToolsAreLent(t *testing.T) {
	r := laneAgent(t, "0s", func(a *Agent) {
		a.lentToolsFor = func(e bus.Event) []tools.Tool {
			s, _ := e.Payload["summary"].(string)
			return []tools.Tool{&boundTool{"common", "all"}, &boundTool{"for-" + s, s}}
		}
	})
	release := r.busyWith()
	r.send(posted("room", "uno"), posted("room", "dos"), posted("room", "tres"))
	r.waitScreened(3)
	release()
	r.waitIdle()
	got := r.session.turns()[1]
	for _, want := range []string{"for-uno", "for-dos", "for-tres"} {
		if !strings.Contains(got, want+":") {
			t.Errorf("%s is not lent", want)
		}
	}
	if strings.Count(got, "- common:") != 1 {
		t.Error("one tool is lent more than once, or not at all")
	}
}

// Every urgent event a turn took is in what the operator is told.
func TestTheReportNamesEveryEvent(t *testing.T) {
	var told []string
	r := laneAgent(t, "0s", func(a *Agent) {
		a.SetOperatorReport(func(s string) error { told = append(told, s); return nil })
	})
	release := r.busyWith()
	r.send(alarm("cpu", false), alarm("disk", false), alarm("queue", false))
	r.waitScreened(3)
	release()
	r.waitIdle()
	if len(told) != 1 || !inOrder(told[0], "cpu is in ALARM", "disk is in ALARM", "queue is in ALARM") {
		t.Fatalf("told: %q", told)
	}
}

func TestATurnsVerdictIsTheMostSerious(t *testing.T) {
	mk := func(action, effort, approval, urgency, risk string) bus.Event {
		e := posted("room", "x")
		e.Meta = map[string]string{bus.MetaReflexAction: action, bus.MetaReflexEffort: effort, bus.MetaReflexApproval: approval,
			bus.MetaReflexUrgency: urgency, bus.MetaReflexRisk: risk}
		return e
	}
	low, high := mk("handle", effortTrivial, "", "0.10", "0.20"), mk("escalate", effortHeavy, "required", "0.90", "0.80")
	for _, evs := range [][]bus.Event{{low, high, low}, {high, low, low}, {low, low, high}} {
		m := turnInput{events: evs}.lead().Meta
		if m[bus.MetaReflexAction] != "escalate" || m[bus.MetaReflexEffort] != effortHeavy || m[bus.MetaReflexApproval] != "required" ||
			m[bus.MetaReflexUrgency] != "0.90" || m[bus.MetaReflexRisk] != "0.80" {
			t.Errorf("verdict %v", m)
		}
	}
}

// Each run of a job is a turn, and two runs of one job never overlap.
func TestAJobsRunsFollowEachOther(t *testing.T) {
	run := func(id, job string) bus.Event {
		e := bus.NewEvent(bus.EventScheduledJob, "a", map[string]any{"job_id": job, "payload": map[string]any{"prompt": "do the round"}})
		e.ID = id
		return e
	}
	timer := bus.NewEvent(bus.EventTimerFired, "a", map[string]any{"timer_id": "t"})
	if laneKey(run("1", "news")) != laneKey(run("2", "news")) || laneKey(run("1", "news")) == laneKey(run("1", "other")) || laneKey(timer) != "timer_id:t" {
		t.Fatalf("lanes %q %q %q %q", laneKey(run("1", "news")), laneKey(run("2", "news")), laneKey(run("1", "other")), laneKey(timer))
	}
	r := laneAgent(t, "0s", nil)
	release := r.busyWith()
	r.send(run("r1", "news"), run("r2", "news"))
	r.waitScreened(2)
	release()
	r.waitIdle()
	if n := len(r.session.turns()); n != 3 {
		t.Fatalf("%d turns, want one each", n)
	}
}

// A burst past what one turn may hold is the next turn's.
func TestALongBurstIsSeveralTurns(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	release := r.busyWith()
	var evs []bus.Event
	for i := range 250 {
		evs = append(evs, says(operatorChat, fmt.Sprintf("part %03d ", i)+strings.Repeat("words ", 320)))
	}
	r.send(evs...)
	r.waitScreened(250)
	release()
	r.waitIdle()
	got := r.session.turns()[1:]
	all := strings.Join(got, "\n")
	for i := range evs {
		if n := strings.Count(all, fmt.Sprintf("part %03d ", i)); n < 1 {
			t.Fatalf("part %d is in no turn", i)
		}
	}
	if len(got) < 4 || len(got) > 8 {
		t.Fatalf("%d turns", len(got))
	}
	for _, p := range got {
		if len(p) > 2*laneMaxRunes {
			t.Fatalf("a prompt of %d bytes", len(p))
		}
	}

	// And by how many there are, however short.
	release = r.busyWith()
	n := len(r.session.turns())
	for i := range laneMaxEvents + 1 {
		r.send(posted("room", fmt.Sprint(i)))
	}
	r.waitScreened(laneMaxEvents + 1)
	release()
	r.waitIdle()
	if got := len(r.session.turns()) - n; got != 2 {
		t.Fatalf("%d turns for one more than fit, want 2", got)
	}
}

// failOn makes every turn that holds one of these words fail.
func (r *laneRig) failOn(words ...string) {
	r.session.mu.Lock()
	defer r.session.mu.Unlock()
	r.session.fail = func(p string) error {
		for _, w := range words {
			if strings.Contains(p, w) {
				return errors.New("cannot take this")
			}
		}
		return nil
	}
}

func (r *laneRig) statuses(evs []bus.Event) map[string]int {
	out := map[string]int{}
	for _, e := range evs {
		row, _, err := r.st.AgentTurnByEvent(e.ID)
		if err != nil {
			r.t.Fatal(err)
		}
		out[row.Status]++
	}
	return out
}

// One event no turn can take fails alone, wherever it is in the burst.
func TestOneBadEventFailsAlone(t *testing.T) {
	for _, bad := range []int{0, 5, 12} {
		r := laneAgent(t, "0s", nil)
		release := r.busyWith()
		var evs []bus.Event
		for i := range 13 {
			text := fmt.Sprintf("part %d", i)
			if i == bad {
				text = "BAD"
			}
			evs = append(evs, posted("room", text))
		}
		r.send(evs...)
		r.waitScreened(13)
		r.failOn("BAD")
		release()
		r.waitIdle()
		if got := r.statuses(evs); got[store.TurnFailed] != 1 || got[store.TurnOK] != 12 {
			t.Fatalf("bad at %d: %v in %d turns", bad, got, len(r.session.turns()))
		}
	}
}

// When nothing works, taking the burst apart stops early and fails it whole.
func TestABurstThatCannotWorkFailsWithoutARunEach(t *testing.T) {
	var told atomic.Int32
	r := laneAgent(t, "0s", func(a *Agent) {
		a.SetStatusSend(func(_, _, _ string) error { told.Add(1); return nil })
	})
	release := r.busyWith()
	var evs []bus.Event
	for i := range 64 {
		evs = append(evs, says(operatorChat, fmt.Sprintf("part %d", i)))
	}
	r.send(evs...)
	r.waitScreened(64)
	r.failOn("")
	release()
	r.waitIdle()
	if got := r.statuses(evs); got[store.TurnFailed] != 64 {
		t.Fatalf("%v", got)
	}
	if n := len(r.session.turns()); n > 10 {
		t.Fatalf("%d turns to find out", n)
	}
	if n := told.Load(); n < 1 || n > 2 {
		t.Fatalf("the operator was told %d times", n)
	}
}

// A turn that did something before it failed is not run again.
func TestAFailedTurnThatActedIsNotRepeated(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	release := r.busyWith()
	a, b := posted("room", "x"), posted("room", "y")
	r.send(a, b)
	r.waitScreened(2)
	r.session.mu.Lock()
	r.session.during = func(string) { r.a.RecordSend("wa", "someone", "", "the figures")(true) }
	r.session.mu.Unlock()
	r.failOn("")
	release()
	r.waitIdle()
	if n := len(r.session.turns()); n != 2 || r.statuses([]bus.Event{a, b})[store.TurnFailed] != 2 {
		t.Fatalf("%d turns, %v", n, r.statuses([]bus.Event{a, b}))
	}
}

// A deletion says nothing worth a turn, but it changes one that is waiting.
func TestADeletionTheScreenerDropsStillCounts(t *testing.T) {
	for name, message := range map[string]func(string) bus.Event{
		"in a chat":     func(s string) bus.Event { return says(operatorChat, s) },
		"from a source": func(s string) bus.Event { return posted("room", s) },
	} {
		t.Run(name, func(t *testing.T) { deletionTheScreenerDrops(t, message) })
	}
}

func deletionTheScreenerDrops(t *testing.T, message func(string) bus.Event) {
	r := laneAgent(t, "0s", func(a *Agent) {
		a.SetScreener(func(_ context.Context, e bus.Event) (bus.Event, bool) { return e, e.Payload["revision"] == nil })
	})
	release := r.busyWith()
	e, d := message("SECRET"), message("")
	d.Payload["revision"], d.Payload["revision_of"] = "deleted", messageID(e)
	lone := message("")
	lone.Payload["revision"], lone.Payload["revision_of"] = "deleted", "long-gone"
	r.send(e, d, lone)
	r.waitScreened(2)
	eventually(t, "the other deletion is closed", func() bool { row, _, _ := r.st.AgentTurnByEvent(lone.ID); return row.Status == store.TurnOK })
	release()
	r.waitIdle()
	for _, p := range r.session.turns() {
		if strings.Contains(p, "SECRET") {
			t.Fatal("a turn was shown a deleted message")
		}
	}
}

// Urgent things are looked at while a storm of others is, and start at once,
// with what is ahead of them in their conversation.
func TestAnUrgentEventWaitsForNothingOrdinary(t *testing.T) {
	hold := make(chan struct{})
	var seen atomic.Bool
	r := laneAgent(t, "5s", func(a *Agent) {
		a.SetScreener(func(_ context.Context, e bus.Event) (bus.Event, bool) {
			switch s, _ := e.Payload["summary"].(string); s {
			case "noise":
				<-hold
			case "the real one":
				seen.Store(true)
			}
			return e, true
		})
	})
	defer close(hold)
	for i := range 40 {
		r.send(posted(fmt.Sprintf("room-%d", i), "noise"))
	}
	u := posted("boss", "the real one")
	u.Payload["urgent"] = true
	first := posted("boss", "a word first")
	r.send(first)
	l := r.a.laneSet()
	eventually(t, "what is ahead of it waits its turn to be looked at", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		q := l.queues[laneKey(first)]
		return q != nil && q.hurry != nil
	})
	r.send(u)
	eventually(t, "it is looked at", seen.Load)
	if got := r.waitTurns(1); !inOrder(got[0], "a word first", "the real one") { // on a clock that never moves
		t.Fatalf("the turn:\n%s", got[0])
	}
}

// Two people in one conversation, the second urgent: the first is not made to
// wait out its quiet, which would keep the urgent one waiting too.
func TestWhatIsAheadOfAnUrgentEventDoesNotWait(t *testing.T) {
	l := &lanes{cfg: LaneConfig{Quiet: 5 * time.Second, MaxWait: 20 * time.Second}}
	now := time.Now()
	first, second := &waiting{at: now, screened: true, party: "one"}, &waiting{at: now, screened: true, party: "two", urgent: true}
	q := &laneQueue{events: []*waiting{first, second}}
	if got := l.due(q, q.ready()); len(q.ready()) != 1 || !got.Equal(now) {
		t.Fatalf("due %v after it came, taking %d", got.Sub(now), len(q.ready()))
	}
}

// The session.

// While one turn has the session for too long, the operator's other chats are
// answered by the engine behind it.
func TestAStuckTurnDoesNotHoldTheOtherChats(t *testing.T) {
	r := laneAgent(t, "0s", func(a *Agent) { a.SetOperatorChats([]string{operatorChat, "op2", "op3"}) })
	r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &fakeBrain{reply: "from the fallback"}))
	release := r.session.hold()
	r.send(says(operatorChat, "the stuck one"))
	r.waitTurns(1)
	r.send(says("op2", "are you there"), posted("room", "nobody waits for this"))
	r.waitScreened(2)
	r.clock.advance(defaultTurnBudget - time.Second)
	time.Sleep(30 * time.Millisecond)
	if got := r.chats.all(); len(got) != 0 {
		t.Fatalf("too soon: %q", got)
	}
	r.clock.advance(time.Second)
	eventually(t, "the other chat is answered", func() bool { return len(r.chats.all()) == 1 })
	if got := r.chats.all(); got[0] != "op2: from the fallback" {
		t.Fatalf("answers: %q", got)
	}
	r.send(says("op3", "and me"))
	r.waitScreened(2)
	r.clock.advance(defaultTurnBudget)
	eventually(t, "so is a third", func() bool { return len(r.chats.all()) == 2 })
	if n := len(r.session.turns()); n != 1 {
		t.Fatalf("%d turns reached the session", n)
	}
	release()
	r.waitIdle()
	if n := len(r.session.turns()); n != 2 {
		t.Fatalf("%d turns in the session, want the stuck one and the room's", n)
	}
}

// slowBrain is a fallback that takes its time.
type slowBrain struct {
	fakeBrain
	in, out chan struct{}
}

func (s *slowBrain) ProcessMessageWithheld(ctx context.Context, m string, l []tools.Tool, w map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	s.in <- struct{}{}
	<-s.out
	return s.fakeBrain.ProcessMessageWithheld(ctx, m, l, w)
}

// A turn the session turned away leaves it to the next while the fallback works.
func TestATurnOnTheFallbackLeavesTheSession(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	slow := &slowBrain{fakeBrain: fakeBrain{reply: "from the fallback"}, in: make(chan struct{}, 1), out: make(chan struct{})}
	r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", slow))
	r.failOn("out of quota")
	r.send(says(operatorChat, "this one is out of quota"))
	<-slow.in
	r.send(posted("room", "another"))
	if got := r.waitTurns(2); !strings.Contains(got[1], "another") {
		t.Fatalf("next in the session:\n%s", got[1])
	}
	close(slow.out)
	r.waitIdle()
	if got := r.chats.all(); len(got) != 1 {
		t.Fatalf("answers: %q", got)
	}
}

// What is done after the answer keeps nobody from the session.
func TestDeliveringAnAnswerDoesNotHoldTheSession(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	sending, sent := make(chan struct{}, 1), make(chan struct{})
	r.a.SetCommsSend(func(_, _, _ string) error { sending <- struct{}{}; <-sent; return nil })
	r.send(says(operatorChat, "one question"))
	<-sending
	r.send(posted("room", "another"))
	r.waitTurns(2)
	close(sent)
	r.waitIdle()
}

// Work judged heavy starts without the session; when no task takes it, it
// waits for the session like any other.
func TestHeavyWorkNoTaskTakesWaitsForTheSession(t *testing.T) {
	r := laneAgent(t, "0s", func(a *Agent) {
		a.SetTaskOwner(&fakeOwner{err: errors.New("no room for another")})
		a.SetScreener(func(_ context.Context, e bus.Event) (bus.Event, bool) {
			if e.Kind == bus.EventCommsMessage {
				e.Meta = map[string]string{bus.MetaReflexAction: "handle", bus.MetaReflexEffort: effortHeavy}
			}
			return e, true
		})
	})
	release := r.busyWith()
	r.send(says(operatorChat, "rebuild everything"))
	l := r.a.laneSet()
	eventually(t, "it waits for the session", func() bool { l.mu.Lock(); defer l.mu.Unlock(); return len(l.asks) == 1 })
	if n := len(r.session.turns()); n != 1 {
		t.Fatalf("%d turns in a session that takes one", n)
	}
	release()
	r.waitTurns(2)
	r.waitIdle()
}

// Granted at the moment the caller gave up: the session is not lost.
func TestASessionGrantedTooLateIsGivenBack(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	l := r.a.laneSet()
	gone, stop := context.WithCancel(context.Background())
	stop()
	for range 200 {
		if l.enter(gone, rankOperator, time.Minute, nil) {
			l.free()
		}
		l.mu.Lock()
		busy, asks := l.busy, len(l.asks)
		l.mu.Unlock()
		if busy || asks != 0 {
			t.Fatalf("busy %v with nobody in it, %d still asking", busy, asks)
		}
	}
}

// An ask that has waited ten minutes goes ahead of what is merely urgent.
func TestAnOldAskIsUrgent(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", nil))
	release := r.busyWith()
	l := r.a.laneSet()
	in := make(chan bool, 1)
	go func() { in <- l.enter(context.Background(), rankOther, time.Minute, nil) }()
	eventually(t, "it asks", func() bool { l.mu.Lock(); defer l.mu.Unlock(); return len(l.asks) == 1 })
	r.clock.advance(laneUrgentAge)
	r.send(sources.Event{Source: "aws", Account: "acct", Key: "cpu", Title: "cpu is in ALARM", Condition: "alarm/cpu", Urgent: true, At: time.Now()}.BusEvent("a"))
	r.waitScreened(1)
	release()
	if !<-in {
		t.Fatal("not granted")
	}
	if n := len(r.session.turns()); n != 1 {
		t.Fatal("the alarm went first")
	}
	l.free()
	r.waitIdle()
}

// Sends.

type failingTool struct {
	boundTool
	fail atomic.Bool
}

func (f *failingTool) Execute(context.Context, map[string]any) (tools.ToolResult, error) {
	if f.fail.Load() {
		return tools.ToolResult{IsError: true, Error: "refused"}, nil
	}
	return tools.SuccessResult("ok"), nil
}

// What a turn sends with a tool is on record as its own, and as what became of it.
func TestAToolsSendsAreRecorded(t *testing.T) {
	r := laneAgent(t, "0s", nil)
	send, look := &failingTool{boundTool: boundTool{name: "comms.send"}}, &failingTool{boundTool: boundTool{name: "clock.now"}}
	r.a.mu.Lock()
	r.a.allTools = []tools.Tool{send, look}
	r.a.mu.Unlock()
	var got []store.TurnSend
	r.session.during = func(string) {
		id, _ := r.a.CurrentBatch()
		for _, fail := range []bool{false, true} {
			send.fail.Store(fail)
			for _, name := range []string{"comms.send", "clock.now"} {
				in := map[string]any{"channel_id": "wa", "target": "someone", "content": fmt.Sprintf("failing: %v", fail)}
				_, _ = r.a.executeRecorded(context.Background(), map[string]tools.Tool{"comms.send": send, "clock.now": look}[name], in)
			}
		}
		got, _ = r.st.TurnSends(id)
	}
	r.send(posted("room", "tell them"))
	r.waitIdle()
	if len(got) != 2 {
		t.Fatalf("on record: %+v", got)
	}
	want := map[string]string{"failing: false": store.SendSent, "failing: true": store.SendFailed}
	for _, s := range got {
		if s.Status != want[s.Content] || s.Chat != "someone" || s.ChannelID != "wa" || s.Final {
			t.Errorf("%+v", s)
		}
	}
}

// An answer that did not go is on record as failed, and one that did as the
// turn's own.
func TestAnAnswersRecordSaysWhetherItWent(t *testing.T) {
	for _, works := range []bool{true, false} {
		r := laneAgent(t, "0s", nil)
		if !works {
			r.a.SetCommsSend(func(_, _, _ string) error { return errors.New("no route") })
		}
		r.send(says(operatorChat, "one question"))
		r.waitTurns(1)
		r.waitIdle()
		got, err := r.st.OtherSends("", time.Now().Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if (len(got) == 1) != works {
			t.Fatalf("works %v: %+v", works, got)
		}
	}
}
