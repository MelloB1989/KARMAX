package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/wasmloop"
	"github.com/MelloB1989/karmax/internal/withheld"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

const review3Token = "a-token-of-the-fleet-alone-1234"

func review3Door(t *testing.T, c *chatOf) func(method, path string, in any) (int, string) {
	t.Helper()
	reg := agent.NewRegistry(nil, c.db, zap.NewNop())
	if _, err := reg.Register(agent.AgentDef{ID: "a"}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	srv := api.New("127.0.0.1:0", 0, "full", "browser", reg, c.db, nil, nil, &config.KarmaxConfig{}, zap.NewNop())
	srv.OnFleetApprovals(func(p store.StoredProposal, code, login string) error { return c.m.fleetCode(p, code, login) }, c.m.fleetElsewhere)
	if err := srv.SetFleetToken(review3Token); err != nil {
		t.Fatal(err)
	}
	return func(method, path string, in any) (int, string) {
		b, _ := json.Marshal(in)
		req := httptest.NewRequest(method, "/api/fleet/approvals"+path, strings.NewReader(string(b)))
		req.Header.Set("Authorization", "Bearer "+review3Token)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
}

// A no's reason reads the same whether or not a word of it is an open code, in
// each shape, and the code is void after it.
func TestReview3AReasonReadsTheSameWithAndWithoutACode(t *testing.T) {
	for i, shape := range []string{"%s", "code %s", "code: %s", "the code is %s", "password=%s", "--token %s", "yes %s", "%s is your code",
		"https://example.com/?key=%s", "OTP %s", "a%sb", "`%s`"} {
		var notes [2]string
		c := newChat(t)
		wanted := c.pending(fmt.Sprint("r3-w", i), "pay 5", time.Hour)
		code := shownCode(c, wanted)
		door := review3Door(t, c)
		for j, on := range []bool{true, false} {
			p := c.pending(fmt.Sprintf("r3-n%d-%d", i, j), "pay 6", time.Hour)
			if !on {
				withheld.Set(newCodeKeeper())
			}
			status, body := door("POST", "/"+p.ID+"/decision", map[string]any{"approve": false, "seen": p.Hash(), "reason": fmt.Sprintf(shape, code), "by": api.FleetPerson{Login: "asha@example.com"}})
			_, list := door("GET", "", nil)
			withheld.Set(approvalCodes)
			var out struct{ Approval api.FleetApproval }
			_ = json.Unmarshal([]byte(body), &out)
			var all struct{ Approvals []api.FleetApproval }
			_ = json.Unmarshal([]byte(list), &all)
			for _, a := range all.Approvals {
				if a.ID == p.ID {
					notes[j] = fmt.Sprint(status, out.Approval.Note, out.Approval.Masked, a.Note, a.Masked)
				}
			}
		}
		if notes[0] == "" || notes[0] != notes[1] {
			t.Errorf("%q: with the code %q, without %q", shape, notes[0], notes[1])
		}
		if approvalCodes.open(wanted) {
			t.Errorf("%q: everybody reads a code that is still taken", shape)
		}
	}
}

// What a loop proposes with a sender's words in it, as the fleet's list shows it.
func TestReview3ALoopsProposalTellsNoCode(t *testing.T) {
	for _, shown := range []bool{false, true} {
		t.Run(fmt.Sprint("in the chat too ", shown), func(t *testing.T) { review3Loop(t, shown) })
	}
}

func review3Loop(t *testing.T, shown bool) {
	c := newChat(t)
	wanted := c.pending("r3-x", "pay 5", time.Hour)
	code := shownCode(c, wanted)
	w := &wasmKit{rt: &KarmaxRuntime{log: zap.NewNop(), store: c.db, cfg: &config.KarmaxConfig{}}, loop: "chat"}
	guesses := wrongOnes(code, 60)
	guesses[30] = code
	if err := w.ForTool(context.Background()).(*wasmKit).base().Propose("Reply", "Asha wrote: "+strings.Join(guesses, ", "), "say hello to asha@example.com"); err != nil {
		t.Fatal(err)
	}
	if shown { // what the mirror does with each new one that it pushes
		l, _ := c.db.ListProposals("pending", 10)
		for _, p := range l {
			if p.Title == "Reply" {
				c.m.handle(shownEvent(p))
			}
		}
		t.Logf("the code is open after the new one was shown: %v", approvalCodes.open(wanted))
	}
	door := review3Door(t, c)
	_, body := door("GET", "", nil)
	var all struct{ Approvals []api.FleetApproval }
	_ = json.Unmarshal([]byte(body), &all)
	for _, a := range all.Approvals {
		if a.Title != "Reply" {
			continue
		}
		words := strings.Split(strings.TrimPrefix(a.Reason, "Asha wrote: "), ", ")
		for i, word := range words {
			if i < len(guesses) && word != guesses[i] {
				t.Logf("word %d reads %q, was a code: %v, raised %q", i, word, guesses[i] == code, a.Raised)
				if guesses[i] == code && approvalCodes.open(wanted) {
					status, out := door("POST", "/"+wanted.ID+"/decision", map[string]any{"code_only": true, "seen": wanted.Hash(), "by": api.FleetPerson{Login: "x@example.com"}})
					t.Errorf("the list told an open code (%d %.60s); it is taken: %v", status, out, c.m.fleetCode(wanted, guesses[i], "x@example.com") == nil)
				}
			}
		}
	}
}

// A tool whose own request went to a task says nothing more in that chat.
func TestReview3AToolDoesNotSpeakForARequestATaskOwns(t *testing.T) {
	w := &wasmKit{rt: &KarmaxRuntime{log: zap.NewNop(), cfg: &config.KarmaxConfig{}}, loop: "chat"}
	w.run.Store(&loopRunState{})
	w.setTrigger(loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{"channel_id": "1@g.us", "content": "hi"}})
	tool := w.ForTool(context.Background()).(*wasmKit)
	tool.base().run.handedTo("req-1") // what its ask does (noteOwner)
	t.Logf("the refusal that wasmKit.Tool asks: for the tool %v, for the run %v; that of its gateway: %v",
		tool.whole().run.Load().refusal("send"), w.whole().run.Load().refusal("send"), tool.base().run.refusal("gateway"))
	if tool.whole().run.Load().refusal("send") == nil {
		t.Error("the tool may still send into the chat of a request that a task owns")
	}
}

// code_only through the door: it decides nothing, and all of it stays in the share.
func TestReview3CodeOnlyNeitherDecidesNorFloods(t *testing.T) {
	c := newChat(t)
	door := review3Door(t, c)
	seen := map[string]int{}
	for i := range 40 {
		p := c.pending(fmt.Sprint("r3-f", i), fmt.Sprint("pay ", i), time.Hour)
		for _, approve := range []any{nil, true} {
			in := map[string]any{"code_only": true, "seen": p.Hash(), "by": api.FleetPerson{Login: fmt.Sprintf("p%d@example.com", i)}}
			if approve != nil {
				in["approve"] = approve
			}
			status, _ := door("POST", "/"+p.ID+"/decision", in)
			seen[fmt.Sprint(status)]++
		}
		if c.get(p.ID).Status != "pending" {
			t.Fatal("decided")
		}
	}
	t.Logf("%v, %d messages", seen, len(c.sent))
	if len(c.sent) > fleetSendsMost {
		t.Errorf("%d messages", len(c.sent))
	}
}

// Somebody at their limit who goes on trying takes no place from the others.
func TestReview3OneAtTheLimitDoesNotCloseItForOthers(t *testing.T) {
	c := newChat(t)
	p := c.pending("r3-l", "pay 5", time.Hour)
	code := shownCode(c, p)
	wrong := wrongOnes(code, 40)
	for _, g := range wrong[:fleetGuessesEach] {
		_ = c.m.fleetCode(p, g, "asha@example.com")
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_ = c.m.fleetCode(p, wrong[10], "Asha@example.com")
				}
			}
		})
	}
	closed, listed := 0, 0
	for range 100 {
		if err := c.m.fleetCode(p, "", "omar@example.com"); err == errFleetClosed {
			closed++
		}
		if c.m.fleetElsewhere(p) != "" {
			listed++
		}
	}
	close(stop)
	wg.Wait()
	t.Logf("of 100 tries of somebody else %d were told it is closed for good; the list said so %d times", closed, listed)
	if closed > 0 || listed > 0 {
		t.Error("one person shuts out another while they go on")
	}
	if err := c.m.fleetCode(p, code, "omar@example.com"); err != nil {
		t.Errorf("after it: %v", err)
	}
}

