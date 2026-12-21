package views

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// update rewrites the golden files: go test ./internal/tui/views -update.
var update = flag.Bool("update", false, "rewrite the golden files")

func TestMain(m *testing.M) {
	time.Local = time.UTC
	os.Exit(m.Run())
}

func golden(t *testing.T, name, v string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	got := ansi.Strip(v) + "\n"
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from the golden file (go test -update rewrites it):\n%s", name, got)
	}
}

func checkSize(t *testing.T, v string, w, h int) {
	t.Helper()
	lines := strings.Split(v, "\n")
	if len(lines) != h {
		t.Fatalf("%d lines, want %d", len(lines), h)
	}
	for i, l := range lines {
		if lipgloss.Width(l) != w {
			t.Fatalf("line %d is %d cells, want %d: %q", i, lipgloss.Width(l), w, ansi.Strip(l))
		}
	}
}

func taskRows() Rows {
	at := func(d time.Duration) string { return t0.Add(-d).Format(time.RFC3339) }
	items := []map[string]any{
		{"task": "20261221-ui-tabs-1a2b", "agent": "agent-01", "state": "working", "milestone": "m1 tui", "blocked_on": "", "age": float64(5400), "pct": float64(60), "trend": []any{1.0, 3.0, 2.0, 5.0, 8.0}, "updated": at(10 * time.Minute), "size": float64(3 << 20), "msgs": float64(12)},
		{"task": "20261221-views-engine-9ba5", "agent": "agent-03", "state": "review", "milestone": "m1 tui", "blocked_on": "", "age": float64(9000), "pct": float64(95), "trend": []any{2.0, 2.0, 4.0, 6.0}, "updated": at(2 * time.Minute), "size": float64(800 << 10), "msgs": float64(31)},
		{"task": "20261220-fleetd-route-77c1", "agent": "agent-05", "state": "parked", "milestone": "m2 api", "blocked_on": "20261221-views-engine-9ba5", "age": float64(90000), "pct": float64(20), "trend": []any{5.0, 4.0, 1.0}, "updated": at(26 * time.Hour), "size": float64(12 << 30), "msgs": float64(4)},
		{"task": "20261221-docs-pass-0f0f", "agent": "agent-07", "state": "queued", "milestone": "m2 api", "blocked_on": "", "age": float64(300), "pct": float64(0), "trend": []any{}, "updated": at(time.Minute), "size": float64(2048), "msgs": float64(0)},
		{"task": "20261219-merge-train-aa01", "agent": "agent-02", "state": "merged", "milestone": "m1 tui", "blocked_on": "", "age": float64(200000), "pct": float64(100), "trend": []any{1.0, 9.0}, "updated": at(30 * time.Hour), "size": float64(15000), "msgs": float64(52000)},
	}
	return Rows{Columns: []string{"task", "agent", "state", "milestone", "blocked_on", "age", "pct", "trend", "updated", "size", "msgs"}, Items: items}
}

const tableSpec = `title: Tasks
source: {fleet: tasks}
group_by: milestone
sort: [-age, task]
columns:
  - {field: task, width: 28}
  - {field: agent}
  - {field: state, format: badge}
  - {field: blocked_on, title: "waits on"}
  - {field: age, format: age}
  - {field: pct, format: bar}
  - {field: trend, format: spark, width: 8}
  - {field: updated, format: time}
  - {field: size, format: bytes}
  - {field: msgs, format: count}
on_enter: {open: task}
`

var layoutSpecs = map[string]struct {
	spec string
	rows func() Rows
}{
	"table": {tableSpec, taskRows},
	"board": {`title: Board
source: {fleet: tasks}
layout: board
board: {by: state, order: [queued, working, review, merging, merged]}
columns: [{field: task}, {field: agent}, {field: age, format: age}, {field: state}]
`, taskRows},
	"list": {`source: {fleet: tasks}
layout: list
group_by: milestone
columns: [{field: task}, {field: agent}, {field: state, format: badge}, {field: age, format: age}]
`, taskRows},
	"kv": {`source: {fleet: tasks}
layout: kv
where: state in ["working", "review"]
columns: [{field: task}, {field: agent}, {field: pct, format: bar, title: progress}, {field: updated, format: time}]
`, taskRows},
	"split": {`source: {fleet: tasks}
layout: split
sort: [task]
columns: [{field: task}, {field: state, format: badge}, {field: age, format: age}]
`, taskRows},
	"spark": {`title: Coverage
source: {command: [cat, cov.tsv], format: table}
layout: spark
columns: [{field: coverage}, {field: tests}, {field: day}]
`, func() Rows {
		r := parseTable("day\tcoverage\ttests\n" + strings.Join(func() []string {
			var ls []string
			for i := range 30 {
				ls = append(ls, fmt.Sprintf("2026-11-%02d\t%.1f\t%d", i+1, 60+float64(i%7)*2.5+float64(i)/2, 400+i*7))
			}
			return ls
		}(), "\n"))
		return r
	}},
	"log": {`title: Git log
source: {command: [git, log, --oneline]}
`, func() Rows {
		var b strings.Builder
		for i := range 60 {
			fmt.Fprintf(&b, "%07x views: commit number %d with a \x1b[31mred\x1b[0m word\ttab\n", 0xabc000+i, i)
		}
		return parseText(b.String())
	}},
	"markdown": {`title: Notes
source: {file: NOTES.md}
`, func() Rows {
		return Rows{Text: "# Release notes\n\nThe **views** engine reads YAML specs.\n\n- tables\n- boards\n- sparks\n\n```\nkbuild go test ./...\n```\n"}
	}},
}

