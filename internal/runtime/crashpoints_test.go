package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Crash points.
//
// From the moment a request is accepted it is owned until it is done and
// delivered — across a crash, a restart or a power cut at any point. Each
// test below leaves the database exactly as a daemon killed at one point
// would (written through the same store calls the daemon makes), starts a
// fresh daemon on it, and checks the request is finished once and its
// answer delivered once: never lost, never twice.

// beforeCrash opens the database a killed daemon left behind.
func beforeCrash(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "karmax.db")
	db, err := store.New(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	return db, path
}

// restart starts a daemon on what the crash left: the start-up recovery the
// daemon runs, then its task runner.
func restart(t *testing.T, path string) *longWorkFlow {
	t.Helper()
	f := newLongWorkFlow(t, path)
	f.rt.resumeInterruptedTurns()
	return f
}

// askRequestRow is a workflow's ask, journalled the way the agent does
// before the turn starts.
func askRequestRow(t *testing.T, db *store.Store) *agent.Request {
	t.Helper()
	req := agent.NewRequest("ask-crash-1", agent.RequestAsk)
	req.Text = "The operator directly instructed you in the group: make the Northwind onboarding deck."
	req.Asked = "@karmax make the Northwind onboarding deck"
	req.ChannelID, req.Target, req.Where, req.AgentID = waID, teamChat, "the operator, in the chat \"Lakeside team\"", "nexus"
	req.Started = time.Now().Add(-2 * time.Minute)
	if _, err := db.StartAgentTurn(store.AgentTurn{ID: "turn-" + req.ID, AgentID: "nexus", EventID: req.ID,
		EventKind: req.Kind, EventJSON: req.JSON(), Attempt: 1, StartedAt: req.Started}); err != nil {
		t.Fatal(err)
	}
	return req
}

// exactlyOnce checks the chat got the acknowledgement (when wanted), the
// result and the file — each once — and nothing more.
func exactlyOnce(t *testing.T, f *longWorkFlow, target string, wantAck bool) {
	t.Helper()
	n := 2
	if wantAck {
		n = 3
	}
	got := f.waitFor(t, target, n)
	time.Sleep(400 * time.Millisecond)
	got = f.sentTo(target)
	var acks, results, files int
	for _, s := range got {
		switch {
		case s.file == f.deck:
			files++
		case strings.Contains(s.text, "On it"):
			acks++
		case strings.Contains(s.text, "onboarding deck for Northwind"):
			results++
		}
	}
	wantAcks := 0
	if wantAck {
		wantAcks = 1
	}
	if acks != wantAcks || results != 1 || files != 1 || len(got) != n {
		t.Errorf("the chat got %d acks, %d results, %d files (%d messages); want %d, 1, 1:\n%+v",
			acks, results, files, len(got), wantAcks, got)
	}
}

// Killed after the request was journalled, before the turn did anything.
// Its caller (the workflow's run) died with the daemon, so it continues as a
// task: acknowledged, worked, answered — once.
func TestCrashBetweenAcceptingARequestAndStartingIt(t *testing.T) {
	db, path := beforeCrash(t)
	req := askRequestRow(t, db)
	db.Close()

	f := restart(t, path)
	exactlyOnce(t, f, teamChat, true)
	task, found, _ := f.db.GetTaskForRequest(req.ID)
	if !found || task.Status != store.TaskDone {
		t.Fatalf("the request's task = %+v (found %v), want done", task, found)
	}
	if st := turnStatusFor(t, f.db, req.ID); st != store.TurnHandedOff {
		t.Errorf("the request's row says %q, want handed_off", st)
	}

	// A second start finds nothing left to do.
	f.cancel()
	g := restart(t, path)
	time.Sleep(500 * time.Millisecond)
	if again := g.sentTo(teamChat); len(again) != 0 {
		t.Errorf("a second restart delivered again: %+v", again)
	}
}

