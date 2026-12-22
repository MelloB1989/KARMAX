// Package views is the fleet TUI's custom views: a tab defined by a YAML or
// JSON file in a project's views dir, which says where its rows come from
// (fleet data, a command or a file) and how to lay them out.
package views

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Bounds and defaults.
const (
	MinRefresh     = 2 * time.Second
	DefaultRefresh = 30 * time.Second
	MaxRefresh     = 24 * time.Hour
	DefaultTimeout = 10 * time.Second
	MaxTimeout     = 5 * time.Minute
	MaxSpecBytes   = 256 << 10
)

// Enumerations a spec may use.
var (
	FleetKinds = []string{"tasks", "threads", "jobs", "approvals", "milestones", "agents", "events"}
	Formats    = []string{"json", "jsonl", "table", "text", "markdown"}
	CellFmts   = []string{"text", "age", "bytes", "bar", "spark", "badge", "count", "time"}
	Layouts    = []string{"table", "board", "list", "kv", "markdown", "log", "spark", "split"}
	Opens      = []string{"task", "diff", "thread", "file", "url"}
)

// Spec is one parsed, validated view.
type Spec struct {
	Path    string        // the file it came from
	Name    string        // the file's base name, without extension
	Title   string        // tab title
	Order   int           // tabs sort by Order, then Name
	Refresh time.Duration // how often to re-fetch
	Source  SourceSpec
	Where   string // the row filter, as written
	GroupBy string
	Sort    []SortKey
	Columns []Column
	Layout  string
	Board   Board
	OnEnter *OnEnter
	Vars    map[string]string

	where *Expr
}

// SourceSpec is where a view's rows come from: exactly one of Fleet, Command
// and File.
type SourceSpec struct {
	Fleet   string
	Command []string
	File    string
	Format  string
	Timeout time.Duration
}

// SortKey is one sort field; Desc for a leading "-".
type SortKey struct {
	Field string
	Desc  bool
}

// Column is one shown field.
type Column struct {
	Field  string
	Title  string
	Width  int // 0: sized to its content
	Format string
	Align  string // left | right
}

// Board is a board layout's lanes: rows by the value of By, lanes in Order
// first, then any others by name.
type Board struct {
	By    string
	Order []string
}

// OnEnter is what enter does on a row: open Open, named by the row's Field.
type OnEnter struct {
	Open  string
	Field string
}

// WhereExpr is the compiled where filter, nil when there is none.
func (s *Spec) WhereExpr() *Expr { return s.where }

// rawSpec is the file's shape; durations stay strings to report them well.
type rawSpec struct {
	Title   string            `yaml:"title"`
	Order   int               `yaml:"order"`
	Refresh string            `yaml:"refresh"`
	Source  rawSource         `yaml:"source"`
	Where   string            `yaml:"where"`
	GroupBy string            `yaml:"group_by"`
	Sort    []string          `yaml:"sort"`
	Columns []rawColumn       `yaml:"columns"`
	Layout  string            `yaml:"layout"`
	Board   *rawBoard         `yaml:"board"`
	OnEnter *rawOnEnter       `yaml:"on_enter"`
	Vars    map[string]string `yaml:"vars"`
}

type rawSource struct {
	Fleet   string   `yaml:"fleet"`
	Command []string `yaml:"command"`
	File    string   `yaml:"file"`
	Format  string   `yaml:"format"`
	Timeout string   `yaml:"timeout"`
}

type rawColumn struct {
	Field  string `yaml:"field"`
	Title  string `yaml:"title"`
	Width  int    `yaml:"width"`
	Format string `yaml:"format"`
	Align  string `yaml:"align"`
}

type rawBoard struct {
	By    string   `yaml:"by"`
	Order []string `yaml:"order"`
}

type rawOnEnter struct {
	Open  string `yaml:"open"`
	Field string `yaml:"field"`
}

