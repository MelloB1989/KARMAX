package tui

import (
	"cmp"
	"context"
	"fmt"
	"image/color"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The project view: a second set of tabs (P switches) on one project's
// plan, threads, compute and approvals, polled every projectEvery while shown.
// docs/superpowers/specs/2026-12-21-fleet-projects-design.md, "Project view".

const projectEvery = 5 * time.Second

// RunProject starts the TUI in the project view of project ("" picks one).
func RunProject(ctx context.Context, opts Options, project string) error {
	return run(ctx, opts, func(a *App) { a.openProject(project) })
}

// projState is what every project tab draws from: one project, as fleetd last told it.
type projState struct {
	id       string // "" until one is picked
	list     []fleetapi.ProjectSummary
	listErr  error
	listed   bool
	pick     int
	detail   *fleetapi.ProjectDetail
	err      error
	board    *fleetapi.JobBoard
	jobsErr  error
	threads  []fleetapi.ThreadMessage
	after    int64 // the newest thread message held
	approved []fleetapi.Approval
	apprErr  error
	specs    []fleetapi.ViewSpec
	at       time.Time // the last answer
	gen      int       // the poll chain; a new one drops the old
	shown    bool      // project mode is on: the poll goes on
	tabs     []Tab
	fixed    int // the built-in tabs; views come after
	inflight map[string]bool
	termSize [2]int // the terminal's, for the artifact viewer
	now      func() time.Time
	threaded bool // the threads answered once: a message after that is new
	openRow  int  // the selected row on the screen's body, where its detail opens
}

// Messages of the project view.
type (
	projListMsg struct {
		list []fleetapi.ProjectSummary
		err  error
	}
	projDetailMsg struct {
		id  string
		d   *fleetapi.ProjectDetail
		err error
	}
	projJobsMsg struct {
		id  string
		b   *fleetapi.JobBoard
		err error
	}
	projThreadsMsg struct {
		id    string
		after int64
		msgs  []fleetapi.ThreadMessage
		err   error
	}
	projApprovalsMsg struct {
		id  string
		a   []fleetapi.Approval
		err error
	}
	projViewsMsg struct {
		id    string
		specs []fleetapi.ViewSpec
		err   error
	}
	projTickMsg struct{ gen int }
)

// threadWindow is how many of the newest thread messages each poll asks
// for again, for their delivered and read marks.
const threadWindow = 50

func newProjState() *projState {
	ps := &projState{inflight: map[string]bool{}, now: time.Now}
	b := func() projBase { return projBase{ps: ps} }
	ps.tabs = []Tab{&projOverview{projBase: b()}, &projBoard{projBase: b()}, &projThreads{projBase: b()}, &projCompute{projBase: b()}, &projApprovals{projBase: b()}, &archiveTab{projBase: b()}}
	ps.fixed = len(ps.tabs)
	return ps
}

// start is project mode coming on: the list, the project and a new poll
// chain; a fetch the last time left on its way no longer holds the next.
func (ps *projState) start(c *Ctx) tea.Cmd {
	ps.shown = true
	ps.gen++
	ps.inflight = map[string]bool{}
	cmds := []tea.Cmd{ps.fetchList(c), ps.tick()}
	if ps.id != "" {
		cmds = append(cmds, ps.refresh(c, ps.specs == nil))
	}
	for _, t := range ps.tabs[ps.fixed:] {
		if v, ok := t.(*projView); ok {
			cmds = append(cmds, v.init()) // its refresh chain stopped with the view
		}
	}
	return tea.Batch(cmds...)
}

func (ps *projState) stop() { ps.shown = false; ps.gen++ }

func (ps *projState) tick() tea.Cmd {
	gen := ps.gen
	return tea.Tick(projectEvery, func(time.Time) tea.Msg { return projTickMsg{gen: gen} })
}

// choose makes id the project shown.
func (ps *projState) choose(id string, c *Ctx) tea.Cmd {
	if id == ps.id && ps.detail != nil {
		return nil
	}
	ps.id, ps.detail, ps.err, ps.board, ps.threads, ps.after, ps.approved, ps.specs = id, nil, nil, nil, nil, 0, nil, nil
	ps.jobsErr, ps.apprErr, ps.threaded = nil, nil, false
	c.Motion.Reset()
	ps.tabs = ps.tabs[:ps.fixed]
	ps.inflight = map[string]bool{"list": ps.inflight["list"]}
	for _, t := range ps.tabs {
		if b, ok := t.(interface{ base() *projBase }); ok {
			b.base().pane = nil
		}
	}
	return ps.refresh(c, true)
}

// repick is p: back to the project list.
func (ps *projState) repick(c *Ctx) tea.Cmd {
	if len(ps.list) < 2 && ps.listed && ps.listErr == nil && !ps.hasClosed() {
		return toastCmd("this fleet has one project", false)
	}
	ps.choose("", c)
	return ps.fetchList(c)
}

// once runs fetch unless one of its kind is on its way.
func (ps *projState) once(kind string, fetch func(ctx context.Context) tea.Msg) tea.Cmd {
	if ps.inflight[kind] {
		return nil
	}
	ps.inflight[kind] = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		return fetch(ctx)
	}
}

