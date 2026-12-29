package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	hostbook "github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// deskSearch is / over the desk: the sessions of every host by their name,
// their folder and their host. ⏎ goes to one.
type deskSearch struct {
	in textinput.Model
	at sideRow // the chosen one, by what it is: the lists move under it
}

// found is a session the search lists.
type found struct {
	row sideRow
	s   fleetapi.DeskSession
	off bool // its host cannot be gone to
}

// canSearch: / is a key of the desk over several hosts, and of the desk alone.
func (d *deskTab) canSearch() bool { return d.alone || d.hosts.several() }

func newDeskSearch() *deskSearch {
	in := textinput.New()
	in.Prompt, in.Placeholder = "", "a name, a folder or a host"
	in.Focus()
	return &deskSearch{in: in}
}

// find is the sessions that have every word typed, the live host's first.
func (p *deskSearch) find(d *deskTab) []found {
	words := strings.Fields(strings.ToLower(p.in.Value()))
	var out []found
	add := func(host, name string, ss []fleetapi.DeskSession, off bool) {
		for _, s := range ss {
			in := strings.ToLower(strings.Join([]string{name, s.Name, s.Label, s.Title, s.Dir, shortDir(s.Dir), s.Cwd, s.Branch}, "\n"))
			if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(in, w) }) {
				out = append(out, found{sideRow{host: host, ws: s.Workspace, session: s.Name}, s, off})
			}
		}
	}
	if !d.hosts.several() {
		add("", "", d.sessions(), false)
		return out
	}
	add(d.hosts.here, d.hosts.nameOf(d.hosts.here), d.sessions(), false)
	for _, x := range d.hosts.list {
		if x.ID != d.hosts.here && x.Desk != nil {
			add(x.ID, d.hosts.nameOf(x.ID), x.Desk.Sessions, x.State != hostbook.StateUp)
		}
	}
	return out
}

// chosen is the index of the chosen one, 0 when it is not listed any more.
func (p *deskSearch) chosen(fs []found) int {
	return max(0, slices.IndexFunc(fs, func(f found) bool { return f.row == p.at }))
}

func (p *deskSearch) key(d *deskTab, m tea.KeyPressMsg) tea.Cmd {
	fs := p.find(d)
	i := p.chosen(fs)
	switch m.String() {
	case "esc":
		d.search = nil
		return nil
	case "up", "ctrl+p":
		i--
	case "down", "ctrl+n":
		i++
	case "enter":
		if len(fs) == 0 {
			return nil
		}
		d.search = nil
		if r := fs[i].row; d.far(r) {
			return goHostCmd(r.host, r.session)
		}
		d.goTo(fs[i].row.session)
		d.syncCursor()
		return nil
	default:
		return p.typed(m)
	}
	if len(fs) > 0 {
		p.at = fs[min(max(i, 0), len(fs)-1)].row
	}
	return nil
}

// typed gives a key or a paste to the field; the first found is chosen then.
func (p *deskSearch) typed(msg tea.Msg) tea.Cmd {
	was := p.in.Value()
	var cmd tea.Cmd
	p.in, cmd = p.in.Update(msg)
	if p.in.Value() != was {
		p.at = sideRow{}
	}
	return cmd
}

func (p *deskSearch) view(d *deskTab, c *Ctx, w int) []string {
	th := c.Theme
	in := w - 6
	p.in.SetWidth(max(8, in-1))
	fs := p.find(d)
	i := p.chosen(fs)
	rows := max(3, min(12, d.h-12))
	lines := []string{"", fieldView(p.in.View(), in), ""}
	top := keepInView(0, i, len(fs), rows)
	for j := top; j < top+rows; j++ {
		if j >= len(fs) {
			if j == 0 {
				lines = append(lines, th.Muted.Render("no session is called so"))
				continue
			}
			lines = append(lines, "")
			continue
		}
		f := fs[j]
		mark, fg := "  ", th.Text
		if f.off {
			fg = th.Dim
		}
		if j == i {
			mark, fg = "▸ ", th.Amber
		}
		name := shownName(f.s)
		if f.row.host != "" {
			name = d.hosts.nameOf(f.row.host) + "/" + name
		}
		lines = append(lines, line(in, nil, seg{s: mark, fg: th.Amber}, seg{s: name, fg: fg, bold: j == i}, seg{s: "  " + shortDir(f.s.Dir), fg: th.Dim}))
	}
	lines = append(lines, "", hintsFit(th, in, "⏎ go there", "↑↓ choose", "esc close"))
	return deskCard(th.Amber, th.Title.Render("Find a session"), th.Muted.Render(fmt.Sprintf("%d", len(fs))), lines, w)
}
