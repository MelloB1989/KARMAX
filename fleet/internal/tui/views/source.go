package views

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Source fetches a view's rows.
type Source interface {
	Fetch(ctx context.Context) (Rows, error)
}

// CommandRunner runs a view's command and returns its standard output. view
// is the spec's name. The TUI runs commands on its own machine (LocalRunner).
type CommandRunner interface {
	Run(ctx context.Context, view string, argv []string, timeout time.Duration) ([]byte, error)
}

// FleetData is the fleet as a view reads it: the watch snapshot (tasks,
// agents, events), and records the snapshot lacks (threads, jobs,
// approvals, milestones, and extra task fields keyed by "task" or "id").
// Records returns nil, nil for a kind it does not know.
type FleetData interface {
	Snapshot(ctx context.Context) (*fleetapi.Snapshot, error)
	Records(ctx context.Context, kind string) ([]map[string]any, error)
}

// Env is what the caller lends a view's source. Any may be nil when no view
// uses it.
type Env struct {
	Project map[string]string // {{project.*}}: name, repo, dir, …
	Fleet   FleetData
	Runner  CommandRunner
	Trust   *Trust     // when set, a command runs only once the operator allowed its CommandHash
	Files   FileReader // file sources through fleetd; without it, Dir is read here
	Dir     string     // the project dir, for file sources
	Now     func() time.Time
}

// FileReader reads a file source's path, relative to the project.
type FileReader interface {
	ReadFile(ctx context.Context, path string) ([]byte, error)
}

// FleetdFiles reads project's files through fleetd, on its machine, wherever
// the TUI runs.
func FleetdFiles(c fleetapi.ViewFileClient, project string) FileReader {
	return fleetdFiles{c: c, project: project}
}

type fleetdFiles struct {
	c       fleetapi.ViewFileClient
	project string
}

func (f fleetdFiles) ReadFile(ctx context.Context, path string) ([]byte, error) {
	v, err := f.c.ViewFile(ctx, f.project, path)
	if err != nil {
		return nil, err
	}
	return v.Data, nil
}

func (e Env) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// NewSource is the spec's source in env.
func NewSource(s *Spec, env Env) (Source, error) {
	switch {
	case s.Source.Fleet != "":
		if env.Fleet == nil {
			return nil, errors.New("fleet data is not available here")
		}
		return &fleetSource{kind: s.Source.Fleet, env: env}, nil
	case len(s.Source.Command) > 0:
		if env.Runner == nil {
			return nil, errors.New("commands cannot run here")
		}
		argv, err := s.ExpandArgv(env.Project)
		if err != nil {
			return nil, err
		}
		return &commandSource{view: s.Name, argv: argv, timeout: s.Source.Timeout, format: s.Source.Format, run: env.Runner}, nil
	case s.Source.File != "":
		if env.Dir == "" && env.Files == nil {
			return nil, errors.New("project files are not available here")
		}
		p, err := s.Expand(s.Source.File, env.Project)
		if err != nil {
			return nil, fmt.Errorf("source.file: %v", err)
		}
		if !fs.ValidPath(p) {
			return nil, fmt.Errorf("source.file: %q is not a path inside the project", p)
		}
		return &fileSource{dir: env.Dir, files: env.Files, path: p, format: s.Source.Format}, nil
	}
	return nil, errors.New("the spec has no source")
}

type commandSource struct {
	view    string
	argv    []string
	timeout time.Duration
	format  string
	run     CommandRunner
}

func (c *commandSource) Fetch(ctx context.Context) (Rows, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	out, err := c.run.Run(ctx, c.view, c.argv, c.timeout)
	if err != nil {
		return Rows{}, fmt.Errorf("command: %v", err)
	}
	r, err := ParseFormat(c.format, out)
	if err != nil {
		return Rows{}, fmt.Errorf("command output: %v", err)
	}
	return r, nil
}

type fileSource struct {
	dir    string
	files  FileReader
	path   string
	format string
}

// Fetch reads the file through fleetd when it can, else through an os.Root,
// so neither .. nor a symlink leaves the project dir; only a regular file is
// read, at most MaxOutput.
func (f *fileSource) Fetch(ctx context.Context) (Rows, error) {
	if f.files != nil {
		b, err := f.files.ReadFile(ctx, f.path)
		if err != nil {
			return Rows{}, fmt.Errorf("%s: %v", f.path, err)
		}
		r, err := ParseFormat(f.format, b)
		if err != nil {
			return Rows{}, fmt.Errorf("%s: %v", f.path, err)
		}
		return r, nil
	}
	type result struct {
		b   []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		b, err := f.read()
		done <- result{b, err}
	}()
	var res result
	select {
	case <-ctx.Done():
		return Rows{}, fmt.Errorf("%s: %v", f.path, ctx.Err())
	case res = <-done:
	}
	if res.err != nil {
		return Rows{}, res.err
	}
	r, err := ParseFormat(f.format, res.b)
	if err != nil {
		return Rows{}, fmt.Errorf("%s: %v", f.path, err)
	}
	return r, nil
}

