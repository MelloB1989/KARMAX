package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// rigged is the Fake with some answers changed, and its calls counted.
type rigged struct {
	*fleetapi.Fake
	mu        sync.Mutex
	calls     map[string]int
	detail    func(d *fleetapi.ProjectDetail) // edits the shop's detail
	threads   func(m []fleetapi.ThreadMessage) []fleetapi.ThreadMessage
	approvals []fleetapi.Approval
	decideErr error
	log       func(id string, after int64) (string, int64, error)
	arts      []fleetapi.Artifact
	views     []fleetapi.ViewSpec
	viewRun   func(r fleetapi.ViewRun) (*fleetapi.ViewRunResult, error)
	viewFile  func(path string) (*fleetapi.ViewFile, error)
	jobsErr   error
	artsErr   error
}

func newRigged(role fleetapi.Role) *rigged {
	// No custom views unless a test asks: each would leave its refresh timer running.
	return &rigged{Fake: fleetapi.NewFake(role, clock), calls: map[string]int{}, views: []fleetapi.ViewSpec{}}
}

func (r *rigged) count(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[name]
}

func (r *rigged) called(name string) {
	r.mu.Lock()
	r.calls[name]++
	r.mu.Unlock()
}

func (r *rigged) Project(ctx context.Context, id string) (*fleetapi.ProjectDetail, error) {
	r.called("project")
	d, err := r.Fake.Project(ctx, id)
	if err == nil && r.detail != nil {
		r.detail(d)
	}
	return d, err
}

func (r *rigged) Threads(ctx context.Context, q fleetapi.ThreadQuery) ([]fleetapi.ThreadMessage, error) {
	r.called("threads")
	m, err := r.Fake.Threads(ctx, q)
	if err == nil && r.threads != nil {
		m = r.threads(m)
	}
	return m, err
}

func (r *rigged) Task(ctx context.Context, id string) (*fleetapi.TaskDetail, error) {
	r.called("task")
	return r.Fake.Task(ctx, id)
}

func (r *rigged) ProjectApprovals(ctx context.Context, project string) ([]fleetapi.Approval, error) {
	if r.approvals != nil {
		return slices.Clone(r.approvals), nil
	}
	return r.Fake.ProjectApprovals(ctx, project)
}

func (r *rigged) Decide(ctx context.Context, id int64, approve bool, reason string) error {
	if r.decideErr != nil {
		return r.decideErr
	}
	return r.Fake.Decide(ctx, id, approve, reason)
}

func (r *rigged) JobLog(ctx context.Context, id string, after int64) (string, int64, error) {
	r.called("log")
	if r.log != nil {
		return r.log(id, after)
	}
	return r.Fake.JobLog(ctx, id, after)
}

func (r *rigged) Artifacts(ctx context.Context, project, task string) ([]fleetapi.Artifact, error) {
	if r.artsErr != nil {
		return nil, r.artsErr
	}
	if r.arts != nil {
		return slices.Clone(r.arts), nil
	}
	return r.Fake.Artifacts(ctx, project, task)
}

func (r *rigged) Views(ctx context.Context, project string) ([]fleetapi.ViewSpec, error) {
	if r.views != nil {
		return slices.Clone(r.views), nil
	}
	return r.Fake.Views(ctx, project)
}

func (r *rigged) ViewData(ctx context.Context, project, name string) ([]fleetapi.ViewData, error) {
	r.called("viewdata")
	return r.Fake.ViewData(ctx, project, name)
}

func (r *rigged) ViewRun(ctx context.Context, in fleetapi.ViewRun) (*fleetapi.ViewRunResult, error) {
	r.called("viewrun")
	if r.viewRun != nil {
		return r.viewRun(in)
	}
	return r.Fake.ViewRun(ctx, in)
}

