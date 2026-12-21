package views

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// View draws the tab in exactly w×h cells.
func (m *Model) View(w, h int) (out string) {
	if w <= 0 || h <= 0 {
		return ""
	}
	m.lastW, m.lastH = w, h
	m.renderErr = nil
	defer func() {
		if p := recover(); p != nil {
			m.renderErr = fmt.Errorf("render failed: %v", p)
			out = m.errorPanel(m.renderErr, w, h)
		}
	}()
	if m.bad != nil {
		return m.errorPanel(m.bad, w, h)
	}
	var ae *ApprovalError
	if errors.As(m.fetchErr, &ae) {
		return m.approvalPanel(ae, w, h)
	}
	if !m.have {
		if m.fetchErr != nil {
			return m.errorPanel(m.fetchErr, w, h)
		}
		return fillBody(append(make([]string, h/2), center(m.theme.muted().Render("loading "+m.Title()+"…"), w)), w, h)
	}
	body := h - 1
	var lines []string
	switch m.spec.Layout {
	case "board":
		lines = m.board(w, body)
	case "markdown":
		lines = m.markdown(w, body)
	case "log":
		lines = m.log(w, body)
	case "spark":
		lines = m.sparks(w, body)
	case "split":
		lines = m.split(w, body)
	case "list":
		lines = m.window(m.listLines(w), body)
	case "kv":
		lines = m.window(m.kvLines(w), body)
	default:
		lines = m.table(w, body)
	}
	return fillBody(append(padTo(lines, body), m.status(w)), w, h)
}

func padTo(lines []string, h int) []string {
	if len(lines) > h {
		return lines[:h]
	}
	return append(lines, make([]string, h-len(lines))...)
}

func center(s string, w int) string {
	return strings.Repeat(" ", max(0, (w-lipgloss.Width(s))/2)) + s
}

// errorPanel is an error, and the spec it came from, drawn in the tab.
func (m *Model) errorPanel(err error, w, h int) string {
	t := m.theme
	title := "view error"
	if m.spec != nil {
		title = m.Title() + ": " + title
		if m.bad == nil {
			title = m.Title() + ": fetch failed"
		}
	}
	lines := []string{"", " " + t.danger().Render("⚠ "+title), ""}
	for l := range strings.SplitSeq(ansi.Wrap(clean(err.Error()), max(10, w-4), " /,"), "\n") {
		lines = append(lines, "  "+t.fg(t.Text).Render(l))
	}
	lines = append(lines, "", "  "+t.muted().Render("spec  ")+t.fg(t.Text).Render(clean(m.path)))
	hint := "fix the file; the tab reloads it"
	if m.bad == nil {
		hint = "r retries"
	}
	lines = append(lines, "  "+t.muted().Render(hint))
	return fillBody(lines, w, h)
}

// approvalPanel is a command fleetd runs only once the operator approves
// it: the command, and where its approval is.
func (m *Model) approvalPanel(e *ApprovalError, w, h int) string {
	t := m.theme
	head, hint := t.fg(t.Amber).Bold(true).Render("⏳ "+m.Title()+": waiting for approval"),
		fmt.Sprintf("the operator decides it: fleetctl approve %d; the view refreshes on its own", e.Approval)
	if e.Denied {
		head, hint = t.danger().Render("⚠ "+m.Title()+": command denied"), "change the command to ask again"
		if e.Note != "" {
			hint = clean(e.Note) + "; " + hint
		}
	}
	lines := []string{"", " " + head, "", "  " + t.fg(t.Text).Render("This view runs a command on fleetd's host, in the project's repo:"), ""}
	for l := range strings.SplitSeq(ansi.Wrap(clean(e.Command), max(10, w-6), " /,"), "\n") {
		lines = append(lines, "    "+t.strong().Render(l))
	}
	lines = append(lines, "", "  "+t.muted().Render("spec  ")+t.fg(t.Text).Render(clean(m.path)), "  "+t.muted().Render(hint))
	return fillBody(lines, w, h)
}

