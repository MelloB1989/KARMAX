package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/notify"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

const assistantGroups = `groups:
  owner:
    logins: [op@example.com]
    allow:
      - {api: approvals.view, kinds: [assistant]}
      - {api: approvals.decide, kinds: [assistant]}
  deciders:
    logins: [ada@example.com]
    allow:
      - {api: approvals.view, kinds: [assistant]}
      - {api: approvals.decide, kinds: [assistant]}
  lookers:
    logins: [bob@example.org]
    allow:
      - {api: approvals.view, kinds: [assistant]}
`

const assistantKey = "a-key-for-the-approvals-alone"

// fakeKarmax is KARMAX's door to its own approvals, as docs/FLEET-CHAT-API.md has the rules.
type fakeKarmax struct {
	*httptest.Server
	mu     sync.Mutex
	all    []outbound.AssistantApproval
	more   int           // how many it says it left out
	status int           // answers every request with it when set
	wait   time.Duration // before each answer
	got    []outbound.AssistantDecision
	asked  []string // the requests for a code alone
	refuse func(in outbound.AssistantDecision, a *outbound.AssistantApproval) (int, string, string)
}

func newFakeKarmax(t *testing.T) *fakeKarmax {
	k := &fakeKarmax{}
	k.Server = httptest.NewServer(http.HandlerFunc(k.serve))
	t.Cleanup(k.Close)
	return k
}

