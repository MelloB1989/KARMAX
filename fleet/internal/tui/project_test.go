package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// settle runs cmd and what its answers bring, feeding them to the app,
// until nothing comes back quickly: a tick or a long wait is dropped.
func settle(a *App, cmd tea.Cmd) {
	queue := []tea.Cmd{cmd}
	for round := 0; len(queue) > 0 && round < 20; round++ {
		ch := make(chan tea.Msg, 256)
		n := 0
		var flat []tea.Cmd
		for len(queue) > 0 {
			c := queue[0]
			queue = queue[1:]
			if c != nil {
				flat = append(flat, c)
			}
		}
		for _, c := range flat {
			n++
			go func() { ch <- c() }()
		}
		deadline := time.After(150 * time.Millisecond)
	collect:
		for range n {
			select {
			case m := <-ch:
				switch m := m.(type) {
				case nil:
				case tea.BatchMsg:
					queue = append(queue, m...)
				default:
					_, next := a.Update(m)
					queue = append(queue, next)
				}
			case <-deadline:
				break collect
			}
		}
	}
}

// projApp is the app in the project view on the fake's shop project.
func projApp(t *testing.T, role fleetapi.Role, w, h int) (*App, *fleetapi.Fake) {
	t.Helper()
	a, f := testApp(t, role, w, h, false)
	snap(t, a, f)
	a.openProject("shop")
	settle(a, a.proj.start(&a.c))
	if a.proj.detail == nil {
		t.Fatal("the shop project did not load")
	}
	return a, f
}

// goProjTab shows the project tab titled title.
func goProjTab(t *testing.T, a *App, title string) {
	t.Helper()
	for i, tb := range a.visible() {
		if tb.Title() == title {
			_, cmd := a.Update(keyMsg(tabNum(i)))
			settle(a, cmd)
			return
		}
	}
	t.Fatalf("no %s tab in the project view", title)
}

func pressSettle(a *App, keys ...string) {
	for _, k := range keys {
		_, cmd := a.Update(keyMsg(k))
		settle(a, cmd)
	}
}

func shows(t *testing.T, a *App, want ...string) {
	t.Helper()
	v := ansi.Strip(view(a))
	for _, w := range want {
		if !strings.Contains(v, w) {
			t.Errorf("the view has no %q:\n%s", w, v)
		}
	}
}

func TestGoldenProjectViews(t *testing.T) {
	// Not parallel: settle gives a round 150ms: under parallel load a fetch misses it and the view differs.
	for _, sz := range [][2]int{{80, 24}, {120, 40}, {200, 60}} {
		for _, tab := range []struct{ title, name string }{
			{"Overview", "overview"}, {"Board", "board"}, {"Threads", "threads"}, {"Compute", "compute"},
			{"Approvals", "approvals"}, {"Burndown", "view_burndown"}, {"Builds", "view_builds"}, {"Status", "view_status"}, {"Checks", "view_checks"},
		} {
			a, _ := projApp(t, fleetapi.RoleAdmin, sz[0], sz[1])
			goProjTab(t, a, tab.title)
			v := view(a)
			checkSize(t, v, sz[0], sz[1])
			golden(t, fmt.Sprintf("project_%s_%dx%d", tab.name, sz[0], sz[1]), v)
		}
		for i, sub := range []string{"brief", "thread", "diff", "artifacts", "jobs"} {
			a, _ := projApp(t, fleetapi.RoleAdmin, sz[0], sz[1])
			openTask(t, a, "m2-cart")
			for range i {
				pressSettle(a, "right")
			}
			v := view(a)
			checkSize(t, v, sz[0], sz[1])
			golden(t, fmt.Sprintf("project_task_%s_%dx%d", sub, sz[0], sz[1]), v)
		}
	}
}

