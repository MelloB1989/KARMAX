package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// sentTo is the messages a box was sent.
func sentTo(b *box) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, c := range b.calls {
		if strings.HasPrefix(c, "relay ") {
			out = append(out, c)
		}
	}
	return out
}

// The operator assigns while a lead's brief is on its way, by assign or by
// run, to the same id or another: the agent ends on the operator's brief, the
// lead is told, and the operator's task stays open.
func TestALeadsBriefOvertakenOnItsWay(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"assign", "run"} {
		for _, id := range []string{"T-op", "T-lead"} {
			for _, brief := range []string{"the operator's work", ""} {
				t.Run(how+" "+id+" "+brief, func(t *testing.T) {
					t.Parallel()
					f, boxes := newPool(t)
					ctx := context.Background()
					var once atomic.Bool
					opDone := make(chan error, 1)
					boxes["agent-01"].onRelay = func() {
						if !once.CompareAndSwap(false, true) {
							return
						}
						go func() { opDone <- f.Assign(ctx, "agent-01", id, "operator", brief, t0) }()
						for {
							if tk, err := f.db.Task(id); err == nil && tk.Assigner == "operator" {
								return
							}
						}
					}
					var err error
					if how == "assign" {
						err = f.AssignFree(ctx, "agent-01", "T-lead", "lead-shop", "the lead's work", t0)
					} else {
						_, err = f.Run(ctx, RunRequest{Brief: "the lead's work", Agent: "agent-01", Task: "T-lead", From: "lead-shop"}, t0)
					}
					if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "superseded") {
						t.Errorf("the lead was told %v", err)
					}
					if err := <-opDone; err != nil {
						t.Fatal(err)
					}
					got := sentTo(boxes["agent-01"])
					last := got[len(got)-1]
					if brief != "" && !strings.Contains(last, brief) || brief == "" && !strings.Contains(last, "Do not work on the message from lead-shop") {
						t.Errorf("the agent ends on %q", last)
					}
					if !slices.ContainsFunc(got, func(s string) bool {
						return strings.Contains(s, "Do not work on the message from lead-shop") && strings.Contains(s, "Your task is "+id)
					}) {
						t.Errorf("the agent was not told to leave the lead's: %q", got)
					}
					if tk, err := f.db.Task(id); err != nil || tk.Assigner != "operator" || !tk.Closed.IsZero() || f.State("agent-01").Task != id {
						t.Errorf("the operator's task: %+v %v, state %q", tk, err, f.State("agent-01").Task)
					}
				})
			}
		}
	}
}

// Overtaken before it is sent at all, here while its first tries fail, a lead's brief never lands.
func TestALeadsBriefOvertakenBeforeItIsSent(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"T-op", "T-lead"} {
		f, boxes := newPool(t)
		b := boxes["agent-01"]
		b.relayFails = 1
		var once atomic.Bool
		b.onRelay = func() {
			if once.CompareAndSwap(false, true) {
				if err := f.Assign(context.Background(), "agent-01", id, "operator", "", t0); err != nil {
					t.Error(err)
				}
			}
		}
		err := f.AssignFree(context.Background(), "agent-01", "T-lead", "lead-shop", "the lead's work", t0)
		if !errors.Is(err, errOvertaken) {
			t.Errorf("%s: %v", id, err)
		}
		if got := sentTo(b); len(got) != 1 { // the try that failed
			t.Errorf("%s: sent %q", id, got)
		}
		f.Tick(context.Background(), t0)
		if got := sentTo(b); len(got) != 1 {
			t.Errorf("%s: sent later %q", id, got)
		}
	}
}