func (r *rigged) ViewFile(ctx context.Context, project, path string) (*fleetapi.ViewFile, error) {
	r.called("viewfile")
	if r.viewFile != nil {
		return r.viewFile(path)
	}
	return r.Fake.ViewFile(ctx, project, path)
}

func (r *rigged) Jobs(ctx context.Context, q fleetapi.JobQuery) (*fleetapi.JobBoard, error) {
	if r.jobsErr != nil {
		return nil, r.jobsErr
	}
	return r.Fake.Jobs(ctx, q)
}

// riggedApp is the app in the project view of shop, on r.
func riggedApp(t *testing.T, r *rigged, w, h int) *App {
	t.Helper()
	a := newApp(context.Background(), Options{Client: r, Version: "v0.3.0", NoAnim: true, Now: clock})
	a.Init()
	a.Update(tea.WindowSizeMsg{Width: w, Height: h})
	s, err := r.Watch(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	a.Update(SnapshotMsg{Snap: s})
	a.openProject("shop")
	settle(a, a.proj.start(&a.c))
	if a.proj.detail == nil {
		t.Fatal("the shop project did not load")
	}
	return a
}

// runFor runs cmd and the batches it brings, and returns what they answer
// within wait.
func runFor(cmd tea.Cmd, wait time.Duration) []tea.Msg {
	ch := make(chan tea.Msg, 64)
	var spawn func(c tea.Cmd)
	n := 0
	spawn = func(c tea.Cmd) {
		if c != nil {
			n++
			go func() { ch <- c() }()
		}
	}
	spawn(cmd)
	var out []tea.Msg
	deadline := time.After(wait)
	for n > 0 {
		select {
		case m := <-ch:
			n--
			if b, ok := m.(tea.BatchMsg); ok {
				for _, c := range b {
					spawn(c)
				}
			} else if m != nil {
				out = append(out, m)
			}
		case <-deadline:
			return out
		}
	}
	return out
}

func TestRapidPToggleNeverFreezesThePoll(t *testing.T) {
	t.Parallel()
	r := newRigged(fleetapi.RoleAdmin)
	a := riggedApp(t, r, 120, 40)
	// Off, on, off: the on's fetches are on their way when the view goes off again.
	var cmds []tea.Cmd
	for range 3 {
		_, c := a.Update(keyMsg("P"))
		cmds = append(cmds, c)
	}
	if a.inProj {
		t.Fatal("P P P did not end in the fleet view")
	}
	settle(a, tea.Batch(cmds...)) // the replies land in the fleet view
	for k, on := range a.proj.inflight {
		if on {
			t.Errorf("%s is still in flight after its reply came", k)
		}
	}
	n := r.count("project")
	pressSettle(a, "P")
	_, cmd := a.Update(projTickMsg{gen: a.proj.gen})
	settle(a, cmd)
	if got := r.count("project"); got < n+2 {
		t.Errorf("back in the project view, the project was asked for %d times, want 2 (start and tick)", got-n)
	}
}

func TestATickFromLeavingMidPollIsDroppedAndItsRepliesStillFreeTheNext(t *testing.T) {
	t.Parallel()
	r := newRigged(fleetapi.RoleAdmin)
	a := riggedApp(t, r, 120, 40)
	_, poll := a.Update(projTickMsg{gen: a.proj.gen}) // the poll leaves...
	pressSettle(a, "P")                               // ...and the view goes off
	settle(a, poll)
	if slices.Contains(mapValues(a.proj.inflight), true) {
		t.Errorf("a reply in the fleet view left a fetch held: %v", a.proj.inflight)
	}
}

func mapValues(m map[string]bool) []bool {
	var out []bool
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// hostile is text from an agent that tries the terminal.
const (
	conceal = "\x1b[8m"
	dcs     = "\x1bPtmux;\x1b\x1b]52;c;ZXZpbA==\x07\x1b\\"
	osc8    = "\x1b]8;;https://example.com/x\x1b\\"
	osc8end = "\x1b]8;;\x1b\\"
)

func hostileRig() *rigged {
	r := newRigged(fleetapi.RoleAdmin)
	r.detail = func(d *fleetapi.ProjectDetail) {
		d.Milestones[0].Title = osc8 + "Accounts" + osc8end + "\nsecond line"
		d.Milestones[0].Goal = "goal" + conceal + "\nmore"
		for i := range d.Tasks {
			d.Tasks[i].Title = conceal + d.Tasks[i].Title + "\ninjected line\r\n"
			d.Tasks[i].Note = dcs + "note\nmore"
			d.Tasks[i].Agent += "\x07"
		}
		d.Merges[0].Error = dcs + "merge failed\n\x1b[2Jboom"
		d.Merges[0].ReviewNote = "review" + osc8 + "\n"
	}
	r.threads = func(m []fleetapi.ThreadMessage) []fleetapi.ThreadMessage {
		for i := range m {
			m[i].Text = osc8 + "link" + osc8end + " " + conceal + "secret\n" + dcs + "line two"
			m[i].From += "\n"
			m[i].Error = "err\n" + conceal
		}
		return m
	}
	r.approvals = []fleetapi.Approval{{ID: 41, Kind: "merge\n", Ref: "merge 7" + osc8, Agent: "lead-shop", Tool: "merge",
		Reason: conceal + "the reason\n" + dcs + "second", At: testNow.Add(-time.Minute), Expires: testNow.Add(time.Hour)}}
	r.log = func(id string, after int64) (string, int64, error) {
		l := "\x1b[31mred\x1b[0m " + conceal + "hidden " + osc8 + "x" + osc8end + "\x1b[2J\x1b[10;10H\n" + dcs + "tail\n"
		if after >= int64(len(l)) {
			return "", int64(len(l)), nil
		}
		return l[after:], int64(len(l)), nil
	}
	return r
}

// clean: v carries no escape an agent sent: no OSC, DCS, concealed text or screen clear.
func noAgentEscapes(t *testing.T, where, v string) {
	t.Helper()
	for _, bad := range []string{"\x1b]", "\x1bP", conceal, "\x1b[2J", "\x1b[10;10H", "\x07", "injected line"} {
		if strings.Contains(v, bad) {
			t.Errorf("%s: the view holds %q", where, bad)
		}
	}
}

func TestAgentTextIsCleanedAtEverySize(t *testing.T) {
	t.Parallel()
	for _, sz := range [][2]int{{40, 10}, {80, 24}, {200, 60}} {
		w, h := sz[0], sz[1]
		for _, tab := range []string{"Overview", "Board", "Threads", "Compute", "Approvals"} {
			a := riggedApp(t, hostileRig(), w, h)
			goProjTab(t, a, tab)
			v := view(a)
			where := fmt.Sprintf("%s %dx%d", tab, w, h)
			checkSize(t, v, w, h)
			noAgentEscapes(t, where, v)
		}
		for i := range taskSubs {
			a := riggedApp(t, hostileRig(), w, h)
			openTask(t, a, "m2-cart")
			for range i {
				pressSettle(a, "right")
			}
			v := view(a)
			where := fmt.Sprintf("task %s %dx%d", taskSubs[i], w, h)
			checkSize(t, v, w, h)
			noAgentEscapes(t, where, v)
		}
	}
	a := riggedApp(t, hostileRig(), 120, 40)
	if got := a.proj.detail.Tasks[0].Title; strings.ContainsAny(got, "\n\r\x1b") {
		t.Errorf("a title kept a newline or escape: %q", got)
	}
	openTask(t, a, "m2-cart")
	pressSettle(a, "left") // the jobs
	if !strings.Contains(view(a), "\x1b[31mred") {
		t.Error("the log lost its colour")
	}
}

func TestCustomViewsStopPollingInTheFleetView(t *testing.T) {
	t.Parallel()
	r := newRigged(fleetapi.RoleAdmin)
	r.views = []fleetapi.ViewSpec{{Project: "shop", Name: "fast", Title: "Fast", File: "views/shop/fast.yaml",
		Spec: []byte(`{"title":"Fast","refresh":"2s","source":{"command":["./fast"],"format":"json"},"layout":"table","columns":[{"field":"day"}]}`)}}
	a := riggedApp(t, r, 120, 40)
	var v *projView
	for _, tb := range a.proj.tabs {
		if pv, ok := tb.(*projView); ok {
			v = pv
		}
	}
	if v == nil {
		t.Fatal("no custom view")
	}
	pressSettle(a, "P")
	var tick tea.Msg
	for _, m := range runFor(v.init(), 3*time.Second) {
		if isViewsTick(m) {
			tick = m
		} else {
			a.Update(m)
		}
	}
	if tick == nil {
		t.Fatal("the view's refresh tick never came")
	}
	n := r.count("viewrun")
	_, cmd := a.Update(tick)
	settle(a, cmd)
	if got := r.count("viewrun"); got != n {
		t.Errorf("a view refreshed in the fleet view: %d fetches", got-n)
	}
	pressSettle(a, "P")
	if got := r.count("viewrun"); got == n {
		t.Error("coming back did not start the view's refresh again")
	}
}

func TestApprovalsKeepTheSelectionByIDAcrossPolls(t *testing.T) {
	t.Parallel()
	r := newRigged(fleetapi.RoleAdmin)
	a41 := fleetapi.Approval{ID: 41, Kind: "merge", Ref: "merge 7", Agent: "lead-shop", Tool: "merge", Reason: "touches migrations", At: testNow, Expires: testNow.Add(time.Hour)}
	a42 := fleetapi.Approval{ID: 42, Kind: "spec", Ref: "docs/specs/checkout.md", Agent: "lead-shop", Tool: "spec", Reason: "guest checkout added", At: testNow, Expires: testNow.Add(time.Hour)}
	r.approvals = []fleetapi.Approval{a41, a42}
	a := riggedApp(t, r, 120, 40)
	goProjTab(t, a, "Approvals")
	pressSettle(a, "down")
	r.approvals = []fleetapi.Approval{{ID: 40, Kind: "karmax", Tool: "comms.send", Agent: "agent-02", Reason: "a new one", At: testNow, Expires: testNow.Add(time.Hour)}, a41, a42}
	_, cmd := a.Update(projTickMsg{gen: a.proj.gen})
	settle(a, cmd)
	pressSettle(a, "a")
	ap := a.current().(*projApprovals)
	if ap.confirm == nil {
		t.Fatal("a asked nothing")
	}
	if !strings.Contains(ap.confirm.ask, "#42") || !strings.Contains(ap.confirm.ask, "guest checkout added") {
		t.Errorf("the confirm is not #42 with its reason: %q", ap.confirm.ask)
	}
	shows(t, a, "Approve #42", "guest checkout added?")
	pressSettle(a, "y")
	if !slices.Contains(r.Calls, "decide 42 approved ") {
		t.Errorf("y did not decide #42: %v", r.Calls)
	}
}

func TestGuestsCannotDecideApprovals(t *testing.T) {
	t.Parallel()
	r := newRigged(fleetapi.RoleGuest)
	r.approvals = []fleetapi.Approval{{ID: 41, Kind: "merge", Ref: "merge 7", Tool: "merge", Reason: "r", At: testNow, Expires: testNow.Add(time.Hour)}}
	a := riggedApp(t, r, 120, 40)
	goProjTab(t, a, "Approvals")
	for _, b := range a.current().Help() {
		if h := b.Help(); h.Key == "a" || h.Key == "d" {
			t.Errorf("a guest is offered %s %s", h.Key, h.Desc)
		}
	}
	pressSettle(a, "a")
	pressSettle(a, "d")
	if ap := a.current().(*projApprovals); ap.confirm != nil || ap.input != nil {
		t.Error("a guest's a or d asked to decide")
	}
	if err := r.Fake.Decide(context.Background(), 41, true, ""); err == nil {
		t.Error("the guest demo decided an approval")
	}
}

func TestARefusedDecisionHidesTheKeys(t *testing.T) {
	t.Parallel()
	r := newRigged(fleetapi.RoleAdmin)
	r.decideErr = errors.New("403: console may: reads, prompt, rotate")
	a := riggedApp(t, r, 120, 40)
	goProjTab(t, a, "Approvals")
	pressSettle(a, "a", "y")
	for _, b := range a.current().Help() {
		if h := b.Help(); h.Key == "a" {
			t.Error("a is still offered after fleetd refused this token")
		}
	}
	pressSettle(a, "a")
	if a.current().(*projApprovals).confirm != nil {
		t.Error("a asked again after a refusal")
	}
}

func TestAJobLogIsTailedAndCapped(t *testing.T) {
	t.Parallel()
	r := newRigged(fleetapi.RoleAdmin)
	var b strings.Builder
	for i := 0; b.Len() < 3*logChunk; i++ {
		fmt.Fprintf(&b, "line %07d of a long build\n", i)
	}
	full := b.String()
	last := strings.TrimSpace(full[strings.LastIndex(strings.TrimRight(full, "\n"), "\n"):])
	r.log = func(id string, after int64) (string, int64, error) {
		end := min(int(after)+logChunk, len(full))
		return full[after:end], int64(end), nil
	}
	a := riggedApp(t, r, 120, 40)
	openTask(t, a, "m2-cart")
	pressSettle(a, "left")
	p := a.current().(*projOverview).pane
	l := p.logs["j-0193"]
	if l == nil || p.logNext["j-0193"] != int64(len(full)) {
		t.Fatalf("the log was not read to its end: at %d of %d", p.logNext["j-0193"], len(full))
	}
	if l.size > logKeep {
		t.Errorf("%d bytes held, more than %d", l.size, logKeep)
	}
	shows(t, a, last)
}

func TestTheOverviewFitsAt130AndWider(t *testing.T) {
	t.Parallel()
	for _, w := range []int{130, 131, 160} {
		a, _ := projApp(t, fleetapi.RoleAdmin, w, 40)
		v := view(a)
		checkSize(t, v, w, 40)
		if w == 130 {
			golden(t, "project_overview_130x40", v)
		}
	}
}

func TestGoldenProjectViewsAt40x10(t *testing.T) {
	t.Parallel()
	for _, tab := range []struct{ title, name string }{
		{"Overview", "overview"}, {"Board", "board"}, {"Threads", "threads"}, {"Compute", "compute"}, {"Approvals", "approvals"},
	} {
		a, _ := projApp(t, fleetapi.RoleAdmin, 40, 10)
		goProjTab(t, a, tab.title)
		v := view(a)
		checkSize(t, v, 40, 10)
		golden(t, "project_"+tab.name+"_40x10", v)
	}
	a, _ := projApp(t, fleetapi.RoleAdmin, 40, 10)
	openTask(t, a, "m2-cart")
	v := view(a)
	checkSize(t, v, 40, 10)
	golden(t, "project_task_brief_40x10", v)
}

func TestThreadsRefreshTheirMarks(t *testing.T) {
	t.Parallel()
	r := newRigged(fleetapi.RoleAdmin)
	a := riggedApp(t, r, 120, 40)
	ps := a.proj
	i := slices.IndexFunc(ps.threads, func(m fleetapi.ThreadMessage) bool { return m.ID == 503 })
	if i < 0 || !ps.threads[i].Read.IsZero() {
		t.Fatal("#503 should start unread")
	}
	r.threads = func(m []fleetapi.ThreadMessage) []fleetapi.ThreadMessage {
		for j := range m {
			if m[j].ID == 503 {
				m[j].Read = testNow
			}
		}
		return m
	}
	_, cmd := a.Update(projTickMsg{gen: ps.gen})
	settle(a, cmd)
	if len(ps.threads) != 6 {
		t.Errorf("%d messages after the poll, want 6", len(ps.threads))
	}
	if ps.threads[i].Read.IsZero() {
		t.Error("the poll did not bring #503's read mark")
	}
}

func TestThePollAsksAgainForTheNewestWindowOnly(t *testing.T) {
	t.Parallel()
	ps := newProjState()
	for i := range threadWindow + 10 {
		ps.threads = append(ps.threads, fleetapi.ThreadMessage{ID: int64(100 + i)})
	}
	ps.after = ps.threads[len(ps.threads)-1].ID
	ps.mergeThreads([]fleetapi.ThreadMessage{{ID: 150, Read: testNow}, {ID: 500}})
	if len(ps.threads) != threadWindow+11 || ps.after != 500 || ps.threads[50].Read.IsZero() {
		t.Errorf("the merge kept %d messages, after %d", len(ps.threads), ps.after)
	}
}

func TestPGoesBackToTheProjectList(t *testing.T) {
	t.Parallel()
	a, _ := projApp(t, fleetapi.RoleAdmin, 120, 40)
	openTask(t, a, "m2-cart")
	pressSettle(a, "p")
	if a.proj.id != "" {
		t.Fatalf("p kept %q", a.proj.id)
	}
	shows(t, a, "Pick a project", "docs-site")
	if a.current().(*projOverview).pane != nil {
		t.Error("the task detail stayed open over the picker")
	}
	pressSettle(a, "enter")
	if a.proj.id != "shop" || a.proj.detail == nil {
		t.Errorf("enter on the list opened %q", a.proj.id)
	}
}

func TestATaskDetailsFetchesSurviveATabSwitch(t *testing.T) {
	t.Parallel()
	r := newRigged(fleetapi.RoleAdmin)
	a := riggedApp(t, r, 120, 40)
	goProjTab(t, a, "Overview")
	o := a.current().(*projOverview)
	_, ts := o.rows()
	n := 0
	for _, x := range ts {
		if x != nil && x.ID == "m2-cart" {
			break
		}
		if x != nil {
			n++
		}
	}
	o.sel = n
	_, open := a.Update(keyMsg("enter"))
	_, sw := a.Update(keyMsg("2"))
	settle(a, tea.Batch(open, sw)) // the answers land while the Board is shown
	pressSettle(a, "1")
	p := o.pane
	if p == nil || p.brief == nil && p.briefErr == nil || p.arts == nil || p.jobs == nil {
		t.Fatalf("the detail lost its answers to the tab switch: %+v", p)
	}
}

func TestATaskDetailRefetchesWhenItsAgentChanges(t *testing.T) {
	t.Parallel()
	r := newRigged(fleetapi.RoleAdmin)
	a := riggedApp(t, r, 120, 40)
	openTask(t, a, "m2-cart")
	n := r.count("task")
	r.detail = func(d *fleetapi.ProjectDetail) {
		for i := range d.Tasks {
			if d.Tasks[i].ID == "m2-cart" {
				d.Tasks[i].Agent, d.Tasks[i].Branch = "agent-09", "fleet/agent-09/m2-cart"
			}
		}
	}
	for range 2 { // the first tick brings the new detail, the second sees it
		_, cmd := a.Update(projTickMsg{gen: a.proj.gen})
		settle(a, cmd)
	}
	p := a.current().(*projOverview).pane
	if p.pt.Agent != "agent-09" || r.count("task") == n {
		t.Errorf("a new agent did not refetch the detail: agent %s, %d asks", p.pt.Agent, r.count("task")-n)
	}
}

func TestArtifactPaths(t *testing.T) {
	t.Parallel()
	ok := fleetapi.Artifact{Task: "t1", Project: "shop", Job: "j-1", Name: "out/report.html", Path: "/state/artifacts/shop/t1/j-1/out/report.html"}
	for _, c := range []struct {
		name string
		edit func(a *fleetapi.Artifact)
		want bool
	}{
		{"in its dir", func(a *fleetapi.Artifact) {}, true},
		{"no job dir", func(a *fleetapi.Artifact) { a.Path = "/state/artifacts/shop/t1/out/report.html" }, true},
		{"elsewhere", func(a *fleetapi.Artifact) { a.Path = "/etc/passwd"; a.Name = "passwd" }, false},
		{"climbs out", func(a *fleetapi.Artifact) { a.Path = "/state/artifacts/shop/t1/../../../etc/passwd" }, false},
		{"another name", func(a *fleetapi.Artifact) { a.Name = "innocent.txt" }, false},
		{"another task", func(a *fleetapi.Artifact) { a.Path = "/state/artifacts/shop/t2/j-1/out/report.html" }, false},
		{"relative", func(a *fleetapi.Artifact) { a.Path = "shop/t1/j-1/out/report.html" }, false},
		{"name climbs", func(a *fleetapi.Artifact) { a.Name = "../t2/x"; a.Path = "/state/artifacts/shop/t1/../t2/x" }, false},
	} {
		a := ok
		c.edit(&a)
		if got := artifactPathOK(a, a.Project, a.Task); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestAnArtifactOutsideItsDirStaysClosed(t *testing.T) {
	t.Parallel()
	r := newRigged(fleetapi.RoleAdmin)
	r.arts = []fleetapi.Artifact{{ID: 9, Task: "20261221-m2-cart-7a8b", Project: "shop", Name: "test-output.txt", Kind: "log", Path: "/etc/passwd", At: testNow}}
	a := riggedApp(t, r, 120, 40)
	openTask(t, a, "m2-cart")
	pressSettle(a, "left", "left", "enter")
	if a.fullscreen() {
		t.Error("an artifact outside its task's dir opened")
	}
}

func TestOddProjectsDrawAtEverySize(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("very-long-name-", 12)
	for _, c := range []struct {
		name string
		edit func(d *fleetapi.ProjectDetail)
	}{
		{"empty", func(d *fleetapi.ProjectDetail) {
			d.Tasks, d.Links, d.Merges, d.Loops = nil, nil, nil, nil
			for i := range d.Summary.Milestones {
				d.Summary.Milestones[i].Done, d.Summary.Milestones[i].Total = 0, 0
			}
		}},
		{"no milestones", func(d *fleetapi.ProjectDetail) { d.Milestones, d.Summary.Milestones = nil, nil }},
		{"long names", func(d *fleetapi.ProjectDetail) {
			d.Summary.Repo, d.Summary.Base, d.Summary.Lead = long, long, long
			d.Milestones[0].Title = long
			for i := range d.Tasks {
				d.Tasks[i].ID, d.Tasks[i].Title, d.Tasks[i].Agent = long+d.Tasks[i].ID, long, long
				d.Tasks[i].WaitsOn = []string{long, long}
				d.Tasks[i].Note = long
			}
		}},
	} {
		for _, sz := range [][2]int{{40, 10}, {80, 24}, {130, 40}, {200, 60}} {
			r := newRigged(fleetapi.RoleAdmin)
			r.detail = c.edit
			a := riggedApp(t, r, sz[0], sz[1])
			for _, tab := range []string{"Overview", "Board", "Threads", "Compute", "Approvals"} {
				goProjTab(t, a, tab)
				v := view(a)
				if strings.Contains(ansi.Strip(v), "panic") {
					t.Errorf("%s %s %v: %s", c.name, tab, sz, ansi.Strip(v))
				}
				checkSize(t, v, sz[0], sz[1])
			}
			pressSettle(a, "1", "enter")
			checkSize(t, view(a), sz[0], sz[1])
		}
	}
}
