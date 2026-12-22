package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

const twoTasks = `milestones: [{id: m1, tasks: [{id: cart}, {id: checkout}]}]`

// shop is a fleet with project shop added from plan, its tasks dispatched as far as agents go.
func shop(t *testing.T, planYAML string) (*Fleet, map[string]*box, *fakeDesk, *fakeRepo) {
	t.Helper()
	f, boxes, d, repo := projectFleet(t, planYAML)
	if _, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	return f, boxes, d, repo
}

// onPlanTask is the agent on a plan task's fleet task.
func onPlanTask(t *testing.T, f *Fleet, id string) (agent, task string) {
	t.Helper()
	pt := planTask(t, f, id)
	ft, err := f.db.Task(pt.Task)
	if err != nil {
		t.Fatalf("plan task %s names no fleet task: %+v %v", id, pt, err)
	}
	return ft.Agent, pt.Task
}

func told(d *fakeDesk, part string) int {
	n := 0
	for _, s := range d.toldLead() {
		if strings.Contains(s, part) {
			n++
		}
	}
	return n
}

// parkCheckout blocks checkout on cart and parks it; its session is archived and its slot gets a fresh one.
func parkCheckout(t *testing.T, f *Fleet, boxes map[string]*box) (agent, sid string) {
	t.Helper()
	ctx := context.Background()
	agent, _ = onPlanTask(t, f, "checkout")
	sid = "s-" + agent
	boxes[agent].transcript[sid] = strings.ReplaceAll(transcript, "s-agent-03", sid)
	if _, err := f.Block(ctx, fleetapi.BlockRequest{From: agent, On: "cart", Reason: "Reserve()", Park: true, Handoff: "client half done"}, t0); err != nil {
		t.Fatal(err)
	}
	f.Tick(ctx, t0.Add(time.Minute))
	f.Settle() // the plans pass runs beside the tick
	freshSession(boxes, agent)
	f.Tick(ctx, t0.Add(2*time.Minute))
	f.Settle() // the plans pass runs beside the tick
	if a, _ := f.db.SessionArchive(sid); a == "" {
		t.Fatal("the parked session was not archived")
	}
	return agent, sid
}

func freshSession(boxes map[string]*box, agent string) {
	boxes[agent].mu.Lock()
	boxes[agent].obs = healthy(agent)
	boxes[agent].obs.Sessions[0].SessionID = "s-fresh-" + agent
	boxes[agent].mu.Unlock()
}

