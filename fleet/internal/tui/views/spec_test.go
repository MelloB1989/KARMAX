package views

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const example = `title: Blockers
refresh: 30s
source:
  fleet: tasks
where: state == "parked" || blocked_on != ""
group_by: milestone
sort: [-age, task]
columns:
  - {field: task, width: 28}
  - {field: agent}
  - {field: blocked_on, title: "waits on"}
  - {field: age, format: age}
  - {field: pct, format: bar}
layout: table
board: {by: state, order: [queued, working, review, merging, merged]}
on_enter: {open: task}
vars: {repo: "{{project.repo}}"}
`

func TestParseExample(t *testing.T) {
	s, err := Parse("views/blockers.yaml", []byte(example))
	if err != nil {
		t.Fatal(err)
	}
	if s.Title != "Blockers" || s.Name != "blockers" || s.Refresh != 30*time.Second || s.Source.Fleet != "tasks" {
		t.Errorf("spec = %+v", s)
	}
	if s.Source.Format != "json" || s.Source.Timeout != DefaultTimeout {
		t.Errorf("source defaults = %+v", s.Source)
	}
	if len(s.Sort) != 2 || s.Sort[0] != (SortKey{"age", true}) || s.Sort[1] != (SortKey{"task", false}) {
		t.Errorf("sort = %+v", s.Sort)
	}
	if c := s.Columns[2]; c.Title != "waits on" || c.Format != "text" || c.Align != "left" {
		t.Errorf("column 2 = %+v", c)
	}
	if c := s.Columns[3]; c.Title != "age" || c.Align != "right" {
		t.Errorf("column 3 = %+v", c)
	}
	if s.OnEnter == nil || s.OnEnter.Field != "task" {
		t.Errorf("on_enter = %+v", s.OnEnter)
	}
	if !s.WhereExpr().Match(Row{"state": "parked"}) || s.WhereExpr().Match(Row{"state": "working"}) {
		t.Error("where does not filter")
	}
}

func TestParseJSON(t *testing.T) {
	s, err := Parse("v/cov.json", []byte(`{"title":"Coverage","source":{"file":"reports/coverage.json"},"layout":"spark"}`))
	if err != nil {
		t.Fatal(err)
	}
	if s.Source.Format != "json" || s.Refresh != DefaultRefresh || s.Layout != "spark" {
		t.Errorf("spec = %+v", s)
	}
}