// The second look: work given while a lead's task gets its skills is found before the brief is written down at all.
func TestALeadsBriefIsNotBegunOnceOvertaken(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	stop := make(chan struct{})
	in := make(chan struct{})
	f.beforeBrief = func() { close(in); <-stop }
	done := make(chan error, 1)
	go func() {
		done <- f.AssignFree(context.Background(), "agent-01", "T-lead", "lead-shop", "the lead's work", t0)
	}()
	<-in
	if err := f.Assign(context.Background(), "agent-01", "T-op", "operator", "", t0); err != nil {
		t.Fatal(err)
	}
	close(stop)
	if err := <-done; !errors.Is(err, ErrConflict) {
		t.Errorf("the lead was told %v", err)
	}
	if got := sentTo(boxes["agent-01"]); len(got) > 0 {
		t.Errorf("sent %q", got)
	}
	if id, err := f.db.LastInstruction("T-lead"); err != nil || id != 0 {
		t.Errorf("a brief was begun: %d %v", id, err)
	}
}

// A lead's brief kept for an agent that was away does not go to it under an id the operator took since.
func TestAHeldBriefOvertakenIsDropped(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	b := boxes["agent-01"]
	set(f, "agent-01", func(s *reconcile.State) { s.Phase = reconcile.Down })
	var held *Held
	if err := f.Assign(context.Background(), "agent-01", "T-lead", "lead-shop", "the lead's work", t0); !errors.As(err, &held) {
		t.Fatalf("%v", err)
	}
	if err := f.Assign(context.Background(), "agent-01", "T-lead", "operator", "", t0); err != nil {
		t.Fatal(err)
	}
	set(f, "agent-01", func(s *reconcile.State) { s.Phase = reconcile.Standby })
	if err := f.flush(context.Background(), "agent-01", b, t0); err != nil {
		t.Fatal(err)
	}
	if got := sentTo(b); len(got) > 0 {
		t.Errorf("sent %q", got)
	}
	if pend, err := f.db.Pending("agent-01", ledger.Relay{}.At); err != nil || len(pend) > 0 {
		t.Errorf("still kept: %+v %v", pend, err)
	}
}

// A queued run that was overtaken is over: it does not wait out its queue on a closed task.
func TestAnOvertakenQueuedRunStops(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	var once atomic.Bool
	boxes["agent-01"].onRelay = func() {
		if once.CompareAndSwap(false, true) {
			if err := f.Assign(context.Background(), "agent-01", "T-op", "operator", "", t0); err != nil {
				t.Error(err)
			}
		}
	}
	at := time.Now()
	_, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-01", Task: "T-lead", From: "lead-shop", Queue: 20 * time.Second}, t0)
	if !errors.Is(err, errOvertaken) || time.Since(at) > 5*time.Second {
		t.Errorf("%v after %v", err, time.Since(at))
	}
}

// A kept brief that is overtaken while it goes out is taken back, as a first one is.
func TestAHeldBriefOvertakenInFlightIsTakenBack(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	b := boxes["agent-01"]
	set(f, "agent-01", func(s *reconcile.State) { s.Phase = reconcile.Down })
	var held *Held
	if err := f.Assign(context.Background(), "agent-01", "T-lead", "lead-shop", "the lead's work", t0); !errors.As(err, &held) {
		t.Fatalf("%v", err)
	}
	set(f, "agent-01", func(s *reconcile.State) { s.Phase = reconcile.Standby })
	var once atomic.Bool
	b.onRelay = func() {
		if once.CompareAndSwap(false, true) {
			if err := f.Assign(context.Background(), "agent-01", "T-op", "operator", "", t0); err != nil {
				t.Error(err)
			}
		}
	}
	if err := f.flush(context.Background(), "agent-01", b, t0); err != nil {
		t.Fatal(err)
	}
	got := sentTo(b)
	if len(got) != 2 || !strings.Contains(got[0], "the lead's work") || !strings.Contains(got[1], "Do not work on the message from lead-shop") {
		t.Errorf("sent %q", got)
	}
}

