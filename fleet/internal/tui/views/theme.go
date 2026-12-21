package views

import (
	"fmt"
	"hash/fnv"
	"image/color"
	"math"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Theme is the few colors a view draws with. The TUI passes its own
// (tui.Theme has the same field names); views cannot import it.
type Theme struct {
	Dark                                                              bool
	Text, Dim, Line, Amber, Cyan, Alert, Green, Violet, Frost, Ground color.Color
}

// DefaultTheme is the TUI's palette for a dark (or light) terminal.
func DefaultTheme(dark bool) Theme {
	ld := lipgloss.LightDark(dark)
	c := func(light, darkHex string) color.Color { return ld(lipgloss.Color(light), lipgloss.Color(darkHex)) }
	return Theme{
		Dark:   dark,
		Ground: c("#F7F9FB", "#05080C"),
		Line:   c("#97A5B3", "#1B2A38"),
		Amber:  c("#B86E00", "#FFB547"),
		Cyan:   c("#007C82", "#5CE1E6"),
		Text:   c("#1B2733", "#D6E2EC"),
		Dim:    c("#5F7080", "#7F93A6"),
		Alert:  c("#C62828", "#FF5D5D"),
		Frost:  c("#1F6FB2", "#8EC9FF"),
		Green:  c("#2E7D32", "#7BE495"),
		Violet: c("#6A3FB5", "#B79CFF"),
	}
}

func (t Theme) fg(c color.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }
func (t Theme) muted() lipgloss.Style           { return t.fg(t.Dim) }
func (t Theme) strong() lipgloss.Style          { return t.fg(t.Text).Bold(true) }
func (t Theme) selected() lipgloss.Style        { return t.fg(t.Amber).Bold(true) }
func (t Theme) danger() lipgloss.Style          { return t.fg(t.Alert).Bold(true) }

// badge is a value's color: a known state's, else one picked by its hash.
func (t Theme) badge(v string) color.Color {
	switch strings.ToLower(v) {
	case "working", "running", "active", "open", "pending", "review", "warn", "warning":
		return t.Amber
	case "done", "merged", "ok", "pass", "passed", "success", "green", "approved", "complete", "completed":
		return t.Green
	case "failed", "fail", "error", "down", "blocked", "parked", "stuck", "rejected", "red", "denied":
		return t.Alert
	case "queued", "waiting", "idle", "standby":
		return t.Cyan
	case "", "closed", "disabled", "none", "-":
		return t.Dim
	}
	h := fnv.New32a()
	h.Write([]byte(v))
	return []color.Color{t.Cyan, t.Violet, t.Frost, t.Green, t.Amber}[h.Sum32()%5]
}

// Drawing helpers, as the TUI's widgets.go draws them.

func bar(t Theme, pct float64, w int) string {
	if w <= 0 {
		return ""
	}
	p := math.Max(0, math.Min(pct, 100)) / 100
	full := int(math.Round(p * float64(w)))
	c := t.Cyan
	switch {
	case pct >= 90:
		c = t.Alert
	case pct >= 70:
		c = t.Amber
	}
	return t.fg(c).Render(strings.Repeat("█", full)) + t.fg(t.Line).Render(strings.Repeat("░", w-full))
}

var sparks = []rune("▁▂▃▄▅▆▇█")

// spark is a w-cell sparkline of the last w values, scaled to their range.
func spark(t Theme, vs []float64, w int, c color.Color) string {
	if w <= 0 {
		return ""
	}
	if len(vs) > w {
		vs = vs[len(vs)-w:]
	}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, v := range vs {
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	var b strings.Builder
	b.WriteString(strings.Repeat(" ", w-len(vs)))
	for _, v := range vs {
		i := 0
		if hi > lo {
			i = int(math.Round((v - lo) / (hi - lo) * float64(len(sparks)-1)))
		}
		b.WriteRune(sparks[max(0, min(i, len(sparks)-1))])
	}
	return t.fg(c).Render(b.String())
}

func age(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	s := int64(d / time.Second)
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm", s/60)
	case s < 86400:
		if m := (s % 3600) / 60; m > 0 {
			return fmt.Sprintf("%dh%dm", s/3600, m)
		}
		return fmt.Sprintf("%dh", s/3600)
	}
	return fmt.Sprintf("%dd%dh", s/86400, (s%86400)/3600)
}

func bytesStr(n float64) string {
	switch {
	case n >= 10<<30:
		return fmt.Sprintf("%dG", int64(n)>>30)
	case n >= 1<<30:
		return fmt.Sprintf("%.1fG", n/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%dM", int64(n)>>20)
	case n >= 1<<10:
		return fmt.Sprintf("%dK", int64(n)>>10)
	}
	return fmt.Sprintf("%dB", int64(n))
}

func count(n float64) string {
	switch {
	case math.Abs(n) >= 1e9:
		return fmt.Sprintf("%.2fG", n/1e9)
	case math.Abs(n) >= 1e6:
		return fmt.Sprintf("%.2fM", n/1e6)
	case math.Abs(n) >= 1e4:
		return fmt.Sprintf("%.1fk", n/1e3)
	case n == math.Trunc(n):
		return fmt.Sprintf("%d", int64(n))
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", n), "0"), ".")
}

// fit cuts s (which may hold ANSI styles) to w cells, with … when cut, and
// pads it to exactly w.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) > w {
		s = ansi.Truncate(s, w, "…")
	}
	return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s)))
}

// fitRight is fit, padded on the left.
func fitRight(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) > w {
		return fit(s, w)
	}
	return strings.Repeat(" ", w-lipgloss.Width(s)) + s
}

// clean makes untrusted text safe to draw on one line: ANSI and control
// bytes go, tabs become spaces.
func clean(s string) string {
	s = ansi.Strip(s)
	if strings.IndexFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 }) < 0 {
		return s
	}
	s = strings.ReplaceAll(s, "\t", "    ")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r':
			return ' '
		case r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0:
			return -1
		}
		return r
	}, s)
}

// fillBody is lines cut and padded to exactly w×h cells.
func fillBody(lines []string, w, h int) string {
	if h <= 0 {
		return ""
	}
	out := make([]string, h)
	for i := range out {
		if i < len(lines) {
			out[i] = fit(lines[i], w)
		} else {
			out[i] = fit("", w)
		}
	}
	return strings.Join(out, "\n")
}

// keepInView is the offset of a window of h rows out of n that keeps sel in
// view, starting from off.
func keepInView(off, sel, n, h int) int {
	if h <= 0 {
		return 0
	}
	if sel < off {
		off = sel
	}
	if sel >= off+h {
		off = sel - h + 1
	}
	return max(0, min(off, n-h))
}