// status is the bottom line: counts and filter on the left, freshness or
// the last error on the right.
func (m *Model) status(w int) string {
	t := m.theme
	n := fmt.Sprintf("%d rows", len(m.shown))
	if m.textual() {
		n = fmt.Sprintf("%d lines", m.textLines())
	} else if len(m.shown) != len(m.rows.Items) {
		n = fmt.Sprintf("%d of %d rows", len(m.shown), len(m.rows.Items))
	}
	left := " " + t.muted().Render(n)
	switch {
	case m.filtering:
		left += "  " + t.selected().Render("/") + t.fg(t.Text).Render(m.filter) + t.selected().Render("▏")
	case m.filter != "":
		left += "  " + t.muted().Render("filter ") + t.fg(t.Text).Render(m.filter) + t.muted().Render(" (esc clears)")
	}
	var right string
	switch {
	case m.fetchErr != nil:
		right = t.danger().Render("⚠ ") + t.fg(t.Alert).Render(clean(firstLine(m.fetchErr.Error()))) +
			t.muted().Render(" · data from "+agoOrNever(m.now(), m.goodAt()))
	case m.loading:
		right = t.muted().Render("refreshing…")
	default:
		right = t.muted().Render("updated " + agoOrNever(m.now(), m.fetched))
	}
	right += " "
	room := w - lipgloss.Width(left) - 1
	if lipgloss.Width(right) > room {
		right = ansi.Truncate(right, max(0, room), "…")
	}
	return left + strings.Repeat(" ", max(1, w-lipgloss.Width(left)-lipgloss.Width(right))) + right
}

func (m *Model) goodAt() time.Time {
	if !m.have {
		return time.Time{}
	}
	return m.fetched
}

func agoOrNever(now, at time.Time) string {
	if at.IsZero() {
		return "never"
	}
	return age(now.Sub(at)) + " ago"
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return l
}

// cell is v shown in col's format in w cells.
func (m *Model) cell(col Column, v any, w int) string {
	t := m.theme
	none := t.muted().Render("—")
	var s string
	switch col.Format {
	case "age":
		d, ok := m.duration(v)
		if !ok {
			return none
		}
		s = age(d)
	case "bytes":
		f, ok := number(v)
		if !ok {
			return none
		}
		s = bytesStr(f)
	case "count":
		f, ok := number(v)
		if !ok {
			return none
		}
		s = count(f)
	case "bar":
		f, ok := number(v)
		if !ok {
			return none
		}
		lbl := fmt.Sprintf("%3.0f%%", math.Max(-99, math.Min(f, 999)))
		if w < 8 {
			return lbl
		}
		return bar(t, f, w-len(lbl)-1) + " " + t.fg(t.Text).Render(lbl)
	case "spark":
		vs := numbers(v)
		if len(vs) == 0 {
			return none
		}
		return spark(t, vs, w, t.Cyan)
	case "badge":
		s = clean(Text(v))
		if s == "" {
			return none
		}
		return t.fg(t.badge(s)).Bold(true).Render(s)
	case "time":
		tm, ok := asTime(v)
		if !ok {
			return none
		}
		tm = tm.Local()
		now := m.now().Local()
		if y1, m1, d1 := tm.Date(); y1 == now.Year() && m1 == now.Month() && d1 == now.Day() {
			s = tm.Format("15:04")
		} else {
			s = tm.Format("Jan 02 15:04")
		}
	default:
		if v == nil {
			return ""
		}
		s = clean(Text(v))
	}
	return t.fg(t.Text).Render(s)
}

// duration is v as an age: seconds, a Go duration or a time it has been
// since.
func (m *Model) duration(v any) (time.Duration, bool) {
	if s, ok := v.(string); ok {
		if d, err := time.ParseDuration(s); err == nil {
			return d, true
		}
		if tm, ok := asTime(s); ok {
			return m.now().Sub(tm), true
		}
	}
	if tm, ok := v.(time.Time); ok {
		return m.now().Sub(tm), !tm.IsZero()
	}
	f, ok := number(v)
	if !ok || math.Abs(f) > 1e12 {
		return 0, false
	}
	return time.Duration(f * float64(time.Second)), true
}

func asTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case time.Time:
		return x, !x.IsZero()
	case string:
		for _, l := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02"} {
			if tm, err := time.Parse(l, x); err == nil {
				return tm, !tm.IsZero()
			}
		}
		return time.Time{}, false
	}
	if f, ok := number(v); ok && f > 0 && f < 1e11 {
		return time.Unix(int64(f), 0), true
	}
	return time.Time{}, false
}

