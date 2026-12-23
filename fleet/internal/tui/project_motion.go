package tui

import (
	"image/color"
	"math"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tui/motion"
)

// The project view's motion. State changes at once; these only draw the way
// there, and draw the plain final state when animation is off.

const (
	scrollFor  = 150 * time.Millisecond
	glideFor   = 180 * time.Millisecond
	switchFor  = 180 * time.Millisecond
	arriveFor  = 300 * time.Millisecond
	pulseFor   = 600 * time.Millisecond
	sparkleFor = 900 * time.Millisecond
	breathFor  = 2 * time.Second         // a working mark's pulse
	shimmerFor = 1600 * time.Millisecond // a light's way across a word or skeleton
)

// ---- What changed ----

// noteDetail starts a pulse for each task and milestone whose state d
// changes, and a sparkle for a milestone it completes.
func (ps *projState) noteDetail(d *fleetapi.ProjectDetail, c *Ctx) {
	if ps.detail == nil || d == nil || !c.Motion.On() {
		return
	}
	was := map[string]string{}
	for _, x := range ps.detail.Tasks {
		was[x.ID] = x.State
	}
	for _, x := range d.Tasks {
		if s, ok := was[x.ID]; ok && s != x.State {
			c.Motion.Start("pulse/task/"+x.ID, pulseFor)
		}
	}
	clear(was)
	for _, m := range ps.detail.Milestones {
		was[m.ID] = m.State
	}
	for _, m := range d.Milestones {
		if s, ok := was[m.ID]; ok && s != m.State {
			c.Motion.Start("pulse/milestone/"+m.ID, pulseFor)
		}
	}
	full := completed(ps.detail)
	for id, ok := range completed(d) {
		if was, known := full[id]; ok && known && !was {
			c.Motion.Start("sparkle/milestone/"+id, sparkleFor)
		}
	}
}

// completed says of each milestone whether all of it is done.
func completed(d *fleetapi.ProjectDetail) map[string]bool {
	out := map[string]bool{}
	for _, m := range d.Milestones {
		out[m.ID] = m.State == "done"
	}
	for _, m := range d.Summary.Milestones {
		out[m.ID] = out[m.ID] || m.Total > 0 && m.Done >= m.Total
	}
	return out
}

// pulseColor is the highlight of a row that came to state s.
func pulseColor(t *Theme, s string) color.Color {
	switch s {
	case "parked":
		return t.Amber
	case "ready", "review", "queued":
		return t.Cyan
	}
	return stateColor(t, s)
}

// pulsed is row in its highlight, fading back, while key's pulse runs.
func pulsed(c *Ctx, key, state, row string) string {
	p, ok := c.Motion.Run("pulse/" + key)
	if !ok {
		return row
	}
	return motion.Tint(row, pulseColor(c.Theme, state), 1-p*p)
}

// arriving is a new message's line, sliding in from the right as it brightens.
func arriving(c *Ctx, key, line string, w int) string {
	p, ok := c.Motion.Run(key)
	if !ok {
		return line
	}
	e := motion.EaseOut(p)
	line = strings.Repeat(" ", int(math.Round((1-e)*6))) + line
	return ansi.Truncate(motion.Tint(line, c.Theme.Line, 1-e), w, "")
}

// ---- Values ----

// rolling is n, or a number on its way to it.
func rolling(c *Ctx, key string, n int) int {
	return int(math.Round(c.Motion.Spring(key, float64(n))))
}

// gliding is a gauge's value on its way to x, to one decimal until it is there.
func gliding(c *Ctx, key string, x float64) float64 {
	if v := c.Motion.Spring(key, x); v != x {
		return math.Round(v*10) / 10
	}
	return x
}

// slidingBar is barIn on its way to pct; a sparkle runs along it when what it
// measures was just completed. Light only ever brightens col: the hue is the state's.
func slidingBar(c *Ctx, key string, col color.Color, pct float64, w int) string {
	x := c.Motion.Spring("bar/"+key, pct)
	p, sparkle := c.Motion.Run("sparkle/" + key)
	if w <= 0 || x == pct && !sparkle {
		return barIn(c.Theme, col, pct, w)
	}
	eighths := int(math.Round(math.Max(0, math.Min(x, 100)) / 100 * float64(w*8)))
	full := eighths / 8
	at := p*float64(w+4) - 2
	var b strings.Builder
	for i := range full {
		cell, fg := "█", col
		if sparkle {
			fg = motion.Fade(col, color.White, 0.8*lightAt(float64(i), at, 3))
			if i == int(math.Round(at)) {
				cell = "✦"
			}
		}
		b.WriteString(paint(fg, cell))
	}
	if part := eighths % 8; part > 0 {
		b.WriteString(paint(col, string([]rune("▏▎▍▌▋▊▉")[part-1])))
		full++
	}
	return b.String() + paint(c.Theme.Line, strings.Repeat("░", w-full))
}

