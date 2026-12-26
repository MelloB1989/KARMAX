package kit

import "github.com/MelloB1989/karmax/fleet/ext/screen"

// Pager shows text that is longer than its window.
type Pager struct {
	Name  string // its key among the motions
	top   int
	total int
	h     int
}

// Top goes to the first line.
func (p *Pager) Top() { p.top = 0 }

// To puts a line at the top of the window, as far as the text allows.
func (p *Pager) To(line int) { p.top = max(0, line) }

// At is the first line shown.
func (p *Pager) At() int { return p.top }

// AtEnd reports that the last line is shown.
func (p *Pager) AtEnd() bool { return p.top+p.h >= p.total }

// Key handles the keys that scroll.
func (p *Pager) Key(k string) bool {
	switch k {
	case "down", "j":
		p.top++
	case "up", "k":
		p.top--
	case "pgdown", "space", "ctrl+d":
		p.top += max(1, p.h-2)
	case "pgup", "ctrl+u":
		p.top -= max(1, p.h-2)
	case "home":
		p.top = 0
	case "end", "G":
		p.top = p.total
	default:
		return false
	}
	p.top = max(0, min(p.top, p.total-p.h))
	return true
}

// View is the window of h lines on lines.
func (p *Pager) View(c *screen.Ctx, lines []string, w, h int) []string {
	if h <= 0 {
		return nil
	}
	p.total, p.h = len(lines), h
	p.top = max(0, min(p.top, p.total-h))
	top := p.top
	if p.Name != "" {
		top = max(0, min(int(c.Motion.Spring("pager:"+p.Name, float64(top))+0.5), max(0, p.total-h)))
	}
	out := make([]string, h)
	copy(out, lines[top:])
	return More(c.Theme, out, top, p.total, w)
}