// Imports and ticks at once never give one plan task two agents, nor one agent two plan tasks.
func TestConcurrentImportsAndTicksDispatchEachTaskOnce(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: a}, {id: b}, {id: c}]}]`)
	if err := f.db.PutProject(ledger.Project{ID: "shop", Repo: "shop", PlanPath: ".fleet/plan.yaml", Base: "main", Lead: "lead-shop", Created: t0, Updated: t0}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			now := t0.Add(time.Duration(i) * time.Second)
			switch i % 3 {
			case 0:
				_ = f.ImportPlan(ctx, "shop", now)
			case 1:
				f.tickPlans(ctx, now)
			default:
				f.advance(ctx, "shop", now)
			}
		}()
	}
	wg.Wait()
	open, err := f.db.Tasks(true, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 2 {
		t.Fatalf("open fleet tasks: %+v, want one per agent", open)
	}
	byTask, byAgent := map[string]string{}, map[string]bool{}
	ts, _ := f.db.PlanTasks("shop", "")
	for _, pt := range ts {
		if pt.Task == "" {
			continue
		}
		if prev, dup := byTask[pt.Task]; dup {
			t.Fatalf("plan tasks %s and %s share fleet task %s", prev, pt.ID, pt.Task)
		}
		byTask[pt.Task] = pt.ID
	}
	for _, ft := range open {
		if byTask[ft.ID] == "" {
			t.Errorf("open fleet task %s on %s is no plan task's", ft.ID, ft.Agent)
		}
		if byAgent[ft.Agent] {
			t.Errorf("%s holds two plan tasks", ft.Agent)
		}
		byAgent[ft.Agent] = true
	}
}

// A run closed where planTaskClosed was not called (rotate; a close the watchdog finds) goes back to ready, its try counted.
func TestAClosedRunIsCaughtAndCounted(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"rotate", "watchdog"} {
		t.Run(how, func(t *testing.T) {
			f, boxes, _, _ := shop(t, `milestones: [{id: m1, tasks: [{id: cart}]}]`)
			f.cfg.Projects.AutoDispatch = ptr(false)
			ctx := context.Background()
			agent, task := onPlanTask(t, f, "cart")
			if how == "rotate" {
				st := f.State(agent)
				a := reconcile.Action{Kind: reconcile.Rotate, Session: st.SessionID, Task: task, Reason: "stale"}
				if err := f.rotate(ctx, agent, boxes[agent], st, a, t0.Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := f.db.CloseTask(task, t0, "crashed", "", ""); err != nil {
					t.Fatal(err)
				}
				f.advance(ctx, "shop", t0.Add(time.Minute))
			}
			c := planTask(t, f, "cart")
			if c.State != ledger.PlanReady || c.Task != "" || c.Tries != 1 || !strings.Contains(c.Note, "closed") {
				t.Fatalf("cart: %+v", c)
			}
		})
	}
}

// A blocked task whose run ended does not go back to working when its blocker lands: nobody is on it.
func TestABlockedTaskWithNobodyOnItIsNotUnblockedToWorking(t *testing.T) {
	t.Parallel()
	f, boxes, _, _ := shop(t, twoTasks)
	f.cfg.Projects.AutoDispatch = ptr(false)
	ctx := context.Background()
	agent, task := onPlanTask(t, f, "checkout")
	if _, err := f.Block(ctx, fleetapi.BlockRequest{From: agent, On: "cart", Reason: "Reserve()"}, t0); err != nil {
		t.Fatal(err)
	}
	_ = f.db.CloseTask(task, t0, "crashed", "", "")
	merge(t, f, "cart", t0)
	f.advance(ctx, "shop", t0.Add(time.Minute))
	if c := planTask(t, f, "checkout"); c.State != ledger.PlanReady || c.Task != "" {
		t.Fatalf("checkout: %+v", c)
	}
	if relayed(boxes[agent], "has landed: carry on") {
		t.Fatal("told to carry on with a task it no longer has")
	}
}

// Auto-park waits for the agent's turn to end, tells it, and only then parks.
func TestAutoParkWaitsForAnIdleAgentAndTellsIt(t *testing.T) {
	t.Parallel()
	f, boxes, _, _ := shop(t, twoTasks)
	ctx := context.Background()
	agent, _ := onPlanTask(t, f, "checkout")
	if _, err := f.Block(ctx, fleetapi.BlockRequest{From: agent, On: "cart", Reason: "Reserve()"}, t0); err != nil {
		t.Fatal(err)
	}
	st := f.State(agent)
	st.Phase = reconcile.Working
	f.setState(st)
	f.advance(ctx, "shop", t0.Add(20*time.Minute))
	if c := planTask(t, f, "checkout"); c.State != ledger.PlanBlocked {
		t.Fatalf("parked mid-turn: %+v", c)
	}
	st.Phase = reconcile.Standby
	f.setState(st)
	f.advance(ctx, "shop", t0.Add(21*time.Minute))
	if c := planTask(t, f, "checkout"); c.State != ledger.PlanParked {
		t.Fatalf("not parked once idle: %+v", c)
	}
	if !relayed(boxes[agent], "fleetd parks it now") {
		t.Fatalf("not told before the park: %v", boxes[agent].snapshotCalls())
	}
}

// Block and park are refused on a closed task, park with nothing to wait on, and a block on a cancelled task.
func TestBlockAndParkRefusals(t *testing.T) {
	t.Parallel()
	f, _, _, repo := shop(t, twoTasks)
	ctx := context.Background()
	agent, task := onPlanTask(t, f, "checkout")
	if err := f.Park(ctx, fleetapi.ParkRequest{From: agent, Handoff: "x"}, t0); !errors.Is(err, ErrBadInput) {
		t.Fatalf("park with no block: %v", err)
	}
	repo.set("c2", ".fleet/plan.yaml", `milestones: [{id: m1, tasks: [{id: checkout}]}]`)
	if err := f.ImportPlan(ctx, "shop", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Block(ctx, fleetapi.BlockRequest{From: agent, On: "cart", Reason: "Reserve()"}, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("block on a cancelled task: %v", err)
	}
	_ = f.db.CloseTask(task, t0, "cancelled", "", "")
	if _, err := f.Block(ctx, fleetapi.BlockRequest{From: agent, On: "cart", Reason: "Reserve()"}, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("block on a closed task: %v", err)
	}
	if err := f.Park(ctx, fleetapi.ParkRequest{From: agent, Handoff: "x"}, t0); !errors.Is(err, ErrConflict) {
		t.Fatalf("park on a closed task: %v", err)
	}
}

// A parked task closed as done by hand goes to review, not to a resume; its agent's own done is refused (TestNothingCountsAfterAPark).
func TestAParkedTaskClosedAsDoneGoesToReview(t *testing.T) {
	t.Parallel()
	f, _, _, _ := shop(t, twoTasks)
	ctx := context.Background()
	agent, task := onPlanTask(t, f, "checkout")
	if _, err := f.Block(ctx, fleetapi.BlockRequest{From: agent, On: "cart", Reason: "Reserve()", Park: true, Handoff: "h"}, t0); err != nil {
		t.Fatal(err)
	}
	if err := f.Close("", task, "done", "fleet/x/checkout", "", t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	c := planTask(t, f, "checkout")
	if c.State != ledger.PlanReview || c.Session != "" || c.Task != task {
		t.Fatalf("checkout: %+v", c)
	}
	if links, _ := f.db.Links("shop", true); len(links) != 0 {
		t.Fatalf("its blocks stay open: %+v", links)
	}
	merge(t, f, "cart", t0)
	f.advance(ctx, "shop", t0.Add(time.Minute))
	if c := planTask(t, f, "checkout"); c.State != ledger.PlanReview {
		t.Fatalf("resumed after its report: %+v", c)
	}
}

// A task that keeps ending without a report stops at maxTries; the lead is told once and dispatches it by hand.
func TestRetryCapAndDispatchByHand(t *testing.T) {
	t.Parallel()
	f, _, d, _ := shop(t, `milestones: [{id: m1, tasks: [{id: cart}]}]`)
	ctx := context.Background()
	for i := 1; i <= maxTries; i++ {
		agent, task := onPlanTask(t, f, "cart")
		if err := f.Close(agent, task, "crashed", "", "", t0); err != nil {
			t.Fatal(err)
		}
		f.advance(ctx, "shop", t0.Add(time.Duration(i)*time.Minute))
		c := planTask(t, f, "cart")
		if c.Tries != i || (i < maxTries) != (c.State == ledger.PlanWorking) {
			t.Fatalf("after %d crashes: %+v", i, c)
		}
	}
	f.advance(ctx, "shop", t0.Add(time.Hour))
	if n := told(d, "ended without a report 3 times"); n != 1 {
		t.Fatalf("the lead was told %d times: %q", n, d.toldLead())
	}
	pt, err := f.DispatchPlanTask(ctx, "shop", "cart", t0.Add(time.Hour))
	if err != nil || pt.State != ledger.PlanWorking || pt.Agent == "" || pt.Task == "" {
		t.Fatalf("dispatch by hand: %+v %v", pt, err)
	}
	if c := planTask(t, f, "cart"); c.Tries != 0 {
		t.Fatalf("tries not started over: %+v", c)
	}
	if _, err := f.DispatchPlanTask(ctx, "shop", "cart", t0.Add(time.Hour)); !errors.Is(err, ErrConflict) {
		t.Fatalf("dispatching a working task: %v", err)
	}
}

// A plan import that drops working tasks cancels their runs; a block on a dropped task lets go, and the lead is told once.
func TestReimportCancelsDroppedRunsAndFreesTheirBlocked(t *testing.T) {
	t.Parallel()
	f, boxes, d, repo := shop(t, twoTasks)
	ctx := context.Background()
	coAgent, _ := onPlanTask(t, f, "checkout")
	cartAgent, cartTask := onPlanTask(t, f, "cart")
	if _, err := f.Block(ctx, fleetapi.BlockRequest{From: coAgent, On: "cart", Reason: "Reserve()"}, t0); err != nil {
		t.Fatal(err)
	}
	repo.set("c2", ".fleet/plan.yaml", `milestones: [{id: m1, tasks: [{id: checkout}]}]`)
	if err := f.ImportPlan(ctx, "shop", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if ft, _ := f.db.Task(cartTask); ft.Outcome != "cancelled" {
		t.Fatalf("the dropped task's run: %+v", ft)
	}
	if !relayed(boxes[cartAgent], "Task "+cartTask+" was cancelled") {
		t.Fatalf("its agent was not told to stop: %v", boxes[cartAgent].snapshotCalls())
	}
	if c := planTask(t, f, "checkout"); c.State != ledger.PlanWorking {
		t.Fatalf("checkout still waits on a cancelled task: %+v", c)
	}
	if !relayed(boxes[coAgent], "was dropped from the plan") {
		t.Fatalf("the blocked agent was not told: %v", boxes[coAgent].snapshotCalls())
	}
	f.advance(ctx, "shop", t0.Add(2*time.Minute))
	if n := told(d, "which was cancelled or dropped"); n != 1 {
		t.Fatalf("the lead was told %d times: %q", n, d.toldLead())
	}
}

// A loop is told once, forgotten when it breaks, told again when it re-forms, and not told again after a restart.
func TestALoopThatReformsIsToldAgain(t *testing.T) {
	t.Parallel()
	f, _, d, _ := shop(t, twoTasks)
	ctx := context.Background()
	link := func(src, dst string) {
		if _, err := f.db.AddLink(ledger.TaskLink{Project: "shop", Src: src, Dst: dst, Kind: ledger.LinkBlockedOn, At: t0}); err != nil {
			t.Fatal(err)
		}
	}
	link("cart", "checkout")
	link("checkout", "cart")
	f.tickPlans(ctx, t0.Add(time.Minute))
	_ = f.db.ResolveLinksFrom("shop", "cart", ledger.LinkBlockedOn, t0)
	f.tickPlans(ctx, t0.Add(2*time.Minute))
	link("cart", "checkout")
	f.tickPlans(ctx, t0.Add(3*time.Minute))
	if n := told(d, "in a loop"); n != 2 {
		t.Fatalf("told %d times: %q", n, d.toldLead())
	}
	f.proj.mu.Lock()
	f.proj.loopAt = time.Time{} // a restarted fleetd
	f.proj.mu.Unlock()
	f.tickPlans(ctx, t0.Add(4*time.Minute))
	if n := told(d, "in a loop"); n != 2 {
		t.Fatalf("told again after a restart: %q", d.toldLead())
	}
}

// dirBox is a box whose container has (or lacks) the directories a restored session works in.
type dirBox struct {
	*box
	has bool
}

func (d dirBox) Rsh(_ context.Context, argv []string, _ io.Reader, _ io.Writer) (target.Result, error) {
	d.log("rsh " + strings.Join(argv[4:], " "))
	if d.has {
		return target.Result{}, nil
	}
	return target.Result{Exit: 1}, nil
}

// A parked session resumes on an idle slot of another container when that one has its working directories; else it starts fresh there.
func TestResumeOnADifferentSlot(t *testing.T) {
	t.Parallel()
	for _, has := range []bool{true, false} {
		t.Run(fmt.Sprintf("dirs=%v", has), func(t *testing.T) {
			f, boxes, _, _ := shop(t, twoTasks)
			ctx := context.Background()
			cartAgent, cartTask := onPlanTask(t, f, "cart")
			parked, sid := parkCheckout(t, f, boxes)
			if err := f.Done(cartAgent, cartTask, "done", "", "", t0.Add(2*time.Minute)); err != nil {
				t.Fatal(err)
			}
			f.Tick(ctx, t0.Add(3*time.Minute))
			f.Settle() // the plans pass runs beside the tick
			freshSession(boxes, cartAgent)
			f.Tick(ctx, t0.Add(4*time.Minute))
			f.Settle() // the plans pass runs beside the tick
			if err := f.Assign(ctx, parked, "T-other", "operator", "", t0.Add(4*time.Minute)); err != nil {
				t.Fatal(err)
			}
			f.box = func(name string) Box {
				if name == cartAgent {
					return dirBox{boxes[name], has}
				}
				return boxes[name]
			}
			merge(t, f, "cart", t0.Add(5*time.Minute))
			f.tickPlans(ctx, t0.Add(5*time.Minute))
			c := planTask(t, f, "checkout")
			ft, _ := f.db.Task(c.Task)
			if c.State != ledger.PlanWorking || ft == nil || ft.Agent != cartAgent {
				t.Fatalf("checkout: %+v on %+v, want the idle %s", c, ft, cartAgent)
			}
			if f.State(cartAgent).Task != c.Task {
				t.Fatalf("%s's state names %q, want %s", cartAgent, f.State(cartAgent).Task, c.Task)
			}
			calls := strings.Join(boxes[cartAgent].snapshotCalls(), "\n")
			if !strings.Contains(calls, "rsh /work") {
				t.Fatalf("its directories were not checked: %s", calls)
			}
			restored := strings.Contains(calls, "restart "+sid)
			if restored != has {
				t.Fatalf("restored=%v with dirs=%v: %s", restored, has, calls)
			}
			if has && !relayed(boxes[cartAgent], "You are resumed on plan task checkout") {
				t.Fatalf("not told it was resumed: %s", calls)
			}
			if !has && !relayed(boxes[cartAgent], "client half done") {
				t.Fatalf("the fresh start has no handoff: %s", calls)
			}
		})
	}
}

// A parked session whose archive is gone (manifest or transcript) fails to restore and starts fresh with its handoff; the slot is not left reserved.
func TestAMissingArchiveFailsRestoreAndStartsFresh(t *testing.T) {
	t.Parallel()
	for _, gone := range []string{"manifest.json", "transcript.jsonl.zst"} {
		t.Run(gone, func(t *testing.T) {
			f, boxes, _, _ := shop(t, twoTasks)
			ctx := context.Background()
			parked, sid := parkCheckout(t, f, boxes)
			a, _ := f.db.SessionArchive(sid)
			if err := os.Remove(filepath.Join(f.archiveRoot(), a, gone)); err != nil {
				t.Fatal(err)
			}
			merge(t, f, "cart", t0.Add(3*time.Minute))
			f.tickPlans(ctx, t0.Add(3*time.Minute))
			c := planTask(t, f, "checkout")
			ft, _ := f.db.Task(c.Task)
			if c.State != ledger.PlanWorking || ft == nil || !ft.Closed.IsZero() {
				t.Fatalf("not started fresh: %+v %+v", c, ft)
			}
			if strings.Contains(strings.Join(boxes[parked].snapshotCalls(), "\n"), "restart "+sid) {
				t.Fatal("a session with no archive was restarted")
			}
			if !relayed(boxes[ft.Agent], "This task was parked; whoever left it wrote:") || !relayed(boxes[ft.Agent], "client half done") {
				t.Fatalf("handoff not in the brief: %v", boxes[ft.Agent].snapshotCalls())
			}
			open, _ := f.db.Tasks(true, "", 0)
			for _, o := range open {
				if o.ID != c.Task && o.Agent == ft.Agent {
					t.Fatalf("a reservation was left open: %+v", o)
				}
			}
		})
	}
}

// A dispatch runs on its own deadline, not the tick's, and one that fails does not stop the next.
func TestDispatchHasItsOwnDeadlineAndGoesOnPastAFailure(t *testing.T) {
	t.Parallel()
	f, boxes, _, _ := projectFleet(t, twoTasks)
	f.cfg.Projects.AutoDispatch = ptr(false)
	if _, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	f.cfg.Projects.AutoDispatch = nil
	first := f.pickAmong("shop", "lead-shop", "", nil, t0).Agent
	boxes[first].mu.Lock()
	boxes[first].relayFails = 3
	boxes[first].mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the tick's deadline has passed
	f.advance(ctx, "shop", t0)
	tries := 0
	for _, c := range boxes[first].snapshotCalls() {
		if strings.HasPrefix(c, "relay ") && strings.Contains(c, "Plan task cart") {
			tries++
		}
	}
	if tries != 3 {
		t.Fatalf("the brief was tried %d times, want 3", tries)
	}
	if c := planTask(t, f, "cart"); c.State != ledger.PlanReady || c.Task == "" {
		t.Fatalf("cart, undelivered: %+v", c)
	}
	if c := planTask(t, f, "checkout"); c.State != ledger.PlanWorking {
		t.Fatalf("checkout waited behind cart's failure: %+v", c)
	}
}

// An undelivered brief that landed after all stays with its agent; one that did not is run again after briefGrace.
func TestAnUndeliveredBriefIsCheckedBeforeItRunsAgain(t *testing.T) {
	t.Parallel()
	for _, landed := range []bool{true, false} {
		t.Run(fmt.Sprintf("landed=%v", landed), func(t *testing.T) {
			f, boxes, _, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart}]}]`)
			for _, b := range boxes {
				b.relayFails = 3
			}
			ctx := context.Background()
			if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
				t.Fatal(err)
			}
			c := planTask(t, f, "cart")
			ft, _ := f.db.Task(c.Task)
			if c.State != ledger.PlanReady || ft == nil || ft.Outcome != "undelivered" {
				t.Fatalf("cart: %+v %+v", c, ft)
			}
			if landed {
				_ = f.db.AddEvent(ledger.Event{Agent: ft.Agent, At: t0.Add(10 * time.Second), Kind: "UserPromptSubmit"})
			}
			f.advance(ctx, "shop", t0.Add(time.Minute))
			now := planTask(t, f, "cart")
			if landed {
				re, _ := f.db.Task(c.Task)
				if now.State != ledger.PlanWorking || now.Task != c.Task || !re.Closed.IsZero() || f.State(ft.Agent).Task != c.Task {
					t.Fatalf("a brief that landed was not kept: %+v %+v", now, re)
				}
				return
			}
			if now.State != ledger.PlanReady || now.Task != c.Task {
				t.Fatalf("run again before briefGrace: %+v", now)
			}
			f.advance(ctx, "shop", t0.Add(5*time.Minute))
			if now := planTask(t, f, "cart"); now.State != ledger.PlanWorking || now.Task == c.Task {
				t.Fatalf("not run again: %+v", now)
			}
		})
	}
}