// Killed while an operator's message was mid-turn. The turn's row is still
// running, so the message is handed back to the agent: its turn runs again,
// outruns its time again, and continues as a task — answered once.
func TestCrashWhileAnOperatorsTurnWasWorking(t *testing.T) {
	db, path := beforeCrash(t)
	evt := operatorMessage("make an onboarding deck for Northwind from the work we did, no filler")
	evt.Timestamp = time.Now()
	raw, _ := json.Marshal(evt)
	if _, err := db.StartAgentTurn(store.AgentTurn{ID: "t-1", AgentID: "nexus", EventID: evt.ID,
		EventKind: string(bus.EventCommsMessage), EventJSON: string(raw), Attempt: 1,
		StartedAt: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	f := restart(t, path)
	exactlyOnce(t, f, opChat, true)
	if task, found, _ := f.db.GetTaskForRequest(evt.ID); !found || task.Status != store.TaskDone {
		t.Fatalf("task = %+v found=%v", task, found)
	}
}

// Killed mid-task: the request had become a task and been acknowledged, and
// the dead daemon had claimed a round. The task is due again at once — not
// half an hour later — and the acknowledgement is not repeated.
func TestCrashMidTask(t *testing.T) {
	db, path := beforeCrash(t)
	req := askRequestRow(t, db)
	task, _, err := db.TakeOverRequest(store.Task{RequestID: req.ID, AgentID: "nexus", Goal: requestGoal(req),
		Title: requestTitle(req), ChannelID: waID, Target: teamChat}, "out of time")
	if err != nil {
		t.Fatal(err)
	}
	ack := store.Delivery{Key: "ack:" + req.ID, ChannelID: waID, Target: teamChat, Content: handoffAck(req)}
	if _, _, err := db.BeginDelivery(ack); err != nil {
		t.Fatal(err)
	}
	if err := db.FinishDelivery(ack.Key); err != nil {
		t.Fatal(err)
	}
	claim := time.Now().Add(taskStuckAfter)
	if err := db.UpdateTask(task.ID, store.TaskUpdate{Status: store.TaskWorking, NextActionAt: &claim, BumpAttempt: true}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	f := restart(t, path)
	exactlyOnce(t, f, teamChat, false)
	if got, _, _ := f.db.GetTask(task.ID); got.Status != store.TaskDone {
		t.Errorf("task status %q, want done", got.Status)
	}
}

// doneRound records a request task's finished round the way the runner does,
// owing its result and file — and stops there, as a daemon killed right
// after it would.
func doneRound(t *testing.T, db *store.Store, deck string) store.Task {
	t.Helper()
	req := askRequestRow(t, db)
	task, _, err := db.TakeOverRequest(store.Task{RequestID: req.ID, AgentID: "nexus", Goal: "make the deck",
		ChannelID: waID, Target: teamChat}, "out of time")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CompleteTaskRound(task.ID, store.TaskUpdate{Status: store.TaskDone, Progress: "built it"}, []store.Delivery{
		{Key: "task:" + task.ID + ":1:00", ChannelID: waID, Target: teamChat, Content: "Here is the onboarding deck for Northwind: six pages, no filler."},
		{Key: "task:" + task.ID + ":1:01", ChannelID: waID, Target: teamChat, Content: "[file] " + filepath.Base(deck), FilePath: deck},
	}); err != nil {
		t.Fatal(err)
	}
	return task
}

// Killed after the result was recorded and before it was sent. It is owed,
// so the next start sends it — once — without running the work again.
func TestCrashBetweenTheResultAndItsDelivery(t *testing.T) {
	db, path := beforeCrash(t)
	f0 := &longWorkFlow{deck: filepath.Join(filepath.Dir(path), "northwind-deck.pdf")}
	doneRound(t, db, f0.deck)
	db.Close()

	f := newLongWorkFlowDeck(t, path, f0.deck)
	f.rt.resumeInterruptedTurns()
	exactlyOnce(t, f, teamChat, false)
	if owed, _ := f.db.OwedDeliveries("task:"); len(owed) != 0 {
		t.Errorf("still owed after the restart delivered: %+v", owed)
	}
}

// Killed after the result was sent and before that was recorded. The chat
// shows it went out, so the next start records it and sends nothing.
func TestCrashBetweenDeliveryAndItsRecord(t *testing.T) {
	db, path := beforeCrash(t)
	deck := filepath.Join(filepath.Dir(path), "northwind-deck.pdf")
	doneRound(t, db, deck)
	// What comms stores right after each send succeeds.
	for i, content := range []string{"Here is the onboarding deck for Northwind: six pages, no filler.", "[file] " + filepath.Base(deck)} {
		if err := db.SaveChannelMessage(store.StoredChannelMessage{ID: "sent-" + string(rune('a'+i)), ChannelID: teamChat,
			ChannelType: "whatsapp", Direction: "outbound", Content: content}); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	f := newLongWorkFlowDeck(t, path, deck)
	f.rt.resumeInterruptedTurns()
	time.Sleep(700 * time.Millisecond)
	if again := f.sentTo(teamChat); len(again) != 0 {
		t.Errorf("a result that had gone out was sent again: %+v", again)
	}
	if owed, _ := f.db.OwedDeliveries("task:"); len(owed) != 0 {
		t.Errorf("a delivered result is still owed: %+v", owed)
	}
}

// A request task whose rounds keep failing tells its requester once — what
// failed and that it is still being retried — not every round, and not
// never.
func TestAStalledRequestTaskSaysSoOnce(t *testing.T) {
	f := newLongWorkFlow(t, "")
	task := store.Task{ID: "req-ask-s", RequestID: "ask-s", Title: "Northwind onboarding deck", ChannelID: waID, Target: teamChat}
	cause := errFor("harness unavailable: the account refused: rejected")
	f.rt.tellStalled(task, cause)
	f.rt.tellStalled(task, cause)
	got := f.sentTo(teamChat)
	if len(got) != 1 || !strings.Contains(got[0].text, "retrying") || !strings.Contains(got[0].text, "rejected") {
		t.Errorf("the requester got %+v, want one honest notice", got)
	}
}

// While the notice is on its way it is on record as owed: whoever sends what is
// owed just then, another task having ended, does not send it as well.
func TestAStalledNoticeOnItsWayIsNotSentTwice(t *testing.T) {
	f := newLongWorkFlow(t, "")
	going, goOn := make(chan struct{}, 9), make(chan struct{})
	record := f.rt.taskHooks.send
	f.rt.taskHooks.send = func(channel, target, text string) error {
		going <- struct{}{}
		<-goOn
		return record(channel, target, text)
	}
	task := store.Task{ID: "req-ask-s", RequestID: "ask-s", Title: "Northwind onboarding deck", ChannelID: waID, Target: teamChat}
	var both sync.WaitGroup
	both.Add(2)
	go func() { defer both.Done(); f.rt.tellStalled(task, errFor("rejected")) }()
	<-going
	go func() { defer both.Done(); f.rt.deliverOwedResults() }()
	select {
	case <-going:
	case <-time.After(300 * time.Millisecond):
	}
	close(goOn)
	both.Wait()
	if got := f.sentTo(teamChat); len(got) != 1 {
		t.Errorf("the requester got it %d times", len(got))
	}
}

type errFor string

func (e errFor) Error() string { return string(e) }

// Killed after the request had been handed over and acknowledged, but before
// that acknowledgement was recorded: the next start sees the chat has it and
// does not acknowledge twice.
func TestCrashBetweenTheAcknowledgementAndItsRecord(t *testing.T) {
	db, path := beforeCrash(t)
	req := askRequestRow(t, db)
	ack := store.Delivery{Key: "ack:" + req.ID, ChannelID: waID, Target: teamChat, Content: handoffAck(req)}
	if _, _, err := db.BeginDelivery(ack); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveChannelMessage(store.StoredChannelMessage{ID: "ack-1", ChannelID: teamChat, ChannelType: "whatsapp",
		Direction: "outbound", Content: ack.Content, SenderID: "status"}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	f := restart(t, path)
	exactlyOnce(t, f, teamChat, false)
}

// What the turn had sent before it died is told to the task that goes on with
// it, also when it went out in the second the request began.
func TestATaskIsToldWhatWentOutInTheRequestsFirstSecond(t *testing.T) {
	db, path := beforeCrash(t)
	time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
	req := agent.NewRequest("ask-crash-2", agent.RequestAsk)
	req.Text, req.Asked, req.AgentID = "Send the client the invoice, then the summary.", "send both", "nexus"
	if _, err := db.StartAgentTurn(store.AgentTurn{ID: "turn-" + req.ID, AgentID: "nexus", EventID: req.ID,
		EventKind: req.Kind, EventJSON: req.JSON(), Attempt: 1, StartedAt: req.Started}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveChannelMessage(store.StoredChannelMessage{ID: "o1", ChannelID: "a-client", ChannelType: "whatsapp",
		Direction: "outbound", Content: "here is the invoice"}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// What counts is what the round is given: the task's own row has the
	// round's words in place of these as soon as the round ends.
	given := filepath.Join(t.TempDir(), "given")
	f := newLongWorkFlowWith(t, path, "", func(t *testing.T, deck string) string {
		cli := longWorkCLI(t, deck)
		body, err := os.ReadFile(cli)
		if err != nil {
			t.Fatal(err)
		}
		const read = "while IFS= read -r line; do\n"
		if !strings.Contains(string(body), read) {
			t.Fatal("the fake CLI does not read its turns line by line")
		}
		keeps := strings.Replace(string(body), read, read+"  printf '%s\\n' \"$line\" >> '"+given+"'\n", 1)
		if err := os.WriteFile(cli, []byte(keeps), 0o755); err != nil {
			t.Fatal(err)
		}
		return cli
	})
	f.rt.resumeInterruptedTurns()

	deadline := time.Now().Add(time.Minute)
	for {
		task, found, err := f.db.GetTaskForRequest(req.ID)
		if err != nil || !found {
			t.Fatalf("no task: %v", err)
		}
		if task.Status == store.TaskDone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the task did not finish: %+v", task)
		}
		time.Sleep(20 * time.Millisecond)
	}
	turns, err := os.ReadFile(given)
	if err != nil {
		t.Fatal(err)
	}
	first := ""
	for _, line := range strings.Split(string(turns), "\n") {
		if strings.Contains(line, "Continue this task") {
			first = line
			break
		}
	}
	if !strings.Contains(first, "here is the invoice") {
		t.Errorf("the task's first round is not told of the invoice: %q", first)
	}
}

// interruptedRequest is a request whose turn died, begun a minute ago.
func interruptedRequest(t *testing.T, rt *KarmaxRuntime, id, kind string) store.AgentTurn {
	t.Helper()
	req := agent.NewRequest(id, kind)
	req.Text, req.Asked, req.AgentID, req.Started = "Send the client the invoice.", "send it", "nexus", time.Now().Add(-time.Minute)
	row := store.AgentTurn{ID: "turn-" + id, AgentID: "nexus", EventID: id, EventKind: kind, EventJSON: req.JSON(), Attempt: 1, StartedAt: req.Started}
	if _, err := rt.store.StartAgentTurn(row); err != nil {
		t.Fatal(err)
	}
	return row
}

// wentOut puts a message on record that went out, and under which turn.
func wentOut(t *testing.T, rt *KarmaxRuntime, n int, producer, chat, text, turn string) {
	t.Helper()
	id := fmt.Sprintf("out-%03d", n)
	if err := rt.store.SaveChannelMessage(store.StoredChannelMessage{ID: id, ChannelID: chat, ChannelType: "whatsapp",
		SenderID: producer, Direction: "outbound", Content: text}); err != nil {
		t.Fatal(err)
	}
	if turn == "" {
		return
	}
	raw, err := json.Marshal(comms.SendRecord{Service: "whatsapp", Target: chat, Text: text, Turn: turn, State: comms.SendSent, At: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.store.KVSet("comms.sends", id, string(raw), time.Hour); err != nil {
		t.Fatal(err)
	}
}

// The messages of others do not crowd out what a request had sent itself, and
// are not told as its own. Of the loops' posts it is told the newest few, last.
func TestATaskIsToldOfItsOwnRequestsSendsAmongManyOthers(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	for _, c := range []struct{ kind, turn string }{
		{agent.RequestChat, "req-many"},
		{agent.RequestAsk, agent.WorkflowTurn + "1"},
	} {
		t.Run(c.kind, func(t *testing.T) {
			rt := sessionRuntime(t)
			row := interruptedRequest(t, rt, "req-many", c.kind)
			journalledTurn(t, rt, "evt-other", bus.EventCommsMessage, nil)
			for i := range 15 {
				wentOut(t, rt, i, comms.ProducerLoop, "a-list", fmt.Sprintf("loop post %d", i), "")
				wentOut(t, rt, 100+i, "", "somebody", fmt.Sprintf("other answer %d", i), "evt-other")
			}
			wentOut(t, rt, 200, "", "a-client", "here is the invoice", c.turn)
			wentOut(t, rt, 201, "", "a-client", "sent by nobody knows whom", "")
			if !rt.recoverRequest(row) {
				t.Fatal("no task goes on with the request")
			}
			task, _, err := rt.store.GetTaskForRequest("req-many")
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"here is the invoice", "sent by nobody knows whom"} {
				if !strings.Contains(task.Progress, want) {
					t.Errorf("not told of %q: %s", want, task.Progress)
				}
			}
			// A workflow's question sends under an id its request does not know.
			if own := strings.Contains(task.Progress, "- sent to a-client: \"here is the invoice\""); own != (c.kind == agent.RequestChat) {
				t.Errorf("told of the invoice as the request's own is %v: %s", own, task.Progress)
			}
			for _, text := range []string{"here is the invoice", "sent by nobody knows whom"} {
				perhaps := strings.Contains(task.Progress, "- "+agent.MaybeSent+"sent to a-client: \""+text)
				if want := c.kind == agent.RequestAsk || text != "here is the invoice"; perhaps != want {
					t.Errorf("told that perhaps it sent %q is %v, want %v: %s", text, perhaps, want, task.Progress)
				}
			}
			if strings.Contains(task.Progress, "other answer") {
				t.Errorf("told of others' messages: %s", task.Progress)
			}
			if n := strings.Count(task.Progress, agent.MaybeSent+"sent to a-list: \"loop post"); n != maxPostsListed {
				t.Errorf("told of %d loop posts, want %d: %s", n, maxPostsListed, task.Progress)
			}
			if strings.Index(task.Progress, "loop post") < strings.Index(task.Progress, "sent by nobody knows whom") {
				t.Errorf("the loops' posts come before the rest: %s", task.Progress)
			}
			if !strings.Contains(handedOver(task.Progress), handedOverDoubt) {
				t.Errorf("not told to check before it says so: %s", task.Progress)
			}
		})
	}
}

// What a loop or the daemon posted is told as perhaps the request's, unless its
// turn is shown to be about something else.
func TestATaskIsToldOfAutomaticPosts(t *testing.T) {
	for _, once := range []string{"1", "0"} {
		t.Setenv("KARMAX_COMMS_SEND_ONCE", once)
		for _, producer := range []string{comms.ProducerLoop, comms.ProducerNotice, comms.ProducerStatus, comms.ProducerSystem} {
			t.Run(producer+once, func(t *testing.T) {
				rt := sessionRuntime(t)
				row := interruptedRequest(t, rt, "req-posts", agent.RequestChat)
				journalledTurn(t, rt, "evt-other", bus.EventCommsMessage, nil)
				wentOut(t, rt, 1, producer, "a-client", "the invoice of the job", "")
				wentOut(t, rt, 2, producer, "a-client", "the answer to another", "evt-other")
				if !rt.recoverRequest(row) {
					t.Fatal("no task goes on with the request")
				}
				task, _, err := rt.store.GetTaskForRequest("req-posts")
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(task.Progress, "- "+agent.MaybeSent+`sent to a-client: "the invoice of the job"`) {
					t.Errorf("not told of the post: %s", task.Progress)
				}
				if once == "1" && strings.Contains(task.Progress, "the answer to another") {
					t.Errorf("told of another's post: %s", task.Progress)
				}
			})
		}
	}
}

// journalledTurn journals the turn of an event.
func journalledTurn(t *testing.T, rt *KarmaxRuntime, id string, kind bus.EventKind, payload map[string]any) {
	t.Helper()
	evt := bus.NewEvent(kind, "nexus", payload)
	evt.ID = id
	if !rt.openTurn(evt) {
		t.Fatalf("the turn of %s is not journalled", id)
	}
}

// What was sent by a turn that heard of the end of a delegation may be the
// request's, whichever request the delegation is recorded under: that is a guess
// when several are in flight. So may be what nothing shows to be another's.
func TestATaskIsToldWhatItsRequestsDelegationsLedToSending(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	rt := sessionRuntime(t)
	row := interruptedRequest(t, rt, "req-deleg", agent.RequestChat)
	journalledTurn(t, rt, "evt-other", bus.EventCommsMessage, nil)
	journalledTurn(t, rt, "delegation-done-1", bus.EventDelegationDone, map[string]any{"origin_request": "req-deleg"})
	journalledTurn(t, rt, "delegation-done-2", bus.EventDelegationDone, map[string]any{"origin_request": "delegation-done-1"})
	journalledTurn(t, rt, "delegation-done-3", bus.EventDelegationDone, map[string]any{"job_id": "3"})
	journalledTurn(t, rt, "delegation-done-4", bus.EventDelegationDone, map[string]any{"origin_request": "evt-other"})
	journalledTurn(t, rt, "delegation-done-5", bus.EventDelegationDone, map[string]any{"origin_request": "req-deleg"})
	for id, events := range map[string][]string{"lane-own": {"evt-other", "delegation-done-5"}, "lane-other": {"evt-other", "delegation-done-4"}} {
		if err := rt.store.StartTurnBatch(store.TurnBatch{ID: id, AgentID: "nexus", EventIDs: events, Lanes: []string{"x"}, StartedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	sends := []struct {
		turn, text string
		told       bool
	}{
		{"delegation-done-1", "the report is ready", true},
		{"delegation-done-2", "the second report is ready", true},
		{"delegation-done-3", "a report of unknown origin", true},
		{"lane-own", "a report from a turn of two events", true},
		{"no-such-turn", "from a turn nothing is known of", true},
		{"evt-other", "an answer to somebody else", false},
		{"delegation-done-4", "a report for somebody else", true},
		{"lane-other", "two things for somebody else", true},
	}
	for i, s := range sends {
		wentOut(t, rt, i, "", "a-client", s.text, s.turn)
	}
	if !rt.recoverRequest(row) {
		t.Fatal("no task goes on with the request")
	}
	task, _, err := rt.store.GetTaskForRequest("req-deleg")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sends {
		if strings.Contains(task.Progress, s.text) != s.told {
			t.Errorf("sent by %s, told should be %v: %q", s.turn, s.told, s.text)
		}
	}
}

// What a request's turn started (a job, a reminder, a workflow) sends under an id
// of its own, and nothing says who started it: the task is told of it as of one
// that may be the request's. A message's turn and another request's are not.
func TestATaskIsToldWhatItsRequestMayHaveStarted(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	for _, kind := range []string{agent.RequestChat, agent.RequestAsk} {
		t.Run(kind, func(t *testing.T) {
			rt := sessionRuntime(t)
			row := interruptedRequest(t, rt, "req-started", kind)
			interruptedRequest(t, rt, "req-other", agent.RequestChat)
			for id, k := range map[string]bus.EventKind{"timer-1": bus.EventTimerFired, "job-1": bus.EventScheduledJob,
				"hook-1": bus.EventWebhookFired, "evt-1": bus.EventCommsMessage, "evt-2": bus.EventCommsMessage} {
				journalledTurn(t, rt, id, k, nil)
			}
			for id, events := range map[string][]string{"lane-job": {"evt-1", "job-1"}, "lane-messages": {"evt-1", "evt-2"}} {
				if err := rt.store.StartTurnBatch(store.TurnBatch{ID: id, AgentID: "nexus", EventIDs: events, Lanes: []string{"x"}, StartedAt: time.Now()}); err != nil {
					t.Fatal(err)
				}
			}
			told := map[string]bool{agent.WorkflowTurn + "1": true, "timer-1": true, "job-1": true, "hook-1": true, "lane-job": true,
				"evt-1": false, "lane-messages": false, "req-other": false}
			i := 0
			for turn := range told {
				wentOut(t, rt, i, "", "a-client", "sent by "+turn, turn)
				i++
			}
			if !rt.recoverRequest(row) {
				t.Fatal("no task goes on with the request")
			}
			task, _, err := rt.store.GetTaskForRequest("req-started")
			if err != nil {
				t.Fatal(err)
			}
			for turn, want := range told {
				if got := strings.Contains(task.Progress, "- "+agent.MaybeSent+`sent to a-client: "sent by `+turn+`"`); got != want {
					t.Errorf("told that perhaps it sent what %s did is %v, want %v: %s", turn, got, want, task.Progress)
				}
				if !want && strings.Contains(task.Progress, "sent by "+turn) {
					t.Errorf("told of what %s sent: %s", turn, task.Progress)
				}
			}
		})
	}
}

// onTheWire puts a send on the ledger alone, as a process leaves it that dies
// before the message's row is stored.
func onTheWire(t *testing.T, rt *KarmaxRuntime, text, turn string, state comms.SendState, wire bool) {
	t.Helper()
	rec := comms.SendRecord{Service: "whatsapp", Target: "a-client", Text: text, Turn: turn, State: state, Wire: wire, At: time.Now()}
	if wire {
		rec.WireAt = rec.At
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.store.KVSet("comms.sends", "wire "+text, string(raw), time.Hour); err != nil {
		t.Fatal(err)
	}
}

// A send that had reached its provider when KARMAX died, and has no row, is told
// as one that may have been made.
func TestATaskIsToldOfASendThatWasOnItsWay(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	for _, c := range []struct{ kind, turn, inDoubt string }{
		{agent.RequestChat, "req-wire", "- may or may not have been sent, look there first: to a-client: "},
		{agent.RequestAsk, agent.WorkflowTurn + "1", "- may or may not have been sent, by this turn or by something else, look there first: to a-client: "},
	} {
		t.Run(c.kind, func(t *testing.T) {
			rt := sessionRuntime(t)
			row := interruptedRequest(t, rt, "req-wire", c.kind)
			journalledTurn(t, rt, "evt-other", bus.EventCommsMessage, nil)
			onTheWire(t, rt, "the invoice", c.turn, comms.SendPending, true)
			onTheWire(t, rt, "the reminder", c.turn, comms.SendUnknown, true)
			onTheWire(t, rt, "never handed to the provider", c.turn, comms.SendPending, false)
			onTheWire(t, rt, "for somebody else", "evt-other", comms.SendPending, true)
			wentOut(t, rt, 1, "", "a-client", "the summary", c.turn)
			if !rt.recoverRequest(row) {
				t.Fatal("no task goes on with the request")
			}
			task, _, err := rt.store.GetTaskForRequest("req-wire")
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{"the invoice", "the reminder"} {
				if !strings.Contains(task.Progress, c.inDoubt+`"`+text+`"`) {
					t.Errorf("not told that %q may have been sent: %s", text, task.Progress)
				}
			}
			for _, text := range []string{"never handed to the provider", "for somebody else"} {
				if strings.Contains(task.Progress, text) {
					t.Errorf("told of %q: %s", text, task.Progress)
				}
			}
			if n := strings.Count(task.Progress, "the summary"); n != 1 {
				t.Errorf("told of the summary %d times: %s", n, task.Progress)
			}
		})
	}
}

// A request that its turn hands over with task.create brings what the turn had
// sent, as one that KARMAX hands over does.
func TestATaskMadeByTheTurnIsToldWhatTheTurnHadSent(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	rt := sessionRuntime(t)
	interruptedRequest(t, rt, "req-made", agent.RequestChat)
	journalledTurn(t, rt, "evt-made", bus.EventCommsMessage, map[string]any{"channel_id": "op-1", "content": "send it"})
	journalledTurn(t, rt, "evt-other", bus.EventCommsMessage, nil)
	for i, id := range []string{"req-made", "evt-made"} {
		wentOut(t, rt, 10*i, "", "a-client", "the invoice of "+id, id)
		wentOut(t, rt, 10*i+1, "", "somebody", "an answer beside "+id, "evt-other")
	}
	for _, id := range []string{"req-made", "evt-made"} {
		res, err := (&taskCreateTool{ref: &harnessRef{rt: rt}, agentID: "nexus"}).Execute(t.Context(), map[string]any{"goal": "send it all", "request": id})
		if err != nil || res.IsError {
			t.Fatalf("%v %v", err, res.Error)
		}
		task, found, err := rt.store.GetTaskForRequest(id)
		if err != nil || !found {
			t.Fatalf("no task owns %s: %v", id, err)
		}
		if !strings.Contains(handedOver(task.Progress), `- sent to a-client: "the invoice of `+id+`"`) {
			t.Errorf("%s: the task is not told of the invoice: %q", id, task.Progress)
		}
		if strings.Contains(task.Progress, "an answer beside") {
			t.Errorf("%s: told of others' messages: %q", id, task.Progress)
		}
	}
}

// A list that is cut keeps the newest and says that it was cut.
func TestATaskIsToldWhenTheListOfSendsIsCut(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	rt := sessionRuntime(t)
	row := interruptedRequest(t, rt, "req-long", agent.RequestChat)
	for i := range maxSentListed + 3 {
		wentOut(t, rt, i, "", "a-client", fmt.Sprintf("page %d.", i), "req-long")
		if _, err := rt.store.DB().Exec(`UPDATE channel_messages SET created_at = ? WHERE id = ?`,
			time.Now().Add(time.Duration(i-40)*time.Second).UTC().Format(time.DateTime), fmt.Sprintf("out-%03d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if !rt.recoverRequest(row) {
		t.Fatal("no task goes on with the request")
	}
	task, _, err := rt.store.GetTaskForRequest("req-long")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(task.Progress, "3 earlier sends that are not listed") || strings.Contains(task.Progress, "page 2.") ||
		!strings.Contains(task.Progress, "page 3.") || !strings.Contains(task.Progress, "page 22.") {
		t.Errorf("told: %s", task.Progress)
	}
}

// What went out before the task began is told in every round, for a later one may
// be in a new session.
func TestEveryRoundOfATaskIsToldWhatWentOutBeforeIt(t *testing.T) {
	rt := sessionRuntime(t)
	home := t.TempDir()
	script := `#!/bin/bash
while IFS= read -r line; do
  printf '%s\n' "$line" >> "` + home + `/given"
  echo "$$" >> "` + home + `/sessions"
  echo '{"type":"result","subtype":"success","is_error":false,"result":"Wrote the summary.\nSTATUS: working","num_turns":1,"duration_ms":10,"usage":{}}'
done
`
	if err := os.WriteFile(rt.cfg.Harness.Binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rt.cfg.Harness.Kinds = map[string]config.HarnessKindConfig{"task": {MaxTurns: 1}}
	rt.harness = rt.startHarness()
	t.Cleanup(func() { rt.harness.Shutdown() })
	row := interruptedRequest(t, rt, "req-rounds", agent.RequestChat)
	wentOut(t, rt, 1, "", "a-client", "here is the invoice", "req-rounds")
	if !rt.recoverRequest(row) {
		t.Fatal("no task goes on with the request")
	}
	for range 3 {
		task, _, err := rt.store.GetTaskForRequest("req-rounds")
		if err != nil {
			t.Fatal(err)
		}
		rt.runTaskRound(t.Context(), task)
	}
	given, _ := os.ReadFile(home + "/given")
	rounds := strings.Split(strings.TrimSpace(string(given)), "\n")
	if len(rounds) != 3 {
		t.Fatalf("%d rounds ran: %s", len(rounds), given)
	}
	pids, _ := os.ReadFile(home + "/sessions")
	if p := strings.Fields(string(pids)); p[0] == p[1] {
		t.Fatal("the second round was in the first one's session, the test proves nothing")
	}
	for i, r := range rounds {
		if n := strings.Count(r, "here is the invoice"); n != 1 {
			t.Errorf("round %d is told of the invoice %d times: %s", i+1, n, r)
		}
		if i > 0 && !strings.Contains(r, "Wrote the summary.") {
			t.Errorf("round %d is not told what the last one did: %s", i+1, r)
		}
	}
}
