package runtime

import (
	"context"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workroute"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

func lentNames(rt *KarmaxRuntime, evt bus.Event) (names []string) {
	for _, t := range rt.operatorTurnTools(evt) {
		names = append(names, t.Manifest().Name)
	}
	return names
}

// With KARMAX_PEOPLE on, who wrote decides, not whose chat it is: somebody else
// in the operator's own chat approves nothing, by the tool or by the record.
func TestAnApprovalAsksWhoSentIt(t *testing.T) {
	a := newAsks(t, "shadow")
	id := a.askMap()
	people, err := newPeople(func(string) string { return "on" }, a.rt.who, a.rt.store, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	a.rt.people = people
	ag, _ := a.rt.agents.Get("main")
	ag.SetPeople(people)

	guest := a.said(ownChat)
	guest.Payload["sender_jid"], guest.Payload["sender_id"] = "15550177@s.whatsapp.net", "15550177"
	if names := lentNames(a.rt, guest); slices.Contains(names, "proposal.decide") {
		t.Errorf("somebody else in the operator's chat is lent %v", names)
	}
	if _, err := a.w.decide(t.Context(), guest, id, "approve", ""); err == nil {
		t.Error("somebody else in the operator's chat changed the record")
	}
	// The record is decided before the operator's turn is lent its tools:
	// lending them decides from the message at once (proposalDecideTool.first)
	// the first time an event id is seen in this process, and the ids of
	// said() repeat across tests, so the other order passed or failed by
	// which tests ran before.
	own := a.said(ownChat)
	if _, err := a.w.decide(t.Context(), own, id, "approve", ""); err != nil {
		t.Errorf("the operator: %v", err)
	}
	if names := lentNames(a.rt, own); !slices.Contains(names, "proposal.decide") {
		t.Errorf("the operator is lent only %v", names)
	}
	if got := a.status(id); got != "executed" {
		t.Errorf("the operator's yes: %s", got)
	}
}

// Lanes give a turn several messages. An answer is read from the newest alone:
// what an earlier one quotes is nobody's yes.
func TestATurnOverSeveralMessagesApprovesByOneOfThem(t *testing.T) {
	a := newAsks(t, "shadow")
	id := a.askMap()
	evt := a.said(ownChat)
	yes, _ := evt.Payload["content"].(string)
	evt.Payload["content"] = yes + "\nwhat is this about"
	evt.Meta = map[string]string{bus.MetaOwnWords: "what is this about"}
	if got := a.approve(evt, id); got == "done" {
		t.Error("an earlier message's words approved it")
	}
	if evt.Payload["content"] != yes+"\nwhat is this about" {
		t.Error("the turn lost what the messages say")
	}
	evt = a.said(ownChat)
	evt.Meta = map[string]string{bus.MetaOwnWords: evt.Payload["content"].(string)}
	evt.Payload["content"] = "good morning\n" + evt.Meta[bus.MetaOwnWords]
	if got := a.approve(evt, id); got != "done" {
		t.Errorf("the newest message's yes: %s", got)
	}
}

// A turn's lane is keyed by the item the router chose, and the reader that
// comes to the event later neither moves it nor asks again. An event the
// model did not answer about is on an item of its own in the record, and on
// none in its lane.
func TestLanesUseTheItemRoutingChose(t *testing.T) {
	t.Setenv("KARMAX_WORK", "on")
	rt := workRuntime(t)
	asked, down := 0, false
	router := workroute.New(rt.workRecord(), rt.store, workroute.Options{Decide: func(_ context.Context, _ any, qs loopkit.Questions) (*loopkit.Decision, error) {
		asked++
		if down {
			return nil, http.ErrServerClosed
		}
		d := &loopkit.Decision{Answers: map[string]loopkit.Answer{}}
		for id := range qs {
			d.Answers[id] = loopkit.Answer{Noul: 0.02}
		}
		d.Answers["item"] = loopkit.Answer{Choice: "new"}
		return d, nil
	}})
	resolve := itemResolver(router.Route, zap.NewNop())
	one, two, three := message("chat-a", "m1", "the lift is broken"), message("chat-a", "m2", "is the lift fixed"), message("chat-a", "m3", "and the door")
	for _, evt := range []bus.Event{one, two, three} {
		down = evt.ID == three.ID
		item := resolve(t.Context(), evt)
		if want := rt.itemOf(evt.ID); want == "" || down && item != "" || !down && item != want {
			t.Fatalf("the lane's item is %q, on record %q", item, want)
		}
		before := asked
		ev, _ := workroute.FromBus(evt)
		if r, err := router.Route(t.Context(), ev); err != nil || !r.Repeat || r.Placed.Item.ID != rt.itemOf(evt.ID) || asked != before {
			t.Errorf("placed again: %+v %v, asked %d times more", r, err, asked-before)
		}
	}
	if got := resolve(t.Context(), bus.NewEvent(bus.EventScheduledJob, packAgent, nil)); got != "" {
		t.Errorf("a job run is on %q", got)
	}
}

func TestAPanickingOrFailingRouterCostsNoTurn(t *testing.T) {
	for name, route := range map[string]func(context.Context, workroute.Event) (workroute.Result, error){
		"panics": func(context.Context, workroute.Event) (workroute.Result, error) { panic("x") },
		"fails": func(context.Context, workroute.Event) (workroute.Result, error) {
			return workroute.Result{}, http.ErrServerClosed
		},
	} {
		if got := itemResolver(route, zap.NewNop())(t.Context(), message("chat-a", "m1", "hello")); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// An account's event may be on record under another id than the bus gives it (a
// name in capitals, one that recurs, a long key). A task knows its request by
// the bus's, and has to find the same item.
func TestATaskFindsTheItemOfAnAccountsEvent(t *testing.T) {
	t.Setenv("KARMAX_WORK", "on")
	rt := workRuntime(t)
	evt := sources.Event{Source: "github", Account: "Alpha", Type: "pull_request", Key: "pr-7-opened", Title: "Fix the lift",
		Data: map[string]any{"repo": "alpha/lift", "number": 7}}.BusEvent(packAgent)
	ev, skip := workroute.FromBus(evt)
	if skip != "" || ev.ID == evt.ID {
		t.Fatalf("the two ids are the same: %q %q", ev.ID, skip)
	}
	r, err := workroute.New(rt.workRecord(), rt.store, workroute.Options{}).Route(t.Context(), ev)
	if err != nil {
		t.Fatal(err)
	}
	if got := rt.itemOf(evt.ID); got == "" || got != r.Placed.Item.ID {
		t.Errorf("the task's item is %q, routed to %q", got, r.Placed.Item.ID)
	}
}

// Memory, packs and routing keep one record, with one install's id.
func TestThereIsOneRecordOfWork(t *testing.T) {
	st, f := packStore(t)
	rt, _ := packRig(t, st, f)
	rt.cfg.Karmax.DataDir = t.TempDir()
	setPacks(t)
	h := rt.newMemoryHost(nil)
	h.jobs()
	if h.record == nil || h.record != rt.workRecord() || rt.packHandler().Work != work.Service(rt.workRecord()) {
		t.Error("more than one record of work")
	}
}

func TestMemorysQuestionsAreCountedAsItsOwn(t *testing.T) {
	rt, _ := jevRuntime(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"m","usage":{"input_tokens":50},"answers":{"q":{"type":"noul","noul":0.9}}}`)
	})
	if _, err := rt.memoryDecider()(t.Context(), "x", loopkit.Questions{"q": loopkit.Noul("?").When("yes", "no")}); err != nil {
		t.Fatal(err)
	}
	if got := rt.jevCalls(t); got["capture"] != 1 || got["decisions"] != 0 {
		t.Errorf("counted %v", got)
	}
	if (&KarmaxRuntime{}).memoryDecider() != nil {
		t.Error("without a model there is something that judges")
	}
}
