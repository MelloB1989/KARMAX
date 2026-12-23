package tui

import (
	"context"
	"fmt"
	"image/color"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The task detail: one plan task's brief, thread, diff, artifacts and jobs,
// opened with ⏎ from the overview, the board or a view; esc closes it.

var taskSubs = []string{"Brief", "Thread", "Diff", "Artifacts", "Jobs"}

const (
	subBrief = iota
	subThread
	subDiff
	subArtifacts
	subJobs
)

// taskDiff is the Diff sub-tab: the task's branch in a DiffView, with its
// timeline and its newest snapshot as the work tree.
type taskDiff struct {
	v    *DiffView
	pt   fleetapi.PlanTask
	src  fleetapi.DiffClient // nil: the client has no diffs
	err  error
	have bool
}

type (
	paneDiffMsg struct {
		task string
		d    *fleetapi.Diff
		err  error
	}
	paneTimelineMsg struct {
		task string
		tl   *fleetapi.Timeline
		err  error
	}
	paneWorkTreeMsg struct {
		task string
		d    *fleetapi.Diff
	}
)

func newTaskDiff(pt fleetapi.PlanTask, c *Ctx) (*taskDiff, tea.Cmd) {
	d := &taskDiff{v: NewDiffView(), pt: pt}
	src, ok := c.Client.(fleetapi.DiffClient)
	if !ok || pt.Task == "" {
		return d, nil
	}
	d.src = src
	task := pt.Task
	d.v.Load = func(it fleetapi.TimelineItem) tea.Cmd {
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
			defer cancel()
			x, err := src.Diff(ctx, diffAt(task, it))
			return DiffLoadedMsg{Ref: it.Ref, Diff: x, Err: err}
		}
	}
	head := func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		x, err := src.Diff(ctx, fleetapi.DiffQuery{Task: task})
		return paneDiffMsg{task: task, d: x, err: err}
	}
	tl := func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		t, err := src.Timeline(ctx, task)
		return paneTimelineMsg{task: task, tl: t, err: err}
	}
	return d, tea.Batch(head, tl)
}

// diffAt is the query for a timeline item: a commit by its hash, a snapshot
// by its number (refs/fleet/snap/<task>/<n>), the base as the branch's diff.
func diffAt(task string, it fleetapi.TimelineItem) fleetapi.DiffQuery {
	q := fleetapi.DiffQuery{Task: task}
	switch it.Kind {
	case fleetapi.TimelineCommit:
		q.Commit = it.Ref
	case fleetapi.TimelineSnapshot:
		q.Snapshot, _ = strconv.Atoi(path.Base(it.Ref))
	}
	return q
}

func (d *taskDiff) capturing() bool { return d.v.Capturing() }

func (d *taskDiff) update(msg tea.Msg, c *Ctx) tea.Cmd {
	switch m := msg.(type) {
	case paneDiffMsg:
		if m.task == d.pt.Task {
			d.err = m.err
			if m.err == nil {
				d.v.SetDiff(m.d)
				d.have = true
			}
		}
		return nil
	case paneTimelineMsg:
		if m.task != d.pt.Task || m.err != nil || m.tl == nil {
			return nil
		}
		d.v.SetTimeline(m.tl)
		n := len(m.tl.Items)
		if n == 0 || m.tl.Items[n-1].Kind != fleetapi.TimelineSnapshot {
			return nil
		}
		src, task, it := d.src, d.pt.Task, m.tl.Items[n-1]
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
			defer cancel()
			x, err := src.Diff(ctx, diffAt(task, it))
			if err != nil {
				return nil
			}
			return paneWorkTreeMsg{task: task, d: x}
		}
	case paneWorkTreeMsg:
		if m.task == d.pt.Task {
			d.v.SetWorkTree(m.d)
		}
		return nil
	}
	return d.v.Update(msg, c)
}

