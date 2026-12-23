package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// ---- Compute ----

// projCompute is the build hosts' load, the jobs running and queued, and
// the merge queue with each merge's gates.
type projCompute struct {
	projBase
	top int
}

func (v *projCompute) Title() string       { return "Compute" }
func (v *projCompute) Capturing() bool     { return v.paneCapturing() }
func (v *projCompute) Help() []key.Binding { return v.help(keyIs("↑↓", "scroll")) }

func (v *projCompute) Update(msg tea.Msg, c *Ctx) tea.Cmd {
	cmd, done := v.common(msg, c)
	if done {
		return cmd
	}
	switch keyOf(msg) {
	case "up", "k":
		v.top = max(0, v.top-1)
	case "down", "j":
		v.top++
	case "pgup":
		v.top = max(0, v.top-10)
	case "pgdown", "space":
		v.top += 10
	}
	return cmd
}

func (v *projCompute) View(c *Ctx, w, h int) string {
	return v.draw(c, w, h, func() string { return v.body(c, w, h) })
}

func (v *projCompute) body(c *Ctx, w, h int) string {
	t := c.Theme
	var lines []string
	b := v.ps.board
	lines = append(lines, section(t, "Build hosts", w))
	switch {
	case b == nil && v.ps.jobsErr != nil:
		lines = append(lines, t.Muted.Render(fetchNote("jobs", v.ps.jobsErr)))
	case b == nil:
		lines = append(lines, t.Muted.Render("loading…"))
	case len(b.Hosts) == 0:
		lines = append(lines, t.Muted.Render("No build hosts: build_hosts in fleet.yaml adds them."))
	default:
		for _, hl := range b.Hosts {
			key := "host/" + hl.Name + "/"
			hl.UsedCPU = gliding(c, key+"cpu", hl.UsedCPU)
			hl.UsedMemGB = gliding(c, key+"mem", hl.UsedMemGB)
			hl.UsedDiskGB = gliding(c, key+"disk", hl.UsedDiskGB)
			lines = append(lines, hostLoad(t, hl, w))
		}
	}
	if b != nil {
		var open, recent []fleetapi.Job
		queued := 0
		for _, j := range b.Jobs {
			switch j.State {
			case "queued":
				queued++
				open = append(open, j)
			case "starting", "running":
				open = append(open, j)
			default:
				recent = append(recent, j)
			}
		}
		slices.SortStableFunc(open, func(a, b fleetapi.Job) int { return strings.Compare(jobRank(a.State), jobRank(b.State)) })
		lines = append(lines, "", section(t, "Jobs", w))
		if queued > 0 {
			lines = append(lines, paint(t.Amber, "▲ ")+lipgloss.NewStyle().Foreground(t.Text).Render(fmt.Sprintf("%d queued", queued))+
				t.Muted.Render(" · the oldest has waited "+Age(b.Waiting)+" for room"))
		} else {
			lines = append(lines, t.Muted.Render("nothing queued"))
		}
		for _, j := range open {
			lines = append(lines, jobRow(t, c.Now, j, false, w))
		}
		for _, j := range recent {
			lines = append(lines, t.Muted.Faint(true).Render(Fit(jobRow(t, c.Now, j, false, w), w)))
		}
	}
	lines = append(lines, "", section(t, "Merge queue", w))
	var ms []fleetapi.Merge
	if d := v.ps.detail; d != nil {
		ms = d.Merges
	}
	if len(ms) == 0 {
		lines = append(lines, t.Muted.Render("empty: fleetctl merge <task> --queue adds a branch"))
	}
	for _, m := range ms {
		lines = append(lines, mergeRows(t, c, m, w)...)
	}
	out := []string{v.ps.header(c, w)}
	return fillBody(append(out, scrolledTo(c, "compute", lines, &v.top, h-1)...), w, h)
}

func jobRank(s string) string {
	switch s {
	case "running":
		return "0"
	case "starting":
		return "1"
	}
	return "2"
}

