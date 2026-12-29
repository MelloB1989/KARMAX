package tui

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tui/motion"
)

// Run starts the TUI in this terminal and returns when the user quits or
// ctx ends.
func Run(ctx context.Context, opts Options) error { return run(ctx, opts, nil) }

// run starts the TUI, set up by prep first when it is not nil.
func run(ctx context.Context, opts Options, prep func(a *App)) error {
	if opts.Client == nil {
		return errors.New("tui: no client")
	}
	a := newApp(ctx, opts)
	if prep != nil {
		prep(a)
	}
	_, err := tea.NewProgram(a, tea.WithContext(ctx)).Run()
	if ctx.Err() != nil && (errors.Is(err, tea.ErrProgramKilled) || errors.Is(err, context.Canceled)) {
		return nil
	}
	return err
}

// defaultTabs is the TUI's tabs in order; task 6's tabs are appended by name.
func defaultTabs() []Tab {
	return []Tab{newFleet(), newScreens(), newSessions(), newFiles(), newTasks(), newEvents(), newQuota(), newAWS(), newHosts(), newAccess()}
}

const (
	bootAnim   = 62                    // the splash moves for 62 frames, about 2 s,
	bootFrames = bootAnim + 14         // … and the logo holds for the rest, 2.5 s in all
	bootSmall  = 15                    // a terminal too small for it: half a second
	bootTick   = 33 * time.Millisecond // about 30 fps
	frameTick  = time.Second / 6       // sprites: about 6 fps
	toastFor   = 4 * time.Second
	minBack    = time.Second
	maxBack    = 15 * time.Second
)

// Messages only the app sends itself.
type (
	bootTickMsg  struct{ at time.Time }
	retryMsg     struct{ gen int }
	toastDoneMsg struct{ n int }
)

// App is the TUI's tea.Model: the frame around the tabs, the boot screen,
// tab switching and the watch loop. Tabs draw the body.
type App struct {
	opts Options
	ctx  context.Context
	c    Ctx
	tabs []Tab // the fleet view's
	// proj is the project view (P): its own tabs, and each mode keeps its active tab.
	proj        *projState
	inProj      bool
	otherActive int
	// active is the shown tab's title, so it survives the visible set
	// changing (the first snapshot says whether this is a guest).
	active   int
	w, h     int
	booting  bool
	bootN    int
	bootAt   time.Time // the first boot tick
	logo     string    // the name the splash draws, the one at the start
	splash   int       // which of splashes this launch shows
	seed     uint64    // and its randomness
	help     bool
	ticking  bool // a FrameMsg is on its way
	tickN    int  // … this one: an older one is dropped
	tickDue  time.Time
	spriteAt time.Time // when Frame last moved

	last    string        // the frame last drawn, for the next transition
	pass    pass          // the transition under way
	bodyTop int           // the body's first row
	cost    time.Duration // what the last frame took to draw

	since uint64        // the last snapshot's seq
	err   error         // the watch's last failure; nil once a snapshot lands
	back  time.Duration // the current retry wait
	retry time.Time     // when the next try goes

	toast  ToastMsg
	toastN int

	leadsOut bool      // a projects list is on its way, for the leads
	leadsAt  time.Time // when the next may go

	fleetStop context.CancelFunc // ends c.FleetCtx
	picker    *fleetPicker       // F's, while open
	extOf     map[Tab]string     // an extension's tab: which extension's
	extOn     map[string]bool    // the extensions the followed fleet has for this person
	extTold   map[string]bool    // "<fleet>/<extension>" whose missing screen was told
	switching string             // the tailnet a switch is pending for
	stayed    string             // the tailnet not followed, for something was open
	following bool               // the fleet of another tailnet is on its way
	landed    bool               // it is here, and no key was pressed yet
	attached  bool               // a session has the whole terminal
	nameAsked int                // FleetGen+1 of the fleet last asked for its name
}