func (d *taskDiff) view(c *Ctx, w, h int) string {
	if d.src != nil && d.have {
		return d.v.View(c, w, h)
	}
	t := c.Theme
	lines := []string{t.Muted.Render("branch ") + lipgloss.NewStyle().Foreground(t.Text).Render(cmpStr(d.pt.Branch, "—"))}
	if s := diffStat(t, d.pt); s != "" {
		lines = append(lines, t.Muted.Render("latest snapshot ")+s)
	}
	switch {
	case d.pt.Task == "":
		lines = append(lines, "", t.Muted.Render("No fleet task yet, so no diff."))
	case d.src == nil:
		lines = append(lines, "", t.Muted.Render("This client has no diffs."))
	case d.err != nil:
		lines = append(lines, "", t.Muted.Render(fetchNote("diff", d.err)))
	default:
		lines = append(lines, "", t.Muted.Render("loading…"))
	}
	return fillBody(lines, w, h)
}

type taskPane struct {
	ps  *projState
	pt  fleetapi.PlanTask
	sub int
	top int // the scroll of Brief and Thread

	brief    *fleetapi.TaskDetail
	briefErr error
	peers    []fleetapi.ThreadMessage
	peersIn  bool // they answered once: a message after that is new
	peerErr  error
	arts     []fleetapi.Artifact
	artErr   error
	artSel   int
	jobs     []fleetapi.Job
	jobErr   error
	jobSel   int
	logs     map[string]*jobLog
	logNext  map[string]int64
	logAsked map[string]bool
	diff     *taskDiff
	files    *filesTab // the artifact open in the Files viewer
	w, h     int       // the terminal's, for the viewer
}

// Messages of the task detail; task is the fleet task (or plan task) they are for.
type (
	paneBriefMsg struct {
		task string
		d    *fleetapi.TaskDetail
		err  error
	}
	panePeersMsg struct {
		task string
		msgs []fleetapi.ThreadMessage
		err  error
	}
	paneArtsMsg struct {
		task string
		arts []fleetapi.Artifact
		err  error
	}
	paneJobsMsg struct {
		task string
		jobs []fleetapi.Job
		err  error
	}
	paneLogMsg struct {
		job   string
		after int64
		text  string
		next  int64
		err   error
	}
)

// isPaneMsg: msg is an answer to a task detail's fetch.
func isPaneMsg(msg tea.Msg) bool {
	switch msg.(type) {
	case paneBriefMsg, panePeersMsg, paneArtsMsg, paneJobsMsg, paneLogMsg, paneDiffMsg, paneTimelineMsg, paneWorkTreeMsg, DiffLoadedMsg:
		return true
	}
	return false
}

func newTaskPane(ps *projState, pt fleetapi.PlanTask, c *Ctx) (*taskPane, tea.Cmd) {
	p := &taskPane{ps: ps, pt: pt}
	if s := ps.termSize; s[0] > 0 {
		p.w, p.h = s[0], s[1]
	}
	return p, p.load(c)
}

// load drops what the detail holds and asks for all of it: when it opens,
// and when its task, agent or branch changes.
func (p *taskPane) load(c *Ctx) tea.Cmd {
	p.peersIn = false
	p.brief, p.briefErr, p.peers, p.peerErr, p.arts, p.artErr, p.jobs, p.jobErr = nil, nil, nil, nil, nil, nil, nil, nil
	p.logs, p.logNext, p.logAsked = map[string]*jobLog{}, map[string]int64{}, map[string]bool{}
	d, dc := newTaskDiff(p.pt, c)
	p.diff = d
	return tea.Batch(p.fetchBrief(c), p.fetchPeers(c), p.fetchArts(c), p.fetchJobs(c), dc)
}

// fleetTask is the fleet task on the plan task, "" before one is given out.
func (p *taskPane) fleetTask() string { return p.pt.Task }

func (p *taskPane) fetchBrief(c *Ctx) tea.Cmd {
	id, cl := p.fleetTask(), c.Client
	if id == "" {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		d, err := cl.Task(ctx, id)
		return paneBriefMsg{task: id, d: d, err: err}
	}
}