func TestParseDefaults(t *testing.T) {
	for _, tc := range []struct{ src, layout, format string }{
		{`source: {command: [git, log]}`, "log", "text"},
		{`source: {command: [cat], format: table}`, "table", "table"},
		{`source: {file: README.md}`, "markdown", "markdown"},
		{`source: {file: x.jsonl}`, "table", "jsonl"},
		{`source: {fleet: agents}`, "table", "json"},
	} {
		s, err := Parse("v/x.yaml", []byte(tc.src))
		if err != nil {
			t.Errorf("%s: %v", tc.src, err)
			continue
		}
		if s.Layout != tc.layout || s.Source.Format != tc.format || s.Title != "x" {
			t.Errorf("%s: layout %q format %q title %q", tc.src, s.Layout, s.Source.Format, s.Title)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{``, "empty spec"},
		{`- a`, "a mapping of fields"},
		{`titel: x`, `unknown field "titel" in the spec (did you mean "title"?)`},
		{"source: {fleet: tasks, fromat: json}", `unknown field "fromat" in source (did you mean "format"?)`},
		{"source: {fleet: tasks}\ncolumns: [{field: a, widht: 3}]", `unknown field "widht" in columns`},
		{"source: {fleet: tasks}\nboard: {by: x, colour: red}", `unknown field "colour" in board`},
		{"source: {fleet: tasks}\non_enter: {open: task, x: 1}", `unknown field "x" in on_enter`},
		{`title: x`, "exactly one of fleet, command and file"},
		{"source: {fleet: tasks, file: a.json}", "exactly one of"},
		{"source: {fleet: nope}", `source.fleet: "nope" is not one of`},
		{"source: {command: []}", "exactly one of"},
		{`source: {command: [""]}`, "the program is empty"},
		{"source: {file: /etc/passwd}", "inside the project"},
		{"source: {file: ../x.json}", "inside the project"},
		{"source: {file: a.txt, format: xml}", `source.format: "xml"`},
		{"source: {fleet: tasks, format: table}", "a fleet source has no format"},
		{"source: {fleet: tasks}\nrefresh: 1s", "refresh: 1s is not between 2s and 24h0m0s"},
		{"source: {fleet: tasks}\nrefresh: soon", `refresh: "soon" is not a duration`},
		{"source: {fleet: tasks, timeout: 10m}", "source.timeout"},
		{"source: {fleet: tasks}\nlayout: grid", `layout: "grid" is not one of`},
		{"source: {fleet: tasks}\nwhere: 'state =='", "where: at 9: unexpected end of expression"},
		{"source: {fleet: tasks}\nsort: ['-']", `sort: "-" is not a field name`},
		{"source: {fleet: tasks}\ncolumns: [{field: 'a b'}]", `columns[0].field: "a b"`},
		{"source: {fleet: tasks}\ncolumns: [{field: a, format: pie}]", `columns[0].format: "pie"`},
		{"source: {fleet: tasks}\ncolumns: [{field: a, width: -1}]", "columns[0].width"},
		{"source: {fleet: tasks}\ncolumns: [{field: a, align: center}]", "columns[0].align"},
		{"source: {fleet: tasks}\ncolumns: {field: a}", "should be a list"},
		{"source: {fleet: tasks}\norder: first", `"first" should be a whole number`},
		{"source: {fleet: tasks}\non_enter: {open: shell}", `on_enter.open: "shell"`},
		{"source: {fleet: tasks}\nvars: {a: '{{env.HOME}}'}", "vars.a: {{env.HOME}}"},
		{"source: {fleet: tasks}\nvars: {a: '{{vars.b}}', b: x}", "vars may refer only to project values"},
		{"source: {command: [git, '{{vars.nope}}']}", `no var "nope"`},
		{"source: {command: [git, '{{project.repo']}", "unclosed {{"},
		{"source: {command: [git, '{{ .Repo }}']}", "a template is"},
		{"source: {fleet: tasks}\nvars: {'a b': x}", "is not a name"},
		{"a: &x 1\nb: *x", "unknown field"},
		{"source: &s {fleet: tasks}\ntitle: *s", "aliases are not allowed"},
		{"title: [unclosed", "did not find expected"},
	} {
		_, err := Parse("views/t.yaml", []byte(tc.src))
		if err == nil {
			t.Errorf("%q: no error, want %q", tc.src, tc.want)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) || !strings.HasPrefix(err.Error(), "views/t.yaml: ") {
			t.Errorf("%q: error %q, want %q", tc.src, err, tc.want)
		}
	}
}

func TestParseTooBig(t *testing.T) {
	_, err := Parse("v.yaml", []byte(strings.Repeat("#", MaxSpecBytes+1)))
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("err = %v", err)
	}
}

