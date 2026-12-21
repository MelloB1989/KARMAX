package views

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
)

// OpenMsg is enter on a row whose view has on_enter: open Open (task, diff,
// thread, file or url) named Value.
type OpenMsg struct {
	View  string // the spec's name
	Open  string
	Value string
	Row   Row
}

type fetchedMsg struct {
	id, seq int64
	rows    Rows
	err     error
	at      time.Time
	md      []string // markdown rendered off the UI goroutine, at mdW
	mdW     int
}

type tickMsg struct{ id, gen int64 }

var ids atomic.Int64

// Model is one view's tab. The caller sends it every message (it ignores
// other views'), and draws it with View.
type Model struct {
	id    int64
	spec  *Spec
	path  string
	bad   error // the spec did not load, or its source could not be made
	src   Source
	theme Theme
	now   func() time.Time

	title    string
	rows     Rows
	have     bool      // rows holds a fetch's result
	fetched  time.Time // the last good fetch
	fetchErr error
	loading  bool
	loadAt   time.Time // when the running fetch started
	seq      int64     // the running fetch; results of others are dropped
	tickGen  int64
	gen      int64 // bumped whenever shown changes
	dataGen  int64 // bumped whenever rows changes

	shown  []Row    // rows after where, filter, sort and grouping
	groups []string // each shown row's group, with group_by
	cols   []Column

	sel, off   int
	lane       int   // board: the selected lane
	laneSel    []int // board: each lane's selected card
	scroll     int   // markdown, log
	follow     bool  // log: stay at the end
	filter     string
	filtering  bool
	lastW      int
	lastH      int
	mdCache    []string
	mdCacheFor [2]int64 // width and generation mdCache was drawn for
	wCache     widthCache
	logCache   []string
	logFor     int64
	renderErr  error // the last View's recovered panic

	trust     *Trust
	untrusted string   // the command's hash, until the operator allows it
	argv      []string // the command, shown when it asks
}

type widthCache struct {
	w, gen int64
	cols   []Column
	ws     []int
}

// New is spec's view, fetching from env.
func New(spec *Spec, env Env, theme Theme) *Model {
	m := &Model{id: ids.Add(1), spec: spec, path: spec.Path, theme: theme, now: env.now, follow: true}
	if env.Now == nil {
		m.now = time.Now
	}
	m.title = spec.Title
	if t, err := spec.Expand(spec.Title, env.Project); err == nil {
		m.title = t
	}
	m.title = clean(m.title)
	m.src, m.bad = NewSource(spec, env)
	if cs, ok := m.src.(*commandSource); ok && env.Trust != nil {
		if h := CommandHash(env.Project["name"], spec.Name, cs.argv); !env.Trust.Trusted(h) {
			m.trust, m.untrusted, m.argv = env.Trust, h, cs.argv
		}
	}
	return m
}

// Untrusted reports whether the view waits for the operator to allow its
// command (y), so the caller sends it keys.
func (m *Model) Untrusted() bool { return m.untrusted != "" }

// Broken is the tab for a spec file that did not load: it shows err.
func Broken(path string, err error, theme Theme) *Model {
	return &Model{id: ids.Add(1), path: path, bad: err, theme: theme, now: time.Now}
}

// Title is the tab's title.
func (m *Model) Title() string {
	if m.spec == nil {
		return "⚠ " + clean(baseName(m.path))
	}
	return m.title
}

// Spec is the view's spec, nil for a Broken one.
func (m *Model) Spec() *Spec { return m.spec }

// Filtering reports whether the view is reading a filter, so the caller
// sends it every key.
func (m *Model) Filtering() bool { return m.filtering }

// Init starts the first fetch and the refresh ticks.
func (m *Model) Init() tea.Cmd {
	if m.bad != nil || m.untrusted != "" {
		return nil
	}
	m.tickGen++
	return tea.Batch(m.fetch(), m.tick())
}

func (m *Model) tick() tea.Cmd {
	id, gen := m.id, m.tickGen
	return tea.Tick(m.spec.Refresh, func(time.Time) tea.Msg { return tickMsg{id: id, gen: gen} })
}

// fetchGrace is how long past its source's timeout a fetch may run before
// the view gives up on it.
const fetchGrace = 5 * time.Second

