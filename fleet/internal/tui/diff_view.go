package tui

import (
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// DiffView reads an agent's work: a timeline of its commits and snapshots
// and the changed files on the left, the selected file's diff (unified or
// side by side) on the right. It is a component, not a tab: a tab embeds
// it, hands it its keys, and gives it the diffs it loads.
type DiffView struct {
	// Load fetches the diff at a timeline item when [ or ] steps to it;
	// its command answers with a DiffLoadedMsg for the item's Ref. Nil:
	// the timeline only marks the item.
	Load func(it fleetapi.TimelineItem) tea.Cmd

	committed, worktree *fleetapi.Diff
	showWT              bool
	items               []fleetapi.TimelineItem
	at                  int    // the selected timeline item
	loading             string // the Ref being loaded, or ""
	loadErr             string

	file, fileOff int  // the selected file and the file list's scroll
	off           int  // the diff pane's first row
	onFiles       bool // the file list has the keys, not the diff
	side          bool // side by side wanted (when it fits)
	lastW, lastH  int  // the diff pane's rows, from the last View

	searching bool
	search    textinput.Model
	query     string // the last search
	note      string // what the last search or step said

	hl hlCache
}

// DiffLoadedMsg is a diff a DiffView's Load fetched, for the timeline item
// at Ref.
type DiffLoadedMsg struct {
	Ref  string
	Diff *fleetapi.Diff
	Err  error
}

// NewDiffView is an empty viewer: set its diffs and timeline.
func NewDiffView() *DiffView {
	in := textinput.New()
	in.Prompt = "/"
	in.Placeholder = "search the diff"
	return &DiffView{search: in}
}

// SetDiff sets the committed diff, keeping the selected file when it is
// still there.
func (v *DiffView) SetDiff(d *fleetapi.Diff) {
	path := v.path()
	v.committed = d
	if d != nil {
		v.showWT = false
	}
	v.reselect(path)
}

// SetWorkTree sets the diff of the uncommitted changes (nil: none); w
// toggles to it when there is a committed diff too.
func (v *DiffView) SetWorkTree(d *fleetapi.Diff) {
	path := v.path()
	v.worktree = d
	if d == nil || v.committed == nil {
		v.showWT = d != nil
	}
	v.reselect(path)
}

// SetTimeline sets the commits and snapshots to step through, selecting
// the newest.
func (v *DiffView) SetTimeline(tl *fleetapi.Timeline) {
	v.items = nil
	if tl != nil {
		v.items = tl.Items
	}
	v.at = max(0, len(v.items)-1)
	v.loading = ""
}

// Shown is the diff on screen: the uncommitted one under w, else the
// committed one.
func (v *DiffView) Shown() *fleetapi.Diff {
	if v.showWT && v.worktree != nil {
		return v.worktree
	}
	if v.committed != nil {
		return v.committed
	}
	return v.worktree
}

// Capturing reports that the search field has the keys.
func (v *DiffView) Capturing() bool { return v.searching }

func (v *DiffView) Help() []key.Binding {
	h := []key.Binding{
		key.NewBinding(key.WithKeys("up", "down"), key.WithHelp("↑↓", "scroll")),
		keyIs("f", "files"), keyIs("s", "side by side"),
		key.NewBinding(key.WithKeys("n", "N"), key.WithHelp("n/N", "hunk")),
		keyIs("/", "search"), keyIs("y", "copy path"),
	}
	if len(v.items) > 1 {
		h = append(h, key.NewBinding(key.WithKeys("[", "]"), key.WithHelp("[ ]", "timeline")))
	}
	if v.committed != nil && v.worktree != nil {
		h = append(h, keyIs("w", "uncommitted"))
	}
	return h
}

func (v *DiffView) Update(msg tea.Msg, c *Ctx) tea.Cmd {
	switch m := msg.(type) {
	case DiffLoadedMsg:
		if m.Ref != v.loading {
			return nil
		}
		v.loading = ""
		if m.Err != nil {
			v.loadErr = m.Err.Error()
			return nil
		}
		v.loadErr = ""
		v.SetDiff(m.Diff)
		return nil
	case tea.KeyPressMsg:
		if v.searching {
			return v.searchKey(m, c)
		}
		return v.key(m.String(), c)
	}
	return nil
}

func (v *DiffView) searchKey(m tea.KeyPressMsg, c *Ctx) tea.Cmd {
	switch m.String() {
	case "enter":
		v.searching = false
		v.search.Blur()
		if q := strings.TrimSpace(v.search.Value()); q != "" {
			v.query = q
		}
		v.search.SetValue("")
		v.find(c, v.query)
	case "esc":
		v.searching = false
		v.search.Blur()
		v.search.SetValue("")
	default:
		var cmd tea.Cmd
		v.search, cmd = v.search.Update(m)
		return cmd
	}
	return nil
}

func (v *DiffView) key(k string, c *Ctx) tea.Cmd {
	d := v.Shown()
	n := 0
	if d != nil {
		n = len(d.Files)
	}
	page := max(1, v.lastH-1)
	switch k {
	case "f":
		v.onFiles = !v.onFiles
	case "enter":
		v.onFiles = false
	case "s":
		v.side = !v.side
		v.off = 0
	case "w":
		if v.committed != nil && v.worktree != nil {
			path := v.path()
			v.showWT = !v.showWT
			v.reselect(path)
		}
	case "[", "]":
		return v.step(k == "]")
	case "n", "N":
		v.hunk(c, k == "n")
	case "/":
		v.searching = true
		return v.search.Focus()
	case "y":
		if p := v.path(); p != "" {
			return tea.Batch(tea.SetClipboard(p), toast("copied "+p, false))
		}
	case "up", "k", "down", "j", "pgup", "pgdown", "home", "g", "end", "G":
		delta := map[string]int{"up": -1, "k": -1, "down": 1, "j": 1, "pgup": -page, "pgdown": page,
			"home": -1 << 30, "g": -1 << 30, "end": 1 << 30, "G": 1 << 30}[k]
		if v.onFiles {
			if n > 0 {
				v.pick(max(0, min(n-1, v.file+delta)))
			}
			return nil
		}
		rows := len(v.rows(c))
		v.off = max(0, min(v.off+delta, rows-v.lastH))
	}
	return nil
}

// step moves along the timeline and loads the diff there.
func (v *DiffView) step(fwd bool) tea.Cmd {
	to := v.at - 1
	if fwd {
		to = v.at + 1
	}
	if to < 0 || to >= len(v.items) {
		return nil
	}
	v.at = to
	v.loadErr = ""
	if v.Load == nil {
		return nil
	}
	it := v.items[to]
	v.loading = it.Ref
	return v.Load(it)
}

// pick selects file i, at its top.
func (v *DiffView) pick(i int) {
	if i != v.file {
		v.off = 0
	}
	v.file = i
}

// path is the selected file's path, or "".
func (v *DiffView) path() string {
	if d := v.Shown(); d != nil && v.file < len(d.Files) {
		return d.Files[v.file].Path
	}
	return ""
}

// reselect selects the file at path in the diff now shown, or the first.
func (v *DiffView) reselect(path string) {
	v.file, v.fileOff, v.off = 0, 0, 0
	if d := v.Shown(); d != nil {
		for i, f := range d.Files {
			if f.Path == path {
				v.file = i
				break
			}
		}
	}
}

// hunk moves to the next (or previous) hunk, into the next file with one
// at either end.
func (v *DiffView) hunk(c *Ctx, fwd bool) {
	d := v.Shown()
	if d == nil {
		return
	}
	heads := func() []int {
		var out []int
		for i, r := range v.rows(c) {
			if r.head {
				out = append(out, i)
			}
		}
		return out
	}
	hs := heads()
	if fwd {
		for _, r := range hs {
			if r > v.off {
				v.off = r
				return
			}
		}
		for i := v.file + 1; i < len(d.Files); i++ {
			if len(d.Files[i].Hunks) > 0 {
				v.pick(i)
				return
			}
		}
		v.note = "no more hunks"
		return
	}
	for j := len(hs) - 1; j >= 0; j-- {
		if hs[j] < v.off {
			v.off = hs[j]
			return
		}
	}
	for i := v.file - 1; i >= 0; i-- {
		if len(d.Files[i].Hunks) > 0 {
			v.pick(i)
			if hs := heads(); len(hs) > 0 {
				v.off = hs[len(hs)-1]
			}
			return
		}
	}
	v.note = "no hunk before"
}

// find moves to the next row holding q (any case), from the row after the
// top one, on through the files and around.
func (v *DiffView) find(c *Ctx, q string) {
	d := v.Shown()
	if d == nil || q == "" || len(d.Files) == 0 {
		return
	}
	q = strings.ToLower(q)
	n := len(d.Files)
	start := v.file
	for k := 0; k <= n; k++ {
		i := (start + k) % n
		rows := v.fileRows(c, d, i)
		from := 0
		if k == 0 {
			from = v.off + 1
		}
		if k == n { // back round to the first file: only what is above
			rows = rows[:min(len(rows), v.off+1)]
		}
		for r := from; r < len(rows); r++ {
			if strings.Contains(strings.ToLower(rowText(d.Files[i], rows[r])), q) {
				v.pick(i)
				v.off = r
				v.note = ""
				return
			}
		}
	}
	v.note = "no match for " + q
}
