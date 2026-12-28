package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The Archive tab: every closed project's lead, its kept conversation read-only, and R to reopen.

// errNoArchive is a client that cannot read the archive (the demo's).
var errNoArchive = errors.New("this fleetctl cannot read the archive")

// The Archive tab's own messages.
type (
	archConvMsg struct {
		id  string
		c   *fleetapi.LeadConversation
		err error
	}
	archReopenMsg struct {
		id  string
		s   *fleetapi.ProjectSummary
		err error
	}
)

// hasClosed: a project on the list is closed.
func (ps *projState) hasClosed() bool {
	return slices.ContainsFunc(ps.list, func(p fleetapi.ProjectSummary) bool { return p.State == fleetapi.ProjectClosed })
}

// closeNote says when a project closes or closed, "" for neither.
func closeNote(p fleetapi.ProjectSummary, now time.Time) string {
	switch {
	case p.State == fleetapi.ProjectClosed:
		return "closed " + Since(now, p.ClosedAt) + " ago"
	case !p.CloseAt.IsZero():
		return "closes in " + Age(p.CloseAt.Sub(now))
	}
	return ""
}

// closedOf is the closed projects of list, the newest close first.
func closedOf(list []fleetapi.ProjectSummary) []fleetapi.ProjectSummary {
	var out []fleetapi.ProjectSummary
	for _, p := range list {
		if p.State == fleetapi.ProjectClosed {
			out = append(out, p)
		}
	}
	slices.SortStableFunc(out, func(a, b fleetapi.ProjectSummary) int { return b.ClosedAt.Compare(a.ClosedAt) })
	return out
}

// archiveTab lists closed projects' leads; ⏎ reads one's kept conversation.
type archiveTab struct {
	projBase
	sel, off int
	conv     *fleetapi.LeadConversation
	convID   string // the conversation shown, or on its way
	err      error  // the conversation's
	confirm  string // the project R asks about
	asking   bool   // the conversation is on its way
}

func (t *archiveTab) Title() string   { return "Archive" }
func (t *archiveTab) Capturing() bool { return false }
func (t *archiveTab) Visible(me fleetapi.Me) bool {
	return me.Role == fleetapi.RoleAdmin && t.ps.hasClosed()
}

func (t *archiveTab) Background(msg tea.Msg) bool {
	switch msg.(type) {
	case archConvMsg, archReopenMsg:
		return true
	}
	return t.projBase.Background(msg)
}

func (t *archiveTab) Help() []key.Binding {
	switch {
	case t.ps.picking():
		return pickerHelp
	case t.confirm != "":
		return []key.Binding{keyIs("y", "reopen"), keyIs("n", "cancel")}
	case t.convID != "":
		return []key.Binding{keyIs("↑↓", "scroll"), keyIs("g G", "top, end"), keyIs("esc", "back to the list")}
	}
	return []key.Binding{keyIs("↑↓", "select"), keyIs("⏎", "read the conversation"), keyIs("R", "reopen"), keyIs("P", "fleet view")}
}

// rows is the closed projects on the project list, which projState polls.
func (t *archiveTab) rows() []fleetapi.ProjectSummary { return closedOf(t.ps.list) }

func (t *archiveTab) open(id string, c *Ctx) tea.Cmd {
	t.convID, t.conv, t.err, t.off = id, nil, nil, 0
	ac, ok := c.Client.(fleetapi.LeadArchiveClient)
	if !ok {
		t.err = errNoArchive
		return nil
	}
	t.asking = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		cv, err := ac.LeadConversation(ctx, id)
		return archConvMsg{id: id, c: cv, err: err}
	}
}

func (t *archiveTab) reopen(id string, c *Ctx) tea.Cmd {
	ac, ok := c.Client.(fleetapi.LeadArchiveClient)
	if !ok {
		return toastCmd(errNoArchive.Error(), true)
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		s, err := ac.ReopenProject(ctx, id)
		return archReopenMsg{id: id, s: s, err: err}
	}
}