func TestExpand(t *testing.T) {
	s, err := Parse("v/log.yaml", []byte(`source: {command: ["sh", "-c", 'ls -- "$1"', "sh", "{{ vars.repo }}/specs", "--since={{vars.since}}"]}
vars: {repo: "{{project.repo}}", since: 1d}`))
	if err != nil {
		t.Fatal(err)
	}
	// a value fills its own element, never more
	argv, err := s.ExpandArgv(map[string]string{"repo": "/srv/my app; rm -rf ~ 'x'"})
	if want := []string{"sh", "-c", `ls -- "$1"`, "sh", "/srv/my app; rm -rf ~ 'x'/specs", "--since=1d"}; err != nil || !slices.Equal(argv, want) {
		t.Errorf("argv = %q, %v; want %q", argv, err, want)
	}
	if _, err := s.ExpandArgv(nil); err == nil || !strings.Contains(err.Error(), `the project has no "repo"`) {
		t.Errorf("missing project value: %v", err)
	}
	// a project value is never itself expanded
	got, _ := s.Expand("{{project.x}}", map[string]string{"x": "{{project.y}}"})
	if got != "{{project.y}}" {
		t.Errorf("expanded twice: %q", got)
	}
	got, err = s.Expand(`{{"{{"}}json .}} {{"{{"}} {{ project.x }}`, map[string]string{"x": "v"})
	if err != nil || got != "{{json .}} {{ v" {
		t.Errorf("literal {{: %q, %v", got, err)
	}

	// a {{ in a shell's script or options is refused
	for _, tc := range []struct {
		cmd     string
		refused bool
	}{
		{`[sh, -c, "echo {{project.x}}"]`, true},
		{`[/bin/bash, -lc, "{{project.x}}", "{{project.x}}"]`, true},
		{`[sh, -e, -c, "{{project.x}}"]`, true},
		{`[bash, -o, pipefail, -c, 'echo {{"{{"}}x']`, true},
		{`[env, sh, -c, "{{vars.v}}"]`, true},
		{`[sh, -c, 'echo "$1"', sh, "{{project.x}}"]`, false},
		{`[git, -c, "{{project.x}}"]`, false},
		{`[sh, script.sh, -c, "{{project.x}}"]`, true}, // conservative: any -c after a shell
		{`[sh, script.sh, "{{project.x}}"]`, false},
		{`[docker, ps, --format, '{{"{{"}}json .}}']`, false},
	} {
		s, err := Parse("v/x.yaml", []byte("source: {command: "+tc.cmd+"}\nvars: {v: a}"))
		if refused := err != nil && strings.Contains(err.Error(), "no {{ in a shell"); refused != tc.refused {
			t.Errorf("%s: refused %v, want %v (%v)", tc.cmd, refused, tc.refused, err)
			continue
		}
		if tc.refused {
			continue
		}
		argv, err := s.ExpandArgv(map[string]string{"x": "a b"})
		if err != nil || !slices.Contains(argv, "a b") && !strings.Contains(tc.cmd, "docker") {
			t.Errorf("%s: %q, %v", tc.cmd, argv, err)
		}
	}

	s, _ = Parse("v/x.yaml", []byte("source: {command: ['{{project.x}}', a]}"))
	if _, err := s.ExpandArgv(map[string]string{"x": " "}); err == nil || !strings.Contains(err.Error(), "the program is empty") {
		t.Errorf("empty argv[0]: %v", err)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"b.yaml":      "source: {fleet: tasks}\norder: 1",
		"a.yml":       "source: {fleet: agents}\norder: 1",
		"z.json":      `{"source": {"fleet": "events"}, "order": -1}`,
		"bad.yaml":    "source: {fleet: tasks}\nrefresh: 1s",
		"notes.txt":   "not a view",
		".hidden.yml": "x: 1",
		"schema.json": `{"$schema": "x"}`,
	}
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	specs, errs := Load(dir)
	var names []string
	for _, s := range specs {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "z,a,b" {
		t.Errorf("order = %v", names)
	}
	if len(errs) != 1 || filepath.Base(errs[0].Path) != "bad.yaml" || !strings.Contains(errs[0].Error(), "refresh") {
		t.Errorf("errs = %v", errs)
	}
	if specs, errs := Load(filepath.Join(dir, "missing")); specs != nil || errs != nil {
		t.Errorf("missing dir: %v %v", specs, errs)
	}
}

func TestSchemaMatches(t *testing.T) {
	b, err := os.ReadFile("schema.json")
	if err != nil {
		t.Fatal(err)
	}
	type obj struct {
		Properties map[string]struct {
			Enum       []string `json:"enum"`
			Properties map[string]struct {
				Enum []string `json:"enum"`
			} `json:"properties"`
			Items struct {
				Properties map[string]struct {
					Enum []string `json:"enum"`
				} `json:"properties"`
			} `json:"items"`
		} `json:"properties"`
	}
	var s obj
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	same := func(what string, got []string, want []string) {
		t.Helper()
		if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
			t.Errorf("schema %s = %v, want %v", what, got, want)
		}
	}
	same("keys", slices.Collect(maps.Keys(s.Properties)), keys[""])
	same("source keys", slices.Collect(maps.Keys(s.Properties["source"].Properties)), keys["source"])
	same("column keys", slices.Collect(maps.Keys(s.Properties["columns"].Items.Properties)), keys["columns[]"])
	same("board keys", slices.Collect(maps.Keys(s.Properties["board"].Properties)), keys["board"])
	same("on_enter keys", slices.Collect(maps.Keys(s.Properties["on_enter"].Properties)), keys["on_enter"])
	same("layouts", s.Properties["layout"].Enum, Layouts)
	same("fleet kinds", s.Properties["source"].Properties["fleet"].Enum, FleetKinds)
	same("formats", s.Properties["source"].Properties["format"].Enum, Formats)
	same("cell formats", s.Properties["columns"].Items.Properties["format"].Enum, CellFmts)
	same("opens", s.Properties["on_enter"].Properties["open"].Enum, Opens)
}