func newApp(ctx context.Context, opts Options) *App {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	a := &App{opts: opts, ctx: ctx, proj: newProjState(), booting: !opts.NoAnim && !opts.NoSplash}
	a.c = Ctx{Client: opts.Client, Theme: NewTheme(true), Now: opts.Now(), NoAnim: opts.NoAnim, Motion: motion.New(!opts.NoAnim), Working: &Samples{},
		Clipboard: opts.Clipboard, Local: opts.Local, DeskState: opts.DeskState, FilesState: opts.FilesState,
		Hosts: newDeskHosts(opts.Hosts), DeskOnly: opts.DeskOnly, Program: opts.Program}
	if opts.Name != nil {
		a.c.Name = opts.Name()
	}
	a.logo = a.c.name()
	a.tabs = a.fleetTabs()
	a.c.DeskOnly = a.alone()
	a.c.FleetCtx, a.fleetStop = context.WithCancel(ctx)
	a.proj.now = opts.Now
	if a.booting {
		if opts.Rand == nil {
			opts.Rand = rand.IntN
		}
		a.splash, a.seed = pickSplash(opts.SplashState, len(splashes), opts.Rand), uint64(opts.Rand(1<<30))
	}
	a.c.Attach = func(worker string, mode fleetapi.TermMode) tea.Cmd {
		if a.opts.Attach == nil {
			return toast("ssh is not available in this build", true)
		}
		a.attached = true
		return tea.Exec(a.opts.Attach(worker, mode), func(err error) tea.Msg {
			if err != nil {
				return attachedMsg{ToastMsg{Text: worker + ": " + err.Error(), Err: true}}
			}
			return attachedMsg{ToastMsg{Text: "back from " + worker}}
		})
	}
	return a
}

// attachedMsg: the session that had the whole terminal gave it back.
type attachedMsg struct{ say ToastMsg }

// toast is a command that shows text in the footer.
func toast(text string, isErr bool) tea.Cmd {
	return func() tea.Msg { return ToastMsg{Text: text, Err: isErr} }
}

func (a *App) Init() tea.Cmd {
	wait := tea.Batch(a.waitFleet(), a.waitTurn(), a.waitHosts())
	a.onFleet()
	cmds := []tea.Cmd{tea.RequestBackgroundColor, a.watch(0), a.askExts(), wait}
	if a.inProj {
		cmds = append(cmds, a.proj.start(&a.c))
	}
	if a.booting {
		cmds = append(cmds, tea.Tick(bootTick, func(at time.Time) tea.Msg { return bootTickMsg{at} }))
	}
	return tea.Batch(cmds...)
}

// watch is one long poll for a snapshot newer than since.
func (a *App) watch(since uint64) tea.Cmd {
	if a.c.DeskOnly {
		return nil // the desk asks for itself
	}
	cl, ctx, gen := a.opts.Client, a.c.onFleet(), a.c.FleetGen
	return func() tea.Msg {
		s, err := cl.Watch(ctx, since)
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil:
			return WatchErrMsg{Err: err, gen: gen}
		case s == nil:
			return WatchErrMsg{Err: errors.New("fleetd sent an empty snapshot"), gen: gen}
		}
		return SnapshotMsg{Snap: s, gen: gen}
	}
}

// shownTabs is the shown mode's tabs.
func (a *App) shownTabs() []Tab {
	if a.inProj {
		return a.proj.tabs
	}
	return a.tabs
}

// allTabs is both modes' tabs, for work that goes on in the background.
func (a *App) allTabs() []Tab { return append(slices.Clone(a.tabs), a.proj.tabs...) }

// openProject starts in the project view on id ("" picks one).
func (a *App) openProject(id string) {
	a.proj.id = id
	a.inProj, a.active, a.otherActive = true, 0, a.active
}

// toggleProject switches between the fleet view and the project view.
func (a *App) toggleProject() tea.Cmd {
	if a.extOnly() || a.c.DeskOnly {
		return nil // no project of the fleet is theirs to see
	}
	a.inProj = !a.inProj
	a.active, a.otherActive = a.otherActive, a.active
	cmds := []tea.Cmd{a.current().Update(tea.WindowSizeMsg{Width: a.w, Height: a.h}, &a.c)}
	if a.inProj {
		cmds = append(cmds, a.proj.start(&a.c))
	} else {
		a.proj.stop()
	}
	return tea.Batch(cmds...)
}

// me is the caller as the last snapshot says; zero before the first.
func (a *App) me() fleetapi.Me {
	if a.c.DeskOnly {
		return fleetapi.Me{Role: fleetapi.RoleAdmin} // a host lets nobody else at its desk, and says so itself
	}
	if a.c.Snap == nil {
		if h := a.c.Hosts; h.several() {
			if x, _ := h.find(h.here); x.Scope == "full" {
				return fleetapi.Me{Role: fleetapi.RoleAdmin} // the host said so, before its first snapshot
			}
		}
		return fleetapi.Me{}
	}
	return a.c.Snap.Me
}

// visible is the tabs this caller has, in order.
func (a *App) visible() []Tab {
	var out []Tab
	for _, t := range a.shownTabs() {
		if a.sees(t) {
			out = append(out, t)
		}
	}
	return out
}

