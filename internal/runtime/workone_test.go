package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workclaim"
)

// No test reaches the fleet on the machine it runs on.
func init() { fleetFollowupFor = func() fleetFollowup { return nil } }

type fakeFleet struct {
	sent      []string
	err       error
	threadErr error
}

func (f *fakeFleet) Thread(context.Context, string) ([]string, error) {
	if f.threadErr != nil {
		return nil, f.threadErr
	}
	return f.sent, nil
}

func (f *fakeFleet) Followup(_ context.Context, task, from, text string) error {
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, task+" from "+from+": "+text)
	return nil
}

// A fleet owner gets news as a follow-up of its task, with where it came
// from and where an answer goes; without a way to the fleet, there is none.
func TestAFleetOwnerGetsAFollowup(t *testing.T) {
	c := newClaims(t, "on", "1")
	m := workclaim.Message{ID: "wd_1", Kind: workclaim.Event, Item: "w_1", Event: "e1", Say: "Something new came in for work you have.",
		From: "dana", Where: "slack channel chat ops", Chat: "conv:slack:C1", Thread: "171.2", Ask: true}
	to := work.Owner{Kind: work.Fleet, Sessions: []string{"20261224-a"}}
	if err := (workOwners{c.rt}).Give(t.Context(), to, m); !errors.Is(err, workclaim.ErrNoWay) {
		t.Fatalf("without the fleet: %v", err)
	}
	f := &fakeFleet{}
	c.rt.work.fleet = f
	if err := (workOwners{c.rt}).Give(t.Context(), to, m); err != nil || len(f.sent) != 1 {
		t.Fatalf("%v %q", err, f.sent)
	}
	for _, want := range []string{"20261224-a from karmax", "An answer is expected", "conv:slack:C1", "thread 171.2", "From: dana", "karmax work show w_1"} {
		if !strings.Contains(f.sent[0], want) {
			t.Errorf("no %q in %q", want, f.sent[0])
		}
	}
	m.Info, m.Ask, m.ID = true, false, "wd_2"
	_ = (workOwners{c.rt}).Give(t.Context(), to, m)
	if !strings.Contains(f.sent[1], "no answer is right") {
		t.Errorf("for information: %q", f.sent[1])
	}
	m.Kind = workclaim.Stop
	if err := (workOwners{c.rt}).Give(t.Context(), to, m); !errors.Is(err, workclaim.ErrNoWay) {
		t.Errorf("a stop: %v", err)
	}
}

// Sessions of matters are bounded: past the bound an idle one closes, and
// when none is idle the turn goes to the agent's main session.
func TestSessionsOfMattersAreBounded(t *testing.T) {
	idle := map[string]bool{}
	var closed []string
	m := &matterSessions{max: 2, close: func(k string) bool {
		if idle[k] {
			closed = append(closed, k)
		}
		return idle[k]
	}}
	if !m.admit("a") || !m.admit("b") || !m.admit("a") {
		t.Fatal("within the bound")
	}
	if m.admit("c") {
		t.Fatal("none idle, yet c got one")
	}
	idle["b"] = true
	if !m.admit("c") || len(closed) != 1 || closed[0] != "b" {
		t.Fatalf("closed %q", closed)
	}
	if (*matterSessions)(nil).admit("a") || (&matterSessions{}).admit("a") {
		t.Error("no bound, yet a session")
	}
}

func TestWorkOneOptions(t *testing.T) {
	env := map[string]string{"KARMAX_WORK_TAKE_UP": "45m", "KARMAX_WORK_ANSWER_WAIT": "soon", "KARMAX_WORK_SESSIONS": "0"}
	take, answer, n, unread := workOneOptions(func(k string) string { return env[k] })
	if take.Minutes() != 45 || answer != 2*time.Minute || n != 0 || len(unread) != 1 || unread[0] != "KARMAX_WORK_ANSWER_WAIT" {
		t.Errorf("%v %v %d %q", take, answer, n, unread)
	}
	if _, _, n, _ := workOneOptions(func(string) string { return "" }); n != workSessionsDefault {
		t.Errorf("default sessions %d", n)
	}
}

func TestWhoWaitsForAnAnswer(t *testing.T) {
	for text, want := range map[string]bool{"can you send the deck?": true, "thanks, got it": false} {
		if asksSomething(text, "slack channel chat ops") != want {
			t.Errorf("%q", text)
		}
	}
	if !asksSomething("hello", "whatsapp dm chat dana") {
		t.Error("a direct chat waits")
	}
}