// keys is every key the spec allows, by path ("" the top, "columns[]" each
// column).
var keys = map[string][]string{
	"":          {"title", "order", "refresh", "source", "where", "group_by", "sort", "columns", "layout", "board", "on_enter", "vars"},
	"source":    {"fleet", "command", "file", "format", "timeout"},
	"columns[]": {"field", "title", "width", "format", "align"},
	"board":     {"by", "order"},
	"on_enter":  {"open", "field"},
}

// Parse reads a spec from YAML or JSON (JSON is YAML), checks it and fills in
// its defaults. path names it in errors.
func Parse(path string, data []byte) (*Spec, error) {
	if len(data) > MaxSpecBytes {
		return nil, fmt.Errorf("%s: spec is larger than %d KiB", path, MaxSpecBytes>>10)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return nil, fmt.Errorf("%s: empty spec", path)
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: line %d: a spec is a mapping of fields", path, root.Line)
	}
	if err := checkKeys(root, ""); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	var raw rawSpec
	if err := root.Decode(&raw); err != nil {
		return nil, fmt.Errorf("%s: %v", path, cleanYAMLErr(err))
	}
	s, err := build(&raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	s.Path = path
	s.Name = baseName(path)
	if s.Title == "" {
		s.Title = s.Name
	}
	return s, nil
}

// checkKeys refuses keys the spec does not have, naming them and where, and
// YAML aliases anywhere.
func checkKeys(n *yaml.Node, at string) error {
	if n.Kind == yaml.AliasNode {
		return fmt.Errorf("line %d: aliases are not allowed", n.Line)
	}
	allowed, known := keys[at]
	if !known || n.Kind != yaml.MappingNode {
		next := "?"
		if at == "columns" {
			next = "columns[]"
		}
		for _, c := range n.Content {
			if err := checkKeys(c, next); err != nil {
				return err
			}
		}
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if !slices.Contains(allowed, k.Value) {
			where := "the spec"
			if at != "" {
				where = strings.TrimSuffix(at, "[]")
			}
			msg := fmt.Sprintf("line %d: unknown field %q in %s", k.Line, k.Value, where)
			if s := closest(k.Value, allowed); s != "" {
				msg += fmt.Sprintf(" (did you mean %q?)", s)
			}
			return errors.New(msg)
		}
		next := "?"
		if at == "" {
			next = k.Value
		}
		if err := checkKeys(v, next); err != nil {
			return err
		}
	}
	return nil
}

var yamlTypeErr = regexp.MustCompile(`line (\d+): cannot unmarshal !!(\w+) (?:` + "`" + `([^` + "`" + `]*)` + "`" + ` )?into (\S+)`)

// cleanYAMLErr says a type error in the spec's words.
func cleanYAMLErr(err error) error {
	var te *yaml.TypeError
	if !errors.As(err, &te) {
		return err
	}
	var msgs []string
	for _, e := range te.Errors {
		if m := yamlTypeErr.FindStringSubmatch(e); m != nil {
			want := m[4]
			switch {
			case strings.HasPrefix(want, "[]"):
				want = "a list"
			case strings.HasPrefix(want, "map"), strings.HasPrefix(want, "views."):
				want = "a mapping"
			case want == "int":
				want = "a whole number"
			default:
				want = "a " + want
			}
			what := fmt.Sprintf("%q", m[3])
			switch {
			case m[2] == "map":
				what = "a mapping"
			case m[2] == "seq":
				what = "a list"
			}
			msgs = append(msgs, fmt.Sprintf("line %s: %s should be %s", m[1], what, want))
			continue
		}
		msgs = append(msgs, e)
	}
	return errors.New(strings.Join(msgs, "; "))
}

func build(r *rawSpec) (*Spec, error) {
	s := &Spec{
		Title:   strings.TrimSpace(r.Title),
		Order:   r.Order,
		Where:   strings.TrimSpace(r.Where),
		GroupBy: r.GroupBy,
		Layout:  r.Layout,
		Vars:    r.Vars,
	}
	var err error
	if s.Refresh, err = duration("refresh", r.Refresh, DefaultRefresh, MinRefresh, MaxRefresh); err != nil {
		return nil, err
	}

	src := r.Source
	n := 0
	if src.Fleet != "" {
		n++
		if !slices.Contains(FleetKinds, src.Fleet) {
			return nil, oneOf("source.fleet", src.Fleet, FleetKinds)
		}
	}
	if len(src.Command) > 0 {
		n++
		if strings.TrimSpace(src.Command[0]) == "" {
			return nil, errors.New("source.command: the program is empty")
		}
	}
	if src.File != "" {
		n++
		if strings.HasPrefix(src.File, "/") || slices.Contains(strings.Split(src.File, "/"), "..") {
			return nil, fmt.Errorf("source.file: %q must be a path inside the project", src.File)
		}
	}
	if n != 1 {
		return nil, errors.New("source: needs exactly one of fleet, command and file")
	}
	s.Source = SourceSpec{Fleet: src.Fleet, Command: src.Command, File: src.File, Format: src.Format}
	if s.Source.Timeout, err = duration("source.timeout", src.Timeout, DefaultTimeout, time.Second, MaxTimeout); err != nil {
		return nil, err
	}
	switch {
	case s.Source.Format == "" && src.Fleet != "":
		s.Source.Format = "json"
	case s.Source.Format == "" && src.File != "":
		s.Source.Format = formatOf(src.File)
	case s.Source.Format == "":
		s.Source.Format = "text"
	case !slices.Contains(Formats, s.Source.Format):
		return nil, oneOf("source.format", s.Source.Format, Formats)
	}
	if src.Fleet != "" && src.Format != "" && src.Format != "json" {
		return nil, errors.New("source.format: a fleet source has no format")
	}

	if s.Layout == "" {
		switch s.Source.Format {
		case "markdown":
			s.Layout = "markdown"
		case "text":
			s.Layout = "log"
		default:
			s.Layout = "table"
		}
	} else if !slices.Contains(Layouts, s.Layout) {
		return nil, oneOf("layout", s.Layout, Layouts)
	}

	if s.Where != "" {
		if s.where, err = Compile(s.Where); err != nil {
			return nil, fmt.Errorf("where: %v", err)
		}
	}
	if s.GroupBy != "" && !fieldName.MatchString(s.GroupBy) {
		return nil, fmt.Errorf("group_by: %q is not a field name", s.GroupBy)
	}
	for _, k := range r.Sort {
		f, desc := strings.CutPrefix(strings.TrimSpace(k), "-")
		f = strings.TrimPrefix(f, "+")
		if !fieldName.MatchString(f) {
			return nil, fmt.Errorf("sort: %q is not a field name", k)
		}
		s.Sort = append(s.Sort, SortKey{Field: f, Desc: desc})
	}
	for i, c := range r.Columns {
		at := fmt.Sprintf("columns[%d]", i)
		if !fieldName.MatchString(c.Field) {
			return nil, fmt.Errorf("%s.field: %q is not a field name", at, c.Field)
		}
		col := Column{Field: c.Field, Title: c.Title, Width: c.Width, Format: c.Format, Align: c.Align}
		if col.Title == "" {
			col.Title = c.Field
		}
		if col.Format == "" {
			col.Format = "text"
		} else if !slices.Contains(CellFmts, col.Format) {
			return nil, oneOf(at+".format", col.Format, CellFmts)
		}
		if col.Width < 0 || col.Width > 500 {
			return nil, fmt.Errorf("%s.width: %d is not between 0 and 500", at, col.Width)
		}
		switch col.Align {
		case "":
			col.Align = "left"
			if col.Format == "count" || col.Format == "bytes" || col.Format == "age" {
				col.Align = "right"
			}
		case "left", "right":
		default:
			return nil, oneOf(at+".align", col.Align, []string{"left", "right"})
		}
		s.Columns = append(s.Columns, col)
	}

	if r.Board != nil {
		s.Board = Board{By: r.Board.By, Order: r.Board.Order}
	}
	if s.Layout == "board" {
		if s.Board.By == "" {
			s.Board.By = "state"
		}
		if !fieldName.MatchString(s.Board.By) {
			return nil, fmt.Errorf("board.by: %q is not a field name", s.Board.By)
		}
	}
	if e := r.OnEnter; e != nil {
		if !slices.Contains(Opens, e.Open) {
			return nil, oneOf("on_enter.open", e.Open, Opens)
		}
		s.OnEnter = &OnEnter{Open: e.Open, Field: e.Field}
		if s.OnEnter.Field == "" {
			s.OnEnter.Field = e.Open
		}
		if !fieldName.MatchString(s.OnEnter.Field) {
			return nil, fmt.Errorf("on_enter.field: %q is not a field name", s.OnEnter.Field)
		}
	}

	for k := range s.Vars {
		if !identName.MatchString(k) {
			return nil, fmt.Errorf("vars: %q is not a name (letters, digits, _ and -)", k)
		}
	}
	for k, v := range s.Vars {
		if err := checkTemplate(v, nil, true); err != nil {
			return nil, fmt.Errorf("vars.%s: %v", k, err)
		}
	}
	if i := fleetapi.ShellTemplated(s.Source.Command); i >= 0 {
		return nil, shellTemplateErr(i)
	}
	for i, a := range s.Source.Command {
		if err := checkTemplate(a, s.Vars, false); err != nil {
			return nil, fmt.Errorf("source.command[%d]: %v", i, err)
		}
	}
	if err := checkTemplate(s.Source.File, s.Vars, false); err != nil {
		return nil, fmt.Errorf("source.file: %v", err)
	}
	if err := checkTemplate(s.Title, s.Vars, false); err != nil {
		return nil, fmt.Errorf("title: %v", err)
	}
	return s, nil
}

var (
	fieldName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_\-]*(\.[A-Za-z_][A-Za-z0-9_\-]*)*$`)
	identName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_\-]*$`)
)