func (ps *projState) fetchList(c *Ctx) tea.Cmd {
	cl := c.Client
	return ps.once("list", func(ctx context.Context) tea.Msg {
		l, err := cl.Projects(ctx)
		return projListMsg{list: l, err: err}
	})
}

// refresh asks for the project, its jobs, the newest thread messages (the
// last threadWindow again, for their marks) and its approvals; views too when all.
func (ps *projState) refresh(c *Ctx, all bool) tea.Cmd {
	id, cl, after := ps.id, c.Client, int64(0)
	if n := len(ps.threads); n > threadWindow {
		after = ps.threads[n-threadWindow-1].ID
	}
	if id == "" {
		return nil
	}
	cmds := []tea.Cmd{
		ps.once("detail", func(ctx context.Context) tea.Msg {
			d, err := cl.Project(ctx, id)
			return projDetailMsg{id: id, d: d, err: err}
		}),
		ps.once("jobs", func(ctx context.Context) tea.Msg {
			b, err := cl.Jobs(ctx, fleetapi.JobQuery{Project: id})
			return projJobsMsg{id: id, b: b, err: err}
		}),
		ps.once("threads", func(ctx context.Context) tea.Msg {
			m, err := cl.Threads(ctx, fleetapi.ThreadQuery{Project: id, After: after})
			return projThreadsMsg{id: id, after: after, msgs: m, err: err}
		}),
		ps.once("approvals", func(ctx context.Context) tea.Msg {
			a, err := cl.ProjectApprovals(ctx, id)
			return projApprovalsMsg{id: id, a: a, err: err}
		}),
	}
	if all {
		cmds = append(cmds, ps.once("views", func(ctx context.Context) tea.Msg {
			s, err := cl.Views(ctx, id)
			return projViewsMsg{id: id, specs: s, err: err}
		}))
	}
	return tea.Batch(cmds...)
}

// update takes the project view's shared messages, whichever tab is shown.
func (ps *projState) update(msg tea.Msg, c *Ctx) tea.Cmd {
	switch m := msg.(type) {
	case projTickMsg:
		if m.gen != ps.gen || !ps.shown {
			return nil
		}
		cmds := []tea.Cmd{ps.tick(), ps.refresh(c, false)}
		if ps.id == "" {
			cmds = append(cmds, ps.fetchList(c))
		}
		return tea.Batch(cmds...)
	case projListMsg:
		ps.inflight["list"] = false
		scrub(m.list)
		ps.list, ps.listErr, ps.listed = m.list, m.err, true
		if ps.id == "" && len(m.list) == 1 {
			return ps.choose(m.list[0].ID, c)
		}
	case projDetailMsg:
		if m.id != ps.id {
			return nil
		}
		ps.inflight["detail"] = false
		ps.err, ps.at = m.err, c.Now
		if m.err == nil {
			scrub(m.d)
			ps.noteDetail(m.d, c)
			ps.detail = m.d
		}
	case projJobsMsg:
		if m.id != ps.id {
			return nil
		}
		ps.inflight["jobs"] = false
		ps.jobsErr = m.err
		if m.err == nil {
			scrub(m.b)
			ps.board = m.b
		}
	case projThreadsMsg:
		if m.id != ps.id {
			return nil
		}
		ps.inflight["threads"] = false
		if m.err != nil {
			return nil
		}
		scrub(m.msgs)
		for _, x := range m.msgs {
			if ps.threaded && x.ID > ps.after {
				c.Motion.Start(fmt.Sprintf("msg/%d", x.ID), arriveFor)
			}
		}
		ps.threaded = true
		ps.mergeThreads(m.msgs)
	case projApprovalsMsg:
		if m.id != ps.id {
			return nil
		}
		ps.inflight["approvals"] = false
		ps.apprErr = m.err
		if m.err == nil {
			scrub(m.a)
			ps.approved = m.a
		}
	case projViewsMsg:
		if m.id != ps.id {
			return nil
		}
		ps.inflight["views"] = false
		if m.err != nil {
			return nil
		}
		scrub(m.specs)
		ps.specs = m.specs
		ps.tabs = ps.tabs[:ps.fixed]
		var cmds []tea.Cmd
		for _, s := range m.specs {
			vt := newProjView(ps, s, c)
			ps.tabs = append(ps.tabs, vt)
			cmds = append(cmds, vt.init())
		}
		return tea.Batch(cmds...)
	}
	return nil
}

