package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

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