// hostLoad is one build host on a line: CPU, memory, disk, jobs and cache.
func hostLoad(t *Theme, hl fleetapi.BuildHostLoad, w int) string {
	bw := 10
	if w < 100 {
		bw = 4
	}
	state := paint(t.Green, "●")
	switch {
	case hl.Disabled:
		state = t.Muted.Render("○")
	case !hl.Reachable:
		state = paint(t.Alert, "▲")
	}
	gauge := func(name string, used, of float64, unit string) string {
		return t.Muted.Render(name+" ") + Bar(t, used*100/max(of, 1), bw) + " " + lipgloss.NewStyle().Foreground(t.Text).Render(fmt.Sprintf("%g/%g%s", used, of, unit))
	}
	jobs := fmt.Sprint(hl.Jobs)
	if hl.MaxJobs > 0 {
		jobs += fmt.Sprintf("/%d", hl.MaxJobs)
	}
	if hl.Waking && !hl.Disabled {
		return Fit(paint(t.Amber, "◐ waking ")+t.Strong.Render(hl.Name)+"  "+t.Muted.Render("jobs ")+lipgloss.NewStyle().Foreground(t.Text).Render(jobs), w)
	}
	if hl.Asleep && !hl.Disabled {
		return Fit(t.Muted.Render("○ "+Fit(hl.Name, 9)+"  "+fleetapi.AsleepNote), w)
	}
	if hl.Error != "" && !hl.Disabled {
		return Fit(paint(t.Alert, "▲ ")+t.Strong.Render(Fit(hl.Name, 9))+"  "+t.Danger.Render(hl.Error)+"  "+t.Muted.Render("jobs ")+jobs, w)
	}
	parts := []string{state + " " + t.Strong.Render(Fit(hl.Name, 9)), gauge("cpu", hl.UsedCPU, hl.CPU, ""), gauge("mem", hl.UsedMemGB, hl.MemGB, "G"),
		gauge("disk", hl.UsedDiskGB, hl.DiskGB, "G"), t.Muted.Render("jobs ") + lipgloss.NewStyle().Foreground(t.Text).Render(jobs)}
	if w >= 120 {
		parts = append(parts, t.Muted.Render(fmt.Sprintf("cache %.1fG · %d", hl.CacheGB, hl.CacheEntries)))
	}
	return Fit(strings.Join(parts, "  "), w)
}

// gate is a merge gate's state as a mark and a word.
func gate(t *Theme, name, state string) string {
	mark := "…"
	switch state {
	case "passed", "approved":
		mark = "✓"
	case "failed", "denied":
		mark = "✕"
	case "skipped", "":
		mark, state = "–", cmpStr(state, "none")
	}
	return t.Muted.Render(name+" ") + paint(stateColor(t, state), mark+" "+state)
}

func mergeRows(t *Theme, c *Ctx, m fleetapi.Merge, w int) []string {
	head := t.Strong.Render(fmt.Sprintf("#%d ", m.ID)) + lipgloss.NewStyle().Foreground(t.Text).Render(cmpStr(m.Item, m.Task)) +
		t.Muted.Render(" "+m.Branch+" → "+m.Base)
	right := paint(stateColor(t, m.State), m.State) + t.Muted.Render(" · "+Since(c.Now, m.At)+" ago")
	gates := []string{gate(t, "review", m.Review), gate(t, "ci", m.CI)}
	if len(m.Risky) > 0 {
		appr := "pending"
		if m.Approval == 0 {
			appr = "unfiled"
		}
		gates = append(gates, paint(t.Amber, "▲ risky ")+t.Muted.Render(strings.Join(m.Risky, ", ")), gate(t, fmt.Sprintf("approval #%d", m.Approval), appr))
	}
	out := []string{spread(head, right, w), Fit("    "+strings.Join(gates, "   "), w)}
	if m.ReviewNote != "" {
		out = append(out, Fit(t.Muted.Render("    review: "+m.ReviewNote), w))
	}
	if m.Error != "" {
		out = append(out, Fit("    "+t.Danger.Render(m.Error), w))
	}
	return out
}