// current is the shown tab: the active one, or the first visible one when
// the active one is not (a guest's first snapshot).
func (a *App) current() Tab {
	tabs := a.shownTabs()
	if a.active < len(tabs) && a.sees(tabs[a.active]) {
		return tabs[a.active]
	}
	for i, t := range tabs {
		if a.sees(t) {
			a.active = i
			return t
		}
	}
	return tabs[0]
}

// show makes the n-th visible tab the active one and tells it so.
func (a *App) show(n int) tea.Cmd {
	vis := a.visible()
	if n < 0 || n >= len(vis) {
		return nil
	}
	for i, t := range a.shownTabs() {
		if t == vis[n] {
			if i == a.active {
				return nil
			}
			a.active = i
		}
	}
	return a.current().Update(FrameMsg{}, &a.c)
}

// shownIndex is the active tab's place among the visible ones.
func (a *App) shownIndex() int {
	cur := a.current()
	for i, t := range a.visible() {
		if t == cur {
			return i
		}
	}
	return 0
}

// animating: sprites move while there is a fleet to draw and animation is on;
// the project view has none.
func (a *App) animating() bool {
	if a.c.DeskOnly && !a.opts.NoAnim && !a.booting {
		d, _ := a.desk()
		return d.working()
	}
	if a.opts.NoAnim || a.booting || a.c.Snap == nil || a.inProj {
		return false
	}
	for _, w := range a.c.Snap.Workers {
		if w.Activity.Kind != fleetapi.ActDown && w.Activity.Kind != "" {
			return true
		}
	}
	return false
}

// tick starts the frame ticker unless one is already on its way.
func (a *App) tick() tea.Cmd {
	var wait time.Duration
	if a.animating() {
		wait = frameTick
	}
	if w := a.c.Motion.Wait(); w > 0 && !a.booting {
		w = max(w, 2*a.cost) // a slow frame: fewer of them, never a queue
		if wait == 0 || w < wait {
			wait = w
		}
	}
	return a.tickIn(wait)
}

// tickIn sends a FrameMsg after wait, unless one comes sooner or wait is 0.
func (a *App) tickIn(wait time.Duration) tea.Cmd {
	due := a.c.Now.Add(wait)
	if wait == 0 || a.ticking && !due.Before(a.tickDue) {
		return nil
	}
	a.ticking, a.tickDue = true, due
	a.tickN++
	n := a.tickN
	return tea.Tick(wait, func(time.Time) tea.Msg { return FrameMsg{n} })
}

func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	a.c.Now = a.opts.Now()
	a.c.Motion.At(a.c.Now)
	switch msg.(type) {
	case tea.KeyPressMsg, tea.WindowSizeMsg:
		a.c.Motion.Stop(passKey) // a key in a transition goes to its end
	}
	was := a.place()
	m, cmd := a.update(msg)
	a.enter(was)
	if _, frame := msg.(FrameMsg); !frame && a.inProj && !a.booting && a.c.Motion.On() {
		return m, tea.Batch(cmd, a.tickIn(max(motion.FrameEvery, 2*a.cost))) // drawing may set something off
	}
	return m, tea.Batch(cmd, a.tick())
}