// mergeThreads takes a poll's messages: newer ones are added in order, ones
// held already replaced, for their marks.
func (ps *projState) mergeThreads(msgs []fleetapi.ThreadMessage) {
	for _, x := range msgs {
		if x.ID > ps.after {
			ps.threads = append(ps.threads, x)
			ps.after = x.ID
			continue
		}
		if i, ok := slices.BinarySearchFunc(ps.threads, x.ID, func(m fleetapi.ThreadMessage, id int64) int { return cmp.Compare(m.ID, id) }); ok {
			ps.threads[i] = x
		}
	}
}

// summary is the project's summary: the detail's, else the list's.
func (ps *projState) summary() (fleetapi.ProjectSummary, bool) {
	if ps.detail != nil {
		return ps.detail.Summary, true
	}
	for _, p := range ps.list {
		if p.ID == ps.id {
			return p, true
		}
	}
	return fleetapi.ProjectSummary{}, false
}

// planTask is the plan task id or fleet task id.
func (ps *projState) planTask(id string) (fleetapi.PlanTask, bool) {
	if ps.detail == nil {
		return fleetapi.PlanTask{}, false
	}
	for _, t := range ps.detail.Tasks {
		if t.ID == id || t.Task != "" && t.Task == id {
			return t, true
		}
	}
	return fleetapi.PlanTask{}, false
}

// waiting is the body shown before the project's data comes: the picker,
// a wait, or why it failed; "" once there is a project to draw.
func (ps *projState) waiting(c *Ctx, w, h int) string {
	t := c.Theme
	switch {
	case ps.id == "" && !ps.listed && c.Motion.On():
		return skeleton(c, "asking fleetd for its projects…", w, h)
	case ps.id == "" && !ps.listed:
		return centerNote(t, "asking fleetd for its projects…", w, h)
	case ps.id == "" && ps.listErr != nil:
		return centerNote(t, "projects: "+oneLine(ps.listErr.Error()), w, h)
	case ps.id == "" && len(ps.list) == 0:
		return centerNote(t, "no projects on this fleet: a plan.yaml makes one", w, h)
	case ps.id == "":
		return ps.pickerView(c, w, h)
	case ps.detail == nil && ps.err != nil:
		return centerNote(t, ps.id+": "+oneLine(ps.err.Error()), w, h)
	case ps.detail == nil && c.Motion.On():
		return skeleton(c, "loading "+ps.id+"…", w, h)
	case ps.detail == nil:
		return centerNote(t, "loading "+ps.id+"…", w, h)
	}
	return ""
}

// pickerView is the project list, one picked with ⏎.
func (ps *projState) pickerView(c *Ctx, w, h int) string {
	t := c.Theme
	lines := []string{t.Title.Render("Pick a project"), ""}
	ps.pick = max(0, min(ps.pick, len(ps.list)-1))
	wide := 16 // the longest id whole: two projects may differ in their last letters only
	for _, p := range ps.list {
		wide = max(wide, lipgloss.Width(p.ID))
	}
	for i, p := range ps.list {
		done, total := 0, 0
		for _, m := range p.Milestones {
			done, total = done+m.Done, total+m.Total
		}
		mark, name := "  ", lipgloss.NewStyle().Foreground(t.Text).Render(p.ID)
		if i == ps.pick {
			mark, name = t.Selected.Render("▸ "), t.Selected.Render(p.ID)
		}
		bar := ""
		if w >= 44+wide {
			bar = slidingBar(c, "project/"+p.ID, progressColor(t, p.State, p.Counts), pct(done, total), 12) + " "
		}
		info := fmt.Sprintf("%d/%d merged · %d agents · lead %s", done, total, len(p.Agents), cmpStr(p.LeadState, "—"))
		if p.Blocked > 0 {
			info += fmt.Sprintf(" · %d blocked", p.Blocked)
		}
		if n := closeNote(p, c.Now); n != "" {
			info += " · " + n
		}
		lines = append(lines, mark+Fit(name, wide)+" "+bar+t.Muted.Render(info))
	}
	glide(c, "picker", lines[2:], ps.pick, "  ", "▸ ")
	return fillBody(lines, w, h)
}

// pickerKey moves the picker; ⏎ picks.
func (ps *projState) pickerKey(k string, c *Ctx) tea.Cmd {
	switch k {
	case "up", "k":
		ps.pick = max(0, ps.pick-1)
	case "down", "j":
		ps.pick = min(len(ps.list)-1, ps.pick+1)
	case "enter":
		if ps.pick >= 0 && ps.pick < len(ps.list) {
			return ps.choose(ps.list[ps.pick].ID, c)
		}
	}
	return nil
}

// picking: the picker is up, so it takes the keys.
func (ps *projState) picking() bool { return ps.id == "" && len(ps.list) > 0 }