func (k *fakeKarmax) serve(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	k.mu.Lock()
	wait, status := k.wait, k.status
	k.mu.Unlock()
	select {
	case <-time.After(wait):
	case <-r.Context().Done():
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	answer := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case status != 0:
		answer(status, map[string]string{"error": "at 192.0.2.7: no"})
	case r.Header.Get("Authorization") != "Bearer "+assistantKey:
		answer(401, map[string]string{"error": "unauthorized"})
	case r.Method == http.MethodGet:
		answer(200, map[string]any{"approvals": k.all, "more": k.more})
	default:
		var in outbound.AssistantDecision
		_ = json.Unmarshal(b, &in)
		var only struct {
			CodeOnly bool `json:"code_only"`
		}
		if _ = json.Unmarshal(b, &only); only.CodeOnly {
			k.asked = append(k.asked, string(b))
		} else {
			k.got = append(k.got, in)
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/fleet/approvals/"), "/decision")
		i := slices.IndexFunc(k.all, func(a outbound.AssistantApproval) bool { return a.ID == id })
		if i < 0 {
			answer(404, map[string]string{"error": "no such approval"})
			return
		}
		a := &k.all[i]
		if k.refuse != nil {
			if code, why, text := k.refuse(in, a); code != 0 {
				answer(code, map[string]any{"error": text, "reason": why, "approval": *a})
				return
			}
		}
		if only.CodeOnly {
			code := "not_needed"
			if a.NeedsCode {
				code = "sent"
			}
			answer(200, map[string]any{"code": code, "approval": *a})
			return
		}
		a.State, a.Decided, a.DecidedBy = "approved", time.Now().UTC(), &in.By
		if !in.Approve {
			a.State, a.Note = "denied", in.Reason
		}
		answer(200, map[string]any{"approval": *a})
	}
}

func (k *fakeKarmax) set(do func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	do()
}

func askedByIt(id string, more func(*outbound.AssistantApproval)) outbound.AssistantApproval {
	a := outbound.AssistantApproval{ID: id, Title: "Pay " + id, Reason: "It is due", Action: "pay 5 for " + id, Seen: "seen-" + id, Raised: "own",
		At: time.Now().Add(-time.Hour).UTC().Truncate(time.Second), State: "pending"}
	a.Floor.State = "off"
	if more != nil {
		more(&a)
	}
	return a
}

func assistantRig(t *testing.T, groups string, all ...outbound.AssistantApproval) (*approvalRig, *fakeKarmax) {
	t.Helper()
	m, k := newApprovalRig(t, groups), newFakeKarmax(t)
	k.all = all
	m.fleet.SetAssistant(outbound.AssistantApprovals{URL: k.URL, Token: assistantKey})
	m.fleet.ReadAssistant(context.Background())
	return m, k
}

func (m *approvalRig) say(ip string, id int64, body string) (int, string) {
	m.t.Helper()
	rec := m.do(ip, "POST", fmt.Sprintf("/v1/approvals/%d/decide", id), body)
	return rec.Code, rec.Body.String()
}

func TestTheAssistantsAreOnTheListOfWhoIsGivenThem(t *testing.T) {
	t.Parallel()
	at := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	m, _ := assistantRig(t, assistantGroups,
		askedByIt("p1", func(a *outbound.AssistantApproval) {
			a.NeedsCode, a.Floor.State, a.Floor.Rule = true, "on", "payments"
			a.Action = "send Bearer abcdefghijklmnop to the bank"
		}),
		askedByIt("p2", func(a *outbound.AssistantApproval) {
			a.State, a.Decided, a.DecidedBy = "ran", at, &outbound.AssistantPerson{Login: "asha@example.com", Name: "Asha"}
		}))
	fleets := m.gate(ledger.ApprovalMerge, "shop")
	for _, ip := range []string{adaIP, bobIP, opIP} {
		b := m.board(ip)
		want := 1
		if ip == opIP {
			want = 2
		}
		if len(b.Open) != want || len(b.Decided) != 1 || len(b.Unread) != 0 {
			t.Fatalf("%s: %+v", ip, b)
		}
		a := b.Open[0]
		if a.Source != "assistant" || a.Kind != "assistant" || a.Title != "Pay p1" || a.Reason != "It is due" || a.Action != "send [secret] to the bank" || !a.Masked ||
			a.Floor == nil || a.Floor.State != "on" || a.Floor.Rule != "payments" || !a.NeedsCode || a.Seen != "seen-p1" || a.Agent != "assistant" ||
			a.MayDecide != (ip != bobIP) || (a.WhyNot == "") != a.MayDecide || a.ID <= 1<<40 || a.ID >= 1<<53 {
			t.Errorf("%s: %+v", ip, a)
		}
		if d := b.Decided[0]; d.State != "ran" || !d.Decided.Equal(at) || d.DecidedBy == nil || d.DecidedBy.Login != "asha@example.com" || d.DecidedBy.Name != "Asha" {
			t.Errorf("%s: %+v", ip, d)
		}
		rec := m.do(ip, "GET", fmt.Sprintf("/v1/approvals/%d/detail", a.ID), "")
		if rec.Code != 200 || strings.Contains(rec.Body.String(), "expires") || strings.Contains(rec.Body.String(), "abcdefghijklmnop") {
			t.Errorf("%s: %d %s", ip, rec.Code, rec.Body)
		}
		if ip == opIP && (b.Open[1].ID != fleets || b.Open[1].Source != "fleet") {
			t.Errorf("the fleet's own: %+v", b.Open[1])
		}
	}
	// The number of one is the same after fleetd starts anew.
	id := m.board(adaIP).Open[0].ID
	if n, err := m.db.AssistantNumber("p1", time.Now()); err != nil || n != id {
		t.Errorf("%d is %d now, %v", id, n, err)
	}
}

// A customize.yaml from before gives nobody anything of the assistant's.
func TestAnOldFileGivesNothingOfTheAssistants(t *testing.T) {
	t.Parallel()
	for _, groups := range []string{
		`groups: {g: {logins: [ada@example.com], allow: [{api: approvals.view}, {api: approvals.decide, kinds: ["*"]}]}}`,
		`groups: {g: {logins: [ada@example.com], allow: [{api: approvals.view, kinds: ["*"]}, {api: approvals.decide, kinds: ["*", "assist*", "[a]ssistant"]}]}}`,
		`groups: {g: {logins: [ada@example.com], allow: [{api: approvals.view, kinds: [karmax, view]}, {api: approvals.decide, kinds: [assistant]}]}}`,
		`groups: {g: {logins: [ada@example.com], allow: [{api: approvals.view, kinds: [assistant], projects: ["*"]}, {api: approvals.decide, kinds: [assistant], agents: ["*"]}]}}`,
	} {
		m, k := assistantRig(t, groups, askedByIt("p1", nil))
		id, err := m.db.AssistantNumber("p1", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if b := m.board(adaIP); len(b.Open)+len(b.Decided)+len(b.Unread) != 0 {
			t.Errorf("%s: %+v", groups, b)
		}
		if rec := m.do(adaIP, "GET", fmt.Sprintf("/v1/approvals/%d/detail", id), ""); rec.Code != 403 {
			t.Errorf("%s: %d %s", groups, rec.Code, rec.Body)
		}
		if code, text := m.say(adaIP, id, `{"approve":true,"seen":"seen-p1"}`); code != 403 || len(k.got) != 0 {
			t.Errorf("%s: %d %s", groups, code, text)
		}
		k.set(func() { k.status = 500 })
		m.fleet.ReadAssistant(context.Background())
		if b := m.board(adaIP); len(b.Unread) != 0 {
			t.Errorf("%s: told of what is not theirs: %+v", groups, b)
		}
		if rec := m.do(adaIP, "GET", fmt.Sprintf("/v1/approvals/%d/detail", id), ""); rec.Code != 403 {
			t.Errorf("%s: %d %s", groups, rec.Code, rec.Body)
		}
	}
}

func TestADecisionOnTheAssistantsIsPassedOnWithWhoMadeIt(t *testing.T) {
	t.Parallel()
	m, k := assistantRig(t, assistantGroups, askedByIt("p1", nil), askedByIt("p2", nil))
	b := m.board(adaIP)
	yes, no := b.Open[0].ID, b.Open[1].ID
	for body, want := range map[string]int{`{"approve":true}`: 400, `{"seen":"x"}`: 400, `{"approve":false,"seen":"seen-p1"}`: 400, `{"approve":true,"seen":"seen-p1","reason":"and more"}`: 400} {
		if code, text := m.say(adaIP, yes, body); code != want || len(k.got) != 0 {
			t.Errorf("%s: %d %s", body, code, text)
		}
	}
	code, text := m.say(adaIP, yes, `{"approve":true,"seen":"seen-p1","code":" K7M2P "}`)
	want := outbound.AssistantDecision{Approve: true, Seen: "seen-p1", Code: "K7M2P", By: outbound.AssistantPerson{Login: "ada@example.com", Name: "Ada"}}
	if code != 200 || len(k.got) != 1 || k.got[0] != want || !strings.Contains(text, `"state":"approved"`) {
		t.Fatalf("%d %s, passed on %+v", code, text, k.got)
	}
	if code, text := m.say(opIP, no, `{"approve":false,"seen":"seen-p2","reason":"not now"}`); code != 200 || k.got[1].By.Login == "" || k.got[1].Reason != "not now" {
		t.Errorf("%d %s %+v", code, text, k.got[1])
	}
	// At once, without another read.
	if b := m.board(adaIP); len(b.Open) != 0 || len(b.Decided) != 2 {
		t.Errorf("%+v", b)
	}
}

func TestWhatKarmaxRefusesIsRefusedInItsWords(t *testing.T) {
	t.Parallel()
	m, k := assistantRig(t, assistantGroups, askedByIt("p1", nil))
	id := m.board(adaIP).Open[0].ID
	yes := `{"approve":true,"seen":"seen-p1"}`
	for _, c := range []struct {
		status, want int
		text         string
	}{{403, 403, "it takes its code"}, {409, 409, "it is decided already"}, {503, 503, "KARMAX has no agent to do it with now"}} {
		k.set(func() {
			k.refuse = func(outbound.AssistantDecision, *outbound.AssistantApproval) (int, string, string) {
				return c.status, "", c.text
			}
		})
		if code, text := m.say(adaIP, id, yes); code != c.want || !strings.Contains(text, c.text) {
			t.Errorf("%d: %d %s", c.status, code, text)
		}
	}
	// Another text by now: it is on the list anew before anybody asks again.
	k.set(func() {
		k.refuse = func(_ outbound.AssistantDecision, a *outbound.AssistantApproval) (int, string, string) {
			a.Action, a.Seen = "pay 5000", "seen-new"
			return 409, "changed", "its text is not what was seen: look again"
		}
	})
	if code, _ := m.say(adaIP, id, yes); code != 409 {
		t.Errorf("%d", code)
	}
	if a := m.board(adaIP).Open[0]; a.Action != "pay 5000" || a.Seen != "seen-new" || a.ID != id {
		t.Errorf("%+v", a)
	}
	// No answer: nobody knows, and no address is told.
	k.set(func() { k.status = 500 })
	if code, text := m.say(adaIP, id, yes); code != 503 || !strings.Contains(text, "not known") || strings.Contains(text, "192.0.2.7") {
		t.Errorf("%d %s", code, text)
	}
}

func TestNobodyDecidesWhatMayBeTheirOwn(t *testing.T) {
	t.Parallel()
	m, k := assistantRig(t, assistantGroups, askedByIt("chat", func(a *outbound.AssistantApproval) { a.Raised = "chat" }), askedByIt("who", func(a *outbound.AssistantApproval) { a.Raised = "" }),
		askedByIt("own", nil))
	for _, a := range m.board(adaIP).Open {
		mine := a.Title == "Pay own"
		if a.MayDecide != mine || (a.WhyNot == "") != mine {
			t.Errorf("%+v", a)
		}
		if mine {
			continue
		}
		if code, text := m.say(adaIP, a.ID, fmt.Sprintf(`{"approve":true,"seen":%q}`, a.Seen)); code != 403 || len(k.got) != 0 {
			t.Errorf("%s: %d %s", a.Title, code, text)
		}
	}
	// The full token is the assistant's own.
	id := m.board(adaIP).Open[2].ID
	req := httptest.NewRequest("POST", fmt.Sprintf("/v1/approvals/%d/decide", id), strings.NewReader(`{"approve":true,"seen":"seen-own"}`))
	req.Header.Set("Authorization", "Bearer full")
	rec := httptest.NewRecorder()
	Handler(m.notes, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil).ServeHTTP(rec, req)
	if rec.Code != 403 || len(k.got) != 0 {
		t.Errorf("the assistant decides on its own: %d %s", rec.Code, rec.Body)
	}
	for _, a := range m.board(opIP).Open {
		if !a.MayDecide {
			t.Errorf("the operator may not: %+v", a)
		}
	}
}

func TestTheFleetsOwnComeWhileKarmaxIsAway(t *testing.T) {
	t.Parallel()
	m, k := assistantRig(t, assistantGroups, askedByIt("p1", nil))
	fleets := m.gate(ledger.ApprovalMerge, "shop")
	id := m.board(adaIP).Open[0].ID
	away := func(name, why string) {
		t.Helper()
		b := m.board(opIP)
		if len(b.Open) != 1 || b.Open[0].ID != fleets || len(b.Unread) != 1 || b.Unread[0].Source != "assistant" || !strings.Contains(b.Unread[0].Why, why) || strings.Contains(b.Unread[0].Why, "192.0.2.7") {
			t.Errorf("%s: %+v", name, b)
		}
		if b := m.board(adaIP); len(b.Open) != 0 || len(b.Unread) != 1 {
			t.Errorf("%s, Ada: %+v", name, b)
		}
		if rec := m.do(adaIP, "GET", fmt.Sprintf("/v1/approvals/%d/detail", id), ""); rec.Code != 503 {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
		if code, _ := m.say(adaIP, id, `{"approve":true,"seen":"seen-p1"}`); code != 503 {
			t.Errorf("%s: decided with %d", name, code)
		}
	}
	for status, why := range map[int]string{500: "does not answer", 404: "too old", 401: "token"} {
		k.set(func() { k.status = status })
		m.fleet.ReadAssistant(context.Background())
		away(fmt.Sprint(status), why)
	}
	k.set(func() { k.status = 0 })
	m.fleet.ReadAssistant(context.Background())
	if b := m.board(adaIP); len(b.Open) != 1 || b.Open[0].ID != id || len(b.Unread) != 0 {
		t.Errorf("back: %+v", b)
	}
	// While it is slow, the list is there at once.
	k.set(func() { k.wait = 3 * time.Second })
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.fleet.ReadAssistant(ctx); close(done) }()
	time.Sleep(50 * time.Millisecond)
	from := time.Now()
	if b := m.board(opIP); len(b.Open) != 2 || time.Since(from) > time.Second {
		t.Errorf("after %s: %+v", time.Since(from), b)
	}
	stop()
	<-done
	k.Close()
	m.fleet.ReadAssistant(context.Background())
	away("gone", "does not answer")
	m.fleet.SetAssistant(nil)
	away("no token", "no token")
}

func TestAReadFromBeforeADecisionDoesNotUndoIt(t *testing.T) {
	t.Parallel()
	m, k := newApprovalRig(t, assistantGroups), newFakeKarmax(t)
	k.all = []outbound.AssistantApproval{askedByIt("p1", nil)}
	old := slices.Clone(k.all)
	var held bool
	gate, came := make(chan struct{}), make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && held {
			close(came)
			<-gate
			_ = json.NewEncoder(w).Encode(map[string]any{"approvals": old})
			return
		}
		k.serve(w, r)
	}))
	defer slow.Close()
	m.fleet.SetAssistant(outbound.AssistantApprovals{URL: slow.URL, Token: assistantKey})
	m.fleet.ReadAssistant(context.Background())
	id := m.board(adaIP).Open[0].ID
	held = true
	done := make(chan struct{})
	go func() { m.fleet.ReadAssistant(context.Background()); close(done) }()
	<-came
	if code, text := m.say(adaIP, id, `{"approve":true,"seen":"seen-p1"}`); code != 200 {
		t.Fatalf("%d %s", code, text)
	}
	close(gate)
	<-done
	if b := m.board(adaIP); len(b.Open) != 0 || len(b.Decided) != 1 {
		t.Errorf("it waits again: %+v", b)
	}
}

