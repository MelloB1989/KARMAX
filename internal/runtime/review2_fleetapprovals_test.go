package runtime

import (
	"context"
	"encoding/json"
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
	w.Calls(wasmloop.FnPropose)
	err := w.base().Propose("Access", "", "give asha@example.com access")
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

// For the report: once the fleet's tries are used up the list still says that a
// code will do.
func TestReview2AClosedListSaysSo(t *testing.T) {
	c := newChat(t)
	p := c.pending("rev2-c", "pay 5", time.Hour)
	code := shownCode(c, p)
	for _, guess := range wrongOnes(code, fleetRounds*wrongCodesMost) {
		_ = c.m.fleetCode(p, guess, "asha@example.com")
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
