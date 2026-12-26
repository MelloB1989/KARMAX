package kit

import (
	"fmt"
	"image/color"
	"strings"

	"charm.land/glamour/v2"
	gansi "charm.land/glamour/v2/ansi"
	"charm.land/glamour/v2/styles"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

// Markdown renders markdown and remembers what it rendered. The zero value
// works.
type Markdown struct{ seen map[string][]string }

const markdownKeep = 200 // texts remembered

// Lines is md in w cells.
func (m *Markdown) Lines(t *screen.Theme, md string, w int) []string {
	w = max(10, w)
	k := fmt.Sprintf("%d %t %s", w, t.Dark, md)
	if ls, ok := m.seen[k]; ok {
		return ls
	}
	if m.seen == nil || len(m.seen) >= markdownKeep {
		m.seen = map[string][]string{}
	}
	ls := renderMarkdown(t, md, w)
	m.seen[k] = ls
	return ls
}

func renderMarkdown(t *screen.Theme, md string, w int) []string {
	md = strings.Map(func(r rune) rune {
		if r < ' ' && r != '\n' && r != '\t' || r == 0x7f {
			return -1 // an escape sequence in a text must not reach the terminal
		}
		return r
	}, md)
	r, err := glamour.NewTermRenderer(glamour.WithStyles(markdownStyle(t)), glamour.WithWordWrap(w))
	if err != nil {
		return Wrap(md, w)
	}
	s, err := r.Render(md)
	if err != nil {
		return Wrap(md, w)
	}
	var out []string
	for l := range strings.SplitSeq(s, "\n") {
		if strings.TrimSpace(ansi.Strip(l)) == "" {
			if len(out) == 0 || out[len(out)-1] == "" {
				continue
			}
			l = ""
		}
		// glamour fills every line up to w: without that, one sees where text ends.
		l = ansi.Truncate(l, Width(strings.TrimRight(ansi.Strip(l), " ")), "")
		if Width(l) > w { // a long word, or a code line
			l = strings.TrimRight(ansi.Strip(l), " ")
			out = append(out, Wrap(l, w)...)
			continue
		}
		out = append(out, l)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

func markdownStyle(t *screen.Theme) gansi.StyleConfig {
	s := styles.LightStyleConfig
	if t.Dark {
		s = styles.DarkStyleConfig
	}
	hex := func(c color.Color) *string {
		r, g, b, _ := c.RGBA()
		h := fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
		return &h
	}
	none, yes := uint(0), true
	s.Document.Margin = &none
	s.Document.BlockPrefix, s.Document.BlockSuffix = "", ""
	s.Document.Color = hex(t.Text)
	s.Heading.Color, s.Heading.Bold = hex(t.Text), &yes
	s.H1 = gansi.StyleBlock{}
	s.H2.Prefix, s.H3.Prefix, s.H4.Prefix, s.H5.Prefix, s.H6.Prefix = "", "", "", "", ""
	s.Link.Color, s.LinkText.Color = hex(t.Accent), hex(t.Accent)
	s.Code = gansi.StyleBlock{StylePrimitive: gansi.StylePrimitive{Color: hex(t.Accent)}}
	s.CodeBlock.Margin = &none
	return s
}
