package runtime

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/withheld"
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

func TestWrongCodesOfAFleetCloseThatOneAlone(t *testing.T) {
	c := newChat(t)
	p, other := c.pending("fleet-c", "pay 5", time.Hour), c.pending("fleet-d", "pay 6", time.Hour)
	shownCode(c, other)
	for round := range fleetRounds {
		_ = c.m.fleetCode(p, "")
		code := approvalCodes.given(p.ID)
		for _, guess := range wrongOnes(code, wrongCodesMost) {
			if err := c.m.fleetCode(p, guess); err == nil {
				t.Fatalf("%q is taken", guess)
			}
		}
		if err := c.m.fleetCode(p, code); err == nil {
			t.Fatalf("round %d: the code counts after %d wrong ones", round, wrongCodesMost)
		}
	}
	n := len(c.sent)
	if err := c.m.fleetCode(p, ""); err == nil || !strings.Contains(err.Error(), "own chat") || len(c.sent) != n {
		t.Errorf("it goes on: %v", err)
	}
	if wrongSoFar(other.ID) != 0 || c.m.fleetCode(other, approvalCodes.given(other.ID)) != nil {
		t.Error("the guesses count against another one")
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
	for title, tc := range map[string]struct {
		from memory.Source
		want string
	}{
		"by itself":    {memory.Internal("nightly"), store.RaisedOwn},
		"in a chat":    {memory.ChatSource("whatsapp", "1", "15550101", "15550101", "m1", time.Now()), store.RaisedChat},
		"nobody knows": {memory.Source{}, ""},
	} {
		res, err := tool.Execute(memory.WithSource(context.Background(), tc.from), map[string]any{"title": title, "action": "do it", "floor": "payments"})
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
	code := shownCode(c, c.pending("fleet-h", "pay 5", time.Hour))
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
	if w.Code != 200 || !strings.Contains(w.Body.String(), "fleet-i") || strings.Contains(w.Body.String(), code) {
		t.Errorf("%d, code %s: %s", w.Code, code, w.Body)
	}
}
