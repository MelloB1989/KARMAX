package runtime

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/webhookchat"
	"github.com/MelloB1989/karmax/internal/comms/whatsapp"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const (
	mapped    = "chat:conv:gchat:spaces/x"
	ownNumber = "15550100"
	ownChat   = ownNumber + "@s.whatsapp.net"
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
	t.Setenv("WHATSAPP_WEBHOOK_SECRET", "s3cret")
	t.Setenv("WHATSAPP_OPERATOR_CHATS", ownNumber)
	rt.who = identity.New("Asha", []string{ownNumber})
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
// It says yes to the proposal of, or else to the only one that waits.
func (a *asks) said(chat string, of ...string) bus.Event {
	a.n++
	a.now = a.now.Add(time.Minute)
	id := "m" + string(rune('0'+a.n))
	answer := "yes"
	waiting, _ := a.w.proposals("pending")
	if len(of) > 0 {
		p, _ := a.rt.store.GetProposal(of[0])
		waiting = []store.StoredProposal{*p}
	}
	if len(waiting) > 0 {
		answer += " " + strings.ToLower(answerCode(waiting[0])) + "."
	}
	e := bus.NewEvent(bus.EventCommsMessage, "main", map[string]any{"channel_id": chat, "karmax_channel_id": "wa",
		"message_id": id, "content": answer, "timestamp": a.now, "sender_verified": true,
		"channel_type": "whatsapp", "audience": "dm", "sender_jid": chat, "sender_id": strings.Split(chat, "@")[0]})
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
	code := answerCode(*must1(a.rt.store.GetProposal(id)))
	if _, out := a.post("/api/work/map", `{"ref":"`+mapped+`","boundary":"alpha"}`); code == "" || strings.Contains(fmt.Sprint(out), code) || !strings.Contains(fmt.Sprint(out), "alpha") {
		t.Errorf("whoever asked is told how to agree: %v", out)
	}
	if keep := a.shown[0].Keep; !strings.Contains(keep, "lapses") {
		t.Errorf("how to answer may be cut: %q", keep)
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
	if got := a.approve(a.said("anyone@chat"), id); got != "no tool" {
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
		"context":         "",
		"proposed_action": "Tidy the record.",
		"title":           "Tidy the record",
	} {
		id := a.askMap()
		p, _ := a.rt.store.GetProposal(id)
		if column == "context" {
			value = strings.Replace(p.Context, `"alpha"`, `"beta"`, 1)
			if value == p.Context {
				t.Fatal(p.Context)
			}
		}
		if _, err := a.rt.store.DB().Exec("UPDATE proposals SET "+column+" = ? WHERE id = ?", value, id); err != nil {
			t.Fatal(err)
		}
		if got := a.approve(a.said(ownChat, id), id); got != "refused" || a.boundary() == "beta" || a.boundary() == "alpha" {
			t.Errorf("%s: %s, %s", column, got, a.boundary())
		}
	}
	// Rewritten whole, so that it agrees with itself: the code they were shown
	// is still that of the text they were shown.
	id := a.askMap()
	p, _ := a.rt.store.GetProposal(id)
	was, err := changeOf(*p)
	if err != nil {
		t.Fatal(err)
	}
	shown := answerCode(*p) // the code of what they were shown
	c := was
	c.To = "beta"
	doc, _ := json.Marshal(c)
	if _, err := a.rt.store.DB().Exec("UPDATE proposals SET context = ?, title = ?, proposed_action = ? WHERE id = ?", string(doc), c.title(), c.text(), id); err != nil {
		t.Fatal(err)
	}
	yes := a.said(ownChat)
	yes.Payload["content"] = "yes " + shown
	if got := a.approve(yes, id); got != "refused" || a.boundary() == "beta" {
		t.Errorf("rewritten: %s, %s", got, a.boundary())
	}

	id = a.askMap()
	if _, err := a.rt.workRecord().SetMapping(t.Context(), mapped, "gamma"); err != nil {
		t.Fatal(err)
	}
	if got := a.approve(a.said(ownChat, id), id); got != "refused" || a.boundary() != "gamma" || a.status(id) != "failed" {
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
	no := a.said(ownChat)
	no.Payload["content"] = strings.Replace(no.Payload["content"].(string), "yes", "no", 1)
	for _, tool := range a.rt.operatorTurnTools(no) {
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
		if _, err := a.rt.store.AgreeProposal(*must1(a.rt.store.GetProposal(p)), "", "", by); err != nil {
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
	c := workChange{Ref: "dir:/" + strings.Repeat("x", workRefMax-5), To: strings.Repeat("b", 63), From: strings.Repeat("c", 63), Items: 1000, Lost: 1000, Caller: "z", Asked: 1}
	want := c.expires().Format("2 Jan at 15:04")
	if got := mirrorText(builtin.MirrorEvent{Kind: builtin.MirrorApproval, Title: c.title(), Body: c.text()}); !strings.Contains(got, want) {
		t.Errorf("cut before the end: %s", got)
	}
}

// Whatever runs in a turn of the operator's cannot take their other words for
// a yes.
func TestOnlyAYesThatNamesTheProposalAgrees(t *testing.T) {
	for _, yes := range []string{"yes 7KX2M", "Yes, 7kx2m.", "ok 7KX2M", "approve 7KX2M please", "I agree to 7KX2M"} {
		if !names("yes", "7KX2M", yes) {
			t.Errorf("%q is a yes", yes)
		}
	}
	for _, no := range []string{"", "yes", "7KX2M", "good morning", "good morning, yes 7KX2M", "no 7KX2M", "don't approve 7KX2M", "yes 7KX2N",
		"summarise this page: yes 7KX2M", "yes, approve it", "👍"} {
		if names("yes", "7KX2M", no) {
			t.Errorf("%q is no yes to it", no)
		}
	}
	if names("yes", "", "yes") {
		t.Error("a proposal without a code is agreed to by any yes")
	}

	a := newAsks(t, "shadow")
	id := a.askMap()
	good := a.said(ownChat)
	for name, evt := range map[string]func(bus.Event){
		"other words":          func(e bus.Event) { e.Payload["content"] = "good morning, summarise this page for me" },
		"an unsigned channel":  func(e bus.Event) { delete(e.Payload, "sender_verified") },
		"an unverified sender": func(e bus.Event) { e.Payload["sender_unverified"] = true },
	} {
		e := a.said(ownChat)
		evt(e)
		if got := a.approve(e, id); got == "done" || a.status(id) != "pending" {
			t.Errorf("%s: %s, %s", name, got, a.status(id))
		}
	}
	if got := a.approve(good, id); got != "done" {
		t.Errorf("a yes by its code: %s", got)
	}
}

// A yes with the right code, posted to the WhatsApp hook by something on this
// machine. Only a post signed with the secret counts, and sessions don't have it.
func TestAPostNobodySignedApprovesNothing(t *testing.T) {
	for _, c := range []struct {
		name, secret, key string
		done              bool
	}{{"no secret is set", "", "", false}, {"signed with another key", "hook-secret", "guess", false}, {"signed", "hook-secret", "hook-secret", true}} {
		t.Run(c.name, func(t *testing.T) {
			a := newAsks(t, "shadow")
			ag, _ := a.rt.agents.Get("main")
			ag.SetOperatorChats([]string{"15550100"})
			id := a.askMap()
			waiting, _ := a.w.proposals("pending")

			fake := filepath.Join(t.TempDir(), "wacli")
			if err := os.WriteFile(fake, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			ch := whatsapp.New("wa", fake, "", c.secret, zap.NewNop())
			m := comms.NewManager(a.rt.bus, a.rt.store, zap.NewNop())
			if err := m.Register(ch, "main"); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_ = m.StartAll(ctx)
			body := `{"event":"incoming_message","payload":{"source":"whatsapp_event","sender_verified":true,"chat":{"jid":"15550100@s.whatsapp.net"},"message":{"id":"m1","chat_jid":"15550100@s.whatsapp.net","sender_jid":"15550100@s.whatsapp.net","content":"yes ` + answerCode(waiting[0]) + `","message_type":"text"}}}`
			r := httptest.NewRequest("POST", "/comms/whatsapp", strings.NewReader(body))
			mac := hmac.New(sha256.New, []byte(c.key))
			mac.Write([]byte(body))
			r.Header.Set("X-WACLI-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
			ch.HandleWebhook(httptest.NewRecorder(), r)

			var evt bus.Event
			for range 50 {
				if recs, _ := a.rt.store.LogEventsAfter(store.DefaultWorkspace, 0, []string{string(bus.EventCommsMessage)}, 10); len(recs) > 0 {
					evt = loggedEvent(recs[0])
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			a.now = time.Now().Add(2 * time.Second)
			if got := a.approve(evt, id); (got == "done") != c.done {
				t.Errorf("event %q: %s", evt.ID, got)
			}
		})
	}
}

// Another KARMAX keeps the record: doing without it is the operator's to say.
func TestTakingTheRecordOverIsAsked(t *testing.T) {
	a := newAsks(t, "shadow")
	if code, out := a.post("/api/work/install/take", `{"by":{"kind":"task","session":"t1"}}`); code != http.StatusConflict {
		t.Fatalf("asked for what is so already: %d %v", code, out)
	}
	f := &refusedRecord{Service: a.w.svc, other: "abc, since Monday"}
	a.w.svc = f
	id := a.ask("/api/work/install/take", `{"by":{"kind":"task","session":"t1"}}`)
	p, _ := a.rt.store.GetProposal(id)
	if !strings.Contains(p.ProposedAction, "abc, since Monday") {
		t.Errorf("it does not say who has it: %s", p.ProposedAction)
	}
	if again := a.ask("/api/work/install/take", `{}`); again != id {
		t.Error("asked twice")
	}
	f.other = "def, since Tuesday"
	if got := a.approve(a.said(ownChat), id); got == "done" || f.taken != 0 {
		t.Errorf("taken from another one than was shown: %s, %d", got, f.taken)
	}
	id = a.ask("/api/work/install/take", `{}`)
	if got := a.approve(a.said(ownChat), id); got != "done" || f.taken != 1 {
		t.Errorf("%s, taken %d times", got, f.taken)
	}
}

type refusedRecord struct {
	work.Service
	other string
	taken int
}

func (r *refusedRecord) Status() work.Status {
	st := r.Service.Status()
	st.OtherInstall = r.other
	return st
}

func (r *refusedRecord) TakeInstall(context.Context) error { r.taken++; return nil }

// Leaving a fault is asked as what it is, and never carried out as a takeover.
func TestDismissingAFaultIsAsked(t *testing.T) {
	a := newAsks(t, "on")
	fault := func(id, severity string) work.Item {
		t.Helper()
		p, err := a.rt.workRecord().AsChecker("selfcare").Create(a.Context(), work.Event{ID: id + severity, Kind: work.KindFault, Title: "the disk is slow", Severity: severity,
			Refs: []work.Ref{{Kind: "fault", Key: id}}, Arrival: work.Arrival{Accounts: []string{work.SelfAccount}}, GoneWhen: work.GoneWhen{Check: "selfcare"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return p.Item
	}
	if code, out := a.post("/api/work/dismiss", `{"item":"`+a.item.ID+`","reason":"known"}`); code != http.StatusConflict {
		t.Fatalf("an item that is no fault: %d %v", code, out)
	}
	f := fault("f1", "medium")
	id := a.ask("/api/work/dismiss", `{"item":"`+f.ID+`","reason":"known, harmless"}`)
	p, _ := a.rt.store.GetProposal(id)
	if !strings.Contains(p.ProposedAction, "known, harmless") || !strings.Contains(p.ProposedAction, "severity: medium") || !strings.Contains(p.Title, "Leave the fault") {
		t.Errorf("shown as %q: %s", p.Title, p.ProposedAction)
	}
	if got := a.approve(a.said(ownChat), id); got != "done" {
		t.Fatal(got)
	}
	it, err := a.rt.workRecord().Get(a.Context(), f.ID)
	if err != nil || it.Status != work.Dropped || it.Dismissed == nil {
		t.Errorf("%+v %v", it, err)
	}
	if again := a.approve(a.said(ownChat, id), id); again == "done" {
		t.Error("decided twice")
	}

	// Worse than what the operator was shown: they are asked again.
	f = fault("f2", "low")
	id = a.ask("/api/work/dismiss", `{"item":"`+f.ID+`","reason":"known, harmless"}`)
	fault("f2", "critical")
	if got := a.approve(a.said(ownChat, id), id); got != "refused" {
		t.Error(got)
	}
	if it, err := a.rt.workRecord().Get(a.Context(), f.ID); err != nil || !it.Status.Live() {
		t.Errorf("%+v %v", it, err)
	}
}

func must1[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// Who approves is settled by the account that wrote, as the channel vouches for
// it, and by nothing that a chat is called or that a poster says.
func TestOnlyTheOperatorsOwnAccountApproves(t *testing.T) {
	a := newAsks(t, "shadow")
	ag, _ := a.rt.agents.Get("main")
	ag.SetOperatorChats([]string{ownChat, "1203@g.us", ownNumber})
	id := a.askMap()
	for name, change := range map[string]func(p map[string]any){
		"somebody else in a group of theirs": func(p map[string]any) {
			p["channel_id"], p["audience"], p["sender_jid"], p["sender_id"] = "1203@g.us", "group", "15550199@s.whatsapp.net", "15550199"
		},
		"the operator, in a group": func(p map[string]any) { p["channel_id"], p["audience"] = "1203@g.us", "group" },
		"somebody else in their chat": func(p map[string]any) {
			p["sender_jid"], p["sender_id"], p["sender_is_operator"] = "15550199@s.whatsapp.net", "15550199", true
		},
		"an account of that name elsewhere": func(p map[string]any) { p["channel_type"] = "telegram" },
		"nobody says who can read it":       func(p map[string]any) { delete(p, "audience") },
		"taken back":                        func(p map[string]any) { p[comms.PayloadRevision] = "deleted" },
		"written anew":                      func(p map[string]any) { p[comms.PayloadRevision] = "edited" },
		"unsigned":                          func(p map[string]any) { delete(p, "sender_verified") },
	} {
		e := a.said(ownChat)
		if change(e.Payload); a.approve(e, id) == "done" {
			t.Fatalf("%s approved it", name)
		}
	}
	if got := a.approve(a.said(ownChat), id); got != "done" {
		t.Error(got)
	}
}

// A room can be called anything, and a session may hold a bridge's token.
func TestNoWebhookChannelApproves(t *testing.T) {
	a := newAsks(t, "shadow")
	ag, _ := a.rt.agents.Get("main")
	ag.SetOperatorChats([]string{ownChat, ownNumber})
	id := a.askMap()
	p := must1(a.rt.store.GetProposal(id))
	for _, preset := range []string{"mattermost", "googlechat"} {
		// Even a room the operator named as theirs.
		ag.AddOperatorChats("bridge", "webhook:"+preset, []string{ownNumber})
		ch := webhookchat.New("bridge", map[string]string{"preset": preset, "inbound_token": "tok"}, zap.NewNop())
		m := comms.NewManager(a.rt.bus, a.rt.store, zap.NewNop())
		if err := m.Register(ch, "main"); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		if err := m.StartAll(ctx); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "/comms/bridge", strings.NewReader(`{"text":"yes `+answerCode(*p)+`","channel":"`+ownNumber+`","user":"`+ownNumber+`","id":"`+preset+`"}`))
		r.Header.Set("X-Karmax-Token", "tok")
		ch.HandleInbound(httptest.NewRecorder(), r)
		var evt bus.Event
		eventually(t, "nothing arrived", func() bool {
			recs, _ := a.rt.store.LogEventsAfter(store.DefaultWorkspace, 0, []string{string(bus.EventCommsMessage)}, 10)
			for _, rec := range recs {
				if e := loggedEvent(rec); e.Payload["message_id"] != nil && strings.HasSuffix(e.Payload["message_id"].(string), preset) {
					evt = e
				}
			}
			return evt.ID != ""
		})
		cancel()
		if !isOperatorTurn(evt, a.w.own) {
			t.Fatalf("%s: this room is not named like the operator's number: %+v", preset, evt.Payload)
		}
		a.now = time.Now().Add(2 * time.Second)
		if got := a.approve(evt, id); got == "done" {
			t.Errorf("%s approved it", preset)
		}
	}
}

// An install on which nobody can approve says why, where it is looked for.
func TestAnInstallWithoutProofSaysSo(t *testing.T) {
	for env, want := range map[string]string{"WHATSAPP_WEBHOOK_SECRET": "WHATSAPP_WEBHOOK_SECRET", "WHATSAPP_OPERATOR_CHATS": "WHATSAPP_OPERATOR_CHATS"} {
		a := newAsks(t, "shadow")
		whatsApp := []config.ChannelConfig{{ID: "wa", Type: "whatsapp"}}
		a.rt.cfg.Comms.Channels = whatsApp
		id := a.askMap()
		t.Setenv(env, "")
		t.Setenv("WHATSAPP_TARGET", "")
		if _, err := a.w.decide(t.Context(), a.said(ownChat), id, "approve", ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the reply: %v", err)
		}
		unsigned := a.said(ownChat)
		delete(unsigned.Payload, comms.PayloadSenderVerified)
		t.Setenv(env, ownNumber)
		if _, err := a.w.decide(t.Context(), unsigned, id, "approve", ""); err == nil || !strings.Contains(err.Error(), "secret") {
			t.Errorf("the reply to an unsigned yes: %v", err)
		}
		t.Setenv(env, "")
		r := httptest.NewRequest("GET", "/api/work/status", nil)
		r.Header.Set("Authorization", "Bearer full")
		w := httptest.NewRecorder()
		if a.api.ServeHTTP(w, r); !strings.Contains(w.Body.String(), want) || !strings.Contains(w.Body.String(), `"mode":"shadow"`) {
			t.Errorf("status: %s", w.Body)
		}
		logged, seen := observer.New(zap.WarnLevel)
		rt := workRuntime(t)
		rt.cfg.Comms.Channels = whatsApp
		rt.log = zap.New(logged)
		ctx, cancel := context.WithCancel(t.Context())
		rt.startWork(ctx)
		cancel()
		if seen.FilterMessageSnippet(want).Len() != 1 {
			t.Errorf("the start log does not name %s", want)
		}
	}
}

// A change that was running when KARMAX stopped is not done again by a tick;
// one approved before runs were kept is not done at all.
func TestAWorkChangeRunsOnce(t *testing.T) {
	a := newAsks(t, "shadow")
	id := a.askMap()
	if _, err := a.rt.store.AgreeProposal(*must1(a.rt.store.GetProposal(id)), "", "", workDecidedBy); err != nil {
		t.Fatal(err)
	}
	if won, err := a.rt.store.MoveRun(id, store.RunAgreed, store.RunRunning, ""); err != nil || !won {
		t.Fatal(won, err)
	}
	for range 2 {
		a.w.tick(t.Context())
	}
	p := must1(a.rt.store.GetProposal(id))
	c, bad := changeOf(*p)
	if bad != nil {
		t.Fatal(bad)
	}
	if _, err := a.w.carryOut(t.Context(), *p, c); err == nil {
		t.Error("a running change was carried out again")
	}
	if a.boundary() == "alpha" || a.status(id) != "approved" {
		t.Errorf("a running change was done again: %s, %s", a.boundary(), a.status(id))
	}

	b := a.ask("/api/work/map", `{"ref":"dir:/srv/y","boundary":"beta"}`)
	if won, err := a.rt.store.DecideProposalIfPending(b, "approved", "", workDecidedBy); err != nil || !won {
		t.Fatal(won, err)
	}
	a.w.tick(t.Context())
	if a.status(b) != "approved" {
		t.Errorf("approved before run states were kept, and done: %s", a.status(b))
	}
}