func TestANewOneOfTheAssistantsIsToldOnce(t *testing.T) {
	m := newNotifyRig(t)
	k := newFakeKarmax(t)
	m.write(assistantGroups)
	m.fleet.SetAssistant(outbound.AssistantApprovals{URL: k.URL, Token: assistantKey})
	x := &Notices{N: m.notes, Of: m.fleet, Log: t.Logf}
	look := func(after time.Duration) {
		t.Helper()
		m.fleet.ReadAssistant(context.Background())
		if err := x.Look(context.Background(), time.Now().Add(after)); err != nil {
			t.Fatal(err)
		}
	}
	k.set(func() {
		k.all = []outbound.AssistantApproval{askedByIt("p1", func(a *outbound.AssistantApproval) { a.At = time.Now().UTC() })}
	})
	look(0)
	if got := m.kinds(adaIP) + m.kinds(opIP); got != "" {
		t.Fatalf("told before KARMAX's policy had its time: %s", got)
	}
	const want = "approval: The assistant waits for an approval"
	check := func(name, want string) {
		t.Helper()
		if a, o, b := m.kinds(adaIP), m.kinds(opIP), m.kinds(bobIP); a != want || o != want || b != "" {
			t.Fatalf("%s: Ada %q, the operator %q, Bob, who may only look, %q", name, a, o, b)
		}
	}
	look(callPatience)
	look(callPatience)
	check("new", want)
	if n := m.inbox(adaIP).Items[0]; n.Body != "" || n.Link != fmt.Sprintf("/approvals/%d", m.board(adaIP).Open[0].ID) {
		t.Errorf("%+v", n)
	}
	// Away and back: it still waits, and is not told anew.
	k.set(func() { k.status = 500 })
	look(callPatience)
	check("away", want)
	k.set(func() { k.status = 0 })
	look(callPatience)
	check("back", want)
	// So does one that is not among the newest any more.
	all := k.all
	k.set(func() { k.all, k.more = []outbound.AssistantApproval{}, 1 })
	look(callPatience)
	check("left out", want)
	k.set(func() { k.all, k.more = all, 0 })
	look(callPatience)
	check("shown again", want)
	// After a new start of fleetd too.
	x = &Notices{N: m.notes, Of: m.fleet, Log: t.Logf}
	look(callPatience)
	check("a new start", want)
	k.set(func() { k.all[0].State, k.all[0].Decided = "denied", time.Now().UTC(); k.more = 1 })
	look(callPatience)
	check("decided, while others are left out", want+" (read)")
}