// scrolledTo is scrolled, easing to *top.
func scrolledTo(c *Ctx, key string, lines []string, top *int, h int) []string {
	scrolled(lines, top, h)
	return lines[easedTop(c, key, *top, len(lines), h):]
}

// easedTop is the first line shown on the way to top.
func easedTop(c *Ctx, key string, top, n, h int) int {
	at := int(math.Round(c.Motion.Ease("top/"+key, float64(top), scrollFor)))
	return max(0, min(at, max(top, n-h), n))
}

// glide draws a trail behind the selection's mark that catches up with it:
// sel is lit at once. blank is what an unselected row starts with.
func glide(c *Ctx, key string, lines []string, sel int, blank, mark string) {
	at := c.Motion.Ease("sel/"+key, float64(sel), glideFor)
	if at == float64(sel) {
		return
	}
	lo, hi := int(math.Floor(math.Min(at, float64(sel)))), int(math.Ceil(math.Max(at, float64(sel))))
	for i := max(0, lo); i <= min(hi, len(lines)-1); i++ {
		rest, ok := strings.CutPrefix(lines[i], blank)
		near := 1 - math.Abs(float64(i-sel))/float64(hi-lo+1)
		if i != sel && ok {
			lines[i] = paint(motion.Fade(c.Theme.Line, c.Theme.Amber, near), mark) + rest
		}
	}
}

// ---- At work ----

// liveState: a state that means work goes on now.
func liveState(s string) bool { return s == "working" || s == "thinking" || s == "running" }

// liveMark is a state's icon, breathing while the work goes on.
func liveMark(c *Ctx, s string) string {
	if !liveState(s) || !c.Motion.On() {
		return stateMark(c.Theme, s)
	}
	dim := (1 - math.Cos(2*math.Pi*c.Motion.Phase(breathFor))) / 2
	return paint(motion.Fade(stateColor(c.Theme, s), c.Theme.Line, dim*0.6), stateIcon(s))
}

// liveWord is word in col, a soft light passing over it while state is live.
func liveWord(c *Ctx, state, word string, col color.Color) string {
	if !liveState(state) || !c.Motion.On() {
		return paint(col, word)
	}
	rs := []rune(word)
	at := c.Motion.Phase(shimmerFor)*float64(len(rs)+8) - 4
	var b strings.Builder
	for i, r := range rs {
		b.WriteString(paint(motion.Fade(col, c.Theme.Text, 0.8*lightAt(float64(i), at, 3)), string(r)))
	}
	return b.String()
}

// lightAt is how lit cell x is by a light at at that reaches span cells.
func lightAt(x, at, span float64) float64 {
	d := math.Abs(x-at) / span
	if d >= 1 {
		return 0
	}
	return (1 + math.Cos(math.Pi*d)) / 2
}

// skeleton is the shape of a project still loading under note, with a soft
// light passing over it.
func skeleton(c *Ctx, note string, w, h int) string {
	t := c.Theme
	at := c.Motion.Phase(shimmerFor)*float64(w+40) - 20
	bar := func(from, n int) string {
		var b strings.Builder
		b.WriteString(strings.Repeat(" ", from))
		for x := from; x < from+n; x += 4 { // four cells share a color: small frames
			b.WriteString(paint(motion.Fade(t.Line, t.Dim, 0.6*lightAt(float64(x), at, 16)), strings.Repeat("░", min(4, from+n-x))))
		}
		return b.String()
	}
	lines := []string{t.Muted.Render(note), ""}
	for i := 0; len(lines) < h; i++ {
		switch {
		case i%5 == 0:
			lines = append(lines, bar(0, w*2/5))
		case i%5 == 4:
			lines = append(lines, "")
		default:
			lines = append(lines, bar(4, w*(9-(i*3)%4)/14))
		}
	}
	return fillBody(lines, w, h)
}

// ---- Transitions ----

// place is what the app shows; a new one is entered with a transition.
type place struct {
	proj   bool
	active int
	id     string
	pane   *taskPane
	sub    int
	view   bool // an artifact, full screen
}

func (a *App) place() place {
	p := place{proj: a.inProj, active: a.active, id: a.proj.id}
	if !a.inProj {
		return p
	}
	if b, ok := a.current().(interface{ base() *projBase }); ok && b.base().pane != nil {
		p.pane = b.base().pane
		p.sub, p.view = p.pane.sub, p.pane.viewing()
	}
	return p
}