func (a *App) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if a.fromOldFleet(msg) {
		if m, ok := msg.(deskDoneMsg); ok && m.err != nil && !errors.Is(m.err, ErrFleetChanged) {
			return a, toast(m.err.Error(), true) // what was asked of the host left failed: that is still to be known
		}
		return a, nil
	}
	if cmd, dropped := a.waitsForKey(msg); dropped {
		return a, cmd
	}
	if a.moving() {
		switch m := msg.(type) {
		case tea.KeyPressMsg:
			if m.String() == "ctrl+c" {
				return a, tea.Quit
			}
			if a.picker == nil {
				return a, nil
			}
		case tea.PasteMsg, tea.MouseClickMsg, tea.MouseWheelMsg, tea.MouseMotionMsg:
			return a, nil
		}
	}
	switch m := msg.(type) {
	case FleetChangedMsg:
		return a, a.fleetChanged()

	case tailnetMsg:
		wait := a.waitTurn() // first, so a change in between is seen
		return a, tea.Batch(wait, a.tailnetTurned())

	case attachedMsg:
		turned := a.tailnetTurned() // while the session still counts as open
		a.attached = false
		return a, tea.Batch(func() tea.Msg { return m.say }, turned)

	case fleetSwitchedMsg:
		return a, a.switched(m)

	case hostsMsg:
		return a, a.hostsChanged()

	case goHostMsg:
		return a, a.goHost(m.id, m.session, false)

	case hostUsedMsg:
		return a, a.hostUsed(m)

	case tea.WindowSizeMsg:
		a.w, a.h = m.Width, m.Height
		a.proj.termSize = [2]int{m.Width, m.Height}
		return a, a.current().Update(m, &a.c)

	case projListMsg, projDetailMsg, projJobsMsg, projThreadsMsg, projApprovalsMsg, projViewsMsg:
		return a, a.proj.update(msg, &a.c) // in either mode: the answer frees the next fetch

	case projTickMsg:
		if m.gen != a.proj.gen || !a.proj.shown {
			return a, nil
		}
		return a, tea.Batch(a.proj.update(m, &a.c), a.current().Update(m, &a.c))

	case tea.BackgroundColorMsg:
		a.c.Theme = NewTheme(m.IsDark())
		return a, nil

	case bootTickMsg:
		if !a.booting {
			return a, nil
		}
		if a.bootAt.IsZero() {
			a.bootAt = m.at
		}
		// By the clock, so a slow terminal drops frames and never drags it out.
		a.bootN = max(a.bootN+1, int(m.at.Sub(a.bootAt)/bootTick)+1)
		if a.bootN >= bootFrames || a.bootN >= bootSmall && a.w > 0 && !splashFits(a.logo, a.w, a.h) {
			a.booting = false
			return a, a.tick()
		}
		return a, tea.Tick(bootTick, func(at time.Time) tea.Msg { return bootTickMsg{at} })

	case tea.KeyPressMsg:
		return a, a.key(m)

	case SnapshotMsg:
		if m.Snap == nil {
			return a, a.watch(a.since)
		}
		a.c.Snap, a.since, a.err, a.back = m.Snap, m.Snap.Seq, nil, 0
		a.c.Working.Add(a.c.Now, float64(working(m.Snap)))
		cmds := []tea.Cmd{a.watch(a.since), a.current().Update(m, &a.c), a.tick(), a.askLeads(), a.refreshName()}
		if a.opts.FleetNotice != nil {
			if n := a.opts.FleetNotice(); n != "" {
				cmds = append(cmds, toast(n, false))
			}
		}
		for _, t := range a.allTabs() {
			if w, ok := t.(waker); ok && t != a.current() && a.sees(t) {
				cmds = append(cmds, w.Wake(&a.c))
			}
		}
		return a, tea.Batch(cmds...)

	case extListMsg:
		return a, a.takeExts(m)

	case extTickMsg:
		return a, a.askExts()

	case nameMsg:
		a.c.Name = m.name
		return a, nil

	case WatchErrMsg:
		a.err = m.Err
		a.back = min(max(a.back*2, minBack), maxBack)
		a.retry = a.c.Now.Add(a.back)
		return a, tea.Batch(a.current().Update(m, &a.c), tea.Tick(a.back, func(time.Time) tea.Msg { return retryMsg{m.gen} }))

	case retryMsg:
		return a, a.watch(a.since)

	case leadsMsg:
		a.takeLeads(m)
		return a, nil

	case FrameMsg:
		if m.n != 0 && m.n != a.tickN {
			return a, nil // a sooner one took its place
		}
		a.ticking = false
		if !a.opts.NoAnim && (m.n == 0 || a.c.Now.Sub(a.spriteAt) >= frameTick*9/10) {
			a.c.Frame++
			a.spriteAt = a.c.Now
		}
		return a, a.current().Update(m, &a.c)

	case ToastMsg:
		a.toast, a.toastN = m, a.toastN+1
		n := a.toastN
		return a, tea.Batch(a.current().Update(m, &a.c), tea.Tick(toastFor, func(time.Time) tea.Msg { return toastDoneMsg{n} }))

	case toastDoneMsg:
		if m.n == a.toastN {
			a.toast = ToastMsg{}
		}
		return a, nil
	}
	cmds := []tea.Cmd{a.current().Update(msg, &a.c)}
	if _, ok := msg.(deskListMsg); ok {
		cmds = append(cmds, a.askLeads()) // a lead may have just come on the desk
	}
	for _, t := range a.allTabs() { // a tab's own work goes on while another is shown
		if b, ok := t.(backgrounder); ok && t != a.current() && b.Background(msg) {
			cmds = append(cmds, t.Update(msg, &a.c))
		}
	}
	return a, tea.Batch(cmds...)
}