func (p *taskPane) fetchPeers(c *Ctx) tea.Cmd {
	id, proj, cl := p.fleetTask(), p.ps.id, c.Client
	if id == "" {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		m, err := cl.Threads(ctx, fleetapi.ThreadQuery{Project: proj, Task: id})
		return panePeersMsg{task: id, msgs: m, err: err}
	}
}

func (p *taskPane) fetchArts(c *Ctx) tea.Cmd {
	id, proj, cl := p.fleetTask(), p.ps.id, c.Client
	if id == "" {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		a, err := cl.Artifacts(ctx, proj, id)
		return paneArtsMsg{task: id, arts: a, err: err}
	}
}

func (p *taskPane) fetchJobs(c *Ctx) tea.Cmd {
	id, proj, cl := p.fleetTask(), p.ps.id, c.Client
	if id == "" {
		return nil
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		b, err := cl.Jobs(ctx, fleetapi.JobQuery{Project: proj, Task: id})
		if err != nil {
			return paneJobsMsg{task: id, err: err}
		}
		return paneJobsMsg{task: id, jobs: b.Jobs}
	}
}

// fetchLog asks for the selected job's log past what is held.
func (p *taskPane) fetchLog(c *Ctx) tea.Cmd {
	j, ok := p.job()
	if !ok || p.logAsked[j.ID] {
		return nil
	}
	p.logAsked[j.ID] = true
	id, after, cl := j.ID, p.logNext[j.ID], c.Client
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		text, next, err := cl.JobLog(ctx, id, after)
		return paneLogMsg{job: id, after: after, text: text, next: next, err: err}
	}
}

func (p *taskPane) job() (fleetapi.Job, bool) {
	if len(p.jobs) == 0 {
		return fleetapi.Job{}, false
	}
	p.jobSel = max(0, min(p.jobSel, len(p.jobs)-1))
	return p.jobs[p.jobSel], true
}

// viewing: an artifact is open in the Files viewer, full screen.
func (p *taskPane) viewing() bool { return p.files != nil && p.files.view != nil }

// capturing: the viewer or the diff's search has every key.
func (p *taskPane) capturing() bool { return p.viewing() || p.sub == subDiff && p.diff.capturing() }

func (p *taskPane) update(msg tea.Msg, c *Ctx) tea.Cmd {
	if p.viewing() {
		if _, ok := msg.(tea.KeyPressMsg); !ok {
			if _, ok := msg.(projTickMsg); !ok {
				return p.files.Update(msg, c)
			}
		}
	}
	switch m := msg.(type) {
	case tea.WindowSizeMsg:
		p.w, p.h = m.Width, m.Height
		if p.viewing() {
			return p.files.Update(m, c)
		}
	case projTickMsg:
		if pt, ok := p.ps.planTask(p.pt.ID); ok {
			moved := pt.Task != p.pt.Task || pt.Agent != p.pt.Agent || pt.Branch != p.pt.Branch
			p.pt = pt
			if moved {
				return p.load(c)
			}
		}
		p.logAsked = map[string]bool{}
		cmds := []tea.Cmd{p.fetchJobs(c), p.fetchPeers(c)}
		if p.sub == subJobs {
			cmds = append(cmds, p.fetchLog(c))
		}
		return tea.Batch(cmds...)
	case paneBriefMsg:
		if m.task == p.fleetTask() {
			scrub(m.d)
			p.brief, p.briefErr = m.d, m.err
		}
	case panePeersMsg:
		if m.task == p.fleetTask() {
			p.peerErr = m.err
			if m.err == nil {
				scrub(m.msgs)
				newest := int64(0)
				for _, x := range p.peers {
					newest = max(newest, x.ID)
				}
				for _, x := range m.msgs {
					if p.peersIn && x.ID > newest {
						c.Motion.Start(fmt.Sprintf("msg/%d", x.ID), arriveFor)
					}
				}
				p.peersIn = true
				p.peers = m.msgs
			}
		}
	case paneArtsMsg:
		if m.task == p.fleetTask() {
			scrub(m.arts)
			p.arts, p.artErr = m.arts, m.err
		}
	case paneJobsMsg:
		if m.task == p.fleetTask() {
			p.jobErr = m.err
			if m.err == nil {
				scrub(m.jobs)
				p.jobs = m.jobs
			}
			if p.sub == subJobs {
				return p.fetchLog(c)
			}
		}
	case paneLogMsg:
		p.logAsked[m.job] = false
		l := p.logs[m.job]
		if m.err != nil {
			if l == nil {
				p.logs[m.job] = &jobLog{err: fetchNote("log", m.err)}
			}
			return nil
		}
		if m.after != p.logNext[m.job] {
			return nil
		}
		if l == nil || l.err != "" {
			l = &jobLog{}
			p.logs[m.job] = l
		}
		l.add(m.text)
		p.logNext[m.job] = m.next
		if m.next-m.after >= logChunk {
			return p.fetchLog(c) // more waits: catch up to the tail
		}
	case tea.KeyPressMsg:
		return p.key(m, c)
	}
	return p.diff.update(msg, c)
}