// openTask selects plan task id on the overview and opens it.
func openTask(t *testing.T, a *App, id string) {
	t.Helper()
	goProjTab(t, a, "Overview")
	o := a.current().(*projOverview)
	_, ts := o.rows()
	n := 0
	for _, x := range ts {
		if x == nil {
			continue
		}
		if x.ID == id {
			o.sel = n
			pressSettle(a, "enter")
			if o.pane == nil || o.pane.pt.ID != id {
				t.Fatalf("enter did not open %s", id)
			}
			return
		}
		n++
	}
	t.Fatalf("no task %s on the overview", id)
}

func TestPOpensThePickerAndPComesBack(t *testing.T) {
	t.Parallel()
	a, f := testApp(t, fleetapi.RoleAdmin, 120, 40, false)
	snap(t, a, f)
	pressSettle(a, "P")
	if !a.inProj {
		t.Fatal("P did not open the project view")
	}
	shows(t, a, "Pick a project", "shop", "docs-site", "1 Overview", "2 Board", "5 Approvals")
	golden(t, "project_picker_120x40", view(a))
	pressSettle(a, "down", "up", "enter")
	if a.proj.id != "shop" || a.proj.detail == nil {
		t.Fatalf("enter did not open shop: %q", a.proj.id)
	}
	shows(t, a, "project shop", "Cart and checkout", "m2-checkout")
	pressSettle(a, "P")
	if a.inProj {
		t.Fatal("P again did not go back to the fleet view")
	}
	shows(t, a, "1 Fleet")
	pressSettle(a, "P")
	if !a.inProj || a.proj.id != "shop" {
		t.Error("the project view did not keep its project")
	}
}

func TestDigitsSwitchTabsWithinEachView(t *testing.T) {
	t.Parallel()
	a, f := projApp(t, fleetapi.RoleAdmin, 120, 40)
	pressSettle(a, "3")
	if a.current().Title() != "Threads" {
		t.Errorf("3 showed %s, not Threads", a.current().Title())
	}
	pressSettle(a, "P", "5")
	if a.current().Title() != "Tasks" {
		t.Errorf("5 in the fleet view showed %s, not Tasks", a.current().Title())
	}
	pressSettle(a, "P")
	if a.current().Title() != "Threads" {
		t.Errorf("back in the project view, %s is shown, not Threads", a.current().Title())
	}
	_ = f
}

func TestTheCustomViewsComeAfterTheBuiltInTabs(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleAdmin, 120, 40)
	var titles []string
	for _, tb := range a.visible() {
		titles = append(titles, tb.Title())
	}
	want := []string{"Overview", "Board", "Threads", "Compute", "Approvals", "Burndown", "Builds", "Status", "Checks"}
	if !slices.Equal(titles, want) {
		t.Errorf("tabs %v, want %v", titles, want)
	}
	goProjTab(t, a, "Burndown")
	shows(t, a, "12-21", "merged")
	goProjTab(t, a, "Builds")
	shows(t, a, "j-0192", "j-0194")
	goProjTab(t, a, "Status")
	shows(t, a, "read through fleetd")
	goProjTab(t, a, "Checks")
	shows(t, a, "ran on fleetd: ./scripts/checks --short")
}

func TestABrokenViewShowsWhy(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleAdmin, 120, 40)
	ps := a.proj
	settle(a, ps.update(projViewsMsg{id: "shop", specs: []fleetapi.ViewSpec{{Project: "shop", Name: "bad", File: "views/shop/bad.yaml", Spec: []byte(`{"panels":[]}`)}}}, &a.c))
	goProjTab(t, a, "⚠ bad")
	shows(t, a, "panels")
}

func TestEnterOpensATaskAndEscGoesBack(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleAdmin, 120, 40)
	openTask(t, a, "m2-checkout")
	shows(t, a, "Checkout flow", "Brief", "waits on", "m2-cart (blocked on: needs the cart's reserve call)")
	pressSettle(a, "right")
	shows(t, a, "Checkout needs Cart.Reserve", "agent-01 → agent-06")
	pressSettle(a, "esc")
	if a.current().(*projOverview).pane != nil {
		t.Fatal("esc did not close the task")
	}
	shows(t, a, "Blocked and parked")
}