func (f *fileSource) read() ([]byte, error) {
	root, err := os.OpenRoot(f.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	st, err := root.Stat(f.path)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", f.path, unwrapPath(err))
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", f.path)
	}
	if st.Size() > MaxOutput {
		return nil, fmt.Errorf("%s: larger than %d MiB", f.path, MaxOutput>>20)
	}
	fh, err := root.Open(f.path)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", f.path, unwrapPath(err))
	}
	defer fh.Close()
	b, err := io.ReadAll(io.LimitReader(fh, MaxOutput+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %v", f.path, unwrapPath(err))
	}
	if len(b) > MaxOutput {
		return nil, fmt.Errorf("%s: larger than %d MiB", f.path, MaxOutput>>20)
	}
	return b, nil
}

// unwrapPath drops a PathError's op and path, which name the project dir.
func unwrapPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

type fleetSource struct {
	kind string
	env  Env
}

func (f *fleetSource) Fetch(ctx context.Context) (Rows, error) {
	switch f.kind {
	case "tasks", "agents", "events":
	default:
		recs, err := f.env.Fleet.Records(ctx, f.kind)
		if err != nil {
			return Rows{}, fmt.Errorf("fleet %s: %v", f.kind, err)
		}
		return fromRecords(recs)
	}
	snap, err := f.env.Fleet.Snapshot(ctx)
	if err != nil {
		return Rows{}, fmt.Errorf("fleet %s: %v", f.kind, err)
	}
	if snap == nil {
		snap = &fleetapi.Snapshot{}
	}
	now := f.env.now()
	switch f.kind {
	case "agents":
		return structRows(snap.Workers, func(m map[string]any, i int) []string {
			w := snap.Workers[i]
			m["name"] = w.Agent
			m["activity"] = string(w.Activity.Kind)
			return []string{"name"}
		})
	case "events":
		return structRows(snap.Events, func(m map[string]any, i int) []string {
			e := snap.Events[i]
			m["age"] = ageSecs(now, e.At)
			return []string{"age"}
		})
	}
	extra, err := f.env.Fleet.Records(ctx, "tasks")
	if err != nil {
		return Rows{}, fmt.Errorf("fleet tasks: %v", err)
	}
	byID := map[string]map[string]any{}
	for _, r := range extra {
		id := Text(r["task"])
		if id == "" {
			id = Text(r["id"])
		}
		byID[id] = r
	}
	return structRows(snap.Tasks, func(m map[string]any, i int) []string {
		t := snap.Tasks[i]
		m["task"] = t.ID
		m["age"] = ageSecs(now, t.Assigned)
		m["state"] = "open"
		if !t.Closed.IsZero() {
			m["state"] = "closed"
			if t.Outcome != "" {
				m["state"] = t.Outcome
			}
		}
		keys := []string{"task", "age", "state"}
		for _, k := range sortedKeys(byID[t.ID]) {
			if _, ok := m[k]; !ok {
				keys = append(keys, k)
			}
			m[k] = byID[t.ID][k]
		}
		return keys
	})
}

// structRows is vs as rows with their JSON names and order, plus what more
// adds to each (its new keys, in order).
func structRows[T any](vs []T, more func(m map[string]any, i int) []string) (Rows, error) {
	if vs == nil {
		vs = []T{}
	}
	b, err := json.Marshal(vs)
	if err != nil {
		return Rows{}, err
	}
	r, err := parseJSON(b)
	if err != nil {
		return Rows{}, err
	}
	seen := map[string]bool{}
	for _, c := range r.Columns {
		seen[c] = true
	}
	var cols []string
	for i, m := range r.Items {
		for _, k := range more(m, i) {
			if !seen[k] {
				seen[k] = true
				cols = append(cols, k)
			}
		}
	}
	r.Columns = append(cols, r.Columns...)
	return r, nil
}

func fromRecords(recs []map[string]any) (Rows, error) {
	if recs == nil {
		recs = []map[string]any{}
	}
	if len(recs) > MaxRows {
		recs = recs[:MaxRows]
	}
	b, err := json.Marshal(recs)
	if err != nil {
		return Rows{}, err
	}
	return parseJSON(b)
}

func ageSecs(now, at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return now.Sub(at).Seconds()
}
