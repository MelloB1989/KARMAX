package runtime

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/wasmloop"
	"github.com/MelloB1989/karmax/internal/withheld"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

func TestAFleetsCodeIsTheOneInTheOperatorsChat(t *testing.T) {
	c := newChat(t)
	p := c.pending("fleet-a", "pay 5 to ram@example.com", time.Hour)
	err := c.m.fleetCode(p, "")
	code := approvalCodes.given(p.ID)
	if err == nil || code == "" || len(c.sent) != 1 || !strings.HasSuffix(c.sent[0], "\nReply: yes "+code) || strings.Contains(err.Error(), code) {
		t.Fatalf("%v, sent %q", err, c.sent)
	}
	if err := c.m.fleetCode(p, ""); err == nil || len(c.sent) != 1 || approvalCodes.given(p.ID) != code {
		t.Errorf("asked again: %v, %q", err, c.sent)
	}
	other := c.pending("fleet-b", "pay 6", time.Hour)
	_ = c.m.fleetCode(other, "")
	if err := c.m.fleetCode(p, approvalCodes.given(other.ID)); err == nil {
		t.Error("another one's code is taken")
	}
	if err := c.m.fleetCode(p, " "+strings.ToLower(code)); err != nil {
		t.Errorf("the right one: %v", err)
	}
	if err := c.m.fleetCode(p, code); err == nil {
		t.Error("it is taken twice")
	}
}

func TestWrongCodesOfAFleetCloseItsListAlone(t *testing.T) {
	c := newChat(t)
	p, other := c.pending("fleet-c", "pay 5", time.Hour), c.pending("fleet-d", "pay 6", time.Hour)
	code, others := shownCode(c, p), shownCode(c, other)
	n := len(c.sent)
	for i, guess := range wrongOnes(code, fleetRounds*wrongCodesMost) {
		if err := c.m.fleetCode(p, guess, fmt.Sprintf("person%d@example.com", i/fleetGuessesEach)); err == nil {
			t.Fatalf("%q is taken", guess)
		}
		if i == wrongCodesMost && c.m.fleetCode(p, "") == nil {
			t.Fatal("no code is one")
		}
	}
	for _, try := range []string{"", code} {
		if err := c.m.fleetCode(p, try, "omar@example.com"); err == nil || !strings.Contains(err.Error(), "own chat") {
			t.Errorf("%q: it goes on: %v", try, err)
		}
	}
	if len(c.sent) != n || wrongSoFar(p.ID) != 0 || approvalCodes.given(p.ID) != code {
		t.Errorf("the operator's chat has it otherwise now: %q, %d wrong", c.sent[n:], wrongSoFar(p.ID))
	}
	if ok, told := c.says(p, "yes "+code); !ok {
		t.Errorf("their own yes is refused: %s", told)
	}
	if err := c.m.fleetCode(other, others); err != nil {
		t.Errorf("the guesses count against another one: %v", err)
	}
}

// The right code uses up none of the wrong ones it may still have.
func TestARightCodeIsNoGuess(t *testing.T) {
	c := newChat(t)
	p := c.pending("fleet-j", "pay 5", time.Hour)
	code := shownCode(c, p)
	_ = c.m.fleetCode(p, "")
	if err := c.m.fleetCode(p, code); err != nil {
		t.Fatal(err)
	}
	if l, err := c.db.KVList(fleetGuessGroup); err != nil || len(l) != 0 {
		t.Errorf("%v %v", l, err)
	}
}

func TestAFleetAsksForCodesOutOfAShareOfItsOwn(t *testing.T) {
	c := newChat(t)
	asked, wait := 0, ""
	ask := func(login string) {
		t.Helper()
		asked++
		n := len(c.sent)
		if wait = c.m.fleetCode(c.pending(fmt.Sprint("fleet-s", asked), "pay 5", time.Hour), "", login).Error(); len(c.sent) == n {
			return
		}
		wait = ""
	}
	for range fleetSendsEach {
		if ask("asha@example.com"); wait != "" {
			t.Fatal(wait)
		}
	}
	if ask("Asha@example.com"); !strings.Contains(wait, "can be asked for in 6") {
		t.Errorf("one person has more than their share: %q", wait)
	}
	for range fleetSendsMost - fleetSendsEach {
		if ask("omar@example.com"); wait != "" {
			t.Fatal(wait)
		}
	}
	if ask("priya@example.com"); wait == "" {
		t.Error("together they have more than the fleet's share")
	}
	if !c.m.roomFor(mostAnHour) {
		t.Error("the chat's own messages of the hour are fewer by it")
	}
	// An hour later there is room again.
	if _, err := c.db.DB().Exec("UPDATE kv_memory SET expires_at = '2026-01-01 00:00:00'"); err != nil {
		t.Fatal(err)
	}
	if ask("asha@example.com"); wait != "" {
		t.Error(wait)
	}
}