// key handles a key: the app's own keys unless the tab has a field
// focused, then the tab's.
func (a *App) key(m tea.KeyPressMsg) tea.Cmd {
	k := m.String()
	if a.picker != nil {
		return a.pickerKey(k)
	}
	if r, ok := a.current().(rawer); ok && r.Raw() && !a.booting && !a.help {
		return a.current().Update(m, &a.c) // typing into a session: every key is its
	}
	if k == "ctrl+c" {
		return tea.Quit
	}
	if a.booting {
		a.booting = false
		return a.tick()
	}
	if a.help {
		a.help = false
		return nil
	}
	tab := a.current()
	if !tab.Capturing() && len(k) == 1 && k >= "A" && k <= "Z" {
		for i, tb := range a.visible() {
			if tabLetter(i, tb) == k {
				return a.show(i)
			}
		}
	}
	if cl, ok := tab.(claimer); ok && cl.Claims(k) {
		return tab.Update(m, &a.c)
	}
	if !tab.Capturing() {
		n := len(a.visible())
		switch k {
		case "q":
			return tea.Quit
		case "?":
			a.help = true
			return nil
		case "tab":
			return a.show((a.shownIndex() + 1) % n)
		case "shift+tab":
			return a.show((a.shownIndex() + n - 1) % n)
		case "1", "2", "3", "4", "5", "6", "7", "8", "9":
			return a.show(int(k[0] - '1'))
		case "0":
			return a.show(9)
		case "P":
			if p := a.leadHere(); p != "" {
				return a.openLeadProject(p)
			}
			return a.toggleProject()
		case "p":
			if a.inProj {
				return a.proj.repick(&a.c)
			}
		case "L":
			if a.inProj {
				return a.toLead()
			}
		case "F":
			if a.canSwitch() {
				a.openPicker("")
				return nil
			}
		}
	}
	return tab.Update(m, &a.c)
}

func (a *App) View() tea.View {
	began := time.Now()
	a.c.Motion.Draw()
	frame := a.landedLine(a.render())
	if a.c.Motion.On() {
		frame = a.passing(frame)
		a.last, a.cost = frame, time.Since(began)
	}
	v := tea.NewView(frame)
	v.AltScreen = true
	v.WindowTitle = a.c.name() + " ▸ " + a.c.program()
	if a.fullscreen() {
		tab := a.current()
		if t, ok := tab.(cursorer); ok && !a.help && a.picker == nil {
			v.Cursor = t.Cursor()
		}
		if t, ok := tab.(mouser); ok && t.Mouse() {
			v.MouseMode = tea.MouseModeCellMotion
		}
	}
	for _, t := range a.allTabs() { // a background tab may name the window too: who needs the operator
		if tt, ok := t.(titler); ok && a.sees(t) {
			if s := tt.WindowTitle(); s != "" {
				v.WindowTitle = s
			}
		}
		if f, ok := t.(focuser); ok && f.ReportFocus() {
			v.ReportFocus = true
		}
	}
	return v
}

// fullscreen: the shown tab draws the whole terminal.
func (a *App) fullscreen() bool {
	if a.booting {
		return false
	}
	f, ok := a.current().(fullscreener)
	return ok && f.Fullscreen()
}

// The frame's fixed rows: top border, tab bar, rule, rule, footer, bottom.
const frameRows = 6

func (a *App) render() string {
	w, h := a.w, a.h
	if w <= 0 || h <= 0 {
		return ""
	}
	if a.booting {
		return splashView(a.c.Theme, a.logo, a.splash, a.seed, a.bootN, w, h)
	}
	if w < 24 || h < frameRows+2 {
		return a.tinyView(w, h)
	}
	if a.fullscreen() {
		if a.picker != nil {
			return a.picker.view(a.c.Theme, a.c.Now, a.switching, w, h)
		}
		if a.help {
			return block(a.helpView(w, h), w, h)
		}
		return a.current().View(&a.c, w, h)
	}
	t := a.c.Theme
	edge := lipgloss.NewStyle().Foreground(t.Grey)
	side := edge.Render("│")
	row := func(s string) string { return side + " " + Fit(s, w-4) + " " + side }

	bw, bh := w-4, h-frameRows
	var body []string
	if a.err != nil && a.c.Snap != nil {
		body = append(body, a.banner(bw))
		bh--
	}
	if s := a.c.Snap; s != nil {
		for _, w := range s.Fleetd.Warnings[:min(len(s.Fleetd.Warnings), max(bh-1, 0))] {
			body = append(body, paint(t.Amber, "▲ "+oneLine(w))) // fleetd's word for the operator, as a lead that can act as them
			bh--
		}
	}
	a.bodyTop = 3 + len(body)
	body = append(body, strings.Split(a.body(bw, bh), "\n")...)

	out := make([]string, 0, h)
	out = append(out, a.top(w), row(a.tabBar(bw)), edge.Render("├"+strings.Repeat("─", w-2)+"┤"))
	for _, l := range body {
		out = append(out, row(l))
	}
	out = append(out, edge.Render("├"+strings.Repeat("─", w-2)+"┤"), row(a.footer(bw)), edge.Render("╰"+strings.Repeat("─", w-2)+"╯"))
	return strings.Join(out, "\n")
}