func numbers(v any) []float64 {
	xs, ok := v.([]any)
	if !ok {
		if s, isStr := v.(string); isStr {
			for f := range strings.FieldsFuncSeq(s, func(r rune) bool { return r == ',' || r == ' ' }) {
				xs = append(xs, f)
			}
		}
	}
	var out []float64
	for _, x := range xs {
		if f, ok := number(x); ok {
			out = append(out, f)
		}
	}
	return out
}

// widths sizes cols to w cells with one-cell gaps: fixed widths as given,
// the others to their content, shrunk widest first; columns that still do
// not fit are dropped.
func (m *Model) widths(cols []Column, w int) ([]Column, []int) {
	c := &m.wCache
	if c.w != int64(w) || c.gen != m.gen || c.ws == nil {
		c.cols, c.ws = m.measure(cols, w)
		c.w, c.gen = int64(w), m.gen
	}
	return c.cols, c.ws
}

func (m *Model) measure(cols []Column, w int) ([]Column, []int) {
	ws := make([]int, len(cols))
	for i, c := range cols {
		switch {
		case c.Width > 0:
			ws[i] = c.Width
			continue
		case c.Format == "bar" || c.Format == "spark":
			ws[i] = 14
			continue
		}
		n := lipgloss.Width(c.Title)
		for j, r := range m.shown {
			if j >= 500 {
				break
			}
			n = max(n, lipgloss.Width(m.cell(c, Lookup(r, c.Field), 40)))
		}
		ws[i] = min(n, 40)
	}
	total := func() int {
		s := len(ws) - 1
		for _, x := range ws {
			s += x
		}
		return s
	}
	for total() > w {
		big := -1
		for i, c := range cols {
			if c.Width == 0 && ws[i] > 6 && (big < 0 || ws[i] > ws[big]) {
				big = i
			}
		}
		if big < 0 {
			break
		}
		ws[big]--
	}
	for total() > w && len(ws) > 1 {
		cols, ws = cols[:len(cols)-1], ws[:len(ws)-1]
	}
	if len(ws) == 1 {
		ws[0] = min(ws[0], w)
	}
	if len(ws) > 0 && cols[len(cols)-1].Width == 0 && cols[len(cols)-1].Align == "left" {
		ws[len(ws)-1] += max(0, w-total())
	}
	return cols, ws
}

func (m *Model) row(cols []Column, ws []int, r Row) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		s := m.cell(c, Lookup(r, c.Field), ws[i])
		if c.Align == "right" {
			parts[i] = fitRight(s, ws[i])
		} else {
			parts[i] = fit(s, ws[i])
		}
	}
	return strings.Join(parts, " ")
}

// line is a drawn line and the shown row it belongs to (-1: none). draw,
// when set, draws s only if the line is in view.
type line struct {
	s    string
	row  int
	draw func() string
}