func (m *Model) fetch() tea.Cmd {
	if m.loading || m.src == nil || m.untrusted != "" {
		return nil
	}
	m.loading, m.loadAt = true, m.now()
	m.seq++
	src, id, seq, now, timeout := m.src, m.id, m.seq, m.now, m.spec.Source.Timeout
	mdW, dark := 0, m.theme.Dark
	if m.spec.Layout == "markdown" {
		mdW = max(m.lastW, 80)
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), timeout+fetchGrace)
		defer cancel()
		rows, err := safeFetch(ctx, src)
		msg := fetchedMsg{id: id, seq: seq, rows: rows, err: err, at: now()}
		if err == nil && mdW > 0 && rows.Text != "" {
			msg.md, msg.mdW = renderMarkdown(capMarkdown(rows.Text), mdW, dark), mdW
		}
		return msg
	}
}

// safeFetch is src.Fetch, which returns by ctx's deadline even when the
// source does not honour ctx, and turns a panic into an error.
func safeFetch(ctx context.Context, src Source) (Rows, error) {
	type result struct {
		r   Rows
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- result{Rows{}, fmt.Errorf("source failed: %v", p)}
			}
		}()
		r, err := src.Fetch(ctx)
		done <- result{r, err}
	}()
	select {
	case res := <-done:
		return res.r, res.err
	case <-ctx.Done():
		return Rows{}, errors.New("timed out")
	}
}

// Update handles the view's own messages and, when it has focus, keys.
func (m *Model) Update(msg tea.Msg) (*Model, tea.Cmd) {
	switch msg := msg.(type) {
	case fetchedMsg:
		if msg.id != m.id || msg.seq != 0 && msg.seq != m.seq {
			return m, nil
		}
		m.loading = false
		m.fetchErr = msg.err
		if msg.err == nil {
			m.rows, m.have, m.fetched = msg.rows, true, msg.at
			m.dataGen++
			m.derive()
			if msg.md != nil {
				m.mdCache, m.mdCacheFor = msg.md, [2]int64{int64(msg.mdW), m.mdGen()}
			}
		}
	case tickMsg:
		if msg.id != m.id || msg.gen != m.tickGen {
			return m, nil
		}
		m.watchdog()
		return m, tea.Batch(m.fetch(), m.tick())
	case tea.KeyPressMsg:
		return m, m.key(msg)
	}
	return m, nil
}

// watchdog gives up on a fetch that has run well past its timeout, so
// loading never sticks; its result, if it ever comes, is dropped.
func (m *Model) watchdog() {
	if m.loading && m.now().Sub(m.loadAt) > m.spec.Source.Timeout+2*fetchGrace {
		m.loading = false
		m.seq++
		m.fetchErr = errors.New("the fetch did not finish")
	}
}

// SetRows sets the view's data as a fetch would; for tests and callers
// that fetch themselves.
func (m *Model) SetRows(r Rows, err error, at time.Time) {
	m.Update(fetchedMsg{id: m.id, rows: r, err: err, at: at})
}

func (m *Model) key(k tea.KeyPressMsg) tea.Cmd {
	if m.filtering {
		switch k.String() {
		case "enter":
			m.filtering = false
		case "esc":
			m.filtering, m.filter = false, ""
			m.derive()
		case "backspace":
			if r := []rune(m.filter); len(r) > 0 {
				m.filter = string(r[:len(r)-1])
				m.derive()
			}
		default:
			if t := k.Text; t != "" && len([]rune(m.filter)) < 200 {
				m.filter += clean(t)
				m.derive()
			}
		}
		return nil
	}
	if m.bad != nil {
		return nil
	}
	if m.untrusted != "" {
		if k.String() != "y" {
			return nil
		}
		if err := m.trust.Allow(m.untrusted); err != nil {
			m.fetchErr = fmt.Errorf("could not record the command as allowed: %v", err)
		}
		m.untrusted = ""
		return m.Init()
	}
	page := max(1, m.lastH-3)
	switch k.String() {
	case "r":
		return m.fetch()
	case "/":
		m.filtering = true
	case "esc":
		if m.filter != "" {
			m.filter = ""
			m.derive()
		}
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup":
		m.move(-page)
	case "pgdown", "space":
		m.move(page)
	case "home", "g":
		m.move(-1 << 30)
	case "end", "G":
		m.move(1 << 30)
	case "left", "h":
		m.lane = max(0, m.lane-1)
	case "right", "l":
		m.lane++
	case "enter":
		return m.open()
	}
	return nil
}

