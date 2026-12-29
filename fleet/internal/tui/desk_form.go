package tui

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"path"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The desk's launch form (n), and the cards it and the other questions
// are drawn in.

type (
	deskMadeMsg struct {
		s   *fleetapi.DeskSession
		err error
		gen int // the FleetGen it was asked under
		// host is where it was made, "" while there is one host only.
		host string
	}
	// dirsTickMsg is a pause in typing the directory: n is its edit count.
	dirsTickMsg struct{ n int }
	dirsMsg     struct {
		n    int
		dirs []string
		err  error
		gen  int
	}
)

// Launch form timing and size.
const (
	dirsWait     = 150 * time.Millisecond
	deskSuggests = 5 // directories the launch form lists at once
)

// isClaude: the command runs Claude Code.
func isClaude(cmd string) bool {
	f := strings.Fields(cmd)
	return len(f) == 0 || f[0] == "claude"
}

// runOf is what runs in a session now: fleetd's word, else what was launched (an older fleetd).
func runOf(s fleetapi.DeskSession) string {
	if s.Run != "" {
		return s.Run
	}
	return s.Command
}

// runsShell: the session's shell waits at its prompt.
func runsShell(s fleetapi.DeskSession) bool { return runOf(s) == fleetapi.RunShell }

// cmdLabel is a session's command in a word: claude, its model, shell, or
// the program it runs.
func cmdLabel(cmd string) string {
	f := strings.Fields(cmd)
	switch {
	case len(f) == 0:
		return "claude"
	case f[0] == "claude":
		for i, x := range f {
			if v, ok := strings.CutPrefix(x, "--model="); ok {
				return v
			}
			if x == "--model" && i+1 < len(f) {
				return f[i+1]
			}
		}
		return "claude"
	}
	return path.Base(f[0])
}

// cmdColor is a command label's color.
func cmdColor(t *Theme, label string) color.Color {
	switch label {
	case "claude":
		return t.Amber
	case "opus":
		return t.Violet
	case "sonnet":
		return t.Cyan
	case "haiku":
		return t.Frost
	case "shell":
		return t.Green
	}
	return t.Dim
}

// shortDir is a directory as its owner writes it: their home as ~.
func shortDir(dir string) string {
	if rest, ok := strings.CutPrefix(dir, "/home/"); ok {
		if _, tail, ok := strings.Cut(rest, "/"); ok {
			return "~/" + tail
		}
		return "~"
	}
	if dir == "/root" {
		return "~"
	}
	if rest, ok := strings.CutPrefix(dir, "/root/"); ok {
		return "~/" + rest
	}
	return dir
}

// edgeLine is a border in cells wide with left and right set into it;
// right goes, then left is cut, when they do not fit.
func edgeLine(bs lipgloss.Style, hz, left, right string, in int) string {
	lw, rw := 0, 0
	if left != "" {
		lw = lipgloss.Width(left) + 3 // "─ left "
	}
	if right != "" {
		rw = lipgloss.Width(right) + 3 // " right ─"
	}
	if lw+rw > in {
		right, rw = "", 0
	}
	if lw > in {
		if in >= 5 {
			left = ansi.Truncate(left, in-3, "…")
			lw = lipgloss.Width(left) + 3
		} else {
			left, lw = "", 0
		}
	}
	var b strings.Builder
	if left != "" {
		b.WriteString(bs.Render(hz+" ") + left + bs.Render(" "))
	}
	b.WriteString(bs.Render(strings.Repeat(hz, max(0, in-lw-rw))))
	if right != "" {
		b.WriteString(bs.Render(" ") + right + bs.Render(" "+hz))
	}
	return b.String()
}

// deskCard is lines in a rounded box w wide with title and right set into
// its top border, each line two cells in from the sides.
func deskCard(col color.Color, title, right string, lines []string, w int) []string {
	if w < 6 {
		return nil
	}
	bs := lipgloss.NewStyle().Foreground(col)
	in := w - 2
	out := []string{bs.Render("╭") + edgeLine(bs, "─", title, right, in) + bs.Render("╮")}
	for _, l := range lines {
		out = append(out, bs.Render("│")+"  "+Fit(l, in-4)+"  "+bs.Render("│"))
	}
	return append(out, bs.Render("╰"+strings.Repeat("─", in)+"╯"))
}