// One the policy carried out by itself is never shown in the operator's chat,
// and stays on the list for 7 days: each code given meanwhile is looked for in it.
func TestReview3ADecidedOnesTextTellsNoLaterCode(t *testing.T) {
	c := newChat(t)
	random := rand.New(rand.NewPCG(3, 4))
	var words []string
	for len(words) < 8000 {
		b := make([]byte, codeLength)
		for i := range b {
			b[i] = codeLetters[random.IntN(len(codeLetters))]
		}
		if w := string(b); hasDigitAndLetter(w) && !numberWord(w) {
			words = append(words, w)
		}
	}
	text := strings.Join(words, " ")
	done := store.StoredProposal{ID: "r3-done", AgentID: "main", Title: "Note", Summary: text, ProposedAction: "keep the note", RaisedIn: store.RaisedChat}
	if err := c.db.CreateProposal(done); err != nil {
		t.Fatal(err)
	}
	if _, err := c.db.DecideProposalIfPending(done.ID, "executed", "", api.ByPolicy); err != nil {
		t.Fatal(err)
	}
	wanted := c.pending("r3-later", "pay 5", time.Hour)
	shownCode(c, wanted)
	door := review3Door(t, c)
	told := 0
	for i := range 20 {
		word := words[random.IntN(len(words))]
		approvalCodes.mu.Lock()
		approvalCodes.by[wanted.ID].code = word // as if it had been drawn
		approvalCodes.mu.Unlock()
		_, body := door("GET", "", nil)
		var all struct{ Approvals []api.FleetApproval }
		_ = json.Unmarshal([]byte(body), &all)
		for _, a := range all.Approvals {
			if a.ID != done.ID {
				continue
			}
			for j, got := range strings.Split(a.Reason, " ") {
				if j < len(words) && got != words[j] {
					if words[j] == word && approvalCodes.open(wanted) {
						told++
					}
					break
				}
			}
			if i == 0 {
				t.Logf("%d bytes of text, %d words, state %q", len(a.Reason), len(words), a.State)
			}
		}
	}
	t.Logf("%d of 20 codes drawn from the text are read off the list, still open", told)
	if told > 0 {
		t.Error("the list tells a code that is open")
	}
}

// The send itself, with the real call.
func TestReview3AToolsSendAfterItsRequestWentToATask(t *testing.T) {
	reg := tools.NewRegistry()
	send := &sendRecorder{}
	reg.Register(send)
	rt := &KarmaxRuntime{log: zap.NewNop(), tools: reg, cfg: &config.KarmaxConfig{}}
	rt.taskHooks.decide = func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) {
		return &loopkit.Decision{}, nil
	}
	w := &wasmKit{rt: rt, loop: "chat-monitor"}
	w.run.Store(&loopRunState{})
	w.setTrigger(loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{"channel_id": teamChat, "content": "hi"}})
	var tool wasmloop.Kit = w
	if k, ok := any(w).(wasmloop.ToolKit); ok {
		tool = k.ForTool(context.Background())
	}
	tool.(*wasmKit).base().run.handedTo("req-1")
	_, err := tool.(*wasmKit).Tool(context.Background(), "whatsapp_send_message", map[string]any{"to": teamChat, "text": "Here is a quick version."})
	if err == nil {
		t.Errorf("the tool spoke for a request a task owns: %v", send.sent)
	}
}