func (m *Model) textual() bool { return m.spec.Layout == "markdown" || m.spec.Layout == "log" }

func (m *Model) move(d int) {
	switch {
	case m.textual():
		if m.follow && m.spec.Layout == "log" {
			// following, the view sits at the end even before it is drawn
			m.scroll = max(0, len(m.logLines())-max(1, m.lastH-1))
		}
		m.scroll = max(0, m.scroll+d)
		m.follow = false
		if d >= 1<<29 {
			m.follow = true
		}
	case m.spec.Layout == "board":
		lanes := m.lanes()
		if len(lanes) == 0 {
			return
		}
		m.lane = max(0, min(m.lane, len(lanes)-1))
		for len(m.laneSel) < len(lanes) {
			m.laneSel = append(m.laneSel, 0)
		}
		n := len(lanes[m.lane].rows)
		m.laneSel[m.lane] = max(0, min(m.laneSel[m.lane]+d, n-1))
	default:
		m.sel = max(0, min(m.sel+d, len(m.shown)-1))
	}
}

// selected is the selected row, nil when there is none.
func (m *Model) selected() Row {
	if m.spec.Layout == "board" {
		lanes := m.lanes()
		if m.lane >= len(lanes) {
			return nil
		}
		l := lanes[m.lane]
		i := 0
		if m.lane < len(m.laneSel) {
			i = m.laneSel[m.lane]
		}
		if i < len(l.rows) {
			return l.rows[i]
		}
		return nil
	}
	if m.sel < len(m.shown) {
		return m.shown[m.sel]
	}
	return nil
}

func (m *Model) open() tea.Cmd {
	oe := m.spec.OnEnter
	row := m.selected()
	if oe == nil || row == nil {
		return nil
	}
	v := Text(Lookup(row, oe.Field))
	if v == "" {
		v = Text(row["id"])
	}
	if v == "" {
		return nil
	}
	msg := OpenMsg{View: m.spec.Name, Open: oe.Open, Value: v, Row: row}
	return func() tea.Msg { return msg }
}

// derive filters, sorts and groups the rows, keeping the selection in range.
func (m *Model) derive() {
	if m.spec == nil {
		return
	}
	m.cols = m.spec.Columns
	if len(m.cols) == 0 {
		for _, c := range m.rows.Columns {
			m.cols = append(m.cols, Column{Field: c, Title: c, Format: "text", Align: "left"})
		}
	}
	needle := strings.ToLower(m.filter)
	var out []Row
	for _, r := range m.rows.Items {
		if !m.spec.where.Match(r) {
			continue
		}
		if needle != "" && !m.rowHas(r, needle) {
			continue
		}
		out = append(out, r)
	}
	keys := m.spec.Sort
	if g := m.spec.GroupBy; g != "" {
		keys = append([]SortKey{{Field: g}}, keys...)
	}
	if len(keys) > 0 {
		slices.SortStableFunc(out, func(a, b Row) int {
			for _, k := range keys {
				c := Compare(Lookup(a, k.Field), Lookup(b, k.Field))
				if k.Desc {
					c = -c
				}
				if c != 0 {
					return c
				}
			}
			return 0
		})
	}
	m.shown = out
	m.groups = nil
	if g := m.spec.GroupBy; g != "" {
		m.groups = make([]string, len(out))
		for i, r := range out {
			m.groups[i] = clean(Text(Lookup(r, g)))
		}
	}
	m.sel = max(0, min(m.sel, len(m.shown)-1))
	m.gen++
}

func (m *Model) rowHas(r Row, needle string) bool {
	if strings.Contains(strings.ToLower(Text(r["line"])), needle) {
		return true
	}
	for _, c := range m.cols {
		if strings.Contains(strings.ToLower(Text(Lookup(r, c.Field))), needle) {
			return true
		}
	}
	return false
}