// window is lines cut to h, scrolled to keep the selected row's first line
// in view, with the selection marked.
func (m *Model) window(ls []line, h int) []string {
	first, last := -1, -1
	for i, l := range ls {
		if l.row == m.sel {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	if first >= 0 {
		m.off = keepInView(m.off, last, len(ls), h)
		m.off = keepInView(m.off, first, len(ls), h)
	} else {
		m.off = max(0, min(m.off, len(ls)-h))
	}
	var out []string
	for i := m.off; i < len(ls) && len(out) < h; i++ {
		l := ls[i]
		mark := "  "
		if l.row == m.sel && l.row >= 0 {
			mark = m.theme.selected().Render("▌ ")
		}
		if l.draw != nil {
			l.s = l.draw()
		}
		out = append(out, mark+l.s)
	}
	return out
}

// groupHead is a group's header line, when row i starts one.
func (m *Model) groupHead(i int) (string, bool) {
	if m.groups == nil || i > 0 && m.groups[i] == m.groups[i-1] {
		return "", false
	}
	n := 0
	for j := i; j < len(m.groups) && m.groups[j] == m.groups[i]; j++ {
		n++
	}
	g := m.groups[i]
	if g == "" {
		g = "(none)"
	}
	return m.theme.selected().Render("▾ "+g) + m.theme.muted().Render(fmt.Sprintf(" (%d)", n)), true
}

func (m *Model) empty(w int) []string {
	msg := "no rows"
	if m.filter != "" || m.spec.where != nil {
		msg = "no rows match"
	}
	return []string{"", center(m.theme.muted().Render(msg), w)}
}

func (m *Model) table(w, h int) []string {
	cols, ws := m.widths(m.cols, w-2)
	var head []string
	for i, c := range cols {
		s := m.theme.muted().Bold(true).Render(clean(c.Title))
		if c.Align == "right" {
			head = append(head, fitRight(s, ws[i]))
		} else {
			head = append(head, fit(s, ws[i]))
		}
	}
	out := []string{"  " + strings.Join(head, " ")}
	if len(m.shown) == 0 {
		return append(out, m.empty(w)...)
	}
	var ls []line
	for i, r := range m.shown {
		if g, ok := m.groupHead(i); ok {
			ls = append(ls, line{s: g, row: -1})
		}
		ls = append(ls, line{row: i, draw: func() string { return m.row(cols, ws, r) }})
	}
	return append(out, m.window(ls, h-1)...)
}

func (m *Model) listLines(w int) []line {
	if len(m.shown) == 0 {
		return []line{{row: -1}, {s: center(m.theme.muted().Render("no rows"), w-2), row: -1}}
	}
	t := m.theme
	var ls []line
	for i, r := range m.shown {
		if g, ok := m.groupHead(i); ok {
			ls = append(ls, line{s: g, row: -1})
		}
		ls = append(ls, line{row: i, draw: func() string {
			var s string
			for j, c := range m.cols {
				v := m.cell(c, Lookup(r, c.Field), 16)
				if ansi.Strip(v) == "" || ansi.Strip(v) == "—" {
					continue
				}
				switch {
				case j == 0:
					s = t.strong().Render(ansi.Strip(v))
				case s == "":
					s = v
				default:
					s += t.muted().Render(" · ") + v
				}
			}
			return s
		}})
	}
	return ls
}

func (m *Model) kvLines(w int) []line {
	if len(m.shown) == 0 {
		return []line{{row: -1}, {s: center(m.theme.muted().Render("no rows"), w-2), row: -1}}
	}
	kw := 0
	for _, c := range m.cols {
		kw = max(kw, lipgloss.Width(clean(c.Title)))
	}
	kw = min(kw, max(8, w/3))
	var ls []line
	for i, r := range m.shown {
		if g, ok := m.groupHead(i); ok {
			ls = append(ls, line{s: g, row: -1})
		}
		if i > 0 && len(m.cols) > 1 {
			ls = append(ls, line{row: -1})
		}
		for _, c := range m.cols {
			ls = append(ls, line{row: i, draw: func() string {
				k := m.theme.muted().Render(fit(clean(c.Title), kw))
				return k + "  " + m.cell(c, Lookup(r, c.Field), max(4, w-kw-4))
			}})
		}
	}
	return ls
}

type lane struct {
	name string
	rows []Row
}

// lanes is the board's lanes: board.order first, then the rest by name.
func (m *Model) lanes() []lane {
	by := map[string][]Row{}
	for _, r := range m.shown {
		k := clean(Text(Lookup(r, m.spec.Board.By)))
		by[k] = append(by[k], r)
	}
	var out []lane
	for _, k := range m.spec.Board.Order {
		out = append(out, lane{name: k, rows: by[k]})
	}
	for _, k := range sortedKeys(by) {
		if !slices.Contains(m.spec.Board.Order, k) {
			out = append(out, lane{name: k, rows: by[k]})
		}
	}
	return out
}

func (m *Model) board(w, h int) []string {
	t := m.theme
	lanes := m.lanes()
	if h <= 0 {
		return nil
	}
	if len(lanes) == 0 {
		return m.empty(w)
	}
	m.lane = max(0, min(m.lane, len(lanes)-1))
	for len(m.laneSel) < len(lanes) {
		m.laneSel = append(m.laneSel, 0)
	}
	perLane := max(1, min(len(lanes), (w+1)/17))
	first := max(0, min(m.lane-perLane/2, len(lanes)-perLane))
	shown := lanes[first : first+perLane]
	lw := (w - (perLane - 1)) / perLane
	var cardCols []Column
	for _, c := range m.cols {
		if c.Field != m.spec.Board.By {
			cardCols = append(cardCols, c)
		}
	}
	cols := make([][]string, len(shown))
	for li, l := range shown {
		idx := first + li
		sel := min(m.laneSel[idx], max(0, len(l.rows)-1))
		m.laneSel[idx] = sel
		name := l.name
		if name == "" {
			name = "(none)"
		}
		head := t.fg(t.badge(l.name)).Bold(true).Render(name) + t.muted().Render(fmt.Sprintf(" %d", len(l.rows)))
		under := strings.Repeat("─", lw)
		if idx == m.lane {
			under = strings.Repeat("━", lw)
		}
		col := []string{head, t.fg(t.badge(l.name)).Render(under)}
		const cardH = 2
		fitN := max(1, (h-2)/(cardH+1))
		off := max(0, sel-fitN+1)
		for ri := off; ri < len(l.rows) && len(col)+cardH <= h; ri++ {
			r := l.rows[ri]
			var title, rest string
			for j, c := range cardCols {
				v := m.cell(c, Lookup(r, c.Field), lw-2)
				if j == 0 {
					title = ansi.Strip(v)
					continue
				}
				if s := ansi.Strip(v); s == "" || s == "—" {
					continue
				}
				if rest != "" {
					rest += t.muted().Render(" · ")
				}
				rest += v
			}
			edge := t.fg(t.Line).Render("│ ")
			ts := t.fg(t.Text).Render(title)
			if idx == m.lane && ri == sel {
				edge = t.selected().Render("▌ ")
				ts = t.selected().Render(title)
			}
			col = append(col, edge+fit(ts, lw-2), edge+fit(rest, lw-2), "")
		}
		if len(l.rows) == 0 {
			col = append(col, t.muted().Render("  —"))
		}
		cols[li] = col
	}
	out := make([]string, h)
	for i := range out {
		parts := make([]string, len(cols))
		for li, c := range cols {
			s := ""
			if i < len(c) {
				s = c[i]
			}
			parts[li] = fit(s, lw)
		}
		out[i] = strings.Join(parts, " ")
	}
	if first > 0 || first+perLane < len(lanes) {
		out[0] = fit(out[0], w-4) + t.muted().Render(fmt.Sprintf("%d/%d", m.lane+1, len(lanes)))
	}
	return out
}

func (m *Model) textLines() int {
	if m.spec.Layout == "markdown" {
		return len(m.mdCache)
	}
	return len(m.logLines())
}

func (m *Model) markdown(w, h int) []string {
	// a fetch renders markdown text ahead at the last width; this draws
	// only after a resize, or for rows shown as markdown
	key := [2]int64{int64(w), m.mdGen()}
	if m.mdCache == nil || m.mdCacheFor != key {
		src := m.rows.Text
		if src == "" && len(m.rows.Items) > 0 {
			var b strings.Builder
			for _, r := range m.shown {
				for _, c := range m.cols {
					fmt.Fprintf(&b, "- **%s**: %s\n", clean(c.Title), clean(Text(Lookup(r, c.Field))))
				}
				b.WriteString("\n")
				if b.Len() > MaxMarkdown {
					break
				}
			}
			src = b.String()
		}
		m.mdCache, m.mdCacheFor = renderMarkdown(capMarkdown(src), w, m.theme.Dark), key
	}
	m.scroll = max(0, min(m.scroll, len(m.mdCache)-h))
	return m.mdCache[m.scroll:min(len(m.mdCache), m.scroll+h)]
}

// MaxMarkdown is how much markdown a view renders; the rest is cut.
const MaxMarkdown = 256 << 10

func capMarkdown(s string) string {
	if len(s) > MaxMarkdown {
		s = strings.ToValidUTF8(s[:MaxMarkdown], "") + "\n\n… (cut at 256 KiB)\n"
	}
	return stripControls(s)
}

func (m *Model) mdGen() int64 {
	if m.rows.Text != "" {
		return m.dataGen
	}
	return m.gen
}

func renderMarkdown(md string, w int, dark bool) []string {
	style := "light"
	if dark {
		style = "dark"
	}
	var lines []string
	if r, err := glamour.NewTermRenderer(glamour.WithStandardStyle(style), glamour.WithWordWrap(max(20, w-2))); err == nil {
		if out, err := r.Render(md); err == nil {
			lines = strings.Split(strings.TrimRight(out, "\n"), "\n")
			for len(lines) > 0 && strings.TrimSpace(ansi.Strip(lines[0])) == "" {
				lines = lines[1:]
			}
			return lines
		}
	}
	for l := range strings.SplitSeq(md, "\n") {
		lines = append(lines, " "+clean(l))
	}
	return lines
}

// stripControls drops ANSI and control bytes from multi-line text, keeping
// its newlines and tabs.
func stripControls(s string) string {
	s = ansi.Strip(s)
	return strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return -1
		}
		return r
	}, s)
}