func newModel(t *testing.T, name, src string, rows Rows) *Model {
	t.Helper()
	s, err := Parse("views/"+name+".yaml", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	m := New(s, Env{Now: func() time.Time { return t0 }, Fleet: &fakeFleet{}, Runner: &fakeRunner{}, Dir: "."}, DefaultTheme(true))
	m.SetRows(rows, nil, t0.Add(-12*time.Second))
	return m
}

func TestGoldenLayouts(t *testing.T) {
	for name, l := range layoutSpecs {
		for _, sz := range [][2]int{{80, 24}, {120, 40}} {
			m := newModel(t, name, l.spec, l.rows())
			if m.spec.Layout != name && name != "table" {
				t.Fatalf("%s: layout %q", name, m.spec.Layout)
			}
			m.Update(key("down"))
			v := m.View(sz[0], sz[1])
			checkSize(t, v, sz[0], sz[1])
			golden(t, fmt.Sprintf("%s_%dx%d", name, sz[0], sz[1]), v)
		}
	}
}

func TestGoldenErrors(t *testing.T) {
	_, err := Parse("views/bad.yaml", []byte("titel: x"))
	m := Broken("views/bad.yaml", err, DefaultTheme(true))
	if m.Title() != "⚠ bad" {
		t.Errorf("title = %q", m.Title())
	}
	if m.Init() != nil {
		t.Error("a broken view fetches")
	}
	v := m.View(80, 24)
	checkSize(t, v, 80, 24)
	golden(t, "error_spec_80x24", v)

	m = newModel(t, "tasks", tableSpec, Rows{})
	m.have = false
	m.SetRows(Rows{}, errors.New("command: exit status 1: fatal: not a git repository"), t0)
	v = m.View(80, 24)
	checkSize(t, v, 80, 24)
	golden(t, "error_fetch_80x24", v)

	// a failed refresh keeps the last good rows and says so
	m = newModel(t, "tasks", tableSpec, taskRows())
	m.SetRows(Rows{}, errors.New("fleetd is away"), t0)
	v = m.View(120, 40)
	checkSize(t, v, 120, 40)
	if !strings.Contains(ansi.Strip(v), "20261221-ui-tabs-1a2b") || !strings.Contains(ansi.Strip(v), "⚠ fleetd is away · data from 12s") {
		t.Errorf("stale view:\n%s", ansi.Strip(v))
	}
	golden(t, "error_stale_120x40", v)
}

func TestTinySizes(t *testing.T) {
	for name, l := range layoutSpecs {
		m := newModel(t, name, l.spec, l.rows())
		for _, sz := range [][2]int{{1, 1}, {5, 2}, {20, 3}, {33, 7}, {80, 1}, {80, 2}, {1, 24}} {
			checkSize(t, m.View(sz[0], sz[1]), sz[0], sz[1])
			if m.renderErr != nil {
				t.Errorf("%s at %dx%d: %v", name, sz[0], sz[1], m.renderErr)
			}
		}
		if m.View(0, 5) != "" {
			t.Errorf("%s: drew at width 0", name)
		}
		m = newModel(t, name, l.spec, Rows{})
		checkSize(t, m.View(80, 24), 80, 24)
		if m.renderErr != nil {
			t.Errorf("%s with no rows: %v", name, m.renderErr)
		}
	}
}

func TestTinySizesDrawForReal(t *testing.T) {
	// a board one line high, a split with no columns
	m := newModel(t, "board", layoutSpecs["board"].spec, taskRows())
	m.View(80, 2)
	if m.renderErr != nil {
		t.Errorf("board h=2: %v", m.renderErr)
	}
	m = newModel(t, "split", "source: {fleet: tasks}\nlayout: split\n", Rows{Items: []map[string]any{{}}})
	m.View(80, 10)
	if m.renderErr != nil {
		t.Errorf("split without columns: %v", m.renderErr)
	}
}

func TestStaleness(t *testing.T) {
	m := newModel(t, "tasks", tableSpec, taskRows())
	if m.fetched != t0.Add(-12*time.Second) {
		t.Fatalf("fetched = %v", m.fetched)
	}
	m.SetRows(Rows{}, errors.New("away"), t0)
	m.SetRows(Rows{}, errors.New("away"), t0.Add(time.Minute))
	if m.fetched != t0.Add(-12*time.Second) {
		t.Errorf("a failed fetch moved fetched to %v", m.fetched)
	}
}

type hungSource struct{ release chan struct{} }

func (h hungSource) Fetch(context.Context) (Rows, error) {
	<-h.release
	return Rows{Columns: []string{"n"}, Items: []map[string]any{{"n": 1}}}, nil
}

func TestHungFetch(t *testing.T) {
	h := hungSource{make(chan struct{})}
	defer close(h.release)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := safeFetch(ctx, h); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("safeFetch on a hung source: %v", err)
	}

	now := t0
	s, _ := Parse("views/n.yaml", []byte("source: {fleet: jobs}\nrefresh: 2s"))
	m := New(s, Env{Fleet: &fakeFleet{}, Now: func() time.Time { return now }}, DefaultTheme(false))
	m.src = h
	stuck := m.fetch()
	if !m.loading || stuck == nil {
		t.Fatal("no fetch")
	}
	m.Update(tickMsg{id: m.id, gen: m.tickGen})
	if !m.loading {
		t.Error("gave up on a fetch at once")
	}
	now = now.Add(s.Source.Timeout + 3*fetchGrace)
	_, cmd := m.Update(tickMsg{id: m.id, gen: m.tickGen})
	if m.fetchErr == nil || !strings.Contains(m.fetchErr.Error(), "did not finish") {
		t.Errorf("watchdog: loading %v, err %v", m.loading, m.fetchErr)
	}
	if cmd == nil || !m.loading {
		t.Error("the watchdog did not let the next fetch start")
	}
	// the stuck fetch's late result is dropped
	m.Update(fetchedMsg{id: m.id, seq: m.seq - 1, rows: Rows{Items: []map[string]any{{"n": 9}}}, at: now})
	if m.have {
		t.Error("took a superseded fetch's rows")
	}
}

