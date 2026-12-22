package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/observe"
)

// fakeDesk is the desk the leads run on.
type fakeDesk struct {
	mu      sync.Mutex
	created []fleetapi.DeskCreate
	told    []string
}

func (d *fakeDesk) Create(_ context.Context, c fleetapi.DeskCreate) (fleetapi.DeskSession, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.created = append(d.created, c)
	return fleetapi.DeskSession{Name: c.Name, Dir: c.Dir, Command: c.Command, Running: true}, nil
}

func (d *fakeDesk) List(context.Context, int) (fleetapi.DeskList, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var l fleetapi.DeskList
	for _, c := range d.created {
		l.Sessions = append(l.Sessions, fleetapi.DeskSession{Name: c.Name, Running: true})
	}
	return l, nil
}

func (d *fakeDesk) Tell(_ context.Context, name, from, text string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.told = append(d.told, name+": "+text)
	return nil
}

// toldLead is what the leads were told after their first brief.
func (d *fakeDesk) toldLead() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, s := range d.told {
		if !strings.Contains(s, ": You are lead-") {
			out = append(out, s)
		}
	}
	return out
}

// briefs are the leads' first briefs.
func (d *fakeDesk) briefs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, s := range d.told {
		if strings.Contains(s, ": You are lead-") {
			out = append(out, s)
		}
	}
	return out
}

// fakeRepo is the project's repo as git shows it: the base's commit and its files.
type fakeRepo struct {
	mu     sync.Mutex
	commit string
	files  map[string]string
	calls  []string
}

func (r *fakeRepo) git(_ context.Context, dir string, args ...string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, strings.Join(args, " "))
	last := args[len(args)-1]
	for len(args) > 1 && args[0] == "-c" {
		args = args[2:]
	}
	switch args[0] {
	case "check-ref-format":
		if strings.ContainsAny(last, " ~^:?*[\\") || strings.Contains(last, "..") {
			return "", errors.New("exit status 1")
		}
		return "", nil
	case "rev-parse":
		return r.commit + "\n", nil
	case "init", "fetch":
		return "", nil
	case "config":
		if args[1] == "--get" {
			return "", errors.New("exit status 1") // no push remote
		}
		return "", nil
	case "show":
		_, path, _ := strings.Cut(last, ":")
		if body, ok := r.files[path]; ok {
			return body, nil
		}
		return "", fmt.Errorf("git show: %s: no such path", last)
	}
	return "", errors.New("git " + args[0] + ": not faked")
}

func (r *fakeRepo) set(commit, path, body string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commit, r.files[path] = commit, body
}

const shopPlan = `project: shop
milestones:
  - id: m1
    title: Cart
    contract: docs/contracts/cart.md
    tasks:
      - {id: cart, title: Cart service, brief: docs/tasks/cart.md, skills: [postgres]}
      - {id: checkout, title: Checkout flow, depends_on: [cart]}
`

// projectFleet is a fleet with one project, shop, whose plan is on the fake repo's main.
func projectFleet(t *testing.T, planYAML string) (*Fleet, map[string]*box, *fakeDesk, *fakeRepo) {
	t.Helper()
	f, boxes, _ := newFleet(t)
	f.cfg.Code = "/code"
	f.cfg.Merge.PushRemote = ptr("git@example.com:shop.git")
	repo := &fakeRepo{commit: "c1", files: map[string]string{".fleet/plan.yaml": planYAML, "docs/tasks/cart.md": "Build the cart service."}}
	f.git = repo.git
	d := &fakeDesk{}
	f.SetLeadDesk(d)
	f.Tick(context.Background(), t0) // every agent standby with its session
	f.Settle()                       // the plans pass runs beside the tick
	return f, boxes, d, repo
}

