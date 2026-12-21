package views

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestParseFormat(t *testing.T) {
	for _, tc := range []struct {
		name, format, in string
		cols             []string
		items            []map[string]any
		text             string
	}{
		{"json array", "json", `[{"b":1,"a":"x"},{"c":true,"a":"y"}]`, []string{"b", "a", "c"},
			[]map[string]any{{"b": float64(1), "a": "x"}, {"c": true, "a": "y"}}, ""},
		{"json items", "json", `{"total":2,"items":[{"k":"v"}]}`, []string{"k"}, []map[string]any{{"k": "v"}}, ""},
		{"json object", "json", `{"z":1,"y":[1,2]}`, []string{"z", "y"}, []map[string]any{{"z": float64(1), "y": []any{float64(1), float64(2)}}}, ""},
		{"json scalars", "json", `["a", 2]`, []string{"value"}, []map[string]any{{"value": "a"}, {"value": float64(2)}}, ""},
		{"json empty", "json", `[]`, nil, nil, ""},
		{"jsonl", "jsonl", "{\"a\":1}\n\n{\"b\":\"x\",\"a\":2}\n", []string{"a", "b"},
			[]map[string]any{{"a": float64(1)}, {"b": "x", "a": float64(2)}}, ""},
		{"table tabs", "table", "hash\tauthor\tsubject\nabc1\tagent-01\tfix the bar\n", []string{"hash", "author", "subject"},
			[]map[string]any{{"hash": "abc1", "author": "agent-01", "subject": "fix the bar"}}, ""},
		{"table spaces", "table", "NAME   STATE   NOTE\nweb    up      all good here\ndb     down\n", []string{"NAME", "STATE", "NOTE"},
			[]map[string]any{{"NAME": "web", "STATE": "up", "NOTE": "all good here"}, {"NAME": "db", "STATE": "down", "NOTE": ""}}, ""},
		{"table dup header", "table", "a a\n1 2\n", []string{"a", "col2"}, []map[string]any{{"a": "1", "col2": "2"}}, ""},
		{"text", "text", "one\r\ntwo\n", []string{"line"}, []map[string]any{{"line": "one"}, {"line": "two"}}, "one\ntwo\n"},
		{"markdown", "markdown", "# Hi\n", nil, nil, "# Hi\n"},
	} {
		r, err := ParseFormat(tc.format, []byte(tc.in))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !reflect.DeepEqual(r.Columns, tc.cols) || !reflect.DeepEqual(r.Items, tc.items) || r.Text != tc.text {
			t.Errorf("%s = %#v", tc.name, r)
		}
	}
}

func TestParseFormatErrors(t *testing.T) {
	for _, tc := range []struct{ format, in, want string }{
		{"json", ``, "no JSON"},
		{"json", `[{"a":1}`, "ends too soon"},
		{"json", `{"a":}`, "bad JSON"},
		{"json", `"str"`, "neither a list nor an object"},
		{"json", `[1] [2]`, "more after its value"},
		{"json", strings.Repeat("[", 100) + strings.Repeat("]", 100), "nested deeper"},
		{"jsonl", "{\"a\":1}\n{bad}\n", "line 2: bad JSON"},
		{"jsonl", "{\"a\":1} 2\n", "line 1"},
		{"xml", "<a/>", "unknown format"},
		{"text", strings.Repeat("x", MaxOutput+1), "larger than"},
	} {
		_, err := ParseFormat(tc.format, []byte(tc.in))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %q: err %v, want %q", tc.format, tc.in[:min(len(tc.in), 20)], err, tc.want)
		}
	}
}

func TestParseFormatCaps(t *testing.T) {
	r, err := ParseFormat("jsonl", []byte(strings.Repeat("{\"a\":1}\n", MaxRows+5)))
	if err != nil || len(r.Items) != MaxRows {
		t.Errorf("rows = %d, %v", len(r.Items), err)
	}
	r, _ = ParseFormat("text", []byte("a\xffb\n"))
	if r.Items[0]["line"] != "a�b" {
		t.Errorf("invalid UTF-8 kept: %q", r.Items[0]["line"])
	}
}

func FuzzParseFormat(f *testing.F) {
	for _, s := range []string{`[{"a":1}]`, `{"items":[{"b":[1,{"c":null}]}]}`, "{\"a\":1}\n{\"b\":2}", "h1\th2\nx\ty", "A  B\n1 2 3", "plain\ntext", "# md"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		for _, format := range Formats {
			r, err := ParseFormat(format, []byte(in))
			if err != nil {
				continue
			}
			if len(r.Items) > MaxRows {
				t.Fatalf("%s: %d rows", format, len(r.Items))
			}
			seen := map[string]bool{}
			for _, c := range r.Columns {
				if seen[c] {
					t.Fatalf("%s: column %q twice", format, c)
				}
				seen[c] = true
			}
		}
	})
}

type fakeFleet struct {
	snap *fleetapi.Snapshot
	recs map[string][]map[string]any
	err  error
}

func (f *fakeFleet) Snapshot(context.Context) (*fleetapi.Snapshot, error) { return f.snap, f.err }
func (f *fakeFleet) Records(_ context.Context, kind string) ([]map[string]any, error) {
	return f.recs[kind], f.err
}

type fakeRunner struct {
	out  string
	err  error
	argv []string
	view string
}

