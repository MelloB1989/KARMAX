package tui

import (
	"fmt"
	"image/color"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// sideMin is the narrowest diff pane (inside its box) that is drawn side
// by side; a narrower one is unified.
const sideMin = 80

// drow is a row of a file's diff: a hunk's @@ line, or its line l (and,
// side by side, line r on the right; -1 for none).
type drow struct {
	hunk int
	head bool
	l, r int
}

// sideBySide: the diff is drawn side by side, wanted and wide enough.
func (v *DiffView) sideBySide() bool { return v.side && v.lastW >= sideMin }

// rows is the selected file's rows.
func (v *DiffView) rows(c *Ctx) []drow {
	return v.fileRows(c, v.Shown(), v.file)
}

// fileRows is file i's rows, as drawn now.
func (v *DiffView) fileRows(c *Ctx, d *fleetapi.Diff, i int) []drow {
	if d == nil || i >= len(d.Files) {
		return nil
	}
	side := v.sideBySide()
	var out []drow
	for hi, h := range d.Files[i].Hunks {
		out = append(out, drow{hunk: hi, head: true, l: -1, r: -1})
		if !side {
			for li := range h.Lines {
				out = append(out, drow{hunk: hi, l: li, r: -1})
			}
			continue
		}
		// Side by side, a run of removed lines faces the added run after it.
		// A no-newline marker stays on the side of the line before it.
		in := func(li int, kind byte) bool {
			k := h.Lines[li].Kind
			return k == kind || k == '\\' && li > 0 && h.Lines[li-1].Kind == kind
		}
		for li := 0; li < len(h.Lines); {
			if k := h.Lines[li].Kind; k != '-' && k != '+' {
				out = append(out, drow{hunk: hi, l: li, r: li})
				li++
				continue
			}
			var dels, adds []int
			for ; li < len(h.Lines) && in(li, '-'); li++ {
				dels = append(dels, li)
			}
			for ; li < len(h.Lines) && in(li, '+'); li++ {
				adds = append(adds, li)
			}
			for j := range max(len(dels), len(adds)) {
				r := drow{hunk: hi, l: -1, r: -1}
				if j < len(dels) {
					r.l = dels[j]
				}
				if j < len(adds) {
					r.r = adds[j]
				}
				out = append(out, r)
			}
		}
	}
	return out
}

// rowText is a row's plain text, to search.
func rowText(f fleetapi.FileDiff, r drow) string {
	h := f.Hunks[r.hunk]
	if r.head {
		return h.Header
	}
	var s []string
	for _, i := range []int{r.l, r.r} {
		if i >= 0 {
			s = append(s, h.Lines[i].Text)
		}
	}
	return strings.Join(s, "\n")
}

// hlCache is the highlighted lines of the files drawn, by file, hunk and
// line; it is kept while the diff and the theme stay.
type hlCache struct {
	d     *fleetapi.Diff
	dark  bool
	files map[int][][]string
}

// lines is file i's lines, highlighted: each side of a hunk is coloured
// as a whole, so a construct that spans lines keeps its colours.
func (hc *hlCache) lines(d *fleetapi.Diff, i int, dark bool) [][]string {
	if hc.d != d || hc.dark != dark || hc.files == nil {
		*hc = hlCache{d: d, dark: dark, files: map[int][][]string{}}
	}
	if out, ok := hc.files[i]; ok {
		return out
	}
	f := d.Files[i]
	out := make([][]string, len(f.Hunks))
	for hi, h := range f.Hunks {
		out[hi] = make([]string, len(h.Lines))
		for _, side := range []byte{'-', '+'} {
			var idx []int
			var text []string
			for li, l := range h.Lines {
				if l.Kind == ' ' || l.Kind == side {
					idx = append(idx, li)
					text = append(text, visible(l.Text))
				}
			}
			hl := highlight(f.Path, strings.Join(text, "\n"), dark)
			for j, li := range idx {
				if j < len(hl) && len(hl) == len(idx) {
					out[hi][li] = hl[j]
				} else {
					out[hi][li] = plainLines(text[j])[0]
				}
			}
		}
	}
	hc.files[i] = out
	return out
}

// visible is s with what plainLines lets through shown too: \r as ␍
// (a change of line ending stays visible) and C1 controls as ·.
func visible(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\r':
			return '␍'
		case r >= 0x80 && r < 0xa0:
			return '·'
		}
		return r
	}, s)
}

