package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/clock"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/scheduler"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

const oldJob = "0f6f3f8e-6f3c-4c55-9a53-1f1d9f3b7a10"

// parkedRig holds one reminder, one job and one task from before, and one of
// each that says it is the operator's.
func parkedRig(t *testing.T) (*KarmaxRuntime, *[]string) {
	t.Helper()
	gateOn(t)
	rt, _ := criticalRuntime(t, policy.Default())
	rt.people = peopleOver(t, rt.store, identity.ModeOn, installOperator)
	rt.clock = clock.New(rt.store, rt.bus, "", zap.NewNop())
	rt.scheduler = scheduler.New(rt.store, rt.bus, zap.NewNop())
	var sent []string
	rt.reportOperator = func(text string) error {
		sent = append(sent, text)
		return rt.store.SaveChannelMessage(store.StoredChannelMessage{ID: uuid.NewString(), ChannelID: ownJID, ChannelType: "whatsapp", Direction: "outbound", Content: text})
	}
	mine := circle.Own(t.Context(), circle.ByApp)
	for id, payload := range map[string]map[string]any{"old": {"prompt": "call the bank"}, "new": circle.Carry(mine, map[string]any{"prompt": "x"})} {
		if err := rt.store.SetTimer(store.Timer{ID: id, Kind: string(bus.EventTimerFired), AgentID: "nexus", FireAt: time.Now().Add(-time.Minute), Payload: payload}); err != nil {
			t.Fatal(err)
		}
	}
	if err := rt.scheduler.AddJob(scheduler.ScheduledJob{ID: oldJob, Name: "digest", Cron: "0 9 * * *", AgentID: "nexus", Enabled: true, Payload: map[string]any{"prompt": "send the digest"}}); err != nil {
		t.Fatal(err)
	}
	for _, task := range []store.Task{{ID: "old-task", Title: "Book the flight", Goal: "book it"}, {ID: "new-task", Title: "n", Goal: "n", Circle: circle.Stored(mine)}} {
		task.AgentID, task.Status = "nexus", store.TaskOpen
		if _, err := rt.store.CreateTask(task); err != nil {
			t.Fatal(err)
		}
	}
	return rt, &sent
}

func parkedKinds(t *testing.T, rt *KarmaxRuntime) string {
	t.Helper()
	all, err := ParkedIn(rt.store)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range all {
		out = append(out, p.Kind)
	}
	return strings.Join(out, " ")
}

func operatorSays(text string, after time.Duration) bus.Event {
	evt := wrote("whatsapp", "wa", ownJID, ownJID)
	evt.ID = uuid.NewString()
	evt.Payload["audience"], evt.Payload["content"], evt.Payload[comms.PayloadAddressedToUs] = "dm", text, true
	evt.Timestamp = time.Now().Add(after)
	return evt
}