// The launch form's fields, in their order.
const (
	launchDir    = iota
	launchCmd    // the chips
	launchCustom // only when Custom… is chosen
	launchBranch // a worktree of the directory's repository (worktrunk)
	launchName
	launchHost // over several hosts, and the first then
)

// chip is a command offered: its label, a short one, and the command sent ("" is Claude Code's default).
type chip struct{ label, short, cmd string }

// launchChips is the picker's own chips; recent commands and Custom… follow.
var launchChips = []chip{
	{"Claude", "Claude", ""},
	{"agy", "agy", "agy"},
	{"Shell", "Shell", "shell"},
	{"Claude Opus", "Opus", "claude --model opus"},
	{"Claude Sonnet", "Sonnet", "claude --model sonnet"},
}

// customChip is the last chip: the command is typed.
var customChip = chip{"Custom…", "Custom…", ""}

// maxRecentChips is how many recent commands the picker offers.
const maxRecentChips = 3

// chipsFor is the picker's chips with recent commands (newest first) not among them.
func chipsFor(recent []string) []chip {
	out := slices.Clone(launchChips)
	n := 0
	for _, cmd := range recent {
		cmd = strings.TrimSpace(cmd)
		if cmd == "" || isClaude(cmd) || n == maxRecentChips || slices.ContainsFunc(out, func(c chip) bool { return c.cmd == cmd }) {
			continue
		}
		label := ansi.Truncate(cmd, 18, "…")
		out = append(out, chip{label, ansi.Truncate(cmd, 10, "…"), cmd})
		n++
	}
	return append(out, customChip)
}

// launchForm is n's form: a directory, completed from fleetd's machine as
// it is typed, a branch to work on in a worktree of its own (worktrunk),
// the command and a name.
type launchForm struct {
	dir, branch, custom, name textinput.Model
	field                     int
	chips                     []chip
	cmd                       int      // the chosen chip
	prefilled                 bool     // the directory is the focused session's, untouched: tab moves on
	sugg                      []string // the directories offered under the field
	recent                    bool     // they are the recent ones: nothing is typed
	hi, top                   int      // the highlighted one, the first in view
	moved                     bool     // ↑↓ chose it
	n                         int      // the directory's edits: an answer for an older one is dropped
	waiting                   bool     // a lookup is due or out
	lookErr                   string
	err                       string // the launch's failure
	busy                      bool   // the launch is out
	recents                   []string
	host                      string // over several hosts: where the session is made
}

// isCustom: Custom… is chosen.
func (f *launchForm) isCustom() bool { return f.cmd == len(f.chips)-1 }

func newLaunchForm(t *Theme, recents, cmds []string) *launchForm {
	in := func(ph string) textinput.Model {
		m := textinput.New()
		m.Prompt, m.Placeholder = "", ph
		return m
	}
	f := &launchForm{dir: in("type a path · tab completes"), branch: in("none: the directory itself · a branch: a worktree of its own"),
		custom: in("any command, run in the directory"), name: in(""), recents: recents, chips: chipsFor(cmds)}
	f.dir.ShowSuggestions = true
	f.style(t)
	f.dir.Focus()
	f.offerRecent()
	return f
}

// style gives the fields the theme's colors and a steady cursor.
func (f *launchForm) style(t *Theme) {
	s := textinput.DefaultStyles(t.Dark)
	text := lipgloss.NewStyle().Foreground(t.Text)
	s.Focused.Text, s.Blurred.Text = text, text
	s.Focused.Placeholder, s.Blurred.Placeholder = t.Muted, t.Muted
	s.Focused.Suggestion, s.Blurred.Suggestion = t.Muted, t.Muted
	s.Cursor.Color, s.Cursor.Blink = t.Amber, false
	for _, m := range []*textinput.Model{&f.dir, &f.branch, &f.custom, &f.name} {
		m.SetStyles(s)
	}
}

// offerRecent lists the recent directories.
func (f *launchForm) offerRecent() {
	f.sugg, f.recent, f.hi, f.moved, f.waiting, f.lookErr = f.recents, true, 0, false, false, ""
	f.ghost()
}

// ghost shows the rest of the highlighted directory after what is typed; none when filled in.
func (f *launchForm) ghost() {
	if f.hi < len(f.sugg) && !f.prefilled {
		f.dir.SetSuggestions([]string{f.sugg[f.hi]})
	} else {
		f.dir.SetSuggestions(nil)
	}
}