// key handles a key; done (esc) is the host's to see with closes().
func (p *taskPane) key(m tea.KeyPressMsg, c *Ctx) tea.Cmd {
	if p.viewing() {
		cmd := p.files.Update(m, c)
		if p.files.view == nil {
			p.files = nil
		}
		return cmd
	}
	k := m.String()
	if p.sub == subDiff && p.diff.capturing() {
		return p.diff.update(m, c)
	}
	if p.sub == subDiff && (k == "[" || k == "]") {
		return p.diff.update(m, c) // the diff's timeline
	}
	switch k {
	case "[", "left", "h":
		p.sub, p.top = (p.sub+len(taskSubs)-1)%len(taskSubs), 0
		return p.subShown(c)
	case "]", "right", "l":
		p.sub, p.top = (p.sub+1)%len(taskSubs), 0
		return p.subShown(c)
	}
	switch p.sub {
	case subBrief, subThread:
		switch k {
		case "up", "k":
			p.top = max(0, p.top-1)
		case "down", "j":
			p.top++
		case "pgup":
			p.top = max(0, p.top-10)
		case "pgdown", "space":
			p.top += 10
		case "home", "g":
			p.top = 0
		}
	case subArtifacts:
		switch k {
		case "up", "k":
			p.artSel = max(0, p.artSel-1)
		case "down", "j":
			p.artSel = min(len(p.arts)-1, p.artSel+1)
		case "enter":
			if p.artSel >= 0 && p.artSel < len(p.arts) {
				return p.openArtifact(p.arts[p.artSel], c)
			}
		}
	case subJobs:
		switch k {
		case "up", "k":
			p.jobSel = max(0, p.jobSel-1)
			return p.fetchLog(c)
		case "down", "j":
			p.jobSel = min(len(p.jobs)-1, p.jobSel+1)
			return p.fetchLog(c)
		}
	case subDiff:
		return p.diff.update(m, c)
	}
	return nil
}

// subShown is a sub-tab coming into view: the job log is asked for then.
func (p *taskPane) subShown(c *Ctx) tea.Cmd {
	if p.sub == subJobs {
		return p.fetchLog(c)
	}
	return nil
}