// clean is s on one line, safe to draw: control bytes and escapes shown,
// never sent, as plainLines does, and a newline as ␤.
func clean(s string) string {
	parts := strings.Split(visible(s), "\n")
	for i, p := range parts {
		parts[i] = plainLines(p)[0]
	}
	return strings.Join(parts, "␤")
}

// Tints of added and removed lines.
func diffTints(t *Theme) (add, del string) {
	if t.Dark {
		return bgSGR(lipgloss.Color("#0F2A1A")), bgSGR(lipgloss.Color("#33141A"))
	}
	return bgSGR(lipgloss.Color("#E3F6E8")), bgSGR(lipgloss.Color("#FBE6E6"))
}

func bgSGR(c color.Color) string {
	r, g, b, _ := c.RGBA()
	return fmt.Sprintf("\x1b[48;2;%d;%d;%dm", r>>8, g>>8, b>>8)
}

// tinted is s (which may hold ANSI styles) cut and padded to w cells, on
// background bg throughout ("" for none).
func tinted(s string, w int, bg string) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) > w {
		s = ansi.Truncate(s, w, "…")
	}
	pad := strings.Repeat(" ", max(0, w-lipgloss.Width(s)))
	if bg == "" {
		return s + "\x1b[0m" + pad
	}
	return bg + strings.ReplaceAll(s, "\x1b[0m", "\x1b[0m"+bg) + pad + "\x1b[0m"
}

func (v *DiffView) View(c *Ctx, w, h int) string {
	t := c.Theme
	if w < 20 || h < 4 {
		return fillBody(nil, w, h)
	}
	d := v.Shown()
	if d == nil {
		msg := "no diff to show"
		if v.loading != "" {
			msg = "loading the diff…"
		}
		return centerNote(t, msg, w, h)
	}
	if v.file >= len(d.Files) {
		v.file = max(0, len(d.Files)-1)
	}
	lw := min(44, max(24, w*3/10))
	switch {
	case w < 60 && v.onFiles:
		return strings.Join(v.leftPane(c, d, w, h), "\n")
	case w < 60:
		return strings.Join(v.diffPane(c, d, w, h), "\n")
	}
	left, right := v.leftPane(c, d, lw, h), v.diffPane(c, d, w-lw, h)
	out := make([]string, h)
	for i := range out {
		out[i] = left[i] + right[i]
	}
	return strings.Join(out, "\n")
}

// leftPane is the timeline over the file list, w×h.
func (v *DiffView) leftPane(c *Ctx, d *fleetapi.Diff, w, h int) []string {
	t := c.Theme
	var out []string
	if len(v.items) > 0 {
		th := min(len(v.items)+2, max(3, h/3))
		body := make([]string, 0, len(v.items))
		for i, it := range v.items {
			mark, st := "  ", t.Muted
			if i == v.at {
				mark, st = t.Selected.Render("▸ "), t.Strong
			}
			glyph := map[string]string{fleetapi.TimelineBase: "◆", fleetapi.TimelineCommit: "●", fleetapi.TimelineSnapshot: "◌"}[it.Kind]
			gc := map[string]color.Color{fleetapi.TimelineBase: t.Dim, fleetapi.TimelineCommit: t.Amber, fleetapi.TimelineSnapshot: t.Cyan}[it.Kind]
			short := it.Short
			if len(short) > 7 {
				short = short[:7]
			}
			if w < 30 {
				short = ""
			} else {
				short += " "
			}
			age := Since(c.Now, it.At)
			text := Fit(mark+lipgloss.NewStyle().Foreground(gc).Render(glyph)+" "+t.Muted.Render(clean(short))+st.Render(clean(it.Subject)), max(0, w-3-len(age)))
			body = append(body, text+" "+t.Muted.Render(age))
		}
		top := keepInView(0, v.at, len(body), th-2)
		out = tileBox(t, t.Title.Render("Timeline"), t.Line, false, body[top:], w, th)
	}
	fh := h - len(out)
	add, del := d.Totals()
	title := t.Title.Render(fmt.Sprintf("Files %d ", len(d.Files))) + addDel(t, add, del)
	var body []string
	for i, f := range d.Files {
		counts := addDel(t, f.Added, f.Deleted)
		if f.Status == fleetapi.DiffBinary {
			counts = t.Muted.Render("bin")
		}
		cw := lipgloss.Width(counts)
		name := leftCut(clean(f.Path), max(1, w-2-4-cw-1))
		st := lipgloss.NewStyle().Foreground(t.Text)
		mark := "  "
		if i == v.file {
			st, mark = t.Selected, t.Selected.Render("▸ ")
		}
		row := mark + statusMark(t, f.Status) + " " + st.Render(name)
		body = append(body, Fit(row, max(0, w-2-cw))+counts)
	}
	if d.Truncated {
		body = append(body, lipgloss.NewStyle().Foreground(t.Amber).Render("  … cut at the size cap"))
	}
	if len(d.Files) == 0 {
		body = append(body, t.Muted.Render("  no changes"))
	}
	v.fileOff = keepInView(v.fileOff, v.file, len(body), fh-2)
	frame := t.Line
	if v.onFiles {
		frame = t.Amber
	}
	return append(out, tileBox(t, title, frame, v.onFiles, body[min(v.fileOff, len(body)):], w, fh)...)
}