func planTask(t *testing.T, f *Fleet, id string) ledger.PlanTask {
	t.Helper()
	ts, err := f.db.PlanTasks("shop", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, pt := range ts {
		if pt.ID == id {
			return pt
		}
	}
	t.Fatalf("no plan task %s in %+v", id, ts)
	return ledger.PlanTask{}
}

func merge(t *testing.T, f *Fleet, id string, now time.Time) {
	t.Helper()
	if err := f.db.UpdatePlanTask("shop", id, ledger.PlanTaskUpdate{State: ptr(ledger.PlanMerged)}, now); err != nil {
		t.Fatal(err)
	}
}

func relayed(b *box, part string) bool {
	for _, c := range b.snapshotCalls() {
		if strings.HasPrefix(c, "relay ") && strings.Contains(c, part) {
			return true
		}
	}
	return false
}

// Adding a project starts its lead, imports its plan and dispatches what is ready; a merge releases what depends on it.
func TestImportReleasesAndDispatchesPlanTasks(t *testing.T) {
	t.Parallel()
	f, boxes, d, repo := projectFleet(t, shopPlan)
	homes := withSkills(t, f)
	ctx := context.Background()
	s, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.created) != 1 || d.created[0].Dir != "/code/shop" || d.created[0].Command != "claude --model opus" || s.Lead != "lead-shop" {
		t.Fatalf("lead: %+v %+v", d.created, s)
	}
	if s.PlanCommit != "c1" || s.Counts[ledger.PlanWorking] != 1 || s.Counts[ledger.PlanPlanned] != 1 || s.Note != "" {
		t.Fatalf("summary: %+v", s)
	}
	cart := planTask(t, f, "cart")
	ft, err := f.db.Task(cart.Task)
	if err != nil || ft.Assigner != "lead-shop" || !ft.Closed.IsZero() {
		t.Fatalf("cart's fleet task %q: %+v %v", cart.Task, ft, err)
	}
	if skills, _ := f.db.TaskSkills(cart.Task); len(skills) != 1 || parseEntry(skills[0]).name != "postgres" {
		t.Fatalf("skills: %v", skills)
	}
	if _, err := os.Stat(filepath.Join(homes[ft.Agent].home, ".claude", "skills", "postgres", "SKILL.md")); err != nil {
		t.Fatalf("the plan task's skill was not installed before the brief: %v", err)
	}
	b := boxes[ft.Agent]
	if !relayed(b, "Plan task cart of project shop") || !relayed(b, "Build the cart service.") || !relayed(b, "docs/contracts/cart.md") {
		t.Fatalf("brief: %v", b.snapshotCalls())
	}
	if c := planTask(t, f, "checkout"); c.State != ledger.PlanPlanned || c.Task != "" {
		t.Fatalf("checkout went before cart merged: %+v", c)
	}

	if err := f.Done(ft.Agent, cart.Task, "done", "fleet/x/cart", "", t0); err != nil {
		t.Fatal(err)
	}
	if c := planTask(t, f, "cart"); c.State != ledger.PlanReview {
		t.Fatalf("a reported task is in review: %+v", c)
	}
	merge(t, f, "cart", t0)
	f.tickPlans(ctx, t0.Add(time.Second))
	co := planTask(t, f, "checkout")
	if co.State != ledger.PlanWorking || co.Task == "" {
		t.Fatalf("checkout not dispatched once cart merged: %+v", co)
	}

	// A new commit on the base with a changed plan is imported at the next import_every.
	repo.set("c2", ".fleet/plan.yaml", shopPlan+"      - {id: receipts, title: Receipts, depends_on: [checkout]}\n")
	f.tickPlans(ctx, t0.Add(2*time.Second))
	if p, _ := f.db.Project("shop"); p.PlanCommit != "c1" {
		t.Fatalf("imported before import_every: %s", p.PlanCommit)
	}
	f.tickPlans(ctx, t0.Add(2*time.Minute))
	if r := planTask(t, f, "receipts"); r.State != ledger.PlanPlanned {
		t.Fatalf("receipts: %+v", r)
	}
}

