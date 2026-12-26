package tui

import (
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// logoRows is how tall the logo is.
const logoRows = 5

// font is the logo's block letters: all a name may hold (custom.CleanName).
var font = map[rune][logoRows]string{
	'A': {" ████ ", "██  ██", "██████", "██  ██", "██  ██"},
	'B': {"█████ ", "██  ██", "█████ ", "██  ██", "█████ "},
	'C': {" █████", "██    ", "██    ", "██    ", " █████"},
	'D': {"█████ ", "██  ██", "██  ██", "██  ██", "█████ "},
	'E': {"██████", "██    ", "█████ ", "██    ", "██████"},
	'F': {"██████", "██    ", "█████ ", "██    ", "██    "},
	'G': {" █████", "██    ", "██ ███", "██  ██", " █████"},
	'H': {"██  ██", "██  ██", "██████", "██  ██", "██  ██"},
	'I': {"████", " ██ ", " ██ ", " ██ ", "████"},
	'J': {"    ██", "    ██", "    ██", "██  ██", " ████ "},
	'K': {"██  ██", "██ ██ ", "████  ", "██ ██ ", "██  ██"},
	'L': {"██    ", "██    ", "██    ", "██    ", "██████"},
	'M': {"██   ██", "███ ███", "██ █ ██", "██   ██", "██   ██"},
	'N': {"██   ██", "███  ██", "██ █ ██", "██  ███", "██   ██"},
	'O': {" ████ ", "██  ██", "██  ██", "██  ██", " ████ "},
	'P': {"█████ ", "██  ██", "█████ ", "██    ", "██    "},
	'Q': {" ████ ", "██  ██", "██  ██", "██ ███", " █████"},
	'R': {"█████ ", "██  ██", "█████ ", "██ ██ ", "██  ██"},
	'S': {" █████", "██    ", " ████ ", "    ██", "█████ "},
	'T': {"██████", "  ██  ", "  ██  ", "  ██  ", "  ██  "},
	'U': {"██  ██", "██  ██", "██  ██", "██  ██", " ████ "},
	'V': {"██  ██", "██  ██", "██  ██", " ████ ", "  ██  "},
	'W': {"██   ██", "██   ██", "██ █ ██", "███ ███", "██   ██"},
	'X': {"██  ██", " ████ ", "  ██  ", " ████ ", "██  ██"},
	'Y': {"██  ██", " ████ ", "  ██  ", "  ██  ", "  ██  "},
	'Z': {"██████", "   ██ ", "  ██  ", " ██   ", "██████"},
	'0': {" ████ ", "██ ███", "███ ██", "██  ██", " ████ "},
	'1': {" ██ ", "███ ", " ██ ", " ██ ", "████"},
	'2': {"█████ ", "    ██", " ████ ", "██    ", "██████"},
	'3': {"█████ ", "    ██", " ████ ", "    ██", "█████ "},
	'4': {"██  ██", "██  ██", "██████", "    ██", "    ██"},
	'5': {"██████", "██    ", "█████ ", "    ██", "█████ "},
	'6': {" ████ ", "██    ", "█████ ", "██  ██", " ████ "},
	'7': {"██████", "    ██", "   ██ ", "  ██  ", "  ██  "},
	'8': {" ████ ", "██  ██", " ████ ", "██  ██", " ████ "},
	'9': {" ████ ", "██  ██", " █████", "    ██", " ████ "},
	' ': {"   ", "   ", "   ", "   ", "   "},
	'-': {"    ", "    ", "████", "    ", "    "},
}

// wordmark is name in block letters, a column apart, in upper case.
func wordmark(name string) []string {
	out := make([]string, logoRows)
	for i, r := range strings.ToUpper(name) {
		for row, cells := range font[r] {
			if i > 0 {
				out[row] += " "
			}
			out[row] += cells
		}
	}
	return out
}

const (
	splashSub   = "f l e e t c t l"
	splashBy    = "made by "
	splashMaker = "MelloB"
)

// splashes are the opening animations. Each draws the logo's cells at p,
// 0 to 1, and at 1 leaves exactly the logo.
var splashes = []struct {
	name string
	draw func(s *splash, p float64)
}{
	{"decode", (*splash).decode},
	{"particles", (*splash).particles},
	{"neon", (*splash).neon},
	{"rain", (*splash).rain},
	{"radar", (*splash).radar},
}

// pickSplash picks one of n at random, never the one state names, and
// writes its pick there. A state it cannot read or write costs only that.
func pickSplash(state string, n int, intn func(int) int) int {
	last := -1
	if state != "" {
		if b, err := os.ReadFile(state); err == nil {
			if i, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && i >= 0 && i < n {
				last = i
			}
		}
	}
	var i int
	if last < 0 || n < 2 {
		i = intn(n)
	} else if i = intn(n - 1); i >= last {
		i++
	}
	if state != "" {
		_ = os.MkdirAll(filepath.Dir(state), 0o700)
		_ = os.WriteFile(state, []byte(strconv.Itoa(i)+"\n"), 0o600)
	}
	return i
}

// splashFits: the terminal has room for name's whole logo and the caption.
func splashFits(name string, w, h int) bool {
	return w >= max(lipgloss.Width(wordmark(name)[0]), len(splashSub))+2 && h >= logoRows+4
}

// splashView is animation which at frame n; from bootAnim on, the logo.
func splashView(t *Theme, name string, which int, seed uint64, n, w, h int) string {
	if !splashFits(name, w, h) {
		return block(center(t.Gradient(name, true), w, h), w, h)
	}
	s := newSplash(t, name, seed, n, w, h)
	p := clamp01(float64(n) / bootAnim)
	splashes[which].draw(s, p)
	s.caption(p)
	return s.String()
}

type splashCell struct {
	r    rune
	c    color.Color
	bold bool
}

// logoCell is one block of the logo: its place on screen and in the wordmark.
type logoCell struct {
	x, y, col, row int
	c              color.Color
}

// splash is one frame being drawn, a function of the seed and n alone.
type splash struct {
	t      *Theme
	seed   uint64
	n      int
	w, h   int
	x0, y0 int // the logo's top left
	ww     int
	logo   []logoCell
	cells  []splashCell
}

func newSplash(t *Theme, name string, seed uint64, n, w, h int) *splash {
	logo := wordmark(name)
	ww := lipgloss.Width(logo[0])
	s := &splash{t: t, seed: seed, n: n, w: w, h: h, ww: ww, x0: (w - ww) / 2, y0: (h - logoRows - 3) / 2,
		cells: make([]splashCell, w*h)}
	cols := lipgloss.Blend1D(ww, t.Brand...)
	for row, line := range logo {
		for col, r := range []rune(line) {
			if r != ' ' {
				s.logo = append(s.logo, logoCell{x: s.x0 + col, y: s.y0 + row, col: col, row: row, c: cols[col]})
			}
		}
	}
	return s
}

func (s *splash) set(x, y int, r rune, c color.Color) {
	if x >= 0 && x < s.w && y >= 0 && y < s.h {
		s.cells[y*s.w+x] = splashCell{r: r, c: c}
	}
}

// fade is c at strength k, 0 being the background.
func (s *splash) fade(c color.Color, k float64) color.Color { return mix(s.t.Ground, c, k) }

// noise is a fixed random number in [0,1) for a and b.
func (s *splash) noise(a, b int) float64 {
	z := s.seed + uint64(int64(a))*0x9E3779B97F4A7C15 + uint64(int64(b))*0xD1B54A32D192ED03
	z = (z ^ z>>30) * 0xBF58476D1CE4E5B9
	z = (z ^ z>>27) * 0x94D049BB133111EB
	return float64((z^z>>31)>>11) / (1 << 53)
}

var splashGlyphs = []rune("01<>/\\#$%&*+=?XZKMRA")

func (s *splash) glyph(a, b int) rune {
	return splashGlyphs[int(s.noise(a, b)*float64(len(splashGlyphs)))]
}

// caption is the product line and its maker, typed in under the logo.
func (s *splash) caption(p float64) {
	line := func(y, from int, text string, col func(i int) color.Color, k float64) {
		rs := []rune(text)
		shown := int(math.Round(k * float64(len(rs))))
		for i, r := range rs[:shown] {
			s.set(from+i, y, r, col(i))
			s.cells[y*s.w+from+i].bold = r != ' '
		}
	}
	y := s.y0 + logoRows + 1
	line(y, (s.w-len(splashSub))/2, splashSub, func(int) color.Color { return s.t.Text }, span(p, 0.6, 0.82))
	k := span(p, 0.78, 0.98)
	brand := lipgloss.Blend1D(len(splashMaker), s.t.Brand...)
	line(y+1, (s.w-len(splashBy)-len(splashMaker))/2, splashBy+splashMaker, func(i int) color.Color {
		if i < len(splashBy) {
			return s.t.Dim
		}
		return brand[i-len(splashBy)]
	}, k)
}

// String is the frame, a style written only where it changes: rain colors
// every cell, and lipgloss is too slow for that at 30 fps.
func (s *splash) String() string {
	var b strings.Builder
	b.Grow(len(s.cells) * 8)
	for y := range s.h {
		if y > 0 {
			b.WriteByte('\n')
		}
		var on splashCell
		for _, c := range s.cells[y*s.w : (y+1)*s.w] {
			if c.c != on.c || c.bold != on.bold {
				if on.c != nil {
					b.WriteString(ansi.ResetStyle)
				}
				if c.c != nil {
					st := ansi.Style{}.ForegroundColor(c.c)
					if c.bold {
						st = st.Bold()
					}
					b.WriteString(st.String())
				}
				on = c
			}
			if c.r == 0 {
				c.r = ' '
			}
			b.WriteRune(c.r)
		}
		if on.c != nil {
			b.WriteString(ansi.ResetStyle)
		}
	}
	return b.String()
}

// decode: random glyphs flicker over the logo, tear sideways, and settle
// into it left to right.
func (s *splash) decode(p float64) {
	beat := s.n / 2
	for i := range int(60 * (1 - span(p, 0, 0.7))) { // static around it
		x, y := int(s.noise(beat, 1000+i)*float64(s.w)), int(s.noise(beat, 2000+i)*float64(s.h))
		s.set(x, y, s.glyph(beat, 3000+i), s.fade(s.t.Dim, 0.5))
	}
	for i, l := range s.logo {
		at := float64(l.col) / float64(s.ww)
		born, settle := s.noise(i, 1)*0.25, 0.3+at*0.35+s.noise(i, 2)*0.2
		if p < born {
			continue
		}
		x := l.x
		if p < 0.8 && s.noise(beat, 40+l.row) < 0.22 {
			x += int(s.noise(beat, 50+l.row)*9) - 4
			s.set(x+2, l.y, '░', s.fade(s.t.Alert, 0.6))
		}
		if p < settle {
			s.set(x, l.y, s.glyph(beat, i), s.fade(mix(s.t.Cyan, l.c, p/settle), 0.45+0.55*s.noise(beat, 500+i)))
			continue
		}
		s.set(x, l.y, '█', mix(s.t.Text, l.c, span(p, settle, settle+0.12)))
	}
}

// particles: every block of the logo flies in from beyond the edges on a
// spiral, trailing sparks, and the logo flashes when they have met.
func (s *splash) particles(p float64) {
	cx, cy := float64(s.w)/2, float64(s.h)/2
	at := func(i int, l logoCell, p float64) (x, y, e float64) {
		delay := s.noise(i, 1) * 0.3
		e = 1 - math.Pow(1-span(p, delay, delay+0.5), 3)
		a := s.noise(i, 2) * 2 * math.Pi
		dx := cx + math.Cos(a)*cx*1.3 - float64(l.x)
		dy := cy + math.Sin(a)*cy*1.5 - float64(l.y)
		sin, cos := math.Sincos((1 - e) * e * 3)
		dx, dy = dx*cos-2*dy*sin, dx*sin/2+dy*cos // a cell is twice as tall as wide
		return float64(l.x) + dx*(1-e), float64(l.y) + dy*(1-e), e
	}
	for back := 4; back >= 1; back-- {
		for i, l := range s.logo {
			if x, y, e := at(i, l, p-float64(back)*0.018); e > 0 && e < 0.995 {
				s.set(int(math.Round(x)), int(math.Round(y)), '⠂', s.fade(l.c, 0.75-0.15*float64(back)))
			}
		}
	}
	flash := 1 - span(p, 0.8, 0.96)
	if p < 0.8 {
		flash = 0
	}
	for i, l := range s.logo {
		x, y, e := at(i, l, p)
		r := '█'
		switch {
		case e <= 0:
			continue
		case e < 0.6:
			r = '⠶'
		case e < 0.97:
			r = '▓'
		}
		s.set(int(math.Round(x)), int(math.Round(y)), r, mix(l.c, s.t.Text, flash))
	}
}

// neon: a beam crosses the screen and leaves the logo's unlit tubes, then
// comes back and lights them, hot at first.
func (s *splash) neon(p float64) {
	const glow = 14
	lo, hi := float64(-glow), float64(s.w+glow)
	out, home := smooth(span(p, 0, 0.42)), smooth(span(p, 0.45, 0.88))
	beam, dir, hue := lo+(hi-lo)*out, 1.0, s.t.Cyan
	if home > 0 {
		beam, dir, hue = hi-(hi-lo)*home, -1, s.t.Brand[1]
	}
	for x := range s.w {
		d := (beam - float64(x)) * dir // how far behind the beam
		if d < 0 || d >= glow || p >= 1 {
			continue
		}
		k := 1 - d/glow
		for y := range s.h {
			switch {
			case d < 1:
				s.set(x, y, '┃', mix(hue, s.t.Text, 0.6))
			case (x+y)%2 == 0:
				s.set(x, y, '⠂', s.fade(hue, k*k*0.7))
			}
		}
	}
	for _, l := range s.logo {
		if home > 0 && beam <= float64(l.x) {
			s.set(l.x, l.y, '█', mix(s.t.Text, l.c, clamp01((float64(l.x)-beam)/glow)))
			continue
		}
		if d := beam - float64(l.x); home > 0 || d >= 0 {
			k := 0.35
			if home == 0 {
				k += 0.65 * (1 - clamp01(d/glow))
			}
			s.set(l.x, l.y, '░', s.fade(l.c, k))
		}
	}
}

// rain: glyphs pour down every column, and those that cross the logo stay.
func (s *splash) rain(p float64) {
	const fall = 0.34 // how long a drop takes from top to bottom
	gone := 1 - span(p, 0.7, 0.95)
	tail := max(5, s.h/3)
	speed := float64(s.h+tail) / fall
	start := func(x, k int) float64 { return -0.1 + float64(k)*0.3 + s.noise(x, k)*0.28 }
	for x := range s.w {
		hue := s.t.Cyan
		if s.noise(x, 9) < 0.3 {
			hue = s.t.Violet
		}
		for k := range 3 {
			if s.noise(x, 20+k) > 0.6 && k != 1 {
				continue
			}
			head := int(math.Floor((p - start(x, k)) * speed))
			for i := tail; i >= 0; i-- {
				c := s.fade(hue, gone*0.8*(1-float64(i)/float64(tail+1)))
				if i == 0 {
					c = s.fade(s.t.Text, gone)
				}
				if gone > 0 {
					s.set(x, head-i, s.glyph(x*131+head-i, s.n/4), c)
				}
			}
		}
	}
	for i, l := range s.logo {
		caught := start(l.x, 1) + float64(l.y)/speed
		if p < caught {
			continue
		}
		r := '█'
		if p < caught+0.06 {
			r = s.glyph(i, s.n)
		}
		s.set(l.x, l.y, r, mix(s.t.Text, l.c, span(p, caught, caught+0.16)))
	}
}

// radar: an arm sweeps round twice. The first turn finds the logo, a blip
// that fades; the second lights it for good.
func (s *splash) radar(p float64) {
	const wake = 1.1 // radians of afterglow behind the arm
	arm := span(p, 0, 0.86) * 4 * math.Pi
	gone := 1 - span(p, 0.8, 0.97)
	cx, cy := float64(s.w-1)/2, float64(s.y0)+float64(logoRows-1)/2
	reach := max(float64(s.ww)/2+4, math.Min(float64(s.w)/2, float64(s.h)))
	polar := func(x, y int) (r, a float64) {
		dx, dy := float64(x)-cx, (float64(y)-cy)*2
		a = math.Atan2(dy, dx) + math.Pi/2 // from twelve o'clock, clockwise
		if a < 0 {
			a += 2 * math.Pi
		}
		return math.Hypot(dx, dy), a
	}
	if gone > 0 {
		for y := range s.h {
			for x := range s.w {
				r, a := polar(x, y)
				if r > reach {
					continue
				}
				lag := math.Mod(arm-a+4*math.Pi, 2*math.Pi)
				ring := math.Mod(r, reach/3) > reach/3-1
				switch {
				case lag < 0.07 && arm >= a:
					s.set(x, y, '⠶', s.fade(s.t.Green, gone))
				case lag < wake && arm >= a:
					s.set(x, y, '⠂', s.fade(s.t.Green, gone*0.7*(1-lag/wake)))
				case ring:
					s.set(x, y, '⠂', s.fade(s.t.Dim, gone*0.4))
				}
			}
		}
	}
	for _, l := range s.logo {
		_, a := polar(l.x, l.y)
		switch {
		case arm >= a+2*math.Pi || p >= 1:
			s.set(l.x, l.y, '█', mix(s.t.Text, l.c, clamp01((arm-a-2*math.Pi)/wake+span(p, 0.86, 0.95))))
		case arm >= a:
			s.set(l.x, l.y, '▒', s.fade(mix(s.t.Green, l.c, 0.3), 0.25+0.75*(1-clamp01((arm-a)/3))))
		}
	}
}

func clamp01(v float64) float64 { return min(max(v, 0), 1) }

// span is how far p is from a to b, 0 to 1.
func span(p, a, b float64) float64 { return clamp01((p - a) / (b - a)) }

func smooth(p float64) float64 { return p * p * (3 - 2*p) }

// mix is the color k of the way from a to b.
func mix(a, b color.Color, k float64) color.Color {
	if k <= 0 {
		return a
	}
	if k >= 1 {
		return b
	}
	ar, ag, ab, _ := a.RGBA()
	br, bg, bb, _ := b.RGBA()
	m := func(x, y uint32) uint8 { return uint8((float64(x) + (float64(y)-float64(x))*k) / 257) }
	return color.RGBA{R: m(ar, br), G: m(ag, bg), B: m(ab, bb), A: 255}
}