func duration(field, v string, def, lo, hi time.Duration) (time.Duration, error) {
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a duration like 30s or 5m", field, v)
	}
	if d < lo || d > hi {
		return 0, fmt.Errorf("%s: %s is not between %s and %s", field, v, lo, hi)
	}
	return d, nil
}

func oneOf(field, v string, ok []string) error {
	return fmt.Errorf("%s: %q is not one of %s", field, v, strings.Join(ok, ", "))
}

func formatOf(path string) string {
	switch {
	case strings.HasSuffix(path, ".json"):
		return "json"
	case strings.HasSuffix(path, ".jsonl"), strings.HasSuffix(path, ".ndjson"):
		return "jsonl"
	case strings.HasSuffix(path, ".md"), strings.HasSuffix(path, ".markdown"):
		return "markdown"
	case strings.HasSuffix(path, ".tsv"):
		return "table"
	}
	return "text"
}

func baseName(path string) string {
	b := path[strings.LastIndexByte(path, '/')+1:]
	if i := strings.LastIndexByte(b, '.'); i > 0 {
		b = b[:i]
	}
	return b
}

// closest is the allowed key nearest to k, when it is near enough to be a
// slip.
func closest(k string, allowed []string) string {
	best, bd := "", 3
	for _, a := range allowed {
		if d := editDistance(k, a); d < bd {
			best, bd = a, d
		}
	}
	return best
}

func editDistance(a, b string) int {
	if len(a) > 64 || len(b) > 64 {
		return 99
	}
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			c := 1
			if a[i-1] == b[j-1] {
				c = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+c)
		}
		prev = cur
	}
	return prev[len(b)]
}

// sortedKeys is m's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