// A base git would read as an option or not take as a ref is refused; git is told where its options end.
func TestAddProjectChecksTheBase(t *testing.T) {
	t.Parallel()
	f, _, _, repo := projectFleet(t, twoTasks)
	ctx := context.Background()
	for _, base := range []string{"-main", "a..b", "main branch"} {
		if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop", Base: base}, t0); !errors.Is(err, ErrBadInput) {
			t.Errorf("base %q: %v", base, err)
		}
	}
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop", Base: "feat/x"}, t0); err != nil {
		t.Fatal(err)
	}
	repo.mu.Lock()
	defer repo.mu.Unlock()
	for _, c := range repo.calls {
		if (strings.HasPrefix(c, "show ") || strings.HasPrefix(c, "rev-parse ")) && !strings.Contains(c, "--end-of-options") {
			t.Errorf("git %s", c)
		}
	}
}

// A resume whose note does not get through after the restore rolls back: the plan task parked again with a try counted, the restored slot's task closed and its session rotated.
func TestAResumeThatFailsAfterRestoreRollsBack(t *testing.T) {
	t.Parallel()
	f, boxes, _, _ := shop(t, twoTasks)
	ctx := context.Background()
	parked, sid := parkCheckout(t, f, boxes)
	boxes[parked].mu.Lock()
	boxes[parked].relayFails = 3
	boxes[parked].mu.Unlock()
	merge(t, f, "cart", t0.Add(3*time.Minute))
	f.tickPlans(ctx, t0.Add(3*time.Minute))
	calls := strings.Join(boxes[parked].snapshotCalls(), "\n")
	if !strings.Contains(calls, "restart "+sid) {
		t.Fatalf("not restored: %s", calls)
	}
	c := planTask(t, f, "checkout")
	if c.State != ledger.PlanParked || c.Session != sid || c.Tries != 1 {
		t.Fatalf("not parked again for a retry: %+v", c)
	}
	open, _ := f.db.Tasks(true, parked, 0)
	if len(open) != 0 {
		t.Fatalf("the reserved task stays open: %+v", open)
	}
	if st := f.State(parked); !st.Done {
		t.Fatalf("the restored session is not rotated out: %+v", st)
	}
}
