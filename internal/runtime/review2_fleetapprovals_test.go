package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/wasmloop"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// The reason of a no comes back with every code in it masked. Whoever wrote the
// reason sees which of their words was one, and none of them was counted.
func TestReview2TheReasonOfANoTellsNoCode(t *testing.T) {
	c := newChat(t)
	wanted, given := c.pending("rev2-a", "pay 5", time.Hour), c.pending("rev2-b", "pay 6", time.Hour)
	code := shownCode(c, wanted)
	guesses := wrongOnes(code, 100)
	guesses[60] = code

	srv := api.New("127.0.0.1:0", 0, "full", "browser", nil, c.db, nil, nil, &config.KarmaxConfig{}, zap.NewNop())
	const token = "a-token-of-the-fleet-alone-1234"
	if err := srv.SetFleetToken(token); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"approve": false, "seen": given.Hash(), "reason": strings.Join(guesses, ", "),
		"by": api.FleetPerson{Login: "asha@example.com"}})
	req := httptest.NewRequest("POST", "/api/fleet/approvals/"+given.ID+"/decision", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, req)
	var out struct{ Approval api.FleetApproval }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
		t.Fatal(w.Code, err, w.Body)
	}

	var hidden []string
	for i, word := range strings.Split(out.Approval.Note, ", ") {
		if i < len(guesses) && word != guesses[i] {
			hidden = append(hidden, guesses[i])
		}
	}
	if len(hidden) != 1 {
		return
	}
	counted, err := c.db.KVList(fleetGuessGroup)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.m.fleetCode(wanted, hidden[0], "asha@example.com"); err == nil {
		t.Errorf("%d guesses in one reason, %d counted: the one that is masked is the operator's code, and it is taken", len(guesses), len(counted))
	}
}

// A tool that a loop provides can be called, with somebody's words as its
// input, while a scheduled run of that loop has read nothing yet. Both use the
// one run of the kit.
func TestReview2AToolCalledDuringARunIsNotThatRun(t *testing.T) {
	c := newChat(t)
	rt := &KarmaxRuntime{log: zap.NewNop(), store: c.db, cfg: &config.KarmaxConfig{}}
	w := &wasmKit{rt: rt, loop: "nightly"}
	started, end, over := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		over <- w.runGuest(context.Background(), &loopKit{rt: rt, trigger: loopkit.Trigger{Kind: loopkit.TriggerSchedule}},
			func(context.Context, time.Duration, string, map[string]any) error {
				close(started)
				<-end
				return nil
			})
	}()
	<-started
	// What dispatch does for the propose of a provided tool (InvokeTool).
	tool := w.ForTool(context.Background()).(*wasmKit)
	tool.Calls(wasmloop.FnPropose)
	err := tool.base().Propose("Access", "", "give asha@example.com access")
	close(end)
	if err := <-over; err != nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	all, err := c.db.ListProposals("pending", 10)
	if err != nil || len(all) != 1 {
		t.Fatal(fmt.Sprint(len(all)), err)
	}
	if all[0].RaisedIn == store.RaisedOwn {
		t.Error("what the caller of a tool asked for is raised as KARMAX's own")
	}
}

// Once the fleet's tries are used up, the list says where alone a yes counts.
func TestReview2AClosedListSaysSo(t *testing.T) {
	c := newChat(t)
	p := c.pending("rev2-c", "pay 5", time.Hour)
	code := shownCode(c, p)
	for i, guess := range wrongOnes(code, fleetRounds*wrongCodesMost) {
		if why := c.m.fleetElsewhere(p); why != "" {
			t.Fatalf("closed after %d: %s", i, why)
		}
		_ = c.m.fleetCode(p, guess, fmt.Sprintf("person%d@example.com", i/fleetGuessesEach))
	}
	if why := c.m.fleetElsewhere(p); !strings.Contains(why, "too many wrong codes were tried") {
		t.Errorf("the list still says that a code will do: %q", why)
	}
	if err := c.m.fleetCode(p, code, "admin@example.com"); err == nil {
		t.Error("the right code is taken after ten wrong ones")
	}
	if onlyInApp(c.db, p) {
		t.Error("it is said to be for the app alone")
	}
	if ok, told := c.says(p, "yes "+code); !ok {
		t.Errorf("the operator's own yes is refused: %s", told)
	}
}