func (m *Model) logLines() []string {
	if m.logCache != nil && m.logFor == m.gen {
		return m.logCache
	}
	if len(m.shown) == 0 && m.rows.Text == "" {
		return nil
	}
	out := []string{}
	for _, r := range m.shown {
		if l, ok := r["line"]; ok && len(r) == 1 {
			out = append(out, clean(Text(l)))
			continue
		}
		var parts []string
		for _, c := range m.cols {
			if s := ansi.Strip(m.cell(c, Lookup(r, c.Field), 40)); s != "" {
				parts = append(parts, s)
			}
		}
		out = append(out, strings.Join(parts, "  "))
	}
	m.logCache, m.logFor = out, m.gen
	return out
}

func (m *Model) log(w, h int) []string {
	ls := m.logLines()
	if len(ls) == 0 {
		return m.empty(w)
	}
	most := max(0, len(ls)-h)
	if m.follow {
		m.scroll = most
	}
	m.scroll = max(0, min(m.scroll, most))
	if m.scroll == most {
		m.follow = true
	}
	var out []string
	for _, l := range ls[m.scroll:min(len(ls), m.scroll+h)] {
		out = append(out, " "+m.theme.fg(m.theme.Text).Render(l))
	}
	return out
}

// sparks draws each numeric column over the shown rows as a sparkline.
func (m *Model) sparks(w, h int) []string {
	t := m.theme
	type series struct {
		title string
		vs    []float64
	}
	var ss []series
	for _, c := range m.cols {
		var vs []float64
		if c.Format == "spark" && len(m.shown) == 1 {
			vs = numbers(Lookup(m.shown[0], c.Field))
		} else {
			for _, r := range m.shown {
				if f, ok := number(Lookup(r, c.Field)); ok {
					vs = append(vs, f)
				}
			}
		}
		if len(vs) > 0 && len(vs) >= len(m.shown)/2 {
			ss = append(ss, series{clean(c.Title), vs})
		}
	}
	if len(ss) == 0 {
		return []string{"", center(t.muted().Render("no numeric columns to draw"), w)}
	}
	colors := []func() lipgloss.Style{
		func() lipgloss.Style { return t.fg(t.Cyan) }, func() lipgloss.Style { return t.fg(t.Amber) },
		func() lipgloss.Style { return t.fg(t.Violet) }, func() lipgloss.Style { return t.fg(t.Green) },
	}
	var ls []line
	for i, s := range ss {
		lo, hi := slices.Min(s.vs), slices.Max(s.vs)
		last := s.vs[len(s.vs)-1]
		head := t.strong().Render(s.title) + t.muted().Render(fmt.Sprintf("  last %s  min %s  max %s", count(last), count(lo), count(hi)))
		c := colors[i%len(colors)]().GetForeground()
		ls = append(ls, line{s: head, row: i}, line{s: spark(t, s.vs, w-4, c), row: i}, line{row: -1})
	}
	m.sel = min(m.sel, len(ss)-1)
	return m.window(ls, h)
}

func (m *Model) split(w, h int) []string {
	lw := w * 11 / 20
	rw := w - lw - 1
	left := m.table(lw, h)
	var right []string
	if r := m.selected(); r != nil && len(m.cols) > 0 {
		fields := m.rows.Columns
		kw := 0
		for _, f := range fields {
			kw = max(kw, lipgloss.Width(f))
		}
		kw = min(kw, max(6, rw/3))
		right = append(right, " "+m.theme.strong().Render(clean(Text(Lookup(r, m.cols[0].Field)))), "")
		for _, f := range fields {
			v := Lookup(r, f)
			col := Column{Field: f, Format: "text"}
			if _, ok := v.([]any); ok {
				col.Format = "text"
			}
			right = append(right, " "+m.theme.muted().Render(fit(clean(f), kw))+" "+m.cell(col, v, rw-kw-2))
		}
	}
	sep := m.theme.fg(m.theme.Line).Render("│")
	out := make([]string, h)
	for i := range out {
		l, r := "", ""
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		out[i] = fit(l, lw) + sep + fit(r, rw)
	}
	return out
}
