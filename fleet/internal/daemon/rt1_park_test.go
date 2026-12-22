package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A parked plan task resumed as a new task carries the branch the parked task had on record, restored or started fresh.
func TestAResumedTaskInheritsTheParkedTasksBranch(t *testing.T) {
	t.Parallel()
	for _, fresh := range []bool{false, true} {
		t.Run(map[bool]string{false: "restored", true: "fresh"}[fresh], func(t *testing.T) {
			f, boxes, _, _ := shop(t, twoTasks)
			ctx := context.Background()
			_, task := onPlanTask(t, f, "checkout")
			if ok, err := f.db.SetTaskBranch(task, "fleet/agent-01/checkout"); !ok || err != nil {
				t.Fatalf("record: %v %v", ok, err)
			}
			_, sid := parkCheckout(t, f, boxes)
			if fresh {
				a, _ := f.db.SessionArchive(sid)
				if err := os.Remove(filepath.Join(f.archiveRoot(), a, "manifest.json")); err != nil {
					t.Fatal(err)
				}
			}
			merge(t, f, "cart", t0.Add(3*time.Minute))
			f.tickPlans(ctx, t0.Add(3*time.Minute))
			c := planTask(t, f, "checkout")
			ft, _ := f.db.Task(c.Task)
			if c.State != ledger.PlanWorking || ft == nil || ft.ID == task {
				t.Fatalf("not resumed: %+v %+v", c, ft)
			}
			if ft.Branch != "fleet/agent-01/checkout" {
				t.Fatalf("resumed task's branch = %q, want the parked task's", ft.Branch)
			}
		})
	}
}

// After a park the parked session's reports, messages and done are refused: the parked task stays parked.
func TestNothingCountsAfterAPark(t *testing.T) {
	t.Parallel()
	f, _, _, _ := shop(t, twoTasks)
	ctx := context.Background()
	agent, task := onPlanTask(t, f, "checkout")
	if _, err := f.Block(ctx, fleetapi.BlockRequest{From: agent, On: "cart", Reason: "Reserve()", Park: true, Handoff: "h"}, t0); err != nil {
		t.Fatal(err)
	}
	for kind, err := range map[string]error{
		"report":   f.Tell(ctx, agent, "lead-shop", "all done", t0.Add(time.Second)),
		"progress": f.TellKind(ctx, agent, "lead-shop", "merged cart in", ledger.KindProgress, t0.Add(time.Second)),
		"done":     f.Done(agent, task, "done", "fleet/x/checkout", "", t0.Add(2*time.Second)),
	} {
		if !errors.Is(err, ErrRefused) {
			t.Errorf("%s after park: %v, want refused", kind, err)
		}
	}
	if ft, _ := f.db.Task(task); ft.Outcome != "parked" || ft.Branch != "" {
		t.Fatalf("parked task: %+v", ft)
	}
	if c := planTask(t, f, "checkout"); c.State != ledger.PlanParked {
		t.Fatalf("checkout: %+v", c)
	}
	if rs, _ := f.db.TaskReports(task, 0); len(rs) != 0 {
		t.Fatalf("filed under the parked task: %+v", rs)
	}
}

// A branch of an agent whose task was just parked is not its host's to bring back: its later pushes do not count.
func TestAParkedTasksBranchIsNotOwned(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	lp := newLinkedPool(t, true)
	f, now := lp.f, time.Now()
	owns := f.ownsBranch("pc2")
	_ = f.db.OpenTask("T2", "agent-02", "karmax", now.Add(-time.Minute))
	_ = f.db.CloseTask("T2", now, "parked", "", "")
	if owns("refs/heads/fleet/agent-02/x") {
		t.Fatal("a parked task's branch is owned")
	}
	_ = f.db.CloseTask("T2", now, "done", "", "")
	if !owns("refs/heads/fleet/agent-02/x") {
		t.Fatal("a just-done task's branch is not owned")
	}
}

// A message that arrives between a park and the session's rotation never reaches the parked session: it waits for the resumed one.
func TestAMessageAfterAParkWaitsForTheResume(t *testing.T) {
	t.Parallel()
	f, boxes, _, _ := shop(t, twoTasks)
	ctx := context.Background()
	cartAgent, _ := onPlanTask(t, f, "cart")
	parked, _ := onPlanTask(t, f, "checkout")
	sid := "s-" + parked
	boxes[parked].transcript[sid] = strings.ReplaceAll(transcript, "s-agent-03", sid)
	if _, err := f.Block(ctx, fleetapi.BlockRequest{From: parked, On: "cart", Reason: "Reserve()", Park: true, Handoff: "h"}, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.SendThread(ctx, fleetapi.ThreadSend{From: cartAgent, To: parked, Kind: "fyi", Text: "merge my branch into yours"}, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := f.Tell(ctx, cartAgent, parked, "or cherry-pick it", t0.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"merge my branch", "cherry-pick"} {
		if relayed(boxes[parked], m) {
			t.Fatalf("%q reached the parked session: %v", m, boxes[parked].snapshotCalls())
		}
	}
	f.Tick(ctx, t0.Add(time.Minute))
	f.Settle()
	freshSession(boxes, parked)
	f.Tick(ctx, t0.Add(2*time.Minute))
	f.Settle()
	merge(t, f, "cart", t0.Add(3*time.Minute))
	f.tickPlans(ctx, t0.Add(3*time.Minute))
	c := planTask(t, f, "checkout")
	ft, _ := f.db.Task(c.Task)
	if c.State != ledger.PlanWorking || ft == nil {
		t.Fatalf("not resumed: %+v", c)
	}
	f.Tick(ctx, t0.Add(4*time.Minute))
	f.Settle()
	for _, m := range []string{"merge my branch", "cherry-pick"} {
		if !relayed(boxes[ft.Agent], m) {
			t.Errorf("%q did not reach the resumed session on %s: %v", m, ft.Agent, boxes[ft.Agent].snapshotCalls())
		}
	}
}