// ---- Approvals ----

// projApprovals is the project's pending approvals: a approves, d denies
// with a reason; only the operator's own token decides.
type projApprovals struct {
	projBase
	selID   int64 // the selected approval, kept across polls
	sel     int
	refused bool // fleetd said this token may not decide
	// canDecide is mayDecide as of the last message, for Help.
	canDecide bool
	confirm   *confirm
	input     *lineInput
}

// projDecidedMsg is an approval decided: the list is asked for again.
type projDecidedMsg struct {
	text string
	err  error
}

func (v *projApprovals) Title() string { return "Approvals" }
func (v *projApprovals) Capturing() bool {
	return v.confirm != nil || v.input != nil || v.paneCapturing()
}
func (v *projApprovals) Help() []key.Binding {
	switch {
	case v.confirm != nil:
		return []key.Binding{keyIs("y", "yes"), keyIs("n", "no")}
	case v.input != nil:
		return []key.Binding{keyIs("⏎", "deny"), keyIs("esc", "drop it")}
	case !v.canDecide:
		return v.help(keyIs("↑↓", "select"))
	}
	return v.help(keyIs("↑↓", "select"), keyIs("a", "approve"), keyIs("d", "deny"))
}

// mayDecide: the caller is an admin and fleetd has not refused it.
func (v *projApprovals) mayDecide(c *Ctx) bool {
	return c.Snap != nil && c.Snap.Me.Role == fleetapi.RoleAdmin && !v.refused
}

// pick is the selected approval: the one with selID, else the one at sel.
func (v *projApprovals) pick() (fleetapi.Approval, bool) {
	list := v.ps.approved
	if len(list) == 0 {
		return fleetapi.Approval{}, false
	}
	if i := slices.IndexFunc(list, func(a fleetapi.Approval) bool { return a.ID == v.selID }); i >= 0 {
		v.sel = i
	}
	v.sel = max(0, min(v.sel, len(list)-1))
	v.selID = list[v.sel].ID
	return list[v.sel], true
}

func (v *projApprovals) Update(msg tea.Msg, c *Ctx) tea.Cmd {
	v.canDecide = v.mayDecide(c)
	if m, ok := msg.(projDecidedMsg); ok {
		v.ps.inflight["approvals"] = false
		if refusal(m.err) {
			v.refused, v.canDecide = true, false
		}
		return tea.Batch(toastCmd(cmpStr(errText(m.err), m.text), m.err != nil), v.ps.refresh(c, false))
	}
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch {
		case v.confirm != nil:
			cf := v.confirm
			v.confirm = nil
			return cf.update(k.String())
		case v.input != nil:
			cmd, done := v.input.update(k)
			if done {
				v.input = nil
			}
			return cmd
		}
	}
	cmd, done := v.common(msg, c)
	if done {
		return cmd
	}
	a, ok := v.pick()
	if !ok {
		return cmd
	}
	list := v.ps.approved
	switch keyOf(msg) {
	case "up", "k":
		v.sel = max(0, v.sel-1)
		v.selID = list[v.sel].ID
	case "down", "j":
		v.sel = min(len(list)-1, v.sel+1)
		v.selID = list[v.sel].ID
	case "a":
		if v.canDecide {
			v.confirm = &confirm{ask: fmt.Sprintf("Approve #%d, %s %s: %s?", a.ID, a.Kind, cmpStr(a.Ref, a.Tool), cmpStr(a.Reason, "no reason given")), act: decide(c, a.ID, true, "")}
		}
	case "d":
		if v.canDecide {
			v.input = newLineInput(fmt.Sprintf("deny #%d (%s) because", a.ID, cmpStr(a.Ref, a.Tool)), func(reason string) tea.Cmd { return decide(c, a.ID, false, reason) })
		}
	}
	return cmd
}