func TestTitleTemplateAndControls(t *testing.T) {
	s, err := Parse("views/t.yaml", []byte("title: \"{{project.name}} log\"\nsource: {fleet: tasks}"))
	if err != nil {
		t.Fatal(err)
	}
	m := New(s, Env{Fleet: &fakeFleet{}, Project: map[string]string{"name": "app\x1b]0;pwned\x07\nx"}}, DefaultTheme(true))
	if got := m.Title(); got != "app x log" {
		t.Errorf("title = %q", got)
	}
	m.SetRows(Rows{Columns: []string{"a"}, Items: []map[string]any{{"a": "ok\x1b[2J\x1b]8;;http://example.com\x07link\x1b]8;;\x07\rz"}}}, nil, t0)
	m.SetRows(Rows{}, errors.New("bad\x1b[31m\nthing\x1b]0;t\x07"), t0)
	v := m.View(80, 6)
	if strings.ContainsAny(ansi.Strip(v), "\x1b\x07\r") || !strings.Contains(ansi.Strip(v), "oklink z") || !strings.Contains(ansi.Strip(v), "bad") {
		t.Errorf("view:\n%q", ansi.Strip(v))
	}
	for _, l := range strings.Split(v, "\n") {
		if strings.Contains(l, "]0;") || strings.Contains(l, "]8;") {
			t.Errorf("an OSC survived: %q", l)
		}
	}
}