// One that does not go takes nothing from the chat: no wait, no slot, no code.
func TestAFleetsFailedSendLeavesTheChatAsItWas(t *testing.T) {
	c := newChat(t)
	c.down = true
	for range 3 {
		if err := c.m.fleetCode(c.pending(fmt.Sprint("fleet-w", time.Now().UnixNano()), "pay 5", time.Hour), "", "asha@example.com"); err == nil {
			t.Fatal("no code is one")
		}
	}
	if c.m.chatWaiting() || !c.m.roomFor(mostAnHour) {
		t.Error("the chat waits for it")
	}
	if until, err := c.m.freeAt(fleetSendsEach, fleetSends("asha@example.com")); err != nil || !until.IsZero() {
		t.Errorf("it is counted: %v %v", until, err)
	}
}

// One too long for one message takes a slot for each of its parts, or none.
func TestALongOneIsAskedForWholeOrNotAtAll(t *testing.T) {
	c := newChat(t)
	_ = c.m.fleetCode(c.pending("fleet-k", "pay 5", time.Hour), "", "asha@example.com")
	n := len(c.sent)
	long := c.pending("fleet-l", strings.Repeat("ask ram@example.com for the report of the week. ", 80), time.Hour)
	if err := c.m.fleetCode(long, "", "asha@example.com"); err == nil || !strings.Contains(err.Error(), "can be asked for in") || len(c.sent) != n {
		t.Errorf("%v, %d messages", err, len(c.sent)-n)
	}
	if err := c.m.fleetCode(long, "", "omar@example.com"); err == nil || !strings.HasSuffix(c.lastSent(), "yes "+approvalCodes.given(long.ID)) {
		t.Errorf("%v %q", err, c.lastSent())
	}
	if err := c.m.fleetCode(long, approvalCodes.given(long.ID), "omar@example.com"); err != nil {
		t.Error(err)
	}
}

// Two who ask for the code of one at once get one message.
func TestACodeOnItsWayIsNotSentTwice(t *testing.T) {
	c := newChat(t)
	p := c.pending("fleet-m", "pay 5", time.Hour)
	post, began, gate, done := c.m.post, make(chan struct{}), make(chan struct{}), make(chan struct{})
	c.m.post = func(producer, text string) (string, error) {
		close(began)
		<-gate
		return post(producer, text)
	}
	go func() { _ = c.m.fleetCode(p, ""); close(done) }()
	<-began
	if err := c.m.fleetCode(p, ""); err == nil || !strings.Contains(err.Error(), "on its way") {
		t.Errorf("%v", err)
	}
	if err := c.m.fleetCode(p, approvalCodes.given(p.ID)); err == nil {
		t.Error("a code is taken that nobody was shown")
	}
	close(gate)
	<-done
	if len(c.sent) != 1 {
		t.Errorf("%d messages", len(c.sent))
	}
}