func TestWhatDoesNotSayWhoSetItIsHeldAndListedOnce(t *testing.T) {
	rt, sent := parkedRig(t)
	if got := parkedKinds(t, rt); got != "timer job task" {
		t.Fatalf("parked: %q", got)
	}
	rt.holdParked()
	due, err := rt.dueTasks()
	if err != nil || len(due) != 1 || due[0].ID != "new-task" {
		t.Errorf("due tasks: %+v, %v", due, err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	rt.clock.Start(ctx)
	fired := func(id string) bool {
		left, _ := rt.store.PendingTimers("", 100)
		for _, x := range left {
			if x.ID == id {
				return false
			}
		}
		return true
	}
	for i := 0; i < 200 && !fired("new"); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !fired("new") || fired("old") {
		t.Errorf("fired: the new one %v, the old one %v", fired("new"), fired("old"))
	}
	if err := rt.scheduler.RunJobNow(oldJob); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if j := rt.scheduler.ListJobs(); len(j) != 1 || j[0].RunCount != 0 || !j[0].Enabled {
		t.Errorf("the old job ran or is gone: %+v", j)
	}
	now := time.Now()
	for _, at := range []time.Duration{0, time.Hour, 71 * time.Hour} {
		if err := rt.tellParked(now.Add(at)); err != nil {
			t.Fatal(err)
		}
	}
	if len(*sent) != 1 || !strings.Contains((*sent)[0], "call the bank") || !strings.Contains((*sent)[0], "Book the flight") || !strings.Contains((*sent)[0], "digest") {
		t.Fatalf("told: %q", *sent)
	}
	for _, at := range []time.Duration{73, 100, 1000} {
		if err := rt.tellParked(now.Add(at * time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if len(*sent) != 2 || parkedKinds(t, rt) != "timer job task" {
		t.Errorf("told %d times; still parked: %q", len(*sent), parkedKinds(t, rt))
	}
}

func TestAListThatDidNotGoOutIsSentAgain(t *testing.T) {
	rt, sent := parkedRig(t)
	works := rt.reportOperator
	rt.reportOperator = func(string) error { return errors.New("offline") }
	if rt.tellParked(time.Now()) == nil {
		t.Fatal("a failed send counts as told")
	}
	rt.reportOperator = works
	if err := rt.tellParked(time.Now()); err != nil || len(*sent) != 1 {
		t.Errorf("sent %d, %v", len(*sent), err)
	}
}

func TestAPlainYesToTheListRunsAllOfIt(t *testing.T) {
	for _, word := range []string{"yes", "Carry on.", "carry on all", "ok"} {
		rt, _ := parkedRig(t)
		if err := rt.tellParked(time.Now().Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
		if !rt.parkedMessage(operatorSays(word, time.Minute)) || parkedKinds(t, rt) != "" {
			t.Errorf("%q: still parked: %q", word, parkedKinds(t, rt))
		}
		if due, _ := rt.dueTasks(); len(due) != 2 {
			t.Errorf("%q: %d tasks due", word, len(due))
		}
		if j := rt.scheduler.ListJobs(); len(j) != 1 || jobParked(j[0]) {
			t.Errorf("%q: the job in memory is still held", word)
		}
	}
}

func TestSingleOnesAndNo(t *testing.T) {
	rt, sent := parkedRig(t)
	if err := rt.tellParked(time.Now()); err != nil {
		t.Fatal(err)
	}
	if reply, ok := rt.chatCommand("carry on 1 and 9"); !ok || !strings.Contains(reply, "Going on: 1.") || !strings.Contains(reply, "Not on the list: 9") {
		t.Errorf("reply %q, %v", reply, ok)
	}
	if got := parkedKinds(t, rt); got != "job task" {
		t.Errorf("parked: %q", got)
	}
	if _, ok := rt.chatCommand("leave all"); !ok || parkedKinds(t, rt) != "job task" {
		t.Error("a no took something away")
	}
	if err := rt.tellParked(time.Now().Add(1000 * time.Hour)); err != nil || len(*sent) != 1 {
		t.Errorf("asked again after a no: %d, %v", len(*sent), err)
	}
	if _, ok := rt.chatCommand("carry on 2"); !ok || parkedKinds(t, rt) != "task" {
		t.Errorf("what was left cannot go on: %q", parkedKinds(t, rt))
	}
	if _, ok := rt.chatCommand("yes"); ok {
		t.Error("a plain yes in the app was taken for the list")
	}
}

func TestAYesToSomethingElseIsNotForTheList(t *testing.T) {
	say := func(rt *KarmaxRuntime, text string) {
		if err := rt.store.SaveChannelMessage(store.StoredChannelMessage{ID: uuid.NewString(), ChannelID: ownJID, ChannelType: "whatsapp", Direction: "outbound", Content: text}); err != nil {
			t.Fatal(err)
		}
	}
	for name, evt := range map[string]func(rt *KarmaxRuntime) bus.Event{
		"something was sent after it": func(rt *KarmaxRuntime) bus.Event {
			say(rt, "Shall I book the table?")
			return operatorSays("yes", time.Minute)
		},
		"written before it": func(*KarmaxRuntime) bus.Event { return operatorSays("yes", -time.Hour) },
		"a colleague": func(*KarmaxRuntime) bus.Event {
			e := operatorSays("carry on all", time.Minute)
			o := wrote("whatsapp", "wa", testOutsider, testOutsider)
			o.ID, o.Timestamp = e.ID, e.Timestamp
			o.Payload["audience"], o.Payload["content"] = "dm", "carry on all"
			return o
		},
		"the operator in a group": func(*KarmaxRuntime) bus.Event {
			o := wrote("whatsapp", "wa", testGroup, ownJID)
			o.ID = uuid.NewString()
			o.Payload["audience"], o.Payload["content"] = "group", "carry on all"
			return o
		},
		"other words": func(*KarmaxRuntime) bus.Event { return operatorSays("yes, and what is the weather?", time.Minute) },
	} {
		rt, _ := parkedRig(t)
		if err := rt.tellParked(time.Now()); err != nil {
			t.Fatal(err)
		}
		if rt.parkedMessage(evt(rt)) || parkedKinds(t, rt) != "timer job task" {
			t.Errorf("%s: it was taken: %q", name, parkedKinds(t, rt))
		}
	}
}

func TestParkedWorkDoesNotBlockWhatIsBehindIt(t *testing.T) {
	rt, _ := parkedRig(t)
	for i := range 80 {
		if _, err := rt.store.CreateTask(store.Task{ID: fmt.Sprint("t", i), AgentID: "nexus", Title: "x", Goal: "x", Status: store.TaskOpen}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rt.store.CreateTask(store.Task{ID: "last", AgentID: "nexus", Title: "x", Goal: "x", Status: store.TaskOpen, Circle: circle.Stored(circle.Own(t.Context(), circle.ByApp))}); err != nil {
		t.Fatal(err)
	}
	if due, err := rt.dueTasks(); err != nil || len(due) != 2 {
		t.Errorf("%d due, %v", len(due), err)
	}
}

func TestWithPeopleOffNothingIsHeld(t *testing.T) {
	rt, sent := parkedRig(t)
	circle.SetGate(false, nil)
	rt.holdParked()
	rt.startParked(t.Context())
	due, _ := rt.dueTasks()
	if rt.clock.Hold != nil || rt.scheduler.Hold != nil || len(due) != 2 || len(*sent) != 0 {
		t.Error("something is held or told with people off")
	}
	if rt.parkedMessage(operatorSays("carry on all", time.Minute)) {
		t.Error("a message was taken with people off")
	}
}

func TestAMissingLoginIsToldOnceADay(t *testing.T) {
	t.Setenv(circleLoginEnv, "")
	rt, sent := parkedRig(t)
	rt.tellNoLogin()
	rt.tellNoLogin()
	if len(*sent) != 1 || !strings.Contains((*sent)[0], circleLoginEnv) {
		t.Errorf("told %q", *sent)
	}
}

// The preview reads a database it cannot write to.
func TestThePreviewShowsWhatWouldChange(t *testing.T) {
	t.Setenv("KARMAX_RECIPES_DIR", t.TempDir())
	path := t.TempDir() + "/k.db"
	s, err := store.New(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTask(store.Task{ID: "a", AgentID: "n", Title: "Book the flight", Goal: "g", Status: store.TaskOpen}); err != nil {
		t.Fatal(err)
	}
	for _, chat := range []string{ownJID, testGroup} {
		if err := s.SaveChannelMessage(store.StoredChannelMessage{ID: chat, ChannelID: chat, ChannelType: "whatsapp", Direction: "inbound", Content: "SECRET WORDS"}); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	ro, err := store.OpenReadOnly(path, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	cfg := &config.KarmaxConfig{}
	cfg.Comms.Channels = []config.ChannelConfig{{ID: "wa", Type: "whatsapp"}}
	cfg.Webhooks.Routes = []config.WebhookRouteConfig{{Path: "/open"}, {Path: "/signed", Secret: "s", SignatureHeader: "X"}}
	env := func(k string) string { return map[string]string{"WHATSAPP_OPERATOR_CHATS": installOperator}[k] }
	var b strings.Builder
	if err := PreviewPeople(&b, ro, cfg, []loopkit.Loop{{Name: "greeter", Events: []string{"comms.message"}}}, env, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	for _, want := range []string{"MISSING", ownJID + ": yours, as now", testGroup + ": a group's", "Book the flight", "greeter: on comms.message", "/open"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "/signed") || strings.Contains(got, "SECRET WORDS") {
		t.Errorf("it shows too much:\n%s", got)
	}
}

// A run that waited since before the switch keeps what woke it, and goes on
// with it once the operator says so.
func TestARunThatWaitedFromBeforeIsHeldWithItsResult(t *testing.T) {
	rt, _ := parkedRig(t)
	base := loopRuntime(t)
	rt.pending, rt.cfg, rt.memory, rt.loopDefaultAgent = base.pending, base.cfg, base.memory, base.loopDefaultAgent
	seen := make(chan circle.Circle, 1)
	rt.loopkitLoops = map[string]loopkit.Loop{"l": {Name: "l", Run: func(ctx context.Context, kit loopkit.Kit) error {
		res, err := kit.Await(ctx, "w", loopkit.AwaitSpec{Event: "deploy.done"})
		if err == nil && res["title"] == "x" {
			c, _ := circle.From(kit.(*loopKit).whose(ctx))
			seen <- c
		}
		return err
	}}}
	if err := rt.store.ArmWaiter(store.Waiter{ID: "w1", ExecutionID: "e1", Loop: "l", Step: "w", EventKind: "deploy.done"}); err != nil {
		t.Fatal(err)
	}
	rt.resolveWaiters(t.Context(), "evt-1", "deploy.done", map[string]any{"title": "x"})
	time.Sleep(100 * time.Millisecond)
	if got := parkedKinds(t, rt); got != "timer job task wait" || len(seen) != 0 {
		t.Fatalf("parked %q, ran %d", got, len(seen))
	}
	// Nor does a restart start it, though its trigger is open.
	rt.replayLoopTriggers(t.Context())
	time.Sleep(100 * time.Millisecond)
	if got := parkedKinds(t, rt); got != "timer job task wait" || len(seen) != 0 {
		t.Fatalf("after a restart: parked %q, ran %d", got, len(seen))
	}
	if err := rt.unpark(Parked{Kind: parkedWait, ID: "w1"}); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-seen:
		if !c.Own() {
			t.Errorf("it goes on as %q", c.Kind)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it does not go on")
	}
}

func TestATriggersOwnFieldsCannotBePosted(t *testing.T) {
	gateOn(t)
	evt := bus.NewEvent("form.sent", "", map[string]any{"event_kind": "timer.fired", bus.PayloadRun: `{"circle":"x"}`,
		bus.PayloadCause: "operator"}).By(bus.CauseNobody)
	k := &loopKit{rt: &KarmaxRuntime{log: zap.NewNop()}, loopName: "l", trigger: eventTrigger(evt)}
	if _, waited := k.waited(); waited || k.triggerKind() != "form.sent" || k.circle().Kind != circle.Unknown {
		t.Errorf("kind %q, circle %q", k.triggerKind(), k.circle().Kind)
	}
}

// Without the login nothing can read a chat: that is no failure, and the next
// run with it reads what was said meanwhile.
func TestMemoryWaitsForTheLogin(t *testing.T) {
	rt := memoryRuntime(t)
	o := &oneChat{at: time.Now().Add(-time.Hour)}
	env := map[string]string{"KARMAX_GCHAT_MEMORY_SINCE": time.Now().AddDate(0, 0, -2).Format("2006-01-02")}
	asked, login := 0, false
	var loop loopkit.Loop
	gchatMemory.start(chatMemoryDeps{Store: rt.store, Memory: o, Getenv: func(k string) string { return env[k] }, Home: t.TempDir(),
		Extract: func(ctx context.Context, key, _ string) (string, error) {
			if !login {
				_, err := (&circleHost{}).cut(circle.Own(ctx, circle.ByUpkeep), key, "extract", "x")
				return "", err
			}
			asked++
			return `{"ops":[]}`, nil
		},
		Log: zap.NewNop(), Covered: newMemorySync(), Register: func(l loopkit.Loop) { loop = l }}, o, nil, nil)
	if err := loop.Run(t.Context(), quietKit{}); err != nil {
		t.Fatalf("a missing login fails the loop: %v", err)
	}
	login = true
	if err := loop.Run(t.Context(), quietKit{}); err != nil || asked == 0 {
		t.Errorf("what was said was not read later: asked %d, %v", asked, err)
	}
}