// openArtifact opens a in the Files viewer, as the Files tab would.
func (p *taskPane) openArtifact(a fleetapi.Artifact, c *Ctx) tea.Cmd {
	if c.Snap == nil || c.Snap.Me.Role != fleetapi.RoleAdmin {
		return toastCmd("artifacts open in Files, which is for admins", true)
	}
	if !artifactPathOK(a, cmpStr(a.Project, p.ps.id), cmpStr(a.Task, p.pt.Task)) {
		return toastCmd(a.Name+": fleetd named a path outside its task's artifacts, so it stays closed", true)
	}
	ft, _ := newFiles().(*filesTab)
	ft.loaded = true // not the Files tab: its saved folders stay as they are
	dir, name := path.Split(a.Path)
	e := fleetapi.FileEntry{Name: name, Kind: fleetapi.KindFile, Size: a.Size, Mod: a.At}
	pn := ft.panes[sideHost]
	pn.path = path.Clean(dir)
	pn.dir = &fleetapi.FileDir{Path: pn.path, Entries: []fleetapi.FileEntry{e}}
	pn.rows = []fleetapi.FileEntry{e}
	if p.w > 0 {
		ft.fullW, ft.fullH, ft.w, ft.h = p.w, p.h, p.w, p.h
	}
	p.files = ft
	return ft.openView(pn, e, c)
}

// artifactPathOK: a.Path is <artifacts dir>/<project>/<task>/[<job>/]<name>,
// whole and clean, so it opens the file shown and nothing outside.
func artifactPathOK(a fleetapi.Artifact, project, task string) bool {
	name := a.Name
	if project == "" || task == "" || name == "" || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
		return false
	}
	if !path.IsAbs(a.Path) || path.Clean(a.Path) != a.Path {
		return false
	}
	seg := "/" + project + "/" + task + "/"
	i := strings.LastIndex(a.Path, seg)
	if i <= 0 {
		return false
	}
	rest := a.Path[i+len(seg):]
	return rest == name || a.Job != "" && rest == a.Job+"/"+name
}

func (p *taskPane) help() []key.Binding {
	if p.viewing() {
		return nil
	}
	b := []key.Binding{keyIs("←→", "brief · thread · diff · artifacts · jobs")}
	switch p.sub {
	case subArtifacts:
		b = append(b, keyIs("↑↓", "select"), keyIs("⏎", "open"))
	case subJobs:
		b = append(b, keyIs("↑↓", "job"))
	case subDiff:
		if p.diff.capturing() {
			return p.diff.v.Help()
		}
		b = append(b, p.diff.v.Help()...)
	default:
		b = append(b, keyIs("↑↓", "scroll"))
	}
	return append(b, keyIs("esc", "back"))
}

// paneHead is the rows over a sub-tab: the task, the sub-tabs, a rule.
const paneHead = 3

func (p *taskPane) view(c *Ctx, w, h int) string {
	if p.viewing() {
		return p.files.View(c, w, h)
	}
	t := c.Theme
	pt := p.pt
	head := liveMark(c, pt.State) + " " + t.Strong.Render(pt.ID) + " " + lipgloss.NewStyle().Foreground(t.Text).Render(pt.Title)
	right := liveWord(c, pt.State, pt.State, stateColor(t, pt.State))
	if pt.Agent != "" {
		right += t.Muted.Render(" · ") + lipgloss.NewStyle().Foreground(t.Text).Render(pt.Agent)
	}
	var tabs []string
	for i, s := range taskSubs {
		n := ""
		switch i {
		case subThread:
			if len(p.peers) > 0 {
				n = fmt.Sprint(len(p.peers))
			}
		case subArtifacts:
			if len(p.arts) > 0 {
				n = fmt.Sprint(len(p.arts))
			}
		case subJobs:
			if len(p.jobs) > 0 {
				n = fmt.Sprint(len(p.jobs))
			}
		}
		label := s
		if n != "" {
			label += " " + n
		}
		if i == p.sub {
			tabs = append(tabs, lipgloss.NewStyle().Foreground(t.Ground).Background(t.Cyan).Bold(true).Render(" "+label+" "))
		} else {
			tabs = append(tabs, t.Muted.Render(" "+label+" "))
		}
	}
	lines := []string{spread(head, right, w), strings.Join(tabs, ""), t.Border.Render(strings.Repeat("─", w))}
	bh := max(0, h-len(lines))
	var body []string
	switch p.sub {
	case subBrief:
		body = scrolledTo(c, "pane/brief/"+pt.ID, p.briefLines(c, w), &p.top, bh)
	case subThread:
		body = scrolledTo(c, "pane/thread/"+pt.ID, p.threadLines(c, w), &p.top, bh)
	case subDiff:
		body = strings.Split(p.diff.view(c, w, bh), "\n")
	case subArtifacts:
		body = p.artLines(c, w, bh)
	case subJobs:
		body = p.jobLines(c, w, bh)
	}
	return fillBody(append(lines, body...), w, h)
}