type passKind int

const (
	slideLeft  passKind = iota // the new comes in from the right
	slideRight                 // … from the left
	grow                       // the new opens from a row
	shrink                     // the old closes to a row
)

// pass is a transition: the old frame, and where and how the new one covers it.
type pass struct {
	kind           passKind
	old            []string
	x0, y0, x1, y1 int
	row            int
}

const passKey = "pass"

// enter starts the transition from was to the place shown now, if it is new
// and either is in the project view.
func (a *App) enter(was place) {
	now := a.place()
	if was == now || !(was.proj || now.proj) || !a.c.Motion.On() || a.last == "" {
		return
	}
	p := pass{old: strings.Split(a.last, "\n"), x0: 2, y0: a.bodyTop, x1: a.w - 2, y1: a.h - 3}
	if len(p.old) != a.h {
		return
	}
	dir := func(on bool) passKind {
		if on {
			return slideLeft
		}
		return slideRight
	}
	switch {
	case was.proj != now.proj:
		p.kind, p.x0, p.y0, p.x1, p.y1 = dir(now.proj), 0, 0, a.w, a.h
	case was.view != now.view:
		p.kind, p.x0, p.y0, p.x1, p.y1, p.row = grow, 0, 0, a.w, a.h, a.h/2
		if was.view {
			p.kind = shrink
		}
	case was.active != now.active || was.id != now.id:
		p.kind = dir(now.active > was.active || was.active == now.active && now.id != "")
	case was.pane == nil || now.pane == nil:
		p.kind, p.row = grow, a.bodyTop+a.paneRow()
		if now.pane == nil {
			p.kind = shrink
		}
	default:
		p.kind, p.y0 = dir(now.sub > was.sub), a.bodyTop+paneHead
	}
	p.row = max(p.y0, min(p.row, p.y1-1))
	a.pass = p
	a.c.Motion.Start(passKey, switchFor)
}

// paneRow is the body row a task detail opens from.
func (a *App) paneRow() int {
	if b, ok := a.current().(interface{ base() *projBase }); ok {
		return b.base().ps.openRow
	}
	return 0
}

// passing is frame on its way in over the last place's.
func (a *App) passing(frame string) string {
	p, ok := a.c.Motion.Run(passKey)
	if !ok {
		a.pass = pass{}
		return frame
	}
	lines := strings.Split(frame, "\n")
	if len(lines) != len(a.pass.old) {
		return frame
	}
	// The first frame shows some of the new at once: a key is seen to land.
	return strings.Join(a.pass.over(lines, max(motion.EaseOut(p), 0.15)), "\n")
}

// over is the new lines e of the way over the old. No cell but the edge's is
// redrawn twice, so a frame stays small.
func (p pass) over(lines []string, e float64) []string {
	w := p.x1 - p.x0
	k := int(math.Round(e * float64(w)))
	open := e
	if p.kind == shrink {
		open = 1 - e
	}
	top := p.row - int(math.Round(open*float64(p.row-p.y0)))
	end := p.row + 1 + int(math.Round(open*float64(p.y1-p.row-1)))
	for y := p.y0; y < min(p.y1, len(lines)); y++ {
		old, in := p.old[y], y >= top && y < end
		if ansi.Strip(old) == ansi.Strip(lines[y]) {
			continue // the same header over both
		}
		switch {
		case p.kind == grow && !in, p.kind == shrink && in:
			lines[y] = old
		case p.kind == slideLeft && k < w:
			lines[y] = cells(old, 0, p.x1-k) + cells(lines[y], p.x0, p.x0+k) + cells(lines[y], p.x1, p.x1+p.x0)
		case p.kind == slideRight && k < w:
			lines[y] = cells(lines[y], 0, p.x0) + cells(lines[y], p.x1-k, p.x1) + cells(old, p.x0+k, p.x1+p.x0)
		}
	}
	return lines
}

// cells is s from cell from to cell to, exactly that wide.
func cells(s string, from, to int) string {
	if to <= from {
		return ""
	}
	lead := ""
	for x := from; ; x++ { // a wide character across the left edge leaves a blank
		if c := ansi.Cut(s, x, to); lipgloss.Width(c) <= to-x || x == to {
			s, lead = c, strings.Repeat(" ", x-from)
			break
		}
	}
	return lead + s + "\x1b[m" + strings.Repeat(" ", max(0, to-from-len(lead)-lipgloss.Width(s)))
}