// notBuilt: fleetd answered 501, a part of it this one does not have yet.
func notBuilt(err error) bool {
	var st interface{ Status() int }
	return errors.As(err, &st) && st.Status() == http.StatusNotImplemented
}

// fetchNote is what failed to load, on a line; a part fleetd lacks is "not available".
func fetchNote(what string, err error) string {
	if notBuilt(err) {
		return what + ": not available in this fleetd"
	}
	return what + ": " + oneLine(err.Error())
}

// refusal: fleetd answered 403, which no retry changes.
func refusal(err error) bool {
	var st interface{ Status() int }
	if errors.As(err, &st) {
		return st.Status() == http.StatusForbidden
	}
	return err != nil && strings.HasPrefix(err.Error(), "403")
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func decide(c *Ctx, id int64, approve bool, reason string) tea.Cmd {
	cl := c.Client
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		err := cl.Decide(ctx, id, approve, reason)
		verb := "denied"
		if approve {
			verb = "approved"
		}
		return projDecidedMsg{text: fmt.Sprintf("#%d %s", id, verb), err: err}
	}
}

func (v *projApprovals) View(c *Ctx, w, h int) string {
	return v.draw(c, w, h, func() string { return v.body(c, w, h) })
}

func (v *projApprovals) body(c *Ctx, w, h int) string {
	t := c.Theme
	out := []string{v.ps.header(c, w)}
	list := v.ps.approved
	foot := ""
	var card []string
	switch {
	case v.confirm != nil:
		card = append(wrapped(v.confirm.ask, w-2, lipgloss.NewStyle().Foreground(t.Text)), hint(t, keyIs("y", "yes"))+t.Muted.Render(" · ")+hint(t, keyIs("n", "no")))
		card = indent(card, lipgloss.NewStyle().Foreground(t.Amber).Bold(true).Render("▌ "))
	case v.input != nil:
		foot = v.input.view(t, w)
	}
	switch {
	case list == nil && v.ps.apprErr != nil:
		out = append(out, "", t.Muted.Render("approvals: "+oneLine(v.ps.apprErr.Error())))
	case len(list) == 0:
		out = append(out, "", t.Muted.Render("Nothing waits on you."))
	}
	v.pick()
	var lines []string
	selAt := 0
	for i, a := range list {
		mark, id := "  ", t.Strong.Render(fmt.Sprintf("#%d", a.ID))
		if i == v.sel {
			mark, id, selAt = t.Selected.Render("▸ "), t.Selected.Render(fmt.Sprintf("#%d", a.ID)), len(lines)
		}
		head := mark + id + " " + paint(t.Violet, a.Kind) + " " + lipgloss.NewStyle().Foreground(t.Text).Render(cmpStr(a.Ref, a.Tool))
		right := t.Muted.Render(a.Agent + " · " + Since(c.Now, a.At) + " ago · expires in " + Age(a.Expires.Sub(c.Now)))
		if lipgloss.Width(head)+1+lipgloss.Width(right) > w {
			lines = append(lines, Fit(head, w), Fit("    "+right, w))
		} else {
			lines = append(lines, spread(head, right, w))
		}
		lines = append(lines, indent(wrapped(a.Reason, w-6, lipgloss.NewStyle().Foreground(t.Text)), "    ")...)
		lines = append(lines, "")
	}
	if foot != "" {
		card = []string{foot}
	}
	if len(card) > h-len(out) {
		card = card[len(card)-max(0, h-len(out)):]
	}
	room := h - len(out) - len(card)
	glide(c, "approvals", lines, selAt, "  ", "▸ ")
	top := easedTop(c, "approvals", scrollTo(0, selAt, len(lines), max(1, room)), len(lines), room)
	out = append(out, lines[min(top, len(lines)):]...)
	if len(card) > 0 {
		return fillBody(append(strings.Split(fillBody(out, w, h-len(card)), "\n"), card...), w, h)
	}
	return fillBody(out, w, h)
}