// A blocked agent's task parks, its session is archived, and when the blocker merges the same session resumes on an idle slot.
func TestBlockParkResolveResume(t *testing.T) {
	t.Parallel()
	f, boxes, _, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart}, {id: checkout}]}]`)
	ctx := context.Background()
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	cart, checkout := planTask(t, f, "cart"), planTask(t, f, "checkout")
	cartT, _ := f.db.Task(cart.Task)
	coT, _ := f.db.Task(checkout.Task)
	if cartT == nil || coT == nil || cartT.Agent == coT.Agent {
		t.Fatalf("both tasks want an agent each: %+v %+v", cartT, coT)
	}
	blocked, cartAgent := coT.Agent, cartT.Agent

	l, err := f.Block(ctx, fleetapi.BlockRequest{From: blocked, On: "cart", Reason: "Reserve() in the cart API"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if l.Src != "checkout" || l.Dst != "cart" || l.Kind != ledger.LinkBlockedOn {
		t.Fatalf("link: %+v", l)
	}
	if c := planTask(t, f, "checkout"); c.State != ledger.PlanBlocked {
		t.Fatalf("checkout: %+v", c)
	}
	if !relayed(boxes[cartAgent], "[blocker #") || !relayed(boxes[cartAgent], "Reserve() in the cart API") {
		t.Fatalf("the agent on cart was not told: %v", boxes[cartAgent].snapshotCalls())
	}

	sid := "s-" + blocked
	boxes[blocked].transcript[sid] = strings.ReplaceAll(transcript, "s-agent-03", sid)
	if err := f.Park(ctx, fleetapi.ParkRequest{From: blocked, Handoff: "API client half written"}, t0); err != nil {
		t.Fatal(err)
	}
	c := planTask(t, f, "checkout")
	if c.State != ledger.PlanParked || c.Session != sid || c.Handoff != "API client half written" {
		t.Fatalf("parked: %+v", c)
	}
	if ft, _ := f.db.Task(checkout.Task); ft.Outcome != "parked" {
		t.Fatalf("the parked task stays open: %+v", ft)
	}
	f.Tick(ctx, t0.Add(time.Minute)) // rotates the parked agent: archived, fresh session
	f.Settle()                       // the plans pass runs beside the tick
	boxes[blocked].mu.Lock()
	boxes[blocked].obs = healthy(blocked)
	boxes[blocked].obs.Sessions[0].SessionID = "s-fresh"
	boxes[blocked].mu.Unlock()
	f.Tick(ctx, t0.Add(2*time.Minute))
	f.Settle() // the plans pass runs beside the tick
	if a, _ := f.db.SessionArchive(sid); a == "" {
		t.Fatal("the parked session was not archived")
	}
	if c := planTask(t, f, "checkout"); c.State != ledger.PlanParked {
		t.Fatalf("resumed before its blocker merged: %+v", c)
	}

	merge(t, f, "cart", t0.Add(3*time.Minute))
	f.tickPlans(ctx, t0.Add(3*time.Minute))
	c = planTask(t, f, "checkout")
	if c.State != ledger.PlanWorking || c.Task == "" || c.Task == checkout.Task || c.Session != "" {
		t.Fatalf("not resumed: %+v", c)
	}
	ft, _ := f.db.Task(c.Task)
	if ft == nil || ft.Agent != blocked {
		t.Fatalf("resumed on %+v, want the idle %s", ft, blocked)
	}
	calls := strings.Join(boxes[blocked].snapshotCalls(), "\n")
	if !strings.Contains(calls, "push "+sid) || !strings.Contains(calls, "restart "+sid) || !relayed(boxes[blocked], "You are resumed on plan task checkout") {
		t.Fatalf("the parked session was not restored and told: %s", calls)
	}
	if links, _ := f.db.Links("shop", true); len(links) != 0 {
		t.Fatalf("open links after the merge: %+v", links)
	}
}

// Tasks blocked on each other in a ring are a loop: the lead is told once, and again only if it comes back.
func TestALoopOfBlockedTasksIsToldToTheLeadOnce(t *testing.T) {
	t.Parallel()
	f, _, d, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart}, {id: checkout}]}]`)
	ctx := context.Background()
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	for _, l := range [][2]string{{"cart", "checkout"}, {"checkout", "cart"}} {
		if _, err := f.db.AddLink(ledger.TaskLink{Project: "shop", Src: l[0], Dst: l[1], Kind: ledger.LinkBlockedOn, At: t0}); err != nil {
			t.Fatal(err)
		}
	}
	f.tickPlans(ctx, t0.Add(time.Minute))
	f.tickPlans(ctx, t0.Add(2*time.Minute))
	told := d.toldLead()
	if len(told) != 1 || !strings.Contains(told[0], "lead-shop: plan tasks wait on each other in a loop: cart -> checkout -> cart") {
		t.Fatalf("told: %q", told)
	}
	det, err := f.ProjectDetail("shop")
	if err != nil || len(det.Loops) != 1 || strings.Join(det.Loops[0], ",") != "cart,checkout" {
		t.Fatalf("detail loops: %+v %v", det, err)
	}
	if det.Tasks[0].WaitsOn[0] != "checkout" {
		t.Fatalf("waits_on: %+v", det.Tasks[0])
	}
}