func TestTheBoardOpensTheSelectedCard(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleAdmin, 200, 60)
	goProjTab(t, a, "Board")
	shows(t, a, "working 1", "blocked 1", "merged 2")
	b := a.current().(*projBoard)
	pressSettle(a, "right", "right", "right", "enter") // planned → ready → working → blocked
	if b.pane == nil || b.pane.pt.ID != "m2-checkout" {
		t.Fatalf("enter on the blocked column opened %v", b.pane)
	}
}

func TestAJobsLogTailIsShown(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleAdmin, 120, 40)
	openTask(t, a, "m2-cart")
	pressSettle(a, "right", "right", "right", "right")
	shows(t, a, "Log j-0193", "TestReserveRefusesOversell")
	pressSettle(a, "down")
	shows(t, a, "Log j-0185", "total = 1999, want 2099")
}

func TestAnArtifactOpensInTheFilesViewer(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleAdmin, 120, 40)
	openTask(t, a, "m2-cart")
	pressSettle(a, "left", "left") // brief → jobs → artifacts
	shows(t, a, "test-output.txt")
	pressSettle(a, "enter")
	if !a.fullscreen() {
		t.Fatal("the artifact did not open full screen")
	}
	shows(t, a, "test-output.txt", "/fleet/artifacts/shop/20261221-m2-cart-7a8b/j-0185")
	pressSettle(a, "q")
	if a.fullscreen() || !a.inProj {
		t.Fatal("q did not close the viewer back to the task")
	}
	shows(t, a, "Artifacts 1")
}

func TestGuestsDoNotOpenArtifacts(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleGuest, 120, 40)
	openTask(t, a, "m2-cart")
	pressSettle(a, "left", "left", "enter")
	if a.fullscreen() {
		t.Error("a guest opened an artifact in Files")
	}
}

func TestApproveAndDenyWithAReason(t *testing.T) {
	t.Parallel()
	a, f := projApp(t, fleetapi.RoleAdmin, 120, 40)
	goProjTab(t, a, "Approvals")
	shows(t, a, "#41", "migrations/0007_sessions.sql", "#42")
	pressSettle(a, "a")
	shows(t, a, "Approve #41")
	pressSettle(a, "y")
	if !slices.Contains(f.Calls, "decide 41 approved ") {
		t.Fatalf("y did not approve #41: %v", f.Calls)
	}
	if len(a.proj.approved) != 1 {
		t.Errorf("the list was not asked for again: %v", a.proj.approved)
	}
	pressSettle(a, "d")
	typeText(a, "not yet")
	pressSettle(a, "enter")
	if !slices.Contains(f.Calls, "decide 42 denied not yet") {
		t.Fatalf("d did not deny #42 with the reason: %v", f.Calls)
	}
	shows(t, a, "Nothing waits on you.")
}

func TestThreadsFilterByAgentTaskAndKind(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleAdmin, 160, 50)
	goProjTab(t, a, "Threads")
	shows(t, a, "#501", "#498", "#490", "3 threads · 6 messages")
	for _, c := range []struct {
		filter string
		in     []string
		out    []string
	}{
		{"agent:agent-04", []string{"#498"}, []string{"#501", "#490"}},
		{"task:m1-web", []string{"#490"}, []string{"#501", "#498"}},
		{"kind:blocker", []string{"#501"}, []string{"#498", "#490"}},
		{"stub", []string{"#501"}, []string{"#490"}},
	} {
		pressSettle(a, "/")
		typeText(a, c.filter)
		pressSettle(a, "enter")
		v := ansi.Strip(view(a))
		for _, s := range c.in {
			if !strings.Contains(v, s) {
				t.Errorf("%s: %s is missing", c.filter, s)
			}
		}
		for _, s := range c.out {
			if strings.Contains(v, s) {
				t.Errorf("%s: %s is shown", c.filter, s)
			}
		}
		pressSettle(a, "esc")
	}
}