// body is the shown tab's view (or help, or a wait for the first snapshot),
// exactly w×h; dimmed while fleetd is unreachable.
func (a *App) body(w, h int) string {
	t := a.c.Theme
	switch {
	case a.picker != nil:
		return a.picker.view(t, a.c.Now, a.switching, w, h)
	case a.help:
		return a.helpView(w, h)
	case a.c.Snap == nil && a.linkErr() != nil:
		return center(t.Danger.Render("fleetd unreachable")+"\n\n"+t.Muted.Render(oneLine(a.err.Error()))+"\n"+
			t.Muted.Render("trying again in "+Age(a.retry.Sub(a.c.Now).Round(time.Second))), w, h)
	case a.c.Snap == nil && !a.extOnly():
		return center(t.Gradient(a.c.name(), true)+"\n\n"+t.Muted.Render("connecting to fleetd…"), w, h)
	}
	s := block(a.current().View(&a.c, w, h), w, h)
	if a.linkErr() == nil {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = t.Muted.Faint(true).Render(ansi.Strip(l))
	}
	return strings.Join(lines, "\n")
}

// banner is the line over a stale snapshot while fleetd is unreachable.
func (a *App) banner(w int) string {
	t := a.c.Theme
	at := ""
	if a.c.Snap != nil {
		at = " · showing " + a.c.Snap.At.Local().Format("15:04:05")
	}
	return t.Danger.Render("▲ fleetd unreachable") + t.Muted.Render(" · retrying in "+Age(a.retry.Sub(a.c.Now).Round(time.Second))+at+" · "+oneLine(a.err.Error()))
}

// top is the top border with the brand, who you are, the counts and the clock.
func (a *App) top(w int) string {
	t := a.c.Theme
	edge := lipgloss.NewStyle().Foreground(t.Grey)
	title := t.Gradient(a.c.name(), true) + t.Muted.Render(" ▸ ") + t.Strong.Render("fleetctl")
	if a.inProj {
		title += t.Muted.Render(" ▸ ") + lipgloss.NewStyle().Foreground(t.Cyan).Bold(true).Render("project "+cmpStr(a.proj.id, "…"))
	}
	// Who you are, the fleet, the counts and the clock; the counts go
	// first when there is no room, then the fleet, then who you are.
	var me, counts, fleet string
	if a.opts.Fleet != nil {
		if f := a.opts.Fleet(); f != "" {
			fleet = lipgloss.NewStyle().Foreground(t.Cyan).Render(f)
		}
	}
	if h := a.c.Hosts; h.several() {
		fleet = lipgloss.NewStyle().Foreground(t.Cyan).Render(h.nameOf(h.here))
	}
	if a.switching != "" {
		fleet = paint(t.Amber, "switching to "+oneLine(a.switching)+"…")
	}
	if s := a.c.Snap; s != nil {
		noun := "workers"
		if len(s.Workers) == 1 {
			noun = "worker"
		}
		counts = t.Muted.Render(fmt.Sprintf("%d %s · ", len(s.Workers), noun)) + paint(t.Amber, fmt.Sprintf("%d working", working(s)))
		role := lipgloss.NewStyle().Foreground(t.Amber).Bold(true)
		if s.Me.Role == fleetapi.RoleGuest {
			role = role.Foreground(t.Violet)
		}
		who := s.Me.Name
		if s.Me.Device != "" {
			who, _, _ = strings.Cut(s.Me.Device, ".")
		}
		me = role.Render(string(s.Me.Role)) + t.Muted.Render(" · "+who)
	}
	clock := t.Strong.Render(a.c.Now.Format("15:04"))
	var tries [][]string
	for _, segs := range [][]string{{me, fleet, counts, clock}, {me, fleet, clock}, {me, clock}, {clock}, {}} {
		var keep []string
		for _, s := range segs {
			if s != "" {
				keep = append(keep, s)
			}
		}
		tries = append(tries, keep)
	}
	for _, segs := range tries {
		right := strings.Join(segs, edge.Render(" ── "))
		fill := w - 4 - lipgloss.Width(title) - lipgloss.Width(right) - 4
		if len(segs) == 0 {
			fill = w - 5 - lipgloss.Width(title)
		}
		switch {
		case fill >= 1 && len(segs) > 0:
			return edge.Render("╭─ ") + title + edge.Render(" "+strings.Repeat("─", fill)+" ") + right + edge.Render(" ─╮")
		case fill >= 1:
			return edge.Render("╭─ ") + title + edge.Render(" "+strings.Repeat("─", fill)+"╮")
		}
	}
	return edge.Render("╭─ ") + Fit(title, w-5) + edge.Render(" ╮")
}