var pickerHelp = []key.Binding{keyIs("↑↓", "select"), keyIs("⏎", "open the project")}

// Plan task states in board order, with their icons.
var planStates = []string{"planned", "ready", "working", "blocked", "parked", "review", "queued", "merged", "cancelled"}

func stateIcon(s string) string {
	switch s {
	case "planned":
		return "○"
	case "ready":
		return "◌"
	case "working":
		return "●"
	case "blocked":
		return "⊘"
	case "parked":
		return "‖"
	case "review":
		return "◐"
	case "queued":
		return "⇡"
	case "merged":
		return "✓"
	case "cancelled":
		return "✕"
	}
	return "·"
}

func stateColor(t *Theme, s string) color.Color {
	switch s {
	case "working", "running", "starting", "pending", "waiting":
		return t.Amber
	case "blocked", "failed", "cancelled", "denied":
		return t.Alert
	case "parked":
		return t.Violet
	case "review", "queued", "ready":
		return t.Cyan
	case "merged", "done", "passed", "approved":
		return t.Green
	}
	return t.Dim
}

// stateMark is a state's icon in its color.
func stateMark(t *Theme, s string) string { return paint(stateColor(t, s), stateIcon(s)) }

// diffStat is "+388 −21 9f", or "".
func diffStat(t *Theme, x fleetapi.PlanTask) string {
	if x.Files == 0 && x.Added == 0 && x.Deleted == 0 {
		return ""
	}
	return paint(t.Green, fmt.Sprintf("+%d", x.Added)) + " " + paint(t.Alert, fmt.Sprintf("−%d", x.Deleted)) + t.Muted.Render(fmt.Sprintf(" %df", x.Files))
}

// progressColor is the color of a milestone's or project's progress, from its
// state and its plan tasks by state; how full the bar is never picks it.
func progressColor(t *Theme, state string, tasks map[string]int) color.Color {
	open := 0
	for s, n := range tasks {
		if s != "merged" && s != "cancelled" {
			open += n
		}
	}
	switch {
	case state == "cancelled" || tasks["blocked"] > 0 || tasks["failed"] > 0:
		return t.Alert
	case open == 0 && (tasks["merged"] > 0 || state == "done"):
		return t.Green
	case open == 0 && tasks["cancelled"] > 0:
		return t.Alert
	case tasks["parked"] > 0:
		return t.Amber
	case tasks["merged"]+tasks["working"]+tasks["review"]+tasks["queued"] == 0:
		return t.Dim
	}
	return t.Cyan
}

func pct(n, of int) float64 {
	if of <= 0 {
		return 0
	}
	return float64(n) * 100 / float64(of)
}

func cmpStr(s, or string) string {
	if s == "" {
		return or
	}
	return s
}

// section is a title rule across w cells.
func section(t *Theme, title string, w int) string {
	head := t.Title.Render(title) + " "
	return head + t.Border.Render(strings.Repeat("─", max(0, w-lipgloss.Width(head))))
}

// projHeader is the line over every project tab: the project, its plan and lead.
func (ps *projState) header(c *Ctx, w int) string {
	t := c.Theme
	s, _ := ps.summary()
	left := t.Strong.Render(s.ID) + t.Muted.Render(" · "+s.Repo+"@"+s.Base)
	if s.PlanCommit != "" {
		left += t.Muted.Render(" · plan " + s.PlanCommit)
	}
	right := t.Muted.Render("updated " + Since(c.Now, ps.at) + " ago")
	if n := closeNote(s, c.Now); n != "" {
		right = t.Muted.Render(n+" · ") + right
	}
	if s.State == fleetapi.ProjectClosed {
		left += t.Muted.Render(" · read-only")
	}
	if ps.err != nil {
		right = t.Danger.Render("▲ ") + t.Muted.Render(oneLine(ps.err.Error()))
	}
	if ps.err == nil && lipgloss.Width(s.ID)+1+lipgloss.Width(right) > w {
		right = "" // a long id whole comes before how old it is
	}
	return spread(left, right, w)
}

// tasksOf is the plan's tasks in milestone order.
func (ps *projState) tasksOf(milestone string) []fleetapi.PlanTask {
	if ps.detail == nil {
		return nil
	}
	var out []fleetapi.PlanTask
	for _, x := range ps.detail.Tasks {
		if x.Milestone == milestone {
			out = append(out, x)
		}
	}
	return out
}

// milestones is the plan's milestones by order.
func (ps *projState) milestones() []fleetapi.Milestone {
	if ps.detail == nil {
		return nil
	}
	ms := slices.Clone(ps.detail.Milestones)
	slices.SortStableFunc(ms, func(a, b fleetapi.Milestone) int { return a.Ord - b.Ord })
	return ms
}