func TestThePollAsksForNewerThreadMessagesOnly(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleAdmin, 120, 40)
	ps := a.proj
	if ps.after != 503 || len(ps.threads) != 6 {
		t.Fatalf("after %d with %d messages", ps.after, len(ps.threads))
	}
	settle(a, ps.update(projTickMsg{gen: ps.gen}, &a.c))
	if len(ps.threads) != 6 {
		t.Errorf("a poll doubled the threads: %d", len(ps.threads))
	}
}

func TestThePollStopsInTheFleetView(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleAdmin, 120, 40)
	gen := a.proj.gen
	pressSettle(a, "P")
	if cmd := a.proj.update(projTickMsg{gen: gen}, &a.c); cmd != nil {
		t.Error("a tick from before the switch polled again")
	}
}

func TestComputeShowsHostsJobsAndTheMergeQueue(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleAdmin, 120, 40)
	goProjTab(t, a, "Compute")
	shows(t, a, "build-1", "build-2", "1 queued", "j-0194", "#7", "risky", "approval #41", "review ✓ passed", "ci … pending")
}

func TestOneProjectNeedsNoPicker(t *testing.T) {
	t.Parallel()
	a, f := testApp(t, fleetapi.RoleAdmin, 120, 40, false)
	snap(t, a, f)
	pressSettle(a, "P")
	settle(a, a.proj.update(projListMsg{list: a.proj.list[:1]}, &a.c))
	if a.proj.id != "shop" {
		t.Errorf("one project was not opened at once: %q", a.proj.id)
	}
}

func TestTheDiffTabStepsThroughCommitsAndSnapshots(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleAdmin, 160, 50)
	openTask(t, a, "m2-cart")
	pressSettle(a, "right", "right")
	shows(t, a, "cart/cart.go", "cart/store.go", "Reserve holds qty of sku")
	p := a.current().(*projOverview).pane
	if p.diff.v.Shown() == nil || len(p.diff.v.Shown().Files) != 2 {
		t.Fatalf("the branch diff is not shown: %+v", p.diff.v.Shown())
	}
	pressSettle(a, "[")
	if p.sub != subDiff {
		t.Fatal("[ left the Diff tab")
	}
	if d := p.diff.v.Shown(); d == nil || d.Head != fakeCommit(2) {
		t.Errorf("[ did not load the second commit: %+v", d)
	}
	pressSettle(a, "w")
	if d := p.diff.v.Shown(); d == nil || len(d.Files) != 1 || d.Files[0].Path != "cart/cart_test.go" {
		t.Errorf("w did not show the newest snapshot's work: %+v", d)
	}
}

func fakeCommit(n int) string {
	return map[int]string{1: "3e1f0a7c9b2d4e6f8a0b1c2d3e4f5a6b7c8d9e0f", 2: "8c4d2b6e0f1a3c5e7a9b0c1d2e3f4a5b6c7d8e9f"}[n]
}

func TestATimelineItemIsItsDiffQuery(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		it   fleetapi.TimelineItem
		want fleetapi.DiffQuery
	}{
		{fleetapi.TimelineItem{Kind: fleetapi.TimelineBase, Ref: "abc"}, fleetapi.DiffQuery{Task: "t1"}},
		{fleetapi.TimelineItem{Kind: fleetapi.TimelineCommit, Ref: "abc"}, fleetapi.DiffQuery{Task: "t1", Commit: "abc"}},
		{fleetapi.TimelineItem{Kind: fleetapi.TimelineSnapshot, Ref: "refs/fleet/snap/t1/7"}, fleetapi.DiffQuery{Task: "t1", Snapshot: 7}},
	} {
		if got := diffAt("t1", c.it); got != c.want {
			t.Errorf("%+v: %+v, want %+v", c.it, got, c.want)
		}
	}
}

func TestThePlansBriefShowsBeforeATaskIsGivenOut(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleAdmin, 120, 40)
	openTask(t, a, "m2-search")
	shows(t, a, "Search products by name and tag")
	pressSettle(a, "esc")
	openTask(t, a, "m2-cart")
	shows(t, a, "brief      docs/tasks/m2-cart.md")
}