func key(s string) tea.KeyPressMsg {
	switch s {
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	case "left":
		return tea.KeyPressMsg{Code: tea.KeyLeft}
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "end":
		return tea.KeyPressMsg{Code: tea.KeyEnd}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

func TestKeys(t *testing.T) {
	m := newModel(t, "tasks", tableSpec, taskRows())
	// grouped m1 tui first, by -age: merge-train, views-engine, ui-tabs
	if got := Text(m.selected()["task"]); got != "20261219-merge-train-aa01" {
		t.Errorf("first = %s", got)
	}
	m.Update(key("down"))
	m.Update(key("down"))
	_, cmd := m.Update(key("enter"))
	if cmd == nil {
		t.Fatal("enter did nothing")
	}
	om, ok := cmd().(OpenMsg)
	if !ok || om.Open != "task" || om.Value != "20261221-ui-tabs-1a2b" || om.View != "tasks" {
		t.Errorf("open = %+v", om)
	}
	m.Update(key("end"))
	if got := Text(m.selected()["task"]); got != "20261221-docs-pass-0f0f" {
		t.Errorf("end = %s", got)
	}

	// filter
	m.Update(key("/"))
	if !m.Filtering() {
		t.Fatal("/ does not filter")
	}
	for _, r := range "agent-05" {
		m.Update(key(string(r)))
	}
	if len(m.shown) != 1 || Text(m.selected()["task"]) != "20261220-fleetd-route-77c1" {
		t.Errorf("filtered = %v", m.shown)
	}
	m.Update(key("backspace"))
	m.Update(key("enter"))
	if m.Filtering() || m.filter != "agent-0" || len(m.shown) != 5 {
		t.Errorf("filter %q shown %d", m.filter, len(m.shown))
	}
	v := ansi.Strip(m.View(80, 24))
	if !strings.Contains(v, "filter agent-0 (esc clears)") {
		t.Errorf("no filter in status:\n%s", v)
	}
	m.Update(key("/"))
	m.Update(key("z"))
	m.Update(key("esc"))
	if m.filter != "" || len(m.shown) != 5 {
		t.Errorf("esc kept %q", m.filter)
	}

	// board lanes
	m = newModel(t, "board", layoutSpecs["board"].spec, taskRows())
	m.View(120, 40)
	m.Update(key("right"))
	m.Update(key("right"))
	if got := Text(m.selected()["task"]); got != "20261221-views-engine-9ba5" {
		t.Errorf("board lane 3 = %s", got)
	}

	// log follows the end until scrolled up
	m = newModel(t, "log", layoutSpecs["log"].spec, layoutSpecs["log"].rows())
	if v := ansi.Strip(m.View(80, 10)); !strings.Contains(v, "commit number 59") {
		t.Errorf("log does not follow:\n%s", v)
	}
	m.Update(key("up"))
	if v := ansi.Strip(m.View(80, 10)); strings.Contains(v, "commit number 59") {
		t.Errorf("log did not scroll up:\n%s", v)
	}
}

type slowSource struct {
	n    int
	fail bool
}

func (s *slowSource) Fetch(ctx context.Context) (Rows, error) {
	s.n++
	if s.fail {
		return Rows{}, errors.New("boom")
	}
	if s.n == 4 {
		panic("source bug")
	}
	return Rows{Columns: []string{"n"}, Items: []map[string]any{{"n": float64(s.n)}}}, nil
}

func TestAsyncFetch(t *testing.T) {
	s, err := Parse("views/n.yaml", []byte("source: {fleet: jobs}\nrefresh: 2s"))
	if err != nil {
		t.Fatal(err)
	}
	src := &slowSource{}
	m := New(s, Env{Fleet: &fakeFleet{}, Now: func() time.Time { return t0 }}, DefaultTheme(false))
	m.src = src
	run := func(cmd tea.Cmd) {
		t.Helper()
		if cmd == nil {
			t.Fatal("no fetch")
		}
		m.Update(cmd())
	}
	if !strings.Contains(m.View(40, 5), "loading") {
		t.Error("no loading note")
	}
	run(m.fetch())
	if m.rows.Items[0]["n"] != float64(1) {
		t.Errorf("rows = %v", m.rows)
	}
	c1 := m.fetch()
	if m.fetch() != nil {
		t.Error("two fetches at once")
	}
	run(c1)
	src.fail = true
	run(m.fetch())
	if m.rows.Items[0]["n"] != float64(2) || m.fetchErr == nil {
		t.Errorf("lost the last good rows: %v %v", m.rows, m.fetchErr)
	}
	src.fail = false
	run(m.fetch())
	if m.fetchErr == nil || !strings.Contains(m.fetchErr.Error(), "source failed: source bug") {
		t.Errorf("panic not caught: %v", m.fetchErr)
	}

	// another view's messages are not this one's
	other := New(s, Env{Fleet: &fakeFleet{}}, DefaultTheme(false))
	other.Update(fetchedMsg{id: m.id, rows: Rows{Items: []map[string]any{{}}}})
	if other.have {
		t.Error("took another view's rows")
	}
	if _, cmd := other.Update(tickMsg{id: other.id, gen: 99}); cmd != nil {
		t.Error("a stale tick fetched")
	}
}
