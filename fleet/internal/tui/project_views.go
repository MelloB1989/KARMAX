package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing/fstest"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tui/views"
)

// The custom views: one tab per spec the project's lead wrote, drawn by the
// views engine. Commands and files are fleetd's to run and read (ViewData);
// fleet sources read the project through the client.

type projView struct {
	projBase
	spec fleetapi.ViewSpec
	m    *views.Model
}

func newProjView(ps *projState, s fleetapi.ViewSpec, c *Ctx) *projView {
	theme := views.DefaultTheme(c.Theme.Dark)
	v := &projView{projBase: projBase{ps: ps}, spec: s}
	file := cmpStr(s.File, s.Name+".yaml")
	var spec *views.Spec
	err := errors.New(s.Error)
	if s.Error == "" {
		spec, err = views.Parse(file, s.Spec)
	}
	if err != nil {
		v.m = views.Broken(file, err, theme)
		return v
	}
	spec.Name = cmpStr(s.Name, spec.Name)
	sum, _ := ps.summary()
	env := views.Env{
		Project: map[string]string{"name": ps.id, "repo": sum.Repo, "base": sum.Base},
		Fleet:   &projFleet{cl: c.Client, project: ps.id},
		Runner:  &projRunner{cl: c.Client, project: ps.id},
		Files:   &projFiles{cl: c.Client, project: ps.id, view: spec.Name},
		Now:     ps.now,
	}
	v.m = views.New(spec, env, theme)
	return v
}

func (v *projView) init() tea.Cmd   { return v.m.Init() }
func (v *projView) Title() string   { return v.m.Title() }
func (v *projView) Capturing() bool { return v.m.Filtering() || v.paneCapturing() }
func (v *projView) Help() []key.Binding {
	return v.help(keyIs("↑↓", "select"), keyIs("/", "filter"), keyIs("⏎", "open"))
}

// Background: the view's own fetches and ticks land while another tab is shown.
func (v *projView) Background(msg tea.Msg) bool { return isViewsMsg(msg) }

func isViewsMsg(msg tea.Msg) bool { return strings.HasPrefix(fmt.Sprintf("%T", msg), "views.") }

func (v *projView) Update(msg tea.Msg, c *Ctx) tea.Cmd {
	if _, ok := msg.(views.OpenMsg); !ok && isViewsMsg(msg) {
		_, cmd := v.m.Update(msg)
		return cmd
	}
	if om, ok := msg.(views.OpenMsg); ok {
		if om.View != v.m.Spec().Name {
			return nil
		}
		if om.Open == "task" {
			return v.open(om.Value, c)
		}
		return toastCmd("a view opens "+om.Open+" "+om.Value+": not from the project view yet", true)
	}
	cmd, done := v.common(msg, c)
	if done {
		return cmd
	}
	if _, ok := msg.(tea.KeyPressMsg); ok {
		_, kc := v.m.Update(msg)
		return tea.Batch(cmd, kc)
	}
	return cmd
}

func (v *projView) View(c *Ctx, w, h int) string {
	return v.draw(c, w, h, func() string { return v.ps.header(c, w) + "\n" + v.m.View(w, h-1) })
}

// projFleet is fleet data for a view: the snapshot, and the project's records.
type projFleet struct {
	cl      fleetapi.Client
	project string
}

func (f *projFleet) Snapshot(ctx context.Context) (*fleetapi.Snapshot, error) {
	return f.cl.Watch(ctx, 0)
}

func (f *projFleet) Records(ctx context.Context, kind string) ([]map[string]any, error) {
	var v any
	switch kind {
	case "tasks", "milestones":
		d, err := f.cl.Project(ctx, f.project)
		if err != nil {
			return nil, err
		}
		if kind == "milestones" {
			return milestoneRecords(d)
		}
		recs, err := records(d.Tasks)
		if err != nil {
			return nil, err
		}
		for i, x := range d.Tasks {
			recs[i]["plan_task"] = x.ID
			recs[i]["task"], recs[i]["id"] = cmpStr(x.Task, x.ID), x.ID
		}
		return recs, nil
	case "threads":
		m, err := f.cl.Threads(ctx, fleetapi.ThreadQuery{Project: f.project})
		if err != nil {
			return nil, err
		}
		v = m
	case "jobs":
		b, err := f.cl.Jobs(ctx, fleetapi.JobQuery{Project: f.project})
		if err != nil {
			return nil, err
		}
		v = b.Jobs
	case "approvals":
		a, err := f.cl.ProjectApprovals(ctx, f.project)
		if err != nil {
			return nil, err
		}
		v = a
	default:
		return nil, nil
	}
	return records(v)
}

// milestoneRecords is the plan's milestones with their done and total counts.
func milestoneRecords(d *fleetapi.ProjectDetail) ([]map[string]any, error) {
	recs, err := records(d.Milestones)
	if err != nil {
		return nil, err
	}
	for i, m := range d.Milestones {
		for _, s := range d.Summary.Milestones {
			if s.ID == m.ID {
				recs[i]["done"], recs[i]["total"] = s.Done, s.Total
			}
		}
	}
	return recs, nil
}

// records is v (a slice) as JSON objects.
func records(v any) ([]map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out, nil
}

// projRunner is a view's command as fleetd last ran it on its machine.
type projRunner struct {
	cl      fleetapi.Client
	project string
}

func (r *projRunner) Run(ctx context.Context, view string, argv []string, timeout time.Duration) ([]byte, error) {
	data, err := r.cl.ViewData(ctx, r.project, view)
	if err != nil {
		return nil, err
	}
	want := "command:" + strings.Join(argv, " ")
	var hit *fleetapi.ViewData
	for i := range data {
		if data[i].Source == want {
			hit = &data[i]
			break
		}
		if hit == nil && strings.HasPrefix(data[i].Source, "command:") {
			hit = &data[i]
		}
	}
	return viewBytes(hit, "fleetd has not run this view's command yet")
}

// projFiles is a view's file sources, as fleetd read them.
type projFiles struct {
	cl            fleetapi.Client
	project, view string
}

func (f *projFiles) Open(name string) (fs.File, error) {
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	data, err := f.cl.ViewData(ctx, f.project, f.view)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	for i := range data {
		if data[i].Source == "file:"+name {
			b, err := viewBytes(&data[i], "")
			if err != nil {
				return nil, &fs.PathError{Op: "open", Path: name, Err: err}
			}
			return fstest.MapFS{name: &fstest.MapFile{Data: b}}.Open(name)
		}
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// viewBytes is a source's output as the engine parses it.
func viewBytes(d *fleetapi.ViewData, none string) ([]byte, error) {
	switch {
	case d == nil:
		return nil, errors.New(none)
	case d.Error != "" && len(d.Data) == 0 && d.Text == "":
		return nil, errors.New(d.Error)
	case len(d.Data) > 0:
		return d.Data, nil
	}
	return []byte(d.Text), nil
}