func (t *archiveTab) Update(msg tea.Msg, c *Ctx) tea.Cmd {
	switch m := msg.(type) {
	case archConvMsg:
		if m.id != t.convID {
			return nil
		}
		t.asking = false
		scrub(m.c)
		t.conv, t.err = m.c, m.err
		return nil
	case archReopenMsg:
		if m.err != nil {
			return toastCmd("reopen "+m.id+": "+oneLine(m.err.Error()), true)
		}
		scrub(m.s)
		if t.convID == m.id {
			t.convID, t.conv, t.err = "", nil, nil
		}
		return tea.Batch(toastCmd("reopened "+m.id+": "+m.s.Note, false), t.ps.fetchList(c))
	}
	cmd, done := t.common(msg, c)
	if done {
		return cmd
	}
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return cmd
	}
	if t.confirm != "" {
		id := t.confirm
		t.confirm = ""
		if k.String() == "y" {
			return t.reopen(id, c)
		}
		return nil
	}
	if t.convID != "" {
		switch k.String() {
		case "esc":
			t.convID, t.conv, t.err, t.asking = "", nil, nil, false
		case "up", "k":
			t.off = max(0, t.off-1)
		case "down", "j":
			t.off++
		case "pgup":
			t.off = max(0, t.off-10)
		case "pgdown", "pgdn":
			t.off += 10
		case "home", "g":
			t.off = 0
		case "end", "G":
			t.off = 1 << 30
		}
		return nil
	}
	rows := t.rows()
	if len(rows) == 0 {
		return nil
	}
	t.sel = max(0, min(t.sel, len(rows)-1))
	switch k.String() {
	case "up", "k":
		t.sel = max(0, t.sel-1)
	case "down", "j":
		t.sel = min(len(rows)-1, t.sel+1)
	case "enter":
		return t.open(rows[t.sel].ID, c)
	case "R":
		t.confirm = rows[t.sel].ID
	}
	return nil
}

func (t *archiveTab) View(c *Ctx, w, h int) string {
	if s := t.ps.waiting(c, w, h); s != "" {
		return s
	}
	if t.convID != "" {
		return t.conversation(c, w, h)
	}
	th := c.Theme
	lines := []string{th.Title.Render("Closed projects") + th.Muted.Render(" · their leads' kept conversations, read-only"), ""}
	rows := t.rows()
	if len(rows) == 0 {
		return centerNote(th, "no closed projects", w, h)
	}
	t.sel = max(0, min(t.sel, len(rows)-1))
	wide := 16 // the longest id whole, as in the project picker
	for _, p := range rows {
		wide = max(wide, lipgloss.Width(p.ID))
	}
	for i, p := range rows {
		mark, name := "  ", lipgloss.NewStyle().Foreground(th.Text).Render(p.ID)
		if i == t.sel {
			mark, name = th.Selected.Render("▸ "), th.Selected.Render(p.ID)
		}
		when := "closed " + p.ClosedAt.Local().Format("15:04") + " (" + Since(c.Now, p.ClosedAt) + " ago)"
		lines = append(lines, Fit(mark+Fit(name, wide)+"  "+th.Muted.Render(when)+"  "+p.LastLine, w))
	}
	if t.confirm != "" {
		lines = append(lines, "", th.Danger.Render("reopen "+t.confirm+"? y/n"))
	}
	return fillBody(lines, w, h)
}

// conversation is the kept conversation, scrolled: a head line, the turns, the final screen.
func (t *archiveTab) conversation(c *Ctx, w, h int) string {
	th := c.Theme
	cv := t.conv
	var head string
	if cv != nil {
		head = th.Strong.Render(cv.Lead) + th.Muted.Render(" · "+cv.Project+" · closed "+cv.ClosedAt.Local().Format("15:04")+" · read-only")
	} else {
		head = th.Strong.Render(t.convID) + th.Muted.Render(" · read-only")
	}
	var body []string
	switch {
	case t.err != nil:
		body = append(body, th.Danger.Render(oneLine(t.err.Error())))
	case cv == nil:
		body = append(body, th.Muted.Render("asking fleetd for "+t.convID+"'s conversation…"))
	default:
		if cv.Error != "" {
			body = append(body, Fit(th.Danger.Render("not all kept: "+oneLine(cv.Error)), w))
		}
		if cv.Truncated {
			body = append(body, th.Muted.Render("older turns left out"))
		}
		text := lipgloss.NewStyle().Foreground(th.Text)
		for _, turn := range cv.Turns {
			switch turn.Role {
			case fleetapi.TurnTool:
				body = append(body, th.Muted.Render("  → "+oneLine(turn.Text)))
				continue
			case fleetapi.TurnScreen:
				body = append(body, "", section(th, "final screen", w))
				body = append(body, wrapped(turn.Text, w, th.Muted)...)
				continue
			case fleetapi.TurnUser:
				body = append(body, "", th.Muted.Render(roleOf(turn.Text)))
			default:
				body = append(body, "", th.Strong.Render("lead"))
			}
			for _, l := range wrapped(turn.Text, w-2, text) {
				body = append(body, "  "+l)
			}
		}
	}
	n := max(1, h-1)
	t.off = max(0, min(t.off, len(body)-n))
	out := append([]string{head}, body[t.off:min(len(body), t.off+n)]...)
	return fillBody(out, w, h)
}

// roleOf names who sent a lead a turn: fleetd's own messages start with its name.
func roleOf(text string) string {
	if strings.HasPrefix(text, "[fleetd") || strings.HasPrefix(text, "fleetd") {
		return "fleetd"
	}
	return "operator"
}