// Who a kept message is judged by, all in the second the task was given: a
// person's brief for their own session's task goes out, and a follow-up is no
// brief, whoever sent it; a brief for a task that is somebody else's by now is dropped.
func TestWhichKeptMessagesAreOvertaken(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, giver, from, text string
		sent                    bool
	}{
		{"a login's brief for its session's task", "friend@example.com/review", "friend@example.com", "Task T1 from friend@example.com. do it", true},
		{"a session's brief for its login's task", "friend@example.com", "friend@example.com/review", "Task T1 from friend@example.com/review. do it", true},
		{"another person's follow-up", "friend@example.com", "ram@example.com", "Task T1 follow-up from ram@example.com. and this", true},
		{"another person's word", "friend@example.com", "ram@example.com", "look at this too", true},
		{"a lead's follow-up", "operator", "lead-shop", "Task T1 follow-up from lead-shop. and this", true},
		{"a brief for what is another's now", "ram@example.com", "friend@example.com", "Task T1 from friend@example.com. do it", false},
	} {
		f, boxes := newPool(t)
		assignAs(t, f, "agent-01", "T1", c.giver)
		id, err := f.db.BeginRelay(ledger.Relay{From: c.from, To: "agent-01", Task: "T1", Text: c.text, At: t0})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.db.HoldRelay(id); err != nil {
			t.Fatal(err)
		}
		if err := f.flush(context.Background(), "agent-01", boxes["agent-01"], t0); err != nil {
			t.Fatal(err)
		}
		if got := sentTo(boxes["agent-01"]); (len(got) == 1) != c.sent {
			t.Errorf("%s: sent %q", c.name, got)
		}
	}
}

// An attached brief sent under a bare login is judged by who the task is from.
func TestAnAttachedBriefIsJudgedByItsTasksGiver(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	assignAs(t, f, "agent-01", "T1", "friend@example.com/review")
	if _, err := f.Brief(context.Background(), "T1", "friend@example.com", "", "do it", t0); err != nil {
		t.Fatal(err)
	}
	if got := sentTo(boxes["agent-01"]); len(got) != 1 || !strings.Contains(got[0], "do it") {
		t.Errorf("sent %q", got)
	}
}

// A person's word is for the task it names, and only while that is open; their
// cancel notice may follow the close, until the agent has other work.
func TestAPersonsWordIsForAnOpenTask(t *testing.T) {
	t.Parallel()
	const ada = "ada@example.com"
	for _, c := range []struct {
		name, from, text, outcome, next string
		sent                            bool
	}{
		{"open", ada, "Task T1 follow-up from " + ada + ". and this", "", "", true},
		{"done", ada, "Task T1 follow-up from " + ada + ". and this", "done", "", false},
		{"done, and other work", ada, "Task T1 follow-up from " + ada + ". and this", "done", "T2", false},
		{"their session's", ada + "/review", "Task T1 follow-up from " + ada + "/review. and this", "done", "T2", false},
		{"a cancel notice", ada, "Task T1 was cancelled by " + ada + ": stop work on it now", "cancelled", "", true},
		{"a cancel notice, and other work", ada, "Task T1 was cancelled by " + ada + ": stop work on it now", "cancelled", "T2", false},
		{"a word that is no notice", ada, "Task T1 follow-up from " + ada + ". Task T1 was cancelled by " + ada + ": x", "cancelled", "", false},
		{"the operator's is not held back", "operator", "Task T1 follow-up from operator. and this", "done", "T2", true},
	} {
		f, boxes := newPool(t)
		assignAs(t, f, "agent-01", "T1", ada)
		if c.outcome != "" {
			if err := f.Close("agent-01", "T1", c.outcome, "", "", t0); err != nil {
				t.Fatal(err)
			}
		}
		if c.next != "" {
			assignAs(t, f, "agent-01", c.next, "bob@example.org")
		}
		id, err := f.db.BeginRelay(ledger.Relay{From: c.from, To: "agent-01", Task: "T1", Text: c.text, At: t0.Add(time.Second)})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.db.HoldRelay(id); err != nil {
			t.Fatal(err)
		}
		if err := f.flush(context.Background(), "agent-01", boxes["agent-01"], t0.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if got := sentTo(boxes["agent-01"]); (len(got) == 1) != c.sent {
			t.Errorf("%s: sent %q", c.name, got)
		}
	}
}