// scrolled is the window of lines at *top, which it keeps in range.
func scrolled(lines []string, top *int, h int) []string {
	*top = max(0, min(*top, len(lines)-h))
	if *top >= len(lines) {
		return nil
	}
	return lines[*top:]
}

func (p *taskPane) briefLines(c *Ctx, w int) []string {
	t := c.Theme
	pt := p.pt
	txt := lipgloss.NewStyle().Foreground(t.Text)
	kv := func(k, v string) string { return t.Muted.Render(Fit(k, 11)) + txt.Render(v) }
	var out []string
	for _, m := range p.ps.milestones() {
		if m.ID == pt.Milestone {
			out = append(out, kv("milestone", m.ID+" "+m.Title))
			if m.Goal != "" {
				out = append(out, kv("goal", m.Goal))
			}
			if m.Contract != "" {
				out = append(out, kv("contract", m.Contract))
			}
		}
	}
	if briefIsPath(pt.Brief) {
		out = append(out, kv("brief", pt.Brief))
	}
	if pt.Task != "" {
		out = append(out, kv("task", pt.Task))
	}
	if pt.Branch != "" {
		out = append(out, kv("branch", pt.Branch))
	}
	if len(pt.Skills) > 0 {
		out = append(out, kv("skills", strings.Join(pt.Skills, ", ")))
	}
	if p.ps.detail != nil {
		for _, l := range p.ps.detail.Links {
			if !l.Resolved.IsZero() {
				continue
			}
			why := ""
			if l.Reason != "" {
				why = ": " + l.Reason
			}
			switch pt.ID {
			case l.Src:
				out = append(out, kv("waits on", l.Dst+" ("+strings.ReplaceAll(l.Kind, "_", " ")+why+")"))
			case l.Dst:
				out = append(out, kv("holds up", l.Src+" ("+strings.ReplaceAll(l.Kind, "_", " ")+why+")"))
			}
		}
	}
	if pt.Note != "" {
		out = append(out, kv("note", pt.Note))
	}
	out = append(out, "", section(t, "Brief", w))
	planText := pt.Brief != "" && !briefIsPath(pt.Brief)
	switch {
	case p.brief != nil && len(p.brief.Reports) > 0:
		out = append(out, wrapped(p.brief.Reports[0].Text, w, txt)...)
	case planText && (pt.Task == "" || p.brief != nil || p.briefErr != nil):
		out = append(out, wrapped(pt.Brief, w, txt)...)
	case pt.Task == "":
		out = append(out, t.Muted.Render("No fleet task yet: the brief goes out when the task is given to an agent."))
	case p.brief == nil && p.briefErr != nil:
		out = append(out, t.Muted.Render("The brief is not available: "+oneLine(p.briefErr.Error())))
	case p.brief == nil:
		out = append(out, t.Muted.Render("loading…"))
	default:
		out = append(out, t.Muted.Render("(no brief on record)"))
	}
	return out
}

// briefIsPath: the plan's brief names a file in the repo rather than holding the text.
func briefIsPath(b string) bool {
	return b != "" && !strings.ContainsAny(b, "\n ") && strings.Contains(b, "/")
}

// threadItem is one line of a task's conversation: its relay messages and its peers'.
type threadItem struct {
	at              time.Time
	from, to, kind  string
	text            string
	delivered, read bool
	id              int64 // a thread message's, 0 for a relay one
}