func (f *launchForm) fields() []int {
	fs := []int{launchDir, launchCmd, launchBranch, launchName}
	if f.isCustom() {
		fs = []int{launchDir, launchCmd, launchCustom, launchBranch, launchName}
	}
	if f.host != "" {
		fs = append([]int{launchHost}, fs...)
	}
	return fs
}

// next is the field after this one (by), wrapping.
func (f *launchForm) next(by int) int {
	fs := f.fields()
	i := max(0, slices.Index(fs, f.field))
	return fs[(i+by+len(fs))%len(fs)]
}

func (f *launchForm) focus(field int) tea.Cmd {
	f.field = field
	f.dir.Blur()
	f.branch.Blur()
	f.custom.Blur()
	f.name.Blur()
	switch field {
	case launchDir:
		return f.dir.Focus()
	case launchBranch:
		return f.branch.Focus()
	case launchCustom:
		return f.custom.Focus()
	case launchName:
		return f.name.Focus()
	}
	return nil
}

// formKey takes a key while the form is open.
func (d *deskTab) formKey(m tea.KeyPressMsg, c *Ctx) tea.Cmd {
	f := d.form
	k := m.String()
	switch k {
	case "esc":
		d.form = nil
		return nil
	case "enter":
		return d.launch(c)
	case "shift+tab":
		return f.focus(f.next(-1))
	}
	switch f.field {
	case launchHost:
		hs := d.formHosts()
		i := slices.Index(hs, f.host)
		switch k {
		case "left":
			return d.formHost(hs[max(0, i-1)], c)
		case "right", "space":
			return d.formHost(hs[min(len(hs)-1, i+1)], c)
		case "tab", "down":
			return f.focus(f.next(1))
		case "up":
			return f.focus(f.next(-1))
		}
		return nil
	case launchDir:
		switch k {
		case "tab":
			if !f.prefilled && f.accept() {
				return f.lookup(d.formClient(c), c.FleetGen)
			}
			return f.focus(f.next(1))
		case "up", "ctrl+p":
			if f.hi > 0 {
				f.hi, f.moved, f.prefilled = f.hi-1, true, false
				f.ghost()
			} else if f.host != "" {
				return f.focus(launchHost)
			}
			return nil
		case "down", "ctrl+n":
			if f.hi+1 < len(f.sugg) {
				f.hi, f.moved, f.prefilled = f.hi+1, true, false
				f.ghost()
				return nil
			}
			return f.focus(f.next(1))
		}
		return f.typeInto(m)
	case launchCmd:
		n := len(f.chips)
		switch k {
		case "left":
			f.cmd = (f.cmd + n - 1) % n
		case "right", "space":
			f.cmd = (f.cmd + 1) % n
		case "tab", "down":
			return f.focus(f.next(1))
		case "up":
			return f.focus(f.next(-1))
		default:
			if typed(m) { // any command is typed straight in: it is Custom…
				f.cmd = n - 1
				return tea.Batch(f.focus(launchCustom), f.typeInto(m))
			}
		}
		return nil
	}
	switch k {
	case "tab", "down":
		return f.focus(f.next(1))
	case "up":
		return f.focus(f.next(-1))
	}
	return f.typeInto(m)
}

// typed: the key is a character, as a field takes it.
func typed(m tea.KeyPressMsg) bool {
	r := []rune(m.Text)
	return len(r) == 1 && r[0] > ' ' && m.Mod&^tea.ModShift == 0
}

// typeInto gives a key or a paste to the field in focus; an edit of the
// directory looks again.
func (f *launchForm) typeInto(msg tea.Msg) tea.Cmd {
	if _, paste := msg.(tea.PasteMsg); paste && f.field == launchCmd { // a command pasted on the chips is Custom…
		f.cmd = len(f.chips) - 1
		return tea.Batch(f.focus(launchCustom), f.typeInto(msg))
	}
	in := map[int]*textinput.Model{launchDir: &f.dir, launchBranch: &f.branch, launchCustom: &f.custom, launchName: &f.name}[f.field]
	if in == nil {
		return nil
	}
	before := in.Value()
	var cmd tea.Cmd
	*in, cmd = in.Update(msg)
	if in.Value() == before {
		return cmd
	}
	f.err = ""
	if f.field == launchDir {
		return tea.Batch(cmd, f.edited())
	}
	return cmd
}