func TestTheBoardSaysHowManyOfTheAssistantsAreLeftOut(t *testing.T) {
	t.Parallel()
	m, k := assistantRig(t, assistantGroups, askedByIt("p1", nil))
	if b := m.board(adaIP); b.More == nil || len(b.More) != 0 {
		t.Errorf("none is left out: %+v", b.More)
	}
	tag := m.do(adaIP, "GET", "/v1/approvals/board", "").Header().Get("ETag")
	got := make(chan *httptest.ResponseRecorder, 1)
	go func() { got <- m.do(adaIP, "GET", "/v1/approvals/board?wait=30s", "", "If-None-Match", tag) }()
	time.Sleep(200 * time.Millisecond) // it is held by now
	k.set(func() { k.more = 7 })
	m.fleet.ReadAssistant(context.Background())
	select {
	case rec := <-got:
		if rec.Code != 200 {
			t.Errorf("the number alone is no change: %d", rec.Code)
		}
	case <-time.After(heldLook / 2): // it looks by itself after that
		t.Error("the number alone wakes nobody who waits for a change")
	}
	for _, ip := range []string{adaIP, bobIP, opIP} {
		if b := m.board(ip); len(b.More) != 1 || b.More[0] != (fleetapi.MoreOpen{Source: "assistant", Open: 7}) || len(b.Open) != 1 {
			t.Errorf("%s: %+v", ip, b)
		}
	}
	k.set(func() { k.status = 500 })
	m.fleet.ReadAssistant(context.Background())
	if b := m.board(adaIP); len(b.More) != 0 || len(b.Unread) != 1 {
		t.Errorf("a number that was not read: %+v", b)
	}
	k.set(func() { k.status = 0 })
	m.fleet.ReadAssistant(context.Background())
	m.write("groups:\n  lookers:\n    logins: [bob@example.org]\n    allow:\n      - {api: approvals.view}\n")
	if b := m.board(bobIP); len(b.More) != 0 {
		t.Errorf("told to who may not see them: %+v", b)
	}
}