// Today's route is silent on what an owner has, acts on what nobody owns,
// and, with claims off, acts on everything and writes nothing.
func TestTodaysRouteAsksWhoActs(t *testing.T) {
	evt := func(id string) bus.Event { return bus.Event{ID: id, Kind: bus.EventCommsMessage, AgentID: "nexus"} }
	c := newClaims(t, "on", "1")
	owned := c.item(work.Actor{Kind: work.Task, Session: c.task(store.TaskOpen).ID})
	free := c.item(work.Actor{})
	desk := c.rt.workDesk()
	desk.Arrived(t.Context(), workclaim.Arrival{Event: "w1", Log: "b1", Item: owned.ID, What: "a comment", Handler: work.Actor{Kind: work.Orchestrator, Session: "b1"}})
	desk.Arrived(t.Context(), workclaim.Arrival{Event: "w2", Log: "b2", Item: free.ID, What: "a comment", Handler: work.Actor{Kind: work.Orchestrator, Session: "b2"}})
	if c.rt.workActs(nil, evt("b1")) {
		t.Error("today's route acts on what the task has")
	}
	if !c.rt.workActs(nil, evt("b2")) {
		t.Error("today's route is silent on what nobody owns")
	}
	if !c.rt.workActs(nil, bus.Event{ID: "b3", Kind: bus.EventScheduledJob}) {
		t.Error("a job's turn waits for an owner")
	}

	off := newClaims(t, "on", "")
	unreached := c.item(work.Actor{Kind: work.Task, Session: "gone"})
	desk.Arrived(t.Context(), workclaim.Arrival{Event: "w4", Log: "b4", Item: unreached.ID, What: "a comment", Handler: work.Actor{Kind: work.Orchestrator, Session: "b4"}})
	if !c.rt.workActs(nil, evt("b4")) || !strings.Contains(c.rt.workNote(evt("b4")), "could not be reached") {
		t.Errorf("an owner that cannot be reached: today's route is silent, or does not name them: %q", c.rt.workNote(evt("b4")))
	}
	if !off.rt.workActs(nil, evt("b1")) || off.rt.workNote(evt("b1")) != "" {
		t.Error("claims off: today's route does not act as before")
	}
	if rows, err := off.rt.store.KVList("workactor"); err != nil || len(rows) != 0 {
		t.Errorf("claims off wrote %d rows: %v", len(rows), err)
	}
}

// A follow-up given again after a crash is looked for first: found, it is
// not sent twice; when fleetd cannot say, it is not sent, and the route acts.
func TestAFollowupIsNotGivenTwice(t *testing.T) {
	c := newClaims(t, "on", "1")
	f := &fakeFleet{}
	c.rt.work.fleet = f
	to := work.Owner{Kind: work.Fleet, Sessions: []string{"20261224-a"}}
	m := workclaim.Message{ID: "wd_9", Kind: workclaim.Event, Item: "w_1", Event: "e1", Say: "news"}
	for range 3 {
		if err := (workOwners{c.rt}).Give(t.Context(), to, m); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.sent) != 1 || !strings.Contains(f.sent[0], "[karmax delivery wd_9]") {
		t.Fatalf("sent %q", f.sent)
	}
	f.threadErr = errors.New("fleetd is down")
	if err := (workOwners{c.rt}).Give(t.Context(), to, m); !errors.Is(err, workclaim.ErrNoWay) || len(f.sent) != 1 {
		t.Errorf("fleetd down: %v, sent %d", err, len(f.sent))
	}
	m.ID = "wd_10"
	if err := (workOwners{c.rt}).Give(t.Context(), to, m); err != nil || len(f.sent) != 2 {
		t.Errorf("a first try waits for nothing: %v, sent %d", err, len(f.sent))
	}
}

// The owner's own state says whether it has begun on a question: a turn of
// the orchestrator that runs on the delivery has; one that ended has not
// answered; none yet has not begun. A task that ended is gone.
func TestWhatAnOwnerIsDoingWithAQuestion(t *testing.T) {
	rt := workRuntime(t)
	ctx := t.Context()
	main := work.Item{Owner: work.Owner{Kind: work.Orchestrator, Sessions: []string{"main/a"}}}
	if got := rt.workUptake(ctx, main, "wd_1", time.Now()); got != workclaim.NotBegun {
		t.Errorf("no turn: %d", got)
	}
	if ok, err := rt.store.StartAgentTurn(store.AgentTurn{ID: "t-1", AgentID: "a", EventID: "work:wd_1", EventKind: "k", EventJSON: "{}", StartedAt: time.Now()}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if got := rt.workUptake(ctx, main, "wd_1", time.Now()); got != workclaim.Working {
		t.Errorf("running: %d", got)
	}
	if err := rt.store.FinishAgentTurn("work:wd_1", store.TurnOK, ""); err != nil {
		t.Fatal(err)
	}
	if got := rt.workUptake(ctx, main, "wd_1", time.Now()); got != workclaim.Gone {
		t.Errorf("ended: %d", got)
	}

	made, err := rt.store.CreateTask(store.Task{AgentID: "a", Title: "x", Goal: "x"})
	if err != nil {
		t.Fatal(err)
	}
	task := work.Item{Owner: work.Owner{Kind: work.Task, Sessions: []string{made.ID}}}
	given := time.Now()
	if got := rt.workUptake(ctx, task, "wd_2", given); got != workclaim.NotBegun {
		t.Errorf("task, no round: %d", got)
	}
	if !rt.taskRounds.start(made.ID) {
		t.Fatal("no round")
	}
	if got := rt.workUptake(ctx, task, "wd_2", given); got != workclaim.Working {
		t.Errorf("task, a round since: %d", got)
	}
	rt.taskRounds.done(made.ID)
	if err := rt.store.SetTaskStatus(made.ID, store.TaskDone); err != nil {
		t.Fatal(err)
	}
	if got := rt.workUptake(ctx, task, "wd_2", given); got != workclaim.Gone {
		t.Errorf("task, done: %d", got)
	}
	if workBeginWait(func(string) string { return "off" }) >= 0 || workBeginWait(func(string) string { return "90s" }) != 90*time.Second || workBeginWait(func(string) string { return "" }) != time.Minute {
		t.Error("KARMAX_WORK_BEGIN_WAIT")
	}
}