// edited follows an edit of the directory: the offers narrow to those that
// still match at once, and fleetd is asked once typing pauses.
func (f *launchForm) edited() tea.Cmd {
	f.n++
	f.moved, f.prefilled = false, false
	v := f.dir.Value()
	if v == "" {
		f.offerRecent()
		return nil
	}
	f.sugg = slices.DeleteFunc(slices.Clone(f.sugg), func(s string) bool { return !completes(v, s) && !strings.EqualFold(s, v) })
	f.hi, f.waiting = 0, true
	f.ghost()
	n := f.n
	return tea.Tick(dirsWait, func(time.Time) tea.Msg { return dirsTickMsg{n: n} })
}

// accept takes the highlighted directory into the field and descends into
// it; false when there is none to take.
func (f *launchForm) accept() bool {
	if f.hi >= len(f.sugg) {
		return false
	}
	v := strings.TrimSuffix(f.sugg[f.hi], "/") + "/"
	if v == f.dir.Value() {
		return false
	}
	f.dir.SetValue(v)
	f.dir.CursorEnd()
	f.n++
	f.sugg, f.recent, f.hi, f.moved, f.waiting = nil, false, 0, false, true
	f.ghost()
	return true
}

// lookup asks fleetd for the directories that match what is typed.
func (f *launchForm) lookup(cl fleetapi.Client, gen int) tea.Cmd {
	n, prefix := f.n, f.dir.Value()
	if cl == nil {
		return nil
	}
	f.waiting = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		defer cancel()
		dirs, err := cl.DeskDirs(ctx, prefix)
		return dirsMsg{n: n, dirs: dirs, err: err, gen: gen}
	}
}

// offered is fleetd's directories, unless typing has gone on since.
func (f *launchForm) offered(m dirsMsg) {
	if m.n != f.n {
		return
	}
	f.waiting = false
	if m.err != nil {
		f.sugg, f.lookErr = nil, m.err.Error()
	} else {
		f.sugg, f.lookErr = m.dirs, ""
	}
	f.recent, f.hi, f.top, f.moved = false, 0, 0, false
	f.ghost()
}

// target is the directory a launch goes to: the highlighted offer when ↑↓
// chose it, nothing is typed, or it finishes the name being typed; else
// what is typed (fleetd offers a directory's insides once it is typed
// whole, and ⏎ then means that directory).
func (f *launchForm) target() string {
	v := strings.TrimSpace(f.dir.Value())
	if f.hi < len(f.sugg) {
		pick := f.sugg[f.hi]
		if f.moved || v == "" || completes(v, pick) && !slices.Contains(f.sugg, v) {
			v = pick
		}
	}
	if len(v) > 1 {
		v = strings.TrimSuffix(v, "/")
	}
	return v
}

// completes: dir is beside what typed names, its name starting with the
// last part of typed, whatever the case; not a directory inside typed.
func completes(typed, dir string) bool {
	if typed == "" || strings.HasSuffix(typed, "/") || strings.HasPrefix(dir, typed+"/") {
		return false
	}
	return nameStarts(path.Base(dir), typed[strings.LastIndex(typed, "/")+1:])
}

// nameStarts: name starts with part, whatever the case.
func nameStarts(name, part string) bool {
	return len(name) >= len(part) && strings.EqualFold(name[:len(part)], part)
}

