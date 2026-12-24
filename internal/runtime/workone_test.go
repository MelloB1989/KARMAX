package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workclaim"
)

// No test reaches the fleet on the machine it runs on.
func init() { fleetFollowupFor = func() fleetFollowup { return nil } }

type fakeFleet struct {
	sent []string
	err  error
}

func (f *fakeFleet) Followup(_ context.Context, task, from, text string) error {
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, task+" from "+from+": "+text)
	return nil
}

// A fleet owner gets news as a follow-up of its task, with where it came
// from and where an answer goes; without a way to the fleet, there is none.
func TestAFleetOwnerGetsAFollowup(t *testing.T) {
	c := newClaims(t, "on", "1")
	m := workclaim.Message{ID: "wd_1", Kind: workclaim.Event, Item: "w_1", Event: "e1", Say: "Something new came in for work you have.",
		From: "dana", Where: "slack channel chat ops", Chat: "conv:slack:C1", Thread: "171.2", Ask: true}
	to := work.Owner{Kind: work.Fleet, Sessions: []string{"20261224-a"}}
	if err := (workOwners{c.rt}).Give(t.Context(), to, m); !errors.Is(err, workclaim.ErrNoWay) {
		t.Fatalf("without the fleet: %v", err)
	}
	f := &fakeFleet{}
	c.rt.work.fleet = f
	if err := (workOwners{c.rt}).Give(t.Context(), to, m); err != nil || len(f.sent) != 1 {
		t.Fatalf("%v %q", err, f.sent)
	}
	for _, want := range []string{"20261224-a from karmax", "An answer is expected", "conv:slack:C1", "thread 171.2", "From: dana", "karmax work show w_1"} {
		if !strings.Contains(f.sent[0], want) {
			t.Errorf("no %q in %q", want, f.sent[0])
		}
	}
	m.Info, m.Ask = true, false
	_ = (workOwners{c.rt}).Give(t.Context(), to, m)
	if !strings.Contains(f.sent[1], "no answer is right") {
		t.Errorf("for information: %q", f.sent[1])
	}
	m.Kind = workclaim.Stop
	if err := (workOwners{c.rt}).Give(t.Context(), to, m); !errors.Is(err, workclaim.ErrNoWay) {
		t.Errorf("a stop: %v", err)
	}
}

// Sessions of matters are bounded: past the bound an idle one closes, and
// when none is idle the turn goes to the agent's main session.
func TestSessionsOfMattersAreBounded(t *testing.T) {
	idle := map[string]bool{}
	var closed []string
	m := &matterSessions{max: 2, close: func(k string) bool {
		if idle[k] {
			closed = append(closed, k)
		}
		return idle[k]
	}}
	if !m.admit("a") || !m.admit("b") || !m.admit("a") {
		t.Fatal("within the bound")
	}
	if m.admit("c") {
		t.Fatal("none idle, yet c got one")
	}
	idle["b"] = true
	if !m.admit("c") || len(closed) != 1 || closed[0] != "b" {
		t.Fatalf("closed %q", closed)
	}
	if (*matterSessions)(nil).admit("a") || (&matterSessions{}).admit("a") {
		t.Error("no bound, yet a session")
	}
}

func TestWorkOneOptions(t *testing.T) {
	env := map[string]string{"KARMAX_WORK_TAKE_UP": "45m", "KARMAX_WORK_ANSWER_WAIT": "soon", "KARMAX_WORK_SESSIONS": "0"}
	take, answer, n, unread := workOneOptions(func(k string) string { return env[k] })
	if take.Minutes() != 45 || answer != 0 || n != 0 || len(unread) != 1 || unread[0] != "KARMAX_WORK_ANSWER_WAIT" {
		t.Errorf("%v %v %d %q", take, answer, n, unread)
	}
	if _, _, n, _ := workOneOptions(func(string) string { return "" }); n != workSessionsDefault {
		t.Errorf("default sessions %d", n)
	}
}

func TestWhoWaitsForAnAnswer(t *testing.T) {
	for text, want := range map[string]bool{"can you send the deck?": true, "thanks, got it": false} {
		if asksSomething(text, "slack channel chat ops") != want {
			t.Errorf("%q", text)
		}
	}
	if !asksSomething("hello", "whatsapp dm chat dana") {
		t.Error("a direct chat waits")
	}
}