func (p *taskPane) threadLines(c *Ctx, w int) []string {
	t := c.Theme
	var items []threadItem
	if p.brief != nil {
		for _, m := range p.brief.Reports {
			items = append(items, threadItem{at: m.At, from: m.From, to: m.To, kind: cmpStr(m.Kind, "message"), text: m.Text, delivered: m.Delivered || !m.DeliveredAt.IsZero(), read: !m.ReadAt.IsZero()})
		}
	}
	for _, m := range p.peers {
		items = append(items, threadItem{at: m.Sent, from: m.From, to: m.To, kind: m.Kind, text: m.Text, delivered: !m.Delivered.IsZero(), read: !m.Read.IsZero(), id: m.ID})
	}
	slices.SortStableFunc(items, func(a, b threadItem) int { return a.at.Compare(b.at) })
	if len(items) == 0 {
		msg := "No messages on this task yet."
		if p.peerErr != nil {
			msg = "threads: " + oneLine(p.peerErr.Error())
		}
		return []string{t.Muted.Render(msg)}
	}
	var out []string
	for _, it := range items {
		from := len(out)
		out = append(out, threadHead(t, it.at, it.from, it.to, it.kind, it.delivered, it.read))
		out = append(out, indent(wrapped(it.text, w-4, lipgloss.NewStyle().Foreground(t.Text)), "    ")...)
		for i := from; it.id != 0 && i < len(out); i++ {
			out[i] = arriving(c, fmt.Sprintf("msg/%d", it.id), out[i], w)
		}
	}
	return out
}

// threadHead is a message's first line: when, who to whom, its kind, delivered and read.
func threadHead(t *Theme, at time.Time, from, to, kind string, delivered, read bool) string {
	mark := t.Muted.Render("…")
	switch {
	case read:
		mark = paint(t.Green, "✓✓")
	case delivered:
		mark = t.Muted.Render("✓")
	}
	return t.Muted.Render(at.Local().Format("15:04")+"  ") + t.Strong.Render(from) + t.Muted.Render(" → ") +
		lipgloss.NewStyle().Foreground(t.Text).Render(to) + "  " + paint(msgKindColor(t, kind), kind) + " " + mark
}

func msgKindColor(t *Theme, kind string) color.Color {
	switch kind {
	case "blocker":
		return t.Alert
	case "question":
		return t.Amber
	case "answer":
		return t.Green
	case "handoff":
		return t.Violet
	case "report":
		return t.Cyan
	}
	return t.Dim
}

func indent(lines []string, pad string) []string {
	for i := range lines {
		lines[i] = pad + lines[i]
	}
	return lines
}

func (p *taskPane) artLines(c *Ctx, w, h int) []string {
	t := c.Theme
	switch {
	case p.pt.Task == "":
		return []string{t.Muted.Render("No fleet task yet, so no artifacts.")}
	case p.artErr != nil:
		return []string{t.Muted.Render(fetchNote("artifacts", p.artErr))}
	case len(p.arts) == 0:
		return []string{t.Muted.Render("No artifacts yet: a job's --artifact globs bring them back.")}
	}
	p.artSel = max(0, min(p.artSel, len(p.arts)-1))
	var out []string
	for i, a := range p.arts {
		mark, name := "  ", lipgloss.NewStyle().Foreground(t.Text).Render(a.Name)
		if i == p.artSel {
			mark, name = t.Selected.Render("▸ "), t.Selected.Render(a.Name)
		}
		meta := t.Muted.Render(fmt.Sprintf("%-10s %6s  %s  %s ago", a.Kind, Bytes(a.Size), cmpStr(a.Job, "—"), Since(c.Now, a.At)))
		out = append(out, spread(mark+name, meta, w))
	}
	glide(c, "arts/"+p.pt.ID, out, p.artSel, "  ", "▸ ")
	if a := p.arts[p.artSel]; w >= 40 {
		out = append(out, "", t.Muted.Render(Fit(a.Path, w)))
	}
	return out
}

