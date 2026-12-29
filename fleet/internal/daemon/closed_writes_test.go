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
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

var t1 = t0.Add(time.Hour)

// closedShop is shop added (cart working on an agent), then closed in the ledger with its work still open.
func closedShop(t *testing.T) (*Fleet, *fakeDesk, ledger.PlanTask) {
	t.Helper()
	f, _, d, _ := projectFleet(t, shopPlan)
	withSkills(t, f)
	if _, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	cart := planTask(t, f, "cart")
	if cart.State != ledger.PlanWorking || cart.Task == "" {
		t.Fatalf("cart is not working: %+v", cart)
	}
	p, err := f.db.Project("shop")
	if err != nil {
		t.Fatal(err)
	}
	p.State = ledger.ProjectClosed // CloseProject refuses it over open work: a ledger from before that rule has such rows
	if err := f.db.PutProject(*p); err != nil {
		t.Fatal(err)
	}
	return f, d, cart
}

func TestAClosedProjectRefusesEveryWrite(t *testing.T) {
	t.Parallel()
	f, _, cart := closedShop(t)
	ctx := context.Background()
	ft, _ := f.db.Task(cart.Task)
	agent := ft.Agent
	for name, call := range map[string]func() error{
		"import":   func() error { return f.ImportPlan(ctx, "shop", t1) },
		"dispatch": func() error { _, err := f.DispatchPlanTask(ctx, "shop", "checkout", t1); return err },
		"task": func() error {
			_, err := f.TakePlanTask(ctx, "shop", "checkout", fleetapi.PlanTaskBy{By: cart.Task}, t1)
			return err
		},
		"merge": func() error {
			_, err := f.RequestMerge(ctx, fleetapi.MergeRequest{Project: "shop", Task: cart.Task, Queue: true}, t1)
			return err
		},
		"merge cancel": func() error { _, err := f.CancelMerge(ctx, "shop", cart.Task, "operator", t1); return err },
		"block": func() error {
			_, err := f.Block(ctx, fleetapi.BlockRequest{From: agent, On: "checkout", Reason: "rates"}, t1)
			return err
		},
		"park": func() error { return f.Park(ctx, fleetapi.ParkRequest{From: agent, Handoff: "half done"}, t1) },
	} {
		err := call()
		if !errors.Is(err, ErrProjectClosed) || !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "project closed") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if f.ProjectWritable("shop") == nil || f.ProjectWritable("nope") != nil {
		t.Fatal("ProjectWritable")
	}
}

func TestTicksLeaveAClosedProjectAlone(t *testing.T) {
	t.Parallel()
	f, _, _ := closedShop(t)
	merge(t, f, "cart", t1)
	f.Tick(context.Background(), t1)
	f.Settle()
	if c := planTask(t, f, "checkout"); c.State != ledger.PlanPlanned {
		t.Fatalf("checkout moved on a closed project: %+v", c)
	}
	if b := f.repoBase("shop"); b != "" {
		t.Fatalf("a closed project still sets its repo's base: %q", b)
	}
}

// Review Focus 1: once closed, nothing mints the lead a token again.
func TestAClosedProjectsLeadGetsNoNewToken(t *testing.T) {
	t.Parallel()
	f, d, _ := closedShop(t)
	tok := filepath.Join(f.leadsDir(), "shop.token")
	if !strings.HasPrefix(tok, f.cfg.StateDir) {
		t.Fatalf("token outside the test's state dir: %s", tok)
	}
	os.Remove(tok)
	p, _ := f.db.Project("shop")
	d.mu.Lock()
	before := len(d.told)
	d.mu.Unlock()
	f.tellLead(context.Background(), *p, "anything", t1)
	if _, err := os.Stat(tok); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("tellLead minted a token")
	}
	if _, err := f.leadToken("shop"); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatal(err)
	}
	d.mu.Lock()
	after := len(d.told)
	d.mu.Unlock()
	o := f.notify.(*outbox)
	o.mu.Lock()
	alerts := len(o.alerts)
	o.mu.Unlock()
	if after != before || alerts != 0 {
		t.Fatal("a closed project's lead or the operator was told")
	}
}

// Review: a queued run under a project that closes while it waits is refused, not filed under the closed project.
func TestAQueuedRunIsRefusedWhenItsProjectClosesMeanwhile(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	f.waitEvery = 10 * time.Millisecond
	if err := f.db.PutProject(ledger.Project{ID: "shop", Repo: "shop", PlanPath: ".fleet/plan.yaml", Base: "main", State: ledger.ProjectActive, Created: t0, Updated: t0}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"agent-01", "agent-02", "agent-03"} {
		set(f, n, func(s *reconcile.State) { s.Phase = reconcile.Working })
	}
	go func() {
		time.Sleep(40 * time.Millisecond)
		f.db.CloseProject("shop", t1)
		time.Sleep(40 * time.Millisecond)
		set(f, "agent-02", func(s *reconcile.State) { s.Phase = reconcile.Standby })
	}()
	rep, err := f.Run(context.Background(), RunRequest{Brief: "x", Project: "shop", AdminWork: true, Queue: 5 * time.Second}, t0)
	if !errors.Is(err, ErrProjectClosed) {
		t.Fatalf("%+v %v", rep, err)
	}
}

// Review: the skills library and /v1/assign on a closed project's task are refused too.
func TestAClosedProjectsLibraryAndTasksRefuseWrites(t *testing.T) {
	t.Parallel()
	f, _, cart := closedShop(t)
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"lib add":    func() error { _, err := f.AddLibSkill("shop", "operator", strings.NewReader("")); return err },
		"lib remove": func() error { return f.RemoveLibSkill("shop", "operator", "postgres") },
		"assign":     func() error { return f.Assign(ctx, "agent-03", cart.Task, "operator", "go on", t1) },
	} {
		if err := call(); !errors.Is(err, ErrProjectClosed) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Review Focus 1, the race: a token file that reappears for a closed project (minted just before the close) is
// still refused.
func TestAClosedProjectsTokenIsRefusedEvenIfItsFileComesBack(t *testing.T) {
	t.Parallel()
	f, _, _ := closedShop(t)
	tok := strings.Repeat("ab", 32)
	if err := os.MkdirAll(f.leadsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.leadsDir(), "shop.token"), []byte(tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.proj.mu.Lock()
	f.proj.leads = nil
	f.proj.mu.Unlock()
	if p, ok := f.LeadProject(tok); ok {
		t.Fatalf("a closed project's token is accepted for %s", p)
	}
}
