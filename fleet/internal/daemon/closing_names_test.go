package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// Who reads a state while a tick changes it has a map of its own.
func TestAStatesAlertsAreNotShared(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	st := f.State("agent-03")
	st.Alerted = map[string]bool{"stuck": true}
	f.setState(st)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 2000 {
			f.Status(t0)
		}
	}()
	for i := range 2000 {
		st := f.State("agent-03")
		if delete(st.Alerted, "stuck"); i%2 == 0 {
			st.Alerted["stuck"] = true
		}
		f.setState(st)
		st.Alerted["late"] = true
	}
	<-done
	if got := f.State("agent-03").Alerted; got["late"] {
		t.Fatalf("the caller's map is the fleet's: %v", got)
	}
	f.State("agent-03").Alerted["mine"] = true
	if got := f.State("agent-03").Alerted; got["mine"] {
		t.Fatalf("a reader's map is the fleet's: %v", got)
	}
}

// A follow-up that waits for a quiet slot stops when its sender is gone, and
// has opened nothing: sent again, it arrives once.
func TestAFollowupWhoseSenderIsGoneOpensNothing(t *testing.T) {
	t.Parallel()
	f, boxes, _ := closedAndRotated(t)
	f.quietWait, f.waitEvery = time.Minute, time.Minute // only the sender's going ends the wait
	if err := f.Tell(context.Background(), "agent-05", "agent-03", "which port?", t0.Add(179*time.Minute)); err != nil {
		t.Fatal(err)
	}
	ctx, gone := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.Followup(ctx, "T1", "operator", "ONE MORE", t0.Add(3*time.Hour)) }()
	for f.reopeningOn("agent-03") == "" {
		time.Sleep(time.Millisecond)
	}
	gone()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "was not sent") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("it still waits")
	}
	rs, err := f.db.Reopenings()
	if err != nil || len(rs) != 0 || taskOpen(t, f, "T1") || f.State("agent-03").Task != "" || f.reopeningOn("agent-03") != "" {
		t.Fatalf("something was opened: %+v %v %+v", rs, err, f.State("agent-03"))
	}
	tick(f, 182*time.Minute)
	if err := f.Followup(context.Background(), "T1", "operator", "ONE MORE", t0.Add(183*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(strings.Join(boxes["agent-03"].snapshotCalls(), "\n"), "ONE MORE"); n != 1 {
		t.Fatalf("it arrived %d times", n)
	}
}

// A rate limit or a refusal seen between the reservation of a slot and the
// return of its session stays; without one the slot is ready as before.
func TestARestoreKeepsAPhaseThatChangedSinceTheReservation(t *testing.T) {
	t.Parallel()
	for _, phase := range []reconcile.Phase{reconcile.Waiting, reconcile.Cooling, reconcile.Disabled} {
		t.Run(string(phase), func(t *testing.T) {
			t.Parallel()
			f, _, _ := closedAndRotated(t)
			id, err := f.db.TaskArchive("T1")
			if err != nil || id == "" {
				t.Fatal(id, err)
			}
			if err := f.assign("agent-03", "T1", "operator", t0.Add(3*time.Hour)); err != nil {
				t.Fatal(err)
			}
			st := f.State("agent-03")
			st.Phase, st.CoolingUntil = phase, t0.Add(5*time.Hour)
			f.setState(st)
			if err := f.restore(context.Background(), id, "agent-03", "T1", t0.Add(3*time.Hour)); err != nil {
				t.Fatal(err)
			}
			want := phase
			if phase == reconcile.Waiting {
				want = reconcile.Standby
			}
			if st := f.State("agent-03"); st.Phase != want || st.SessionID != "s-agent-03" || st.Task != "T1" {
				t.Fatalf("want %s: %+v", want, st)
			}
		})
	}
}

// A project whose lead would have the name of an ordinary session is refused,
// and that session keeps its tasks and messages, also over a restart.
func TestAProjectDoesNotTakeAnOrdinarySessionsName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	add := func(f *Fleet, id string) error {
		_, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: id, Repo: "shop"}, t0)
		f.Settle()
		return err
	}
	long := strings.Repeat("p", 45)
	for id, session := range map[string]string{"shop": "lead-shop", "web.app": "lead-web_app", long: ("lead-" + long)[:40]} {
		f, _, d, _ := projectFleet(t, "")
		if err := f.db.OpenTask("T9", "agent-03", session, t0); err != nil {
			t.Fatal(err)
		}
		if err := f.db.AddRelay(ledger.Relay{From: "agent-03", To: session, Task: "T9", Text: "done", At: t0, Delivered: true}); err != nil {
			t.Fatal(err)
		}
		if err := add(f, id); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "an ordinary session already has that name") {
			t.Fatalf("%s: err = %v", id, err)
		}
		if _, err := f.db.Project(id); err == nil || len(d.created) != 0 {
			t.Fatalf("%s: added all the same: %+v", id, d.created)
		}
		if err := f.oneLeadNames(); err != nil {
			t.Fatal(err)
		}
		if k, err := f.db.Task("T9"); err != nil || k.Assigner != session {
			t.Fatalf("%s: %+v %v", id, k, err)
		}
		if in, err := f.InboxOf(session, 0); err != nil || len(in) != 1 || in[0].To != session {
			t.Fatalf("%s: inbox %+v %v", id, in, err)
		}
	}

	// One the ledger knows nothing of yet, but the desk runs.
	f, _, d, _ := projectFleet(t, "")
	if _, err := d.Create(ctx, fleetapi.DeskCreate{Name: "lead-shop"}); err != nil {
		t.Fatal(err)
	}
	if err := add(f, "shop"); !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v", err)
	}
	if err := add(f, "cart"); err != nil {
		t.Fatalf("another id: %v", err)
	}
}

// fleetd says so once before it moves names, and not when there is nothing to move.
func TestTheMoveOfNamesIsAnnouncedOnce(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	var said []string
	f.startLog = func(format string, a ...any) {
		if k, err := f.db.Task("web.app"); err != nil || k.Assigner != "lead-web.app" {
			t.Errorf("said after the move: %+v %v", k, err)
		}
		said = append(said, fmt.Sprintf(format, a...))
	}
	for _, id := range []string{"web.app", "api.app"} {
		if err := f.db.PutProject(ledger.Project{ID: id, Repo: "shop", Lead: leadSession(id), State: ledger.ProjectActive, Created: t0, Updated: t0}); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []int{0, 1, 1} {
		if err := f.oneLeadNames(); err != nil || len(said) != want {
			t.Fatalf("start %d: said %q, %v", i, said, err)
		}
		if i == 0 {
			for _, id := range []string{"web.app", "api.app"} {
				if err := f.db.OpenTask(id, "agent-03", "lead-"+id, t0); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}