func (p *taskPane) jobLines(c *Ctx, w, h int) []string {
	t := c.Theme
	switch {
	case p.pt.Task == "":
		return []string{t.Muted.Render("No fleet task yet, so no jobs.")}
	case p.jobErr != nil && len(p.jobs) == 0:
		return []string{t.Muted.Render(fetchNote("jobs", p.jobErr))}
	case len(p.jobs) == 0:
		return []string{t.Muted.Render("No jobs yet: fleetctl job run asks for one.")}
	}
	sel, _ := p.job()
	selAt := 0
	var out []string
	for _, j := range p.jobs {
		if j.ID == sel.ID {
			selAt = len(out)
		}
		out = append(out, jobRow(t, c.Now, j, j.ID == sel.ID, w))
	}
	glide(c, "jobs/"+p.pt.ID, out, selAt, "  ", "▸ ")
	out = append(out, "", section(t, "Log "+sel.ID, w))
	if sel.Error != "" {
		out = append(out, t.Danger.Render(Fit(sel.Error, w)))
	}
	room := max(1, h-len(out))
	log, ok := p.logs[sel.ID]
	switch {
	case !ok:
		return append(out, t.Muted.Render("loading…"))
	case log.err != "":
		return append(out, t.Muted.Render("("+log.err+")"))
	}
	for _, l := range log.tail(room) {
		out = append(out, rawLine(l, w))
	}
	return out
}

// logChunk is the most of a log fleetd sends at once; logKeep is how much
// of its end the detail holds.
const (
	logChunk = 1 << 20
	logKeep  = 256 << 10
)

// jobLog is the end of a job's log, cleaned and split once as it comes.
type jobLog struct {
	lines []string // whole lines
	part  string   // the last line, raw, still growing
	size  int
	err   string // why the log could not be read
}

func (l *jobLog) add(text string) {
	text = l.part + text
	i := strings.LastIndexByte(text, '\n')
	l.part = text[i+1:]
	if len(l.part) > logKeep {
		l.part = l.part[len(l.part)-logKeep:]
	}
	if i < 0 {
		return
	}
	for _, s := range strings.Split(text[:i], "\n") {
		s = cleanLog(s)
		l.lines = append(l.lines, s)
		l.size += len(s) + 1
	}
	drop := 0
	for l.size > logKeep && drop < len(l.lines) {
		l.size -= len(l.lines[drop]) + 1
		drop++
	}
	if drop > 0 {
		l.lines = slices.Delete(l.lines, 0, drop)
	}
}

// tail is the last n lines, the growing one too.
func (l *jobLog) tail(n int) []string {
	lines := l.lines
	if l.part != "" {
		lines = append(slices.Clip(lines), cleanLog(l.part))
	}
	return lines[max(0, len(lines)-n):]
}

// jobRow is a job on one line: state, id, kind, host, how long, the command.
func jobRow(t *Theme, now time.Time, j fleetapi.Job, sel bool, w int) string {
	mark, id := "  ", lipgloss.NewStyle().Foreground(t.Text).Render(Fit(j.ID, 7))
	if sel {
		mark, id = t.Selected.Render("▸ "), t.Selected.Render(Fit(j.ID, 7))
	}
	state := j.State
	if j.ExitCode != nil && *j.ExitCode != 0 {
		state = fmt.Sprintf("%s %d", j.State, *j.ExitCode)
	}
	took := ""
	switch {
	case !j.Ended.IsZero():
		took = Age(j.Ended.Sub(j.Started))
	case !j.Started.IsZero():
		took = Age(now.Sub(j.Started))
	default:
		took = "waits " + Since(now, j.Queued)
	}
	cache := ""
	if j.CacheHit {
		cache = " ⚡"
	}
	head := mark + id + " " + paint(stateColor(t, j.State), Fit(state, 9)) + " " + t.Muted.Render(Fit(j.Kind, 6)+" "+Fit(cmpStr(j.Host, "—"), 8)+" "+Fit(took, 8))
	return Fit(head+" "+lipgloss.NewStyle().Foreground(t.Text).Render(j.Cmd)+t.Muted.Render(cache), w)
}
