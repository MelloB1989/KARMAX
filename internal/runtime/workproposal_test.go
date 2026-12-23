package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

const (
	mapped  = "chat:conv:gchat:spaces/x"
	ownChat = "op@chat"
)

// asks is a daemon with an operator who has a chat, and one open item of a
// chat nobody has mapped.
type asks struct {
	*testing.T
	rt    *KarmaxRuntime
	api   http.Handler
	w     *workProposals
	now   time.Time
	item  work.Item
	shown []builtin.MirrorEvent
	n     int
}

func newAsks(t *testing.T, mode string) *asks {
	t.Helper()
	t.Setenv("KARMAX_WORK", mode)
	t.Setenv("KARMAX_WORK_CLAIMS", "1")
	rt := selfcareRuntime(t)
	rt.agents = agent.NewRegistry(rt.bus, rt.store, zap.NewNop())
	ag, err := rt.agents.Register(agent.AgentDef{ID: "main", Name: "Test", Provider: "none", Model: "none"},
		memory.NewFactory(t.TempDir(), rt.store, zap.NewNop()).For("main", ""), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ag.SetOperatorChats([]string{ownChat})
	rt.api = api.New("127.0.0.1:0", 0, "full", "browser", nil, rt.store, nil, nil, rt.cfg, zap.NewNop())
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	rt.startWork(ctx)
	a := &asks{T: t, rt: rt, api: rt.api.Handler(), w: rt.workAsks(), now: time.Now()}
	a.w.now = func() time.Time { return a.now }
	p, err := rt.workRecord().Create(ctx, work.Event{ID: "e1", Title: "the lift is broken", What: "message",
		Arrival: work.Arrival{Chats: []string{mapped}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.item = p.Item
	builtin.SetMirrorHook(func(ev builtin.MirrorEvent) { a.shown = append(a.shown, ev) })
	t.Cleanup(func() { builtin.SetMirrorHook(nil) })
	return a
}

// post is a request with the operator's full token, which every session has.
func (a *asks) post(path, body string) (int, map[string]any) {
	a.Helper()
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer full")
	w := httptest.NewRecorder()
	a.api.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (a *asks) ask(path, body string) string {
	a.Helper()
	code, out := a.post(path, body)
	asked, _ := out["asked"].(map[string]any)
	id, _ := asked["proposal"].(string)
	if code != http.StatusAccepted || id == "" {
		a.Fatalf("%s %s: %d %v", path, body, code, out)
	}
	return id
}

func (a *asks) askMap() string {
	a.Helper()
	return a.ask("/api/work/map", `{"ref":"`+mapped+`","boundary":"alpha","by":{"kind":"task","session":"t1"}}`)
}

// said is a message in a chat, as the comms manager publishes it, a minute on.
func (a *asks) said(chat string) bus.Event {
	a.n++
	a.now = a.now.Add(time.Minute)
	id := "m" + string(rune('0'+a.n))
	e := bus.NewEvent(bus.EventCommsMessage, "main", map[string]any{"channel_id": chat, "karmax_channel_id": "wa",
		"message_id": id, "content": "yes, approve it", "timestamp": a.now})
	e.ID, e.Timestamp = comms.InboundEventID("wa", id), a.now
	return e
}

// approve is what the turn that evt started does with a yes.
func (a *asks) approve(evt bus.Event, id string) string {
	a.Helper()
	for _, tool := range a.rt.operatorTurnTools(evt) {
		if tool.Manifest().Name == "proposal.decide" {
			res, err := tool.Execute(a.Context(), map[string]any{"id": id, "decision": "approve"})
			if err != nil {
				a.Fatal(err)
			}
			if res.IsError {
				return "refused"
			}
			return "done"
		}
	}
	return "no tool"
}

func (a *asks) boundary() string {
	a.Helper()
	b, err := a.rt.workRecord().Boundary(a.Context(), work.Arrival{Chats: []string{mapped}})
	if err != nil {
		a.Fatal(err)
	}
	return b
}

func (a *asks) status(id string) string {
	a.Helper()
	p, err := a.rt.store.GetProposal(id)
	if err != nil || p == nil {
		a.Fatal(p, err)
	}
	return p.Status
}

func TestTheOperatorApprovesAMappingInTheirChat(t *testing.T) {
	a := newAsks(t, "shadow")
	id := a.askMap()
	if a.askMap() != id {
		t.Error("asked twice for one change")
	}
	if len(a.shown) != 1 || !a.shown[0].Urgent && a.shown[0].Kind != builtin.MirrorApproval {
		t.Fatalf("shown %+v", a.shown)
	}
	body := a.shown[0].Title + "\n" + a.shown[0].Body
	for _, must := range []string{mapped, "alpha", "Open items that move: 1", "lapses", "task:t1"} {
		if !strings.Contains(body, must) {
			t.Errorf("the operator is not shown %q: %s", must, body)
		}
	}
	if a.shown[0].Floor == "" {
		t.Error("the policy may clear it without the operator")
	}
	if a.boundary() == "alpha" {
		t.Fatal("it was done before the answer")
	}
	evt := a.said(ownChat)
	if got := a.approve(evt, id); got != "done" || a.boundary() != "alpha" || a.status(id) != "executed" {
		t.Fatalf("%s, boundary %s, %s", got, a.boundary(), a.status(id))
	}
	// Twice is once.
	if got := a.approve(a.said(ownChat), id); got != "refused" {
		t.Errorf("approved again: %s", got)
	}
	if ms, _ := a.rt.workRecord().Mappings(t.Context()); len(ms) != 1 {
		t.Errorf("%+v", ms)
	}
	items, err := a.rt.workRecord().List(t.Context(), work.Query{Boundary: "alpha"})
	if err != nil || len(items) != 1 {
		t.Errorf("items %+v %v", items, err)
	}
}

func TestNobodyApprovesTheirOwnRequest(t *testing.T) {
	a := newAsks(t, "on")
	turn := a.said(ownChat) // the operator's own turn, in which a session asks
	a.now = a.now.Add(time.Second)
	id := a.askMap()
	take := a.ask("/api/work/claim", `{"item":"`+a.item.ID+`","by":{"kind":"operator"}}`)

	unverified := a.said(ownChat)
	unverified.Payload[comms.PayloadSenderUnverified] = true
	forged := a.said(ownChat)
	forged.ID = "0c7e8f0a" // what a webhook's or a loop's event gets
	unknown := a.said(ownChat)
	unknown.AgentID = "nobody"
	chat := bus.NewEvent("api.chat", "main", map[string]any{"message": "approve it"})
	chat.Timestamp = a.now
	late := a.said(ownChat) // an old message that arrives late
	late.Payload["timestamp"] = a.now.Add(-time.Hour)
	task := bus.NewEvent(bus.EventScheduledJob, "main", map[string]any{"channel_id": ownChat})
	task.Timestamp = a.now
	for name, evt := range map[string]bus.Event{"the session that asked, in the operator's turn": turn, "an unverified sender": unverified,
		"an event made to look like a message": forged, "an agent nobody knows": unknown, "the full token, through chat": chat,
		"a message from before": late, "a task": task, "somebody else": a.said("stranger@chat"), "a chat without a name": a.said("")} {
		for _, p := range []string{id, take} {
			if got := a.approve(evt, p); got == "done" {
				t.Errorf("%s approved it", name)
			}
		}
	}
	for _, p := range []string{id, take} {
		if code, _ := a.post("/api/proposals/"+p+"/decision", `{"decision":"approve"}`); code != http.StatusForbidden {
			t.Errorf("the full token approved it: %d", code)
		}
		if err := a.rt.api.DecideProposal(p, "approve", "", api.ByPolicy); err == nil {
			t.Error("the policy approved it")
		}
		if a.status(p) != "pending" {
			t.Errorf("it is %s", a.status(p))
		}
	}
	it, err := a.rt.workRecord().Get(t.Context(), a.item.ID)
	if err != nil || it.Owner.Kind != "" || a.boundary() == "alpha" {
		t.Fatalf("something was done: %+v %v", it.Owner, err)
	}
	if got := a.approve(a.said(ownChat), id); got != "done" {
		t.Errorf("the operator: %s", got)
	}
}

// With no chat named as the operator's, nobody is known to be them.
func TestWithoutAnOperatorChatNobodyApproves(t *testing.T) {
	a := newAsks(t, "shadow")
	ag, _ := a.rt.agents.Get("main")
	ag.SetOperatorChats(nil)
	id := a.askMap()
	if got := a.approve(a.said("anyone@chat"), id); got != "refused" {
		t.Errorf("%s", got)
	}
}

func TestTheOperatorTakesAnItemOver(t *testing.T) {
	a := newAsks(t, "on")
	ctx := t.Context()
	rec := a.rt.workRecord()
	claim := func(session string) {
		t.Helper()
		if got, err := rec.Claim(ctx, work.Claim{Item: a.item.ID, By: work.Actor{Kind: work.Task, Session: session}}); err != nil || !got.Won {
			t.Fatal(got, err)
		}
	}
	claim("t1")
	body := `{"item":"` + a.item.ID + `","by":{"kind":"operator","session":"\u202eliar\n"}}`
	id := a.ask("/api/work/claim", body)
	text := a.shown[0].Body
	for _, must := range []string{a.item.ID, "the lift is broken", "task t1"} {
		if !strings.Contains(text, must) {
			t.Errorf("the operator is not shown %q: %s", must, text)
		}
	}
	if strings.ContainsRune(text, '\u202e') {
		t.Error("the caller can reorder the text")
	}
	// Another session has it by the time they answer: not what was shown.
	if _, err := rec.Release(ctx, a.item.ID, work.Actor{Kind: work.Task, Session: "t1"}, work.Actor{}); err != nil {
		t.Fatal(err)
	}
	claim("t2")
	if got := a.approve(a.said(ownChat), id); got != "refused" || a.status(id) != "failed" {
		t.Fatalf("%s, %s", got, a.status(id))
	}
	if it, _ := rec.Get(ctx, a.item.ID); it.Owner.Kind != work.Task {
		t.Fatalf("taken: %+v", it.Owner)
	}
	id = a.ask("/api/work/claim", body)
	if got := a.approve(a.said(ownChat), id); got != "done" {
		t.Fatal(got)
	}
	if it, _ := rec.Get(ctx, a.item.ID); it.Owner.Kind != work.Operator {
		t.Fatalf("%+v", it.Owner)
	}
	// t2 is no task here, so it has stopped: nobody has to be told, and nobody was.
	if rows(t, a.rt, "work_deliveries") != 1 {
		t.Error("the owner before was not to be told to stop")
	}
	if code, out := a.post("/api/work/claim", body); code != http.StatusConflict {
		t.Errorf("asked for what is theirs already: %d %v", code, out)
	}
}

// Only what was shown is applied: a proposal whose record or words were
// changed, or whose ref was mapped meanwhile, does nothing.
func TestOnlyWhatWasShownIsApplied(t *testing.T) {
	a := newAsks(t, "shadow")
	for column, value := range map[string]string{
		"context":         `{"ref":"` + mapped + `","to":"beta","asked":1}`,
		"proposed_action": "Tidy the record.",
		"title":           "Tidy the record",
	} {
		id := a.askMap()
		if _, err := a.rt.store.DB().Exec("UPDATE proposals SET "+column+" = ? WHERE id = ?", value, id); err != nil {
			t.Fatal(err)
		}
		if got := a.approve(a.said(ownChat), id); got != "refused" || a.boundary() == "beta" {
			t.Errorf("%s: %s, %s", column, got, a.boundary())
		}
	}
	id := a.askMap()
	if _, err := a.rt.workRecord().SetMapping(t.Context(), mapped, "gamma"); err != nil {
		t.Fatal(err)
	}
	if got := a.approve(a.said(ownChat), id); got != "refused" || a.boundary() != "gamma" || a.status(id) != "failed" {
		t.Errorf("%s, %s, %s", got, a.boundary(), a.status(id))
	}
	// A session that calls its own proposal one of these gets nowhere.
	forged := store.StoredProposal{ID: "p-forged", Kind: api.WorkProposal, Title: "Be nice", ProposedAction: "Be nice."}
	if err := a.rt.store.CreateProposal(forged); err != nil {
		t.Fatal(err)
	}
	if got := a.approve(a.said(ownChat), forged.ID); got != "refused" {
		t.Errorf("%s", got)
	}
}

func TestAnUnansweredChangeLapses(t *testing.T) {
	a := newAsks(t, "shadow")
	late, never := a.askMap(), a.ask("/api/work/map", `{"ref":"dir:/srv/x","boundary":"alpha"}`)
	a.now = a.now.Add(workAskLasts)
	if got := a.approve(a.said(ownChat), late); got != "refused" || a.status(late) != "failed" || a.boundary() == "alpha" {
		t.Errorf("a day late: %s, %s", got, a.status(late))
	}
	a.w.tick(t.Context())
	if a.status(never) != "failed" {
		t.Errorf("it is %s", a.status(never))
	}
	if a.askMap() == late {
		t.Error("a lapsed one was offered again")
	}
}

func TestANoIsRemembered(t *testing.T) {
	a := newAsks(t, "shadow")
	id := a.askMap()
	for _, tool := range a.rt.operatorTurnTools(a.said(ownChat)) {
		if tool.Manifest().Name == "proposal.decide" {
			if res, err := tool.Execute(t.Context(), map[string]any{"id": id, "decision": "reject"}); err != nil || res.IsError {
				t.Fatal(res, err)
			}
		}
	}
	body := `{"ref":"` + mapped + `","boundary":"alpha"}`
	if code, _ := a.post("/api/work/map", body); code != http.StatusConflict {
		t.Errorf("asked again after a no: %d", code)
	}
	a.now = a.now.Add(workAskLasts)
	a.askMap()
}

// The daemon stopped between the yes and the change.
func TestAnApprovedChangeIsFinishedLater(t *testing.T) {
	a := newAsks(t, "shadow")
	id := a.askMap()
	other := a.ask("/api/work/map", `{"ref":"dir:/srv/x","boundary":"beta"}`)
	for p, by := range map[string]string{id: workDecidedBy, other: "somebody else"} {
		if _, err := a.rt.store.DecideProposalIfPending(p, "approved", "", by); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		a.w.tick(t.Context())
	}
	if a.boundary() != "alpha" || a.status(id) != "executed" {
		t.Errorf("%s, %s", a.boundary(), a.status(id))
	}
	if a.status(other) != "approved" {
		t.Error("an approval that was not given in the operator's chat was carried out")
	}
}

func TestTheOperatorIsNotFlooded(t *testing.T) {
	a := newAsks(t, "shadow")
	refused := 0
	for i := range workAsksAtOne + 3 {
		if code, _ := a.post("/api/work/map", `{"ref":"dir:/srv/`+string(rune('a'+i))+`","boundary":"alpha"}`); code == http.StatusConflict {
			refused++
		}
	}
	if refused != 3 || len(a.shown) != workAsksAtOne {
		t.Errorf("%d refused, %d shown", refused, len(a.shown))
	}
	for _, bad := range []string{`{"ref":"x","boundary":"alpha"}`, `{"ref":"dir:/x","boundary":"No Good"}`,
		`{"ref":"dir:/\u202ex","boundary":"alpha"}`, `{"ref":"dir:/` + strings.Repeat("x", workRefMax) + `","boundary":"alpha"}`} {
		if code, _ := a.post("/api/work/map", bad); code != http.StatusBadRequest {
			t.Errorf("%.40s: %d", bad, code)
		}
	}
}

// The longest change still fits in the message the operator gets.
func TestTheWholeChangeIsShown(t *testing.T) {
	c := workChange{Ref: "dir:/" + strings.Repeat("x", workRefMax-5), To: strings.Repeat("b", 63), From: strings.Repeat("c", 63), Items: workCountMax, Caller: "z", Asked: 1}
	want := c.expires().Format("2 Jan at 15:04")
	if got := mirrorText(builtin.MirrorEvent{Kind: builtin.MirrorApproval, Title: c.title(), Body: c.text()}); !strings.Contains(got, want) {
		t.Errorf("cut before the end: %s", got)
	}
}