// A reply chain between two agents on plan tasks keeps its project, both tasks, kinds and one thread; reads come from turns.
func TestThreadMetadataOnAReplyChain(t *testing.T) {
	t.Parallel()
	f, boxes, _, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart}, {id: checkout}, {id: receipts, depends_on: [checkout]}]}]`)
	ctx := context.Background()
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	cart, checkout := planTask(t, f, "cart"), planTask(t, f, "checkout")
	cartT, _ := f.db.Task(cart.Task)
	coT, _ := f.db.Task(checkout.Task)
	a, b := coT.Agent, cartT.Agent

	q, err := f.SendThread(ctx, fleetapi.ThreadSend{From: a, To: "cart", Kind: "question", Text: "is Reserve() idempotent?"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !relayed(boxes[b], fmt.Sprintf("[question #%d: reply with --reply-to %d] is Reserve() idempotent?", q, q)) {
		t.Fatalf("question: %v", boxes[b].snapshotCalls())
	}
	ans, err := f.SendThread(ctx, fleetapi.ThreadSend{From: b, To: a, Kind: "answer", Text: "yes", ReplyTo: q}, t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	more, err := f.SendThread(ctx, fleetapi.ThreadSend{From: a, To: b, Kind: "fyi", Text: "thanks", ReplyTo: ans}, t0.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.SendThread(ctx, fleetapi.ThreadSend{From: a, To: b, Kind: "gossip", Text: "x"}, t0); !errors.Is(err, ErrBadInput) {
		t.Fatalf("a bad kind: %v", err)
	}
	ms, err := f.Threads(fleetapi.ThreadQuery{Project: "shop"})
	if err != nil || len(ms) != 3 {
		t.Fatalf("threads: %+v %v", ms, err)
	}
	want := []struct {
		id, reply  int64
		from, kind string
		fromTask   string
		toTask     string
	}{{q, 0, a, "question", checkout.Task, cart.Task}, {ans, q, b, "answer", cart.Task, checkout.Task}, {more, ans, a, "fyi", checkout.Task, cart.Task}}
	for i, w := range want {
		m := ms[i]
		if m.ID != w.id || m.Thread != q || m.ReplyTo != w.reply || m.From != w.from || m.Kind != w.kind || m.FromTask != w.fromTask || m.ToTask != w.toTask || m.Project != "shop" {
			t.Errorf("message %d: %+v, want %+v", i, m, w)
		}
		if m.Delivered.IsZero() || strings.HasPrefix(m.Text, "[") {
			t.Errorf("message %d: not delivered, or its tag shows: %+v", i, m)
		}
	}

	// A message to a plan task nobody is on is held for whoever takes it.
	held, err := f.SendThread(ctx, fleetapi.ThreadSend{From: b, To: "receipts", Kind: "fyi", Text: "use the v2 tax table"}, t0.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if ms, _ := f.Threads(fleetapi.ThreadQuery{Thread: held}); len(ms) != 1 || !ms[0].Held || ms[0].To != "receipts" {
		t.Fatalf("held: %+v", ms)
	}

	// The receiver's next turn after delivery reads it.
	boxes[b].mu.Lock()
	boxes[b].obs.Events = []observe.Event{{T: t0.Add(5 * time.Minute).Unix(), Event: "UserPromptSubmit", Session: "s-" + b}}
	boxes[b].mu.Unlock()
	f.Tick(ctx, t0.Add(5*time.Minute))
	f.Settle() // the plans pass runs beside the tick
	ms, _ = f.Threads(fleetapi.ThreadQuery{Thread: q})
	if ms[0].Read.IsZero() || !ms[1].Read.IsZero() {
		t.Fatalf("reads: %+v", ms)
	}
}

// A plan task left naming a fleet task that never got recorded goes back to ready and is dispatched again.
func TestALostDispatchIsRunAgain(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart}]}]`)
	ctx := context.Background()
	f.cfg.Projects.AutoDispatch = ptr(false)
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	_ = f.db.UpdatePlanTask("shop", "cart", ledger.PlanTaskUpdate{State: ptr(ledger.PlanWorking), Task: ptr("20261221-gone-0000")}, t0)
	f.advance(ctx, "shop", t0.Add(time.Minute))
	if c := planTask(t, f, "cart"); c.State != ledger.PlanWorking {
		t.Fatalf("given up too soon: %+v", c)
	}
	f.cfg.Projects.AutoDispatch = nil
	f.advance(ctx, "shop", t0.Add(time.Hour))
	if c := planTask(t, f, "cart"); c.State != ledger.PlanWorking || c.Task == "20261221-gone-0000" || c.Task == "" {
		t.Fatalf("not run again: %+v", c)
	}
}

// An agent blocked in place longer than park_after is parked, its session kept for the resume.
func TestABlockedTaskParksAfterParkAfter(t *testing.T) {
	t.Parallel()
	f, _, _, _ := projectFleet(t, `milestones: [{id: m1, tasks: [{id: cart}, {id: checkout}]}]`)
	ctx := context.Background()
	if _, err := f.AddProject(ctx, fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	co := planTask(t, f, "checkout")
	ft, _ := f.db.Task(co.Task)
	if _, err := f.Block(ctx, fleetapi.BlockRequest{From: ft.Agent, On: "cart", Reason: "Reserve()"}, t0); err != nil {
		t.Fatal(err)
	}
	f.advance(ctx, "shop", t0.Add(14*time.Minute))
	if c := planTask(t, f, "checkout"); c.State != ledger.PlanBlocked {
		t.Fatalf("parked before park_after: %+v", c)
	}
	f.advance(ctx, "shop", t0.Add(15*time.Minute))
	c := planTask(t, f, "checkout")
	if c.State != ledger.PlanParked || c.Session != "s-"+ft.Agent {
		t.Fatalf("not parked: %+v", c)
	}
	if done, _ := f.db.Task(co.Task); done.Outcome != "parked" {
		t.Fatalf("its task: %+v", done)
	}
}