func (r *fakeRunner) Run(ctx context.Context, view string, argv []string, timeout time.Duration) ([]byte, error) {
	r.view, r.argv = view, argv
	return []byte(r.out), r.err
}

var t0 = time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC)

func TestSources(t *testing.T) {
	ctx := context.Background()
	fl := &fakeFleet{
		snap: &fleetapi.Snapshot{
			Tasks: []fleetapi.Task{
				{ID: "t-1", Agent: "agent-01", Assigned: t0.Add(-time.Hour)},
				{ID: "t-2", Agent: "agent-02", Assigned: t0.Add(-2 * time.Hour), Closed: t0, Outcome: "merged"},
			},
			Workers: []fleetapi.Worker{{Agent: "agent-01", State: "working", Activity: fleetapi.Activity{Kind: fleetapi.ActEditing}}},
			Events:  []fleetapi.Event{{ID: 7, At: t0.Add(-time.Minute), Agent: "agent-01", Kind: "fleet.tell"}},
		},
		recs: map[string][]map[string]any{
			"tasks":      {{"task": "t-1", "state": "parked", "milestone": "m1"}},
			"milestones": {{"name": "m1", "pct": 40}},
		},
	}
	env := Env{Fleet: fl, Now: func() time.Time { return t0 }}
	get := func(src string) Rows {
		t.Helper()
		s, err := Parse("v/x.yaml", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		so, err := NewSource(s, env)
		if err != nil {
			t.Fatal(err)
		}
		r, err := so.Fetch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := get("source: {fleet: tasks}")
	if len(r.Items) != 2 || r.Items[0]["task"] != "t-1" || r.Items[0]["state"] != "parked" || r.Items[0]["milestone"] != "m1" || r.Items[0]["age"] != float64(3600) {
		t.Errorf("tasks = %v", r.Items)
	}
	if r.Items[1]["state"] != "merged" || r.Columns[0] != "task" || !strings.Contains(strings.Join(r.Columns, ","), "milestone") {
		t.Errorf("tasks = %v %v", r.Columns, r.Items[1])
	}
	r = get("source: {fleet: agents}")
	if r.Items[0]["name"] != "agent-01" || r.Items[0]["activity"] != "editing" || r.Items[0]["state"] != "working" {
		t.Errorf("agents = %v", r.Items)
	}
	r = get("source: {fleet: events}")
	if r.Items[0]["kind"] != "fleet.tell" || r.Items[0]["age"] != float64(60) {
		t.Errorf("events = %v", r.Items)
	}
	r = get("source: {fleet: milestones}")
	if r.Items[0]["pct"] != float64(40) {
		t.Errorf("milestones = %v", r.Items)
	}
	r = get("source: {fleet: jobs}")
	if len(r.Items) != 0 {
		t.Errorf("jobs = %v", r.Items)
	}

	run := &fakeRunner{out: "a\tb\n1\t2\n"}
	env = Env{Runner: run, Project: map[string]string{"repo": "/srv/app"}, Files: fstest.MapFS{"reports/c.json": {Data: []byte(`[{"pkg":"x","pct":81}]`)}}}
	r = get("source: {command: [git, -C, '{{vars.r}}', log], format: table}\nvars: {r: '{{project.repo}}'}")
	if !reflect.DeepEqual(run.argv, []string{"git", "-C", "/srv/app", "log"}) || run.view != "x" || r.Items[0]["b"] != "2" {
		t.Errorf("command: %v %q %v", run.argv, run.view, r.Items)
	}
	r = get("source: {file: reports/c.json}")
	if r.Items[0]["pkg"] != "x" {
		t.Errorf("file = %v", r.Items)
	}
}

func TestSourceErrors(t *testing.T) {
	ctx := context.Background()
	mk := func(src string, env Env) (Source, error) {
		s, err := Parse("v/x.yaml", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		return NewSource(s, env)
	}
	for _, tc := range []struct {
		src  string
		env  Env
		want string
	}{
		{"source: {fleet: tasks}", Env{}, "fleet data is not available"},
		{"source: {command: [ls]}", Env{}, "commands cannot run"},
		{"source: {file: a.json}", Env{}, "project files are not available"},
		{"source: {command: ['{{project.x}}']}", Env{Runner: &fakeRunner{}}, `the project has no "x"`},
		{"source: {file: '{{project.x}}'}", Env{Files: fstest.MapFS{}, Project: map[string]string{"x": "../up"}}, "not a path inside"},
	} {
		if _, err := mk(tc.src, tc.env); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.src, err, tc.want)
		}
	}
	for _, tc := range []struct {
		src  string
		env  Env
		want string
	}{
		{"source: {command: [ls]}", Env{Runner: &fakeRunner{err: errors.New("exit status 2")}}, "command: exit status 2"},
		{"source: {command: [ls], format: json}", Env{Runner: &fakeRunner{out: "oops"}}, "command output: bad JSON"},
		{"source: {file: a.json}", Env{Files: fstest.MapFS{}}, "a.json"},
		{"source: {fleet: tasks}", Env{Fleet: &fakeFleet{err: errors.New("fleetd is away")}}, "fleet tasks: fleetd is away"},
	} {
		so, err := mk(tc.src, tc.env)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := so.Fetch(ctx); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.src, err, tc.want)
		}
	}
}