// What a run asks for by itself is KARMAX's own only when it is known to have
// read nothing of anybody's.
func TestWhereARunByItselfAsks(t *testing.T) {
	c := newChat(t)
	rt := &KarmaxRuntime{log: zap.NewNop(), store: c.db, cfg: &config.KarmaxConfig{}}
	raised := func(kind string, do func(w *wasmKit), payload map[string]any) string {
		t.Helper()
		w := &wasmKit{rt: rt, loop: "chat-sweep"}
		title := fmt.Sprint("q", time.Now().UnixNano())
		err := w.runGuest(context.Background(), &loopKit{rt: rt, trigger: loopkit.Trigger{Kind: kind, Payload: payload}}, func(context.Context, time.Duration, string, map[string]any) error {
			do(w)
			w.Calls(wasmloop.FnPropose)
			return w.base().Propose(title, "", "do it")
		})
		if err != nil {
			t.Fatal(err)
		}
		all, err := c.db.ListProposals("pending", 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range all {
			if p.Title == title {
				return p.RaisedIn
			}
		}
		t.Fatal("not raised")
		return ""
	}
	for name, tc := range map[string]struct {
		do   func(w *wasmKit)
		want string
	}{
		"nothing read":        {func(w *wasmKit) { w.Calls(wasmloop.FnLog); w.Calls(wasmloop.FnTrigger) }, store.RaisedOwn},
		"a question":          {func(w *wasmKit) { w.Calls(wasmloop.FnAsk) }, ""},
		"a tool":              {func(w *wasmKit) { w.Calls(wasmloop.FnTool) }, ""},
		"a summary of a chat": {func(w *wasmKit) { w.Calls(wasmloop.FnChatGet) }, ""},
		"a call that is new":  {func(w *wasmKit) { w.Calls("read_everything") }, ""},
	} {
		if got := raised(loopkit.TriggerSchedule, tc.do, nil); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	left := map[string]any{"ask_for": "what Asha wrote"}
	for _, kind := range []string{loopkit.TriggerTimer, loopkit.TriggerManual} {
		if got := raised(kind, func(*wasmKit) {}, left); got != "" {
			t.Errorf("%s: what an earlier run left for this one: %q", kind, got)
		}
	}
	// A loop of this program's own can read without a word.
	k := &loopKit{rt: rt, loopName: "l", run: &loopRunState{}, trigger: loopkit.Trigger{Kind: loopkit.TriggerSchedule}}
	if got := builtin.RaisedIn(k.raising()); got != "" {
		t.Errorf("a loop that is part of this program: %q", got)
	}
}

func TestACodeThatWasNotSentIsAskedForAnew(t *testing.T) {
	c := newChat(t)
	p := c.pending("fleet-e", "pay 5", time.Hour)
	c.down = true
	if err := c.m.fleetCode(p, ""); err == nil || !strings.Contains(err.Error(), "could not be sent") {
		t.Errorf("%v", err)
	}
	c.down = false
	if err := c.m.fleetCode(p, ""); err == nil || len(c.sent) != 1 || !strings.HasSuffix(c.sent[0], "yes "+approvalCodes.given(p.ID)) {
		t.Errorf("%v %q", err, c.sent)
	}
}

func TestACodeIsForTheTextItStoodUnder(t *testing.T) {
	c := newChat(t)
	p := c.pending("fleet-f", "pay 5", time.Hour)
	code := shownCode(c, p)
	p.ProposedAction = "pay 5000"
	if err := c.m.fleetCode(p, code); err == nil {
		t.Error("the code for 5 pays 5000")
	}
	q := c.pending("fleet-g", "pay 7", time.Hour)
	leaked := shownCode(c, q)
	withheld.Out("somebody else says " + leaked)
	if err := c.m.fleetCode(q, leaked); err == nil {
		t.Error("a code that another message named is taken")
	}
}

// Whose place a proposal comes from is kept with it.
func TestAProposalKeepsWhereItWasRaised(t *testing.T) {
	c := newChat(t)
	tool := &builtin.ProposeTool{Store: c.db, AgentID: "main"}
	chat := memory.ChatSource("whatsapp", "1", "15550101", "15550101", "m1", time.Now())
	own := chat
	own.Operator = true
	for title, tc := range map[string]struct {
		from memory.Source
		turn *memory.Turn
		read []memory.Source
		want string
	}{
		"by itself":               {memory.Internal("nightly"), new(memory.Turn), nil, ""},
		"by itself, of a chat":    {memory.Internal("nightly"), new(memory.Turn), []memory.Source{chat}, ""},
		"by itself, of a mail":    {memory.Internal("nightly"), new(memory.Turn), []memory.Source{{}}, ""},
		"by itself, nobody noted": {memory.Internal("nightly"), nil, nil, ""},
		"in the operator's app":   {memory.Internal("app"), nil, []memory.Source{chat}, store.RaisedOwn},
		"in the operator's chat":  {own, new(memory.Turn), []memory.Source{{}}, store.RaisedOwn},
		"in a chat":               {chat, nil, nil, store.RaisedChat},
		"nobody knows":            {memory.Source{}, nil, nil, ""},
	} {
		ctx := memory.WithSource(memory.InTurn(context.Background(), tc.turn), tc.from)
		for _, s := range tc.read {
			memory.Saw(ctx, s)
		}
		res, err := tool.Execute(ctx, map[string]any{"title": title, "action": "do it", "floor": "payments"})
		if err != nil || res.IsError {
			t.Fatal(err, res.Error)
		}
		all, err := c.db.ListProposals("pending", 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range all {
			if p.Title == title && p.RaisedIn != tc.want {
				t.Errorf("%s: %q", title, p.RaisedIn)
			}
		}
	}
}

// The words of one approval can name the code of another.
func TestAFleetsListHasNoCode(t *testing.T) {
	c := newChat(t)
	p := c.pending("fleet-h", "pay 5", time.Hour)
	code := shownCode(c, p)
	if err := c.db.CreateProposal(store.StoredProposal{ID: "fleet-i", Title: "Say yes " + code, ProposedAction: "send " + code}); err != nil {
		t.Fatal(err)
	}
	srv := api.New("127.0.0.1:0", 0, "full", "browser", nil, c.db, nil, nil, &config.KarmaxConfig{}, zap.NewNop())
	const token = "a-token-of-the-fleet-alone-1234"
	if err := srv.SetFleetToken(token); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/api/fleet/approvals", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "fleet-i") || !strings.Contains(w.Body.String(), "Say yes "+code) || strings.Contains(w.Body.String(), "masked") {
		t.Errorf("%d, code %s: %s", w.Code, code, w.Body)
	}
	if approvalCodes.open(p) {
		t.Error("the list has a code that is taken")
	}
}

// The agent answers from its whole conversation, which others wrote in too.
func TestARunThatAskedTheAgentIsNotKnownToHaveReadNobodys(t *testing.T) {
	f := newLongWorkFlow(t, "")
	k := &loopKit{loopName: "nightly", agentID: "nexus", rt: f.rt, trigger: loopkit.Trigger{Kind: loopkit.TriggerSchedule},
		run: &loopRunState{read: new(memory.Turn)}}
	if got := builtin.RaisedIn(k.raising()); got != store.RaisedOwn {
		t.Fatalf("before it: %q", got)
	}
	_, _ = k.AskWithTools(context.Background(), "anything new?", nil)
	if got := builtin.RaisedIn(k.raising()); got != "" {
		t.Errorf("after it: %q", got)
	}
}