// diffPane is the selected file's diff in a box, w×h, its last row a
// status line (or the search field).
func (v *DiffView) diffPane(c *Ctx, d *fleetapi.Diff, w, h int) []string {
	t := c.Theme
	iw, ih := w-2, h-3
	v.lastW, v.lastH = iw, ih
	frame := t.Line
	if !v.onFiles {
		frame = t.Amber
	}
	if len(d.Files) == 0 {
		return tileBox(t, t.Title.Render("Diff"), frame, !v.onFiles, v.paneFoot(c, d, nil, iw, ih), w, h)
	}
	f := d.Files[v.file]
	title := statusMark(t, f.Status) + " " + t.Title.Render(clean(f.Path))
	if f.OldPath != "" && f.OldPath != f.Path {
		title += t.Muted.Render(" ← " + clean(f.OldPath))
	}
	rows := v.rows(c)
	v.off = max(0, min(v.off, len(rows)-1))
	var body []string
	switch {
	case f.Status == fleetapi.DiffBinary:
		body = []string{"", t.Muted.Render("  binary file: no text to show")}
	case len(f.Hunks) == 0:
		body = []string{"", t.Muted.Render("  " + noText(f))}
	default:
		hl := v.hl.lines(d, v.file, t.Dark)
		gw := numWidth(f)
		for _, r := range rows[v.off:min(len(rows), v.off+ih)] {
			body = append(body, v.drawRow(t, f, hl, r, gw, iw))
		}
	}
	return tileBox(t, title, frame, !v.onFiles, v.paneFoot(c, d, body, iw, ih), w, h)
}

// paneFoot is body padded to ih rows with the status line under it.
func (v *DiffView) paneFoot(c *Ctx, d *fleetapi.Diff, body []string, iw, ih int) []string {
	t := c.Theme
	for len(body) < ih {
		body = append(body, "")
	}
	if v.searching {
		v.search.SetWidth(max(1, iw-2))
		return append(body, v.search.View())
	}
	src := "committed"
	if d == v.worktree {
		src = "uncommitted"
	} else if v.at < len(v.items) {
		src = v.items[v.at].Short
		if len(src) > 7 {
			src = src[:7]
		}
		src = "at " + clean(src)
	}
	mode := "unified"
	if v.sideBySide() {
		mode = "side by side"
	} else if v.side {
		mode = "unified (too narrow for side by side)"
	}
	left := t.Muted.Render(src + " · " + mode)
	switch {
	case v.loading != "":
		left = lipgloss.NewStyle().Foreground(t.Cyan).Render("loading " + clean(shortRef(v.loading)) + "…")
	case v.loadErr != "":
		left = t.Danger.Render(clean(v.loadErr))
	case v.note != "":
		left = lipgloss.NewStyle().Foreground(t.Amber).Render(clean(v.note))
		v.note = ""
	}
	pos := ""
	if n := len(v.rows(c)); n > 0 {
		pos = fmt.Sprintf("%d/%d", min(n, v.off+1), n)
	}
	return append(body, Fit(left, max(0, iw-len(pos)-1))+" "+t.Muted.Render(pos))
}