// A press for the code is no yes, whatever KARMAX has found out meanwhile, and KARMAX is not sent one.
func TestAskingForTheAssistantsCodeIsNeverTheYes(t *testing.T) {
	t.Parallel()
	m, k := assistantRig(t, assistantGroups, askedByIt("a", func(a *outbound.AssistantApproval) { a.NeedsCode, a.CodeOnly = true, true }), askedByIt("b", nil))
	rows := m.board(adaIP).Open
	if len(rows) != 2 || !rows[0].CodeOnly || rows[1].CodeOnly {
		t.Fatalf("who knows the request: %+v", rows)
	}
	one, old := rows[0], rows[1]
	say := func(id int64, body string) (int, string) { return m.say(adaIP, id, body) }

	if code, out := say(one.ID, `{"code_only":true,"seen":"seen-a"}`); code != 200 || strings.TrimSpace(out) != `{"code":"sent"}` {
		t.Errorf("%d %s", code, out)
	}
	k.set(func() { k.all[0].NeedsCode = false })
	for _, body := range []string{`{"code_only":true,"seen":"seen-a"}`, `{"code_only":true,"approve":true,"seen":"seen-a"}`} {
		if code, out := say(one.ID, body); code != 200 || strings.TrimSpace(out) != `{"code":"not_needed"}` {
			t.Errorf("%s: %d %s", body, code, out)
		}
	}
	if now := m.board(adaIP).Open; len(now) != 2 || now[0].NeedsCode || now[0].State != "pending" {
		t.Errorf("the board has not what the answer said: %+v", now)
	}
	var events []string
	all, err := m.db.EventsWhere(ledger.EventQuery{Kinds: []string{"assistant.code"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		events = append(events, e.Detail)
	}
	want := func(code string) string {
		return fmt.Sprintf(`{"approval":%d,"by":"ada@example.com","code":%q}`, one.ID, code)
	}
	slices.Sort(events)
	if !slices.Equal(events, []string{want("not_needed"), want("not_needed"), want("sent")}) {
		t.Errorf("the events: %q", events)
	}
	const sent = `{"code_only":true,"seen":"seen-a","by":{"login":"ada@example.com","name":"Ada"}}`
	k.set(func() {
		if len(k.got) != 0 || !slices.Equal(k.asked, []string{sent, sent, sent}) {
			t.Errorf("KARMAX was sent %q, and the decisions %+v", k.asked, k.got)
		}
	})
	for body, want := range map[string]int{
		`{"code_only":true}`: 400,
		`{"code_only":true,"approve":false,"reason":"no","seen":"seen-a"}`: 400,
		`{"code_only":true,"code":"K7M2P","seen":"seen-a"}`:                400,
		`{"code_only":true,"reason":"why","seen":"seen-a"}`:                400,
	} {
		if code, out := say(one.ID, body); code != want {
			t.Errorf("%s: %d %s", body, code, out)
		}
	}
	k.set(func() {
		k.refuse = func(outbound.AssistantDecision, *outbound.AssistantApproval) (int, string, string) {
			return 409, "decided", "it is decided"
		}
	})
	if code, out := say(one.ID, `{"code_only":true,"seen":"seen-a"}`); code != 409 {
		t.Errorf("one that is decided: %d %s", code, out)
	}
	k.set(func() { k.refuse, k.asked = nil, k.asked[:3] })
	// A KARMAX that does not know the request is not asked.
	if code, out := say(old.ID, `{"code_only":true,"seen":"seen-b"}`); code != 403 || !strings.Contains(out, "too old") {
		t.Errorf("%d %s", code, out)
	}
	if code, _ := m.say(bobIP, one.ID, `{"code_only":true,"seen":"seen-a"}`); code != 403 {
		t.Errorf("who only looks: %d", code)
	}
	k.set(func() {
		if len(k.got) != 0 || len(k.asked) != 3 {
			t.Errorf("more was sent on: %q %+v", k.asked[3:], k.got)
		}
		k.refuse = func(outbound.AssistantDecision, *outbound.AssistantApproval) (int, string, string) {
			return 403, "code", "it takes a code, and none can be sent now"
		}
	})
	if code, out := say(one.ID, `{"code_only":true,"seen":"seen-a"}`); code != 403 || !strings.Contains(out, "none can be sent now") {
		t.Errorf("%d %s", code, out)
	}
}

// The fleet's own have codes of another kind: the request is not for them.
func TestACodeAloneIsAskedOfTheAssistantOnly(t *testing.T) {
	t.Parallel()
	m, _ := assistantRig(t, assistantGroups)
	id := m.gate(ledger.ApprovalMerge, "shop")
	if code, out := m.say(opIP, id, `{"code_only":true,"approve":true,"seen":"`+m.seen(id)+`"}`); code != 400 {
		t.Errorf("%d %s", code, out)
	}
}

func TestTheReasonOfANoToTheAssistantHasALimit(t *testing.T) {
	t.Parallel()
	m, k := assistantRig(t, assistantGroups, askedByIt("a", nil))
	id := m.board(adaIP).Open[0].ID
	if code, out := m.say(adaIP, id, `{"approve":false,"seen":"seen-a","reason":"`+strings.Repeat("😀", 500)+"a"+`"}`); code != 400 || !strings.Contains(out, "1,000 characters") || len(k.got) != 0 {
		t.Errorf("%d %s", code, out)
	}
	if code, out := m.say(adaIP, id, `{"approve":false,"seen":"seen-a","reason":"`+strings.Repeat("😀", 500)+`"}`); code != 200 {
		t.Errorf("%d %s", code, out)
	}
	// The fleet's own have no such limit.
	own := m.gate(ledger.ApprovalMerge, "shop")
	if code, out := m.say(opIP, own, `{"approve":false,"seen":"`+m.seen(own)+`","reason":"`+strings.Repeat("a", 1500)+`"}`); code != 200 {
		t.Errorf("%d %s", code, out)
	}
}

// onlyAda gives the assistant's to one person who is no admin; op's laptop is an admin device in no group for them.
const onlyAda = `groups:
  deciders:
    logins: [ada@example.com]
    allow:
      - {api: approvals.view, kinds: [assistant]}
      - {api: approvals.decide, kinds: [assistant]}
  others:
    logins: [op@example.com]
    allow:
      - {api: approvals.view, kinds: ["*"]}
      - {api: approvals.decide, kinds: ["*"]}
`

// The assistant's are for whom a group names for that kind, admin or not.
func TestAnAdminDeviceWithoutTheGroupHasNothingOfTheAssistants(t *testing.T) {
	t.Parallel()
	for name, groups := range map[string]string{"a group without the kind": onlyAda, "no group": strings.Split(onlyAda, "  others:")[0]} {
		m, k := assistantRig(t, groups, askedByIt("p1", nil), askedByIt("p2", func(a *outbound.AssistantApproval) { a.State = "ran" }))
		k.set(func() { k.more = 7 })
		m.fleet.ReadAssistant(context.Background())
		fleets := m.gate(ledger.ApprovalMerge, "shop")
		id := m.board(adaIP).Open[0].ID
		nothing := func(when string) {
			t.Helper()
			b := m.board(opIP)
			if len(b.Open) != 1 || b.Open[0].ID != fleets || !b.Open[0].MayDecide || len(b.Decided)+len(b.More)+len(b.Unread) != 0 {
				t.Errorf("%s, %s: %+v", name, when, b)
			}
			for _, n := range []int64{id, id + 1000} { // one that is not there is refused the same way
				if rec := m.do(opIP, "GET", fmt.Sprintf("/v1/approvals/%d/detail", n), ""); rec.Code != 403 || strings.Contains(rec.Body.String(), "Pay") {
					t.Errorf("%s, %s: detail %d %s", name, when, rec.Code, rec.Body)
				}
				for _, in := range []string{`{"approve":true,"seen":"seen-p1"}`, `{"approve":false,"seen":"seen-p1","reason":"no"}`, `{"code_only":true,"seen":"seen-p1"}`} {
					if code, out := m.say(opIP, n, in); code != 403 || strings.Contains(out, "Pay") {
						t.Errorf("%s, %s: %s: %d %s", name, when, in, code, out)
					}
				}
			}
		}
		nothing("there")
		k.set(func() { k.status = 500 })
		m.fleet.ReadAssistant(context.Background())
		nothing("away")
		if len(k.got)+len(k.asked) != 0 {
			t.Errorf("%s: KARMAX was asked: %v %v", name, k.got, k.asked)
		}
	}
}

func TestAnAdminDeviceInTheGroupDecidesTheAssistants(t *testing.T) {
	t.Parallel()
	m, k := assistantRig(t, assistantGroups, askedByIt("own", nil), askedByIt("chat", func(a *outbound.AssistantApproval) { a.Raised = "chat" }))
	b := m.board(opIP)
	if len(b.Open) != 2 || !b.Open[0].MayDecide || !b.Open[1].MayDecide {
		t.Fatalf("%+v", b.Open)
	}
	for _, a := range b.Open { // as the operator: what was asked for in somebody's chat too
		if code, out := m.say(opIP, a.ID, fmt.Sprintf(`{"approve":true,"seen":%q}`, a.Seen)); code != 200 {
			t.Errorf("%s: %d %s", a.Title, code, out)
		}
	}
	if len(k.got) != 2 || k.got[0].By.Login != "op@example.com" {
		t.Errorf("%+v", k.got)
	}
	// To see is not to decide, for an admin as for anybody.
	m, k = assistantRig(t, strings.Replace(assistantGroups, "      - {api: approvals.decide, kinds: [assistant]}\n", "", 1), askedByIt("own", nil))
	a := m.board(opIP).Open[0]
	if a.MayDecide || !strings.Contains(a.WhyNot, "no group of yours") {
		t.Errorf("%+v", a)
	}
	if code, out := m.say(opIP, a.ID, `{"approve":true,"seen":"seen-own"}`); code != 403 || len(k.got) != 0 {
		t.Errorf("%d %s", code, out)
	}
	// Taken out of the group, they have nothing at the next look.
	m.write(onlyAda)
	if b := m.board(opIP); len(b.Open) != 0 {
		t.Errorf("%+v", b.Open)
	}
}

func TestAPlainUserInTheGroupDecidesTheAssistants(t *testing.T) {
	t.Parallel()
	m, k := assistantRig(t, onlyAda, askedByIt("p1", nil))
	b := m.board(adaIP)
	if len(b.Open) != 1 || !b.Open[0].MayDecide {
		t.Fatalf("%+v", b.Open)
	}
	if code, out := m.say(adaIP, b.Open[0].ID, `{"approve":true,"seen":"seen-p1"}`); code != 200 || len(k.got) != 1 || k.got[0].By.Login != "ada@example.com" {
		t.Errorf("%d %s, %+v", code, out, k.got)
	}
}

// Of the tokens on fleetd's own machine the operator's sees and decides them, the full one, the assistant's own, nothing.
func TestTheOperatorsTokenNeedsNoGroupForTheAssistants(t *testing.T) {
	t.Parallel()
	m, k := assistantRig(t, onlyAda, askedByIt("p1", nil))
	id := m.board(adaIP).Open[0].ID
	h := Handler(m.notes, Tokens{Full: "full", Relay: "relay", Console: "console", Operator: "op-token"}, nil)
	as := func(token, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	decide := fmt.Sprintf("/v1/approvals/%d/decide", id)
	for token, want := range map[string]int{"full": 0, "op-token": 1} {
		var b fleetapi.ApprovalBoard
		rec := as(token, "GET", fleetapi.PathApprovalBoard, "")
		if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil || rec.Code != 200 || len(b.Open) != want {
			t.Errorf("%s: %d %s", token, rec.Code, rec.Body)
		}
	}
	const yes = `{"approve":true,"seen":"seen-p1"}`
	if rec := as("full", "POST", decide, yes); rec.Code != 403 || len(k.got) != 0 {
		t.Errorf("the full token: %d %s", rec.Code, rec.Body)
	}
	if rec := as("op-token", "POST", decide, yes); rec.Code != 200 || len(k.got) != 1 {
		t.Errorf("the operator's token: %d %s", rec.Code, rec.Body)
	}
}

// An admin device is told of the assistant's only in the group, and what it was told before is hidden once it is out.
func TestAnAdminDeviceIsToldOfTheAssistantsOnlyInTheGroup(t *testing.T) {
	m := newNotifyRig(t)
	k := newFakeKarmax(t)
	k.all = []outbound.AssistantApproval{askedByIt("p1", nil)}
	m.fleet.SetAssistant(outbound.AssistantApprovals{URL: k.URL, Token: assistantKey})
	m.fleet.ReadAssistant(context.Background())
	x := &Notices{N: m.notes, Of: m.fleet, Log: t.Logf}
	m.ok(opIP, "POST", fleetapi.PathNotifyDevices, `{"token":"ExponentPushToken[op-12345678]","platform":"ios","version":"1.0"}`, nil)
	m.ok(opIP, "PUT", fleetapi.PathNotifySettings, `{"off":[],"quiet":false,"from":"22:00","to":"07:00"}`, nil)
	told := func(groups string, op, ada int) {
		t.Helper()
		m.write(groups)
		if err := x.Look(context.Background(), time.Now().Add(callPatience)); err != nil {
			t.Fatal(err)
		}
		for ip, want := range map[string]int{opIP: op, adaIP: ada} {
			n := 0
			for _, x := range m.inbox(ip).Items {
				if strings.HasPrefix(x.Title, "The assistant waits") {
					n++
				}
			}
			if n != want {
				t.Errorf("%s has %d, want %d", ip, n, want)
			}
		}
		m.pushes.Lock()
		defer m.pushes.Unlock()
		if op == 0 && slices.ContainsFunc(m.pushes.got, func(p notify.Message) bool { return strings.Contains(p.To, "op-") }) {
			t.Errorf("pushed: %+v", m.pushes.got)
		}
		m.pushes.got = nil
	}
	told(onlyAda, 0, 1)
	told(assistantGroups, 1, 1)
	told(onlyAda, 0, 1)
}

// The assistant's are in the inbox of requests once for each person, as a notification that says its number and no request
// beside it. Whether it is answered on the list or in KARMAX, it is settled in both, for everybody.
func TestTheInboxHasTheAssistantsOnceAndAnyAnswerSettlesIt(t *testing.T) {
	for _, where := range []string{"on the list", "in KARMAX"} {
		t.Run(where, func(t *testing.T) {
			m := newRequestRig(t)
			m.write(assistantGroups)
			k := newFakeKarmax(t)
			k.all = []outbound.AssistantApproval{askedByIt("p1", nil)}
			m.fleet.SetAssistant(outbound.AssistantApprovals{URL: k.URL, Token: assistantKey})
			x := &Notices{N: m.notes, Of: m.fleet, Log: t.Logf}
			look := func() {
				t.Helper()
				m.fleet.ReadAssistant(context.Background())
				if err := x.Look(context.Background(), time.Now().Add(callPatience)); err != nil {
					t.Fatal(err)
				}
				m.step()
			}
			look()
			look() // it is told once
			id := m.board(adaIP).Open[0].ID
			waiting := func(ip string) (n int) {
				t.Helper()
				for _, i := range m.inbox(ip).Items {
					if i.Kind != fleetapi.NotifyApproval {
						continue
					}
					if i.RequestInfo == nil || i.About == nil || *i.About != (fleetapi.RequestAbout{Type: "approval", Ref: fmt.Sprint(id)}) || i.Request != 0 || i.State != "" || i.Answerable != nil {
						t.Errorf("%s: %+v", ip, i)
					}
					if i.Read.IsZero() {
						n++
					}
				}
				var l fleetapi.RequestList
				if m.ok(ip, "GET", fleetapi.PathRequests, "", &l); len(l.Items) != 0 {
					t.Errorf("%s has it as a request too: %+v", ip, l.Items)
				}
				return n
			}
			for _, ip := range []string{adaIP, opIP} {
				if n := waiting(ip); n != 1 {
					t.Errorf("%s has it %d times", ip, n)
				}
			}
			if where == "on the list" {
				m.ok(adaIP, "POST", fmt.Sprintf("/v1/approvals/%d/decide", id), `{"approve":true,"seen":"seen-p1"}`, nil)
			} else {
				k.set(func() { k.all[0].State, k.all[0].Decided = "denied", time.Now().UTC() })
			}
			look()
			if s := k.all[0].State; s == "pending" {
				t.Errorf("KARMAX still has it as %s", s)
			}
			for _, ip := range []string{adaIP, opIP} {
				if b, n := m.board(ip), waiting(ip); n != 0 || len(b.Open) != 0 || len(b.Decided) != 1 {
					t.Errorf("%s: %d wait in the inbox, the list has %+v", ip, n, b)
				}
			}
		})
	}
}