// tabBar is the numbered tabs, the shown one lit, and the link state.
// When they do not fit, the tabs close up, then the others are cut to three
// letters, then to their numbers: the shown one and a knock stay whole.
func (a *App) tabBar(w int) string {
	t := a.c.Theme
	state := paint(t.Green, "● ") + t.Muted.Render("live")
	switch {
	case a.linkErr() != nil:
		state = paint(t.Alert, "● ") + t.Muted.Render("offline")
	case a.c.Snap == nil && !a.extOnly():
		state = t.Muted.Render("○ connecting")
	}
	// short is how much of the others' titles is shown: all, 3 letters, none.
	tabs := func(compact bool, short int) string {
		cur := a.current()
		var b strings.Builder
		for i, tb := range a.visible() {
			if i > 0 && !compact {
				b.WriteString(" ")
			}
			title := tb.Title()
			if short >= 0 && len([]rune(title)) > short {
				title = string([]rune(title)[:short])
			}
			switch {
			case tb == cur:
				b.WriteString(lipgloss.NewStyle().Foreground(t.Ground).Background(t.Amber).Bold(true).Render(fmt.Sprintf(" %s %s ", tabLetter(i, tb), tb.Title())))
			case compact && title == "":
				b.WriteString(t.Muted.Render(" " + tabLetter(i, tb)))
			case compact:
				b.WriteString(t.Muted.Render(" "+tabLetter(i, tb)+" ") + lipgloss.NewStyle().Foreground(t.Text).Render(title))
			default:
				b.WriteString(t.Muted.Render(" "+tabLetter(i, tb)+" ") + lipgloss.NewStyle().Foreground(t.Text).Render(tb.Title()+" "))
			}
			if tb.Title() == "Access" && a.c.Snap != nil && a.c.Snap.Knocks > 0 {
				badge := fmt.Sprintf("●%d", a.c.Snap.Knocks)
				if compact && tb != cur {
					badge = " " + badge
				}
				b.WriteString(paint(t.Violet, badge))
			}
		}
		return b.String()
	}
	bar := tabs(false, -1)
	if lipgloss.Width(bar)+lipgloss.Width(state)+1 > w {
		bar = tabs(true, -1)
	}
	if lipgloss.Width(bar)+lipgloss.Width(state)+1 > w {
		state = strings.Fields(ansi.Strip(state))[0]
		state = paint(map[bool]color.Color{true: t.Alert, false: t.Green}[a.linkErr() != nil], state)
	}
	for _, short := range []int{3, 0} {
		if lipgloss.Width(bar)+lipgloss.Width(state)+1 > w {
			bar = tabs(true, short)
		}
	}
	if lipgloss.Width(bar)+lipgloss.Width(state)+1 > w {
		state = "" // the tabs (and a knock) first: the banner says when fleetd is gone
	}
	return spread(bar, state, w)
}

// tabLetter is the key that shows tb, the i-th visible tab.
func tabLetter(i int, tb Tab) string {
	if e, ok := tb.(*extTab); ok && e.spec.Key != "" {
		return e.spec.Key
	}
	return tabNum(i)
}

// tabNum is the key that shows the i-th visible tab: 1–9, then 0, then none.
func tabNum(i int) string {
	if i == 9 {
		return "0"
	}
	if i > 9 {
		return "·" // no key of its own: tab goes there
	}
	return fmt.Sprint(i + 1)
}

// footer is the tab's keys (or a toast), and the maker's mark.
func (a *App) footer(w int) string {
	t := a.c.Theme
	mark := t.Muted.Render("made by ") + t.Gradient("MelloB", true)
	if a.opts.Version != "" {
		mark += t.Muted.Render(" · " + a.opts.Version)
	}
	var left string
	switch {
	case a.toast.Text != "" && a.toast.Err:
		left = t.Danger.Render("✕ ") + lipgloss.NewStyle().Foreground(t.Text).Render(oneLine(a.toast.Text))
	case a.toast.Text != "":
		left = lipgloss.NewStyle().Foreground(t.Green).Bold(true).Render("✓ ") + lipgloss.NewStyle().Foreground(t.Text).Render(oneLine(a.toast.Text))
	default:
		var hints []string
		if (a.c.Snap != nil || a.extOnly()) && !a.help {
			for _, b := range a.current().Help() {
				if b.Enabled() {
					hints = append(hints, hint(t, b))
				}
			}
		}
		// While a tab holds the keys, ? and q are its text.
		var keep []string
		if a.help || !a.current().Capturing() {
			keep = []string{hint(t, keyIs("?", "help")), hint(t, keyIs("q", "quit"))}
		}
		// The tab's last hints go first, so ? and q stay in sight.
		room := w
		if lipgloss.Width(mark)+2 <= w {
			room = w - lipgloss.Width(mark) - 2
		}
		sep := t.Muted.Render(" · ")
		wide := func() bool { return lipgloss.Width(strings.Join(slices.Concat(hints, keep), sep)) > room }
		for len(hints) > 1 && wide() {
			hints = hints[:len(hints)-1]
		}
		if len(hints) == 1 && len(keep) > 0 && wide() {
			if avail := room - lipgloss.Width(strings.Join(keep, sep)) - lipgloss.Width(sep); avail > 3 {
				hints[0] = ansi.Truncate(hints[0], avail, "…")
			} else {
				hints = nil
			}
		}
		hints = append(hints, keep...)
		left = strings.Join(hints, t.Muted.Render(" · "))
	}
	if lipgloss.Width(mark)+2 > w {
		return left
	}
	return spread(Fit(left, w-lipgloss.Width(mark)-2), mark, w)
}