// What the reasons of 20 noes cost at each reading of the list, every 5
// seconds, and how many codes one of them tries.
func TestReview2WhatLongReasonsCost(t *testing.T) {
	c := newChat(t)
	shownCode(c, c.pending("rev2-d", "pay 5", time.Hour))
	random := rand.New(rand.NewPCG(1, 2))
	tried := map[string]bool{}
	for i := range 20 {
		b := make([]byte, 60000)
		for j := range b {
			if b[j] = codeLetters[random.IntN(len(codeLetters))]; j%9 == 8 {
				b[j] = ' '
			}
		}
		if i == 0 {
			letters := strings.ReplaceAll(string(b), " ", "")
			for j := range len(letters) - codeLength {
				if w := letters[j : j+codeLength]; hasDigitAndLetter(w) {
					tried[w] = true
				}
			}
		}
		id := fmt.Sprint("rev2-n", i)
		c.pending(id, "pay 6", time.Hour)
		if won, err := c.db.DecideProposalIfPending(id, "rejected", string(b), "fleet: asha@example.com"); err != nil || !won {
			t.Fatal(won, err)
		}
	}
	srv := api.New("127.0.0.1:0", 0, "full", "browser", nil, c.db, nil, nil, &config.KarmaxConfig{}, zap.NewNop())
	const token = "a-token-of-the-fleet-alone-1234"
	if err := srv.SetFleetToken(token); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		req := httptest.NewRequest("GET", "/api/fleet/approvals", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w, from := httptest.NewRecorder(), time.Now()
		srv.Handler().ServeHTTP(w, req)
		t.Logf("status %d, %d bytes in %s; one reason tries %d codes", w.Code, w.Body.Len(), time.Since(from), len(tried))
	}
}

// One person's guesses do not end the yes of everybody else on the fleet.
func TestOnePersonsGuessesLeaveTheYesToOthers(t *testing.T) {
	c := newChat(t)
	p := c.pending("rev2-e", "pay 5", time.Hour)
	code := shownCode(c, p)
	for i, guess := range wrongOnes(code, fleetRounds*wrongCodesMost+2) {
		login := "asha@example.com"
		if i%2 == 1 {
			login = "Asha@Example.com"
		}
		if err := c.m.fleetCode(p, guess, login); err == nil {
			t.Fatal("a wrong code is taken")
		}
	}
	n := len(c.sent)
	for _, try := range []string{"", code} {
		if err := c.m.fleetCode(p, try, "asha@example.com"); err == nil || !strings.Contains(err.Error(), "too many wrong codes were tried") {
			t.Errorf("%q: they go on: %v", try, err)
		}
	}
	if len(c.sent) != n {
		t.Error("a code was sent for somebody who has no try left")
	}
	if err := c.m.fleetCode(p, code, "admin@example.com"); err != nil {
		t.Errorf("an admin's right code is refused: %v", err)
	}
}

// A tool's call reads and settles nothing for the run that goes on, but what it
// sends is still that run's.
func TestAToolsCallSharesOnlyTheSendsOfTheRun(t *testing.T) {
	w := &wasmKit{rt: &KarmaxRuntime{log: zap.NewNop(), cfg: &config.KarmaxConfig{}}, loop: "nightly"}
	run := &loopRunState{}
	w.run.Store(run)
	w.setTrigger(loopkit.Trigger{Kind: loopkit.TriggerSchedule})
	tool := w.ForTool(context.Background()).(*wasmKit)
	if k := tool.base(); k.run == run || k.run == nil || k.trigger.Kind != loopkit.TriggerSchedule {
		t.Errorf("%+v", k)
	}
	if other := w.ForTool(context.Background()).(*wasmKit); other.run.Load() == tool.run.Load() {
		t.Error("two calls share a state")
	}
	if tool.whole() != w {
		t.Error("the sends are not the run's")
	}
}

// The door tells a code that is in the chat from one that could not be sent, and
// its list says when nobody can give one any more.
func TestTheDoorKnowsWhetherTheCodeWasSent(t *testing.T) {
	c := newChat(t)
	p := c.pending("rev2-f", "pay 5", time.Hour)
	c.down = true
	if asked := api.FleetCodeAsked(""); errors.As(c.m.fleetCode(p, "", "asha@example.com"), &asked) {
		t.Errorf("no message went: %q", asked)
	}
	c.down = false
	for range 2 {
		if asked := api.FleetCodeAsked(""); !errors.As(c.m.fleetCode(p, "", "asha@example.com"), &asked) || len(c.sent) != 1 {
			t.Fatalf("%q, %d messages", asked, len(c.sent))
		}
	}
	srv := api.New("127.0.0.1:0", 0, "full", "browser", nil, c.db, nil, nil, &config.KarmaxConfig{}, zap.NewNop())
	srv.OnFleetApprovals(func(p store.StoredProposal, code, login string) error { return c.m.fleetCode(p, code, login) }, c.m.fleetElsewhere)
	const token = "a-token-of-the-fleet-alone-1234"
	if err := srv.SetFleetToken(token); err != nil {
		t.Fatal(err)
	}
	listed := func() api.FleetApproval {
		req := httptest.NewRequest("GET", "/api/fleet/approvals", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		var out struct{ Approvals []api.FleetApproval }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Approvals) != 1 {
			t.Fatal(w.Code, err, w.Body)
		}
		return out.Approvals[0]
	}
	if a := listed(); !a.NeedsCode || a.YesElsewhere != "" || !a.CodeOnly {
		t.Errorf("%+v", a)
	}
	for i, guess := range wrongOnes(approvalCodes.given(p.ID), fleetRounds*wrongCodesMost) {
		_ = c.m.fleetCode(p, guess, fmt.Sprintf("person%d@example.com", i/fleetGuessesEach))
	}
	if a := listed(); a.NeedsCode || !strings.Contains(a.YesElsewhere, "too many wrong codes were tried") {
		t.Errorf("%+v", a)
	}
}