// drawRow is a row of the diff, iw wide.
func (v *DiffView) drawRow(t *Theme, f fleetapi.FileDiff, hl [][]string, r drow, gw, iw int) string {
	h := f.Hunks[r.hunk]
	if r.head {
		at := fmt.Sprintf("@@ -%d,%d +%d,%d @@", h.OldStart, h.OldLines, h.NewStart, h.NewLines)
		s := lipgloss.NewStyle().Foreground(t.Cyan).Render(at)
		if h.Header != "" {
			s += " " + t.Muted.Render(clean(h.Header))
		}
		return Fit(s, iw)
	}
	add, del := diffTints(t)
	half := func(li int, which byte, w int) string {
		if li < 0 {
			return t.Muted.Render(strings.Repeat(" ", gw)+" ") + tinted("", w-gw-1, "")
		}
		l := h.Lines[li]
		n := l.Old
		if which == '+' {
			n = l.New
		}
		return t.Muted.Render(lineNo(n, gw)+" ") + v.code(t, l, hl[r.hunk][li], w-gw-1, add, del)
	}
	if !v.sideBySide() {
		l := h.Lines[r.l]
		gut := t.Muted.Render(lineNo(l.Old, gw) + " " + lineNo(l.New, gw) + " ")
		return gut + v.code(t, l, hl[r.hunk][r.l], iw-2*gw-2, add, del)
	}
	lw := (iw - 1) / 2
	return half(r.l, '-', lw) + t.Border.Render("│") + half(r.r, '+', iw-1-lw)
}

// code is a line's marker and highlighted text, w wide, tinted by kind.
func (v *DiffView) code(t *Theme, l fleetapi.DiffLine, text string, w int, add, del string) string {
	switch l.Kind {
	case '\\':
		return tinted(t.Muted.Render(clean(`\ `+l.Text)), w, "")
	case '+':
		return tinted(lipgloss.NewStyle().Foreground(t.Green).Render("+")+text, w, add)
	case '-':
		return tinted(lipgloss.NewStyle().Foreground(t.Alert).Render("-")+text, w, del)
	}
	return tinted(" "+text, w, "")
}

// numWidth is the digits of a file's largest line number.
func numWidth(f fleetapi.FileDiff) int {
	n := 1
	for _, h := range f.Hunks {
		n = max(n, h.OldStart+h.OldLines, h.NewStart+h.NewLines)
	}
	return len(strconv.Itoa(n))
}

// lineNo is n right-aligned in w cells, blank for 0.
func lineNo(n, w int) string {
	if n == 0 {
		return strings.Repeat(" ", w)
	}
	return fmt.Sprintf("%*d", w, n)
}

// addDel is "+a −d", coloured.
func addDel(t *Theme, a, d int) string {
	return lipgloss.NewStyle().Foreground(t.Green).Render("+"+strconv.Itoa(a)) + " " +
		lipgloss.NewStyle().Foreground(t.Alert).Render("−"+strconv.Itoa(d))
}

// statusMark is a file status's letter, coloured.
func statusMark(t *Theme, status string) string {
	switch status {
	case fleetapi.DiffAdded:
		return lipgloss.NewStyle().Foreground(t.Green).Render("A")
	case fleetapi.DiffDeleted:
		return lipgloss.NewStyle().Foreground(t.Alert).Render("D")
	case fleetapi.DiffRenamed:
		return lipgloss.NewStyle().Foreground(t.Violet).Render("R")
	case fleetapi.DiffBinary:
		return t.Muted.Render("B")
	}
	return lipgloss.NewStyle().Foreground(t.Amber).Render("M")
}

// noText says why a file with no hunks has none.
func noText(f fleetapi.FileDiff) string {
	switch f.Status {
	case fleetapi.DiffRenamed:
		return "renamed, the content unchanged"
	case fleetapi.DiffAdded:
		return "a new empty file"
	case fleetapi.DiffDeleted:
		return "an empty file, deleted"
	}
	return "only the file's mode changed"
}

// leftCut is p cut from the left to w cells, keeping its file name.
func leftCut(p string, w int) string {
	if lipgloss.Width(p) <= w {
		return p
	}
	rs := []rune(p)
	for len(rs) > 0 && lipgloss.Width(string(rs))+1 > w {
		rs = rs[1:]
	}
	return "…" + string(rs)
}

// shortRef is a ref's last part, or a sha's first 7.
func shortRef(ref string) string {
	if i := strings.LastIndexByte(ref, '/'); i >= 0 && strings.HasPrefix(ref, "refs/") {
		ref = ref[i+1:]
	}
	if len(ref) == 40 || len(ref) == 64 {
		return ref[:7]
	}
	return ref
}