func hint(t *Theme, b key.Binding) string {
	h := b.Help()
	return lipgloss.NewStyle().Foreground(t.Text).Bold(true).Render(h.Key) + " " + t.Muted.Render(h.Desc)
}

// helpView is every key: the app's, then the shown tab's.
func (a *App) helpView(w, h int) string {
	t := a.c.Theme
	row := func(k, d string) string {
		return "  " + lipgloss.NewStyle().Foreground(t.Amber).Bold(true).Render(Fit(k, 12)) + lipgloss.NewStyle().Foreground(t.Text).Render(d)
	}
	lines := []string{t.Gradient(a.c.name(), true) + t.Muted.Render(" ▸ ") + t.Strong.Render(a.c.program()) + t.Muted.Render("  made by MelloB · "+a.opts.Version), "",
		t.Title.Render("Everywhere")}
	if !a.c.DeskOnly {
		lines = append(lines, row(fmt.Sprintf("1–%s, tab", tabNum(min(len(a.visible())-1, 9))), "switch tabs (shift+tab goes back)"),
			row("P", "the project view (on a lead's session, its project); P again comes back"),
			row("p", "in the project view, back to the project list"),
			row("L", "in the project view, its lead's session on the desk"))
	}
	lines = append(lines, row("?", "this help; any key closes it"),
		row("q, ctrl+c", "quit"))
	if a.c.Hosts.several() {
		lines = append(lines, row("F", "the hosts: go to another one"))
	} else if a.canSwitch() {
		lines = append(lines, row("F", "switch fleets: another tailnet's (Tailscale switches)"))
	}
	lines = append(lines, "", t.Title.Render(a.current().Title()))
	for _, b := range a.current().Help() {
		lines = append(lines, row(b.Help().Key, b.Help().Desc))
	}
	lines = append(lines, "", t.Muted.Render("  ⏎ and esc open and close; a form sends with ctrl+s"))
	return block(strings.Join(lines, "\n"), w, h)
}

// tinyView is a terminal too small for the frame: the brand and a hint.
func (a *App) tinyView(w, h int) string {
	t := a.c.Theme
	return block(center(t.Gradient(a.c.name(), true)+"\n"+t.Muted.Render("enlarge me"), w, h), w, h)
}

// block cuts or pads s to exactly w×h cells.
func block(s string, w, h int) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	lines := strings.Split(s, "\n")
	out := make([]string, h)
	for i := range out {
		l := ""
		if i < len(lines) {
			l = lines[i]
		}
		out[i] = Fit(l, w)
	}
	return strings.Join(out, "\n")
}

// center puts s's lines in the middle of a w×h block.
func center(s string, w, h int) string {
	lines := strings.Split(s, "\n")
	top := max(0, (h-len(lines))/2)
	out := make([]string, 0, h)
	for range top {
		out = append(out, "")
	}
	for _, l := range lines {
		out = append(out, strings.Repeat(" ", max(0, (w-lipgloss.Width(l))/2))+l)
	}
	return block(strings.Join(out, "\n"), w, h)
}

// spread puts left and right on one line of w cells, left cut to fit.
func spread(left, right string, w int) string {
	rw := lipgloss.Width(right)
	if rw >= w {
		return Fit(right, w)
	}
	return Fit(left, w-rw-1) + " " + right
}

// oneLine is s's first line, trimmed, with no escape or control byte.
func oneLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(sanitize(s, false)), "\n")
	return strings.TrimSpace(s)
}

// paint is s in color c.
func paint(c color.Color, s string) string { return lipgloss.NewStyle().Foreground(c).Render(s) }