// autoName is the name fleetd gives a session in dir when none is asked
// for: the directory's, made unique as fleetd does.
func autoName(dir string, ss []fleetapi.DeskSession) string {
	base := path.Base(dir)
	taken := func(n string) bool {
		return slices.ContainsFunc(ss, func(s fleetapi.DeskSession) bool { return s.Name == n })
	}
	name := base
	for i := 2; taken(name); i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

// launch sends the form: the session is made, and the form closes when
// fleetd says it is (made), or shows why not.
func (d *deskTab) launch(c *Ctx) tea.Cmd {
	f := d.form
	if f.busy {
		return nil
	}
	dir := f.target()
	if dir == "" {
		f.err = "type a directory"
		return f.focus(launchDir)
	}
	command := f.chips[f.cmd].cmd
	if f.isCustom() {
		if command = strings.TrimSpace(f.custom.Value()); command == "" {
			f.err = "type the command to run"
			return f.focus(launchCustom)
		}
	}
	req := fleetapi.DeskCreate{Name: strings.TrimSpace(f.name.Value()), Dir: dir, Command: command, Workspace: d.active, Branch: f.branchName()}
	host := f.host
	cl, gen := d.formClient(c), c.FleetGen
	if host != d.here() {
		req.Workspace = "" // the ids are this host's: over there it is the first
		if _, no := d.farClient(host); no != nil || cl == nil {
			f.err = d.hosts.nameOf(host) + " is not up"
			return nil
		}
	}
	f.busy, f.err = true, ""
	d.opening++
	server, wait := d.server(), callTimeout
	if req.Branch != "" { // worktrunk makes the worktree first, running the repository's hooks
		wait = worktreeWait
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		s, err := cl.DeskCreate(ctx, req)
		if err == nil && s == nil {
			err = errors.New(server + " made no session")
		}
		return deskMadeMsg{s: s, err: err, gen: gen, host: host}
	}
}

// formView is the launch form as a card for the middle of a w×h body.
func (d *deskTab) formView(c *Ctx, w, h int) []string {
	f, th := d.form, c.Theme
	f.style(th)
	cw := min(w-4, 84)
	if cw < 24 || h < 5 {
		return []string{Fit(th.Selected.Render("New session")+th.Muted.Render(" · enlarge me"), w)}
	}
	in := cw - 6 // inside the card's margins
	const lw = 13
	fw := max(1, in-lw)
	label := func(field int, s string) string {
		if f.field == field {
			return lipgloss.NewStyle().Foreground(th.Amber).Bold(true).Render(Fit("▸ "+s, lw))
		}
		return th.Muted.Render(Fit("  "+s, lw))
	}
	rows := min(deskSuggests, max(1, h-17))
	if f.host != "" {
		rows = min(deskSuggests, max(1, h-18))
	}
	host, where := d.host(), "in "+d.wsName(d.active)+" · on "+d.host()
	if f.host != "" && f.host != d.here() {
		host = d.hosts.nameOf(f.host)
		where = "on " + host
	}
	f.dir.SetWidth(fw - 1)
	lines := []string{""}
	if f.host != "" {
		lines = append(lines, label(launchHost, "Host")+d.hostField(th, fw))
	}
	lines = append(lines, label(launchDir, "Directory")+fieldView(f.dir.View(), fw))
	lines = append(lines, f.offersView(th, rows, lw, fw)...)
	lines = append(lines, "", label(launchCmd, "Command")+f.chipsView(th, fw))
	switch {
	case f.isCustom():
		f.custom.SetWidth(fw - 1)
		lines = append(lines, label(launchCustom, "Run")+fieldView(f.custom.View(), fw))
	case f.field == launchCmd:
		lines = append(lines, strings.Repeat(" ", lw)+th.Muted.Render(Fit("←→ choose · or type any command", fw)))
	default:
		lines = append(lines, "")
	}
	f.branch.SetWidth(fw - 1)
	lines = append(lines, label(launchBranch, "Branch")+fieldView(f.branch.View(), fw))
	f.name.Placeholder = "from the directory"
	if b := f.branchName(); b != "" {
		f.name.Placeholder = autoName(strings.ReplaceAll(b, "/", "-"), d.sessionsOf(f.host))
	} else if dir := f.target(); dir != "" {
		f.name.Placeholder = autoName(dir, d.sessionsOf(f.host))
	}
	f.name.SetWidth(fw - 1)
	lines = append(lines, "", label(launchName, "Name")+fieldView(f.name.View(), fw), "")

	switch {
	case f.busy && f.branchName() != "":
		lines = append(lines, paint(th.Amber, "◌ making the worktree, then launching…"))
	case f.busy:
		lines = append(lines, paint(th.Amber, "◌ launching…"))
	case f.err != "":
		lines = append(lines, th.Danger.Render("✕ ")+lipgloss.NewStyle().Foreground(th.Text).Render(oneLine(f.err)))
	case f.branchName() != "":
		lines = append(lines, th.Muted.Render("in a worktree of its own (worktrunk), in tmux on "+host))
	default:
		lines = append(lines, th.Muted.Render("in tmux on "+host+" · a reboot brings back what ran last"))
	}
	tab := "next"
	if f.field == launchDir && !f.prefilled && f.hi < len(f.sugg) {
		tab = "complete"
	}
	keys := []string{hint(th, keyIs("⏎", "launch")), hint(th, keyIs("tab", tab)), hint(th, keyIs("esc", "cancel"))}
	foot := strings.Join(keys, th.Muted.Render(" · "))
	if lipgloss.Width(foot) > in {
		foot = hint(th, keyIs("⏎", "launch"))
	}
	lines = append(lines, foot)
	return deskCard(th.Amber, th.Title.Render("New session"), th.Muted.Render(where), lines, cw)
}

// branchName is the branch typed, if any.
func (f *launchForm) branchName() string { return strings.TrimSpace(f.branch.Value()) }

// worktreeWait is how long a launch on a branch may take: fleetd waits up
// to DeskWorktreeWait on worktrunk.
const worktreeWait = fleetapi.DeskWorktreeWait + callTimeout

// fieldView is an input's view in w cells: the ghost of a completion runs
// past the input's own width, into its padding, which is cut.
func fieldView(v string, w int) string {
	if lipgloss.Width(v) > w {
		v = ansi.Truncate(v, w, "")
	}
	return v
}

// offersView is the directories under the field: rows lines, lw in.
func (f *launchForm) offersView(th *Theme, rows, lw, fw int) []string {
	out := make([]string, rows)
	pad := strings.Repeat(" ", lw)
	switch {
	case f.lookErr != "":
		out[0] = pad + th.Danger.Render("✕ ") + th.Muted.Render(oneLine(f.lookErr))
		return out
	case len(f.sugg) == 0 && f.waiting:
		out[0] = pad + th.Muted.Render("…")
		return out
	case len(f.sugg) == 0 && f.dir.Value() != "":
		out[0] = pad + th.Muted.Render("no directory here starts so; ⏎ launches in what is typed")
		return out
	}
	f.top = keepInView(f.top, f.hi, len(f.sugg), rows)
	typed := f.dir.Value()
	for i := 0; i < rows && f.top+i < len(f.sugg); i++ {
		j := f.top + i
		s := f.sugg[j]
		var line string
		if j == f.hi && !f.prefilled { // a filled-in directory is the one launched in: none is chosen
			line = paint(th.Amber, "▸ ") + th.Selected.Render(s)
		} else if typed != "" && strings.HasPrefix(s, typed) {
			line = "  " + th.Muted.Render(s[:len(typed)]) + lipgloss.NewStyle().Foreground(th.Text).Render(s[len(typed):])
		} else {
			line = "  " + lipgloss.NewStyle().Foreground(th.Text).Render(s)
		}
		var tag string
		switch {
		case i == 0 && f.recent:
			tag = th.Muted.Render("recent")
		case i == rows-1 && len(f.sugg) > f.top+rows:
			tag = th.Muted.Render(fmt.Sprintf("↓ %d more", len(f.sugg)-f.top-rows))
		}
		out[i] = pad + spread(line, tag, fw)
	}
	return out
}

// chipsView is the picker in w, the chosen chip lit; recent ones that do not fit are left out.
func (f *launchForm) chipsView(th *Theme, w int) string {
	render := func(short bool, drop int) string {
		var parts []string
		last := len(f.chips) - 1
		for i, ch := range f.chips {
			if i >= len(launchChips) && i < last && i >= last-drop && i != f.cmd {
				continue
			}
			l := ch.label
			if short {
				l = ch.short
			}
			switch {
			case i == f.cmd && f.field == launchCmd:
				parts = append(parts, lipgloss.NewStyle().Foreground(th.Ground).Background(th.Amber).Bold(true).Render(" ◉ "+l+" "))
			case i == f.cmd:
				parts = append(parts, th.Selected.Render(" ◉ "+l+" "))
			default:
				parts = append(parts, th.Muted.Render(" ○ ")+lipgloss.NewStyle().Foreground(th.Text).Render(l+" "))
			}
		}
		return strings.Join(parts, "")
	}
	recent := len(f.chips) - len(launchChips) - 1
	for drop := 0; ; drop++ {
		for _, short := range []bool{false, true} {
			if s := render(short, drop); lipgloss.Width(s) <= w || drop >= recent && short {
				return s
			}
		}
	}
}
