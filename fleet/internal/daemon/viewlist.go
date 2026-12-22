package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// maxViewSpec caps one view's spec file, as the TUI's views engine does.
const maxViewSpec = 256 << 10

// ViewList is a project's custom views: each YAML or JSON file in views.dir/<project>, then in the repo's
// views.repo_dir when set, a name taken by the first. A spec that does not parse, or has a {{template}} in a
// shell's script or options, is listed with its error and no spec.
func (f *Fleet) ViewList(project string) ([]fleetapi.ViewSpec, error) {
	p, err := f.db.Project(project)
	if err != nil {
		return nil, notFoundProject(err)
	}
	type dir struct{ path, shown string }
	dirs := []dir{{filepath.Join(f.cfg.Views.Dir, p.ID), "views/" + p.ID}}
	if rd := strings.Trim(filepath.ToSlash(f.cfg.Views.RepoDir), "/"); rd != "" && fs.ValidPath(rd) && rd != "." {
		dirs = append(dirs, dir{filepath.Join(f.cfg.Code, p.Repo, rd), rd})
	}
	seen := map[string]bool{}
	type entry struct {
		v     fleetapi.ViewSpec
		order int
	}
	var all []entry
	for _, d := range dirs {
		ents, err := os.ReadDir(d.path)
		if err != nil {
			continue
		}
		for _, e := range ents {
			name := e.Name()
			ext := strings.ToLower(filepath.Ext(name))
			if e.IsDir() || strings.HasPrefix(name, ".") || name == "schema.json" || ext != ".yaml" && ext != ".yml" && ext != ".json" {
				continue
			}
			v := fleetapi.ViewSpec{Project: p.ID, Name: strings.TrimSuffix(name, filepath.Ext(name)), File: d.shown + "/" + name}
			if !viewName.MatchString(v.Name) {
				continue
			}
			if seen[v.Name] {
				v.Error = fmt.Sprintf("a view named %s is listed already: rename this file", v.Name)
				all = append(all, entry{v, 1 << 30})
				continue
			}
			seen[v.Name] = true
			n := 0
			if b, err := readInRoot(d.path, name, maxViewSpec); err != nil {
				v.Error = err.Error()
			} else {
				n = viewSpec(&v, b)
			}
			all = append(all, entry{v, n})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].order < all[j].order })
	out := make([]fleetapi.ViewSpec, len(all))
	for i, e := range all {
		out[i] = e.v
	}
	return out, nil
}

// viewSpec fills v from a spec file's YAML (JSON is YAML too) and returns its order; the TUI checks the rest.
func viewSpec(v *fleetapi.ViewSpec, b []byte) int {
	var raw map[string]any
	if err := yaml.Unmarshal(b, &raw); err != nil {
		v.Error = "the spec is not YAML: " + firstLine(err.Error(), 200)
		return 0
	}
	var head struct {
		Title  string `yaml:"title"`
		Order  int    `yaml:"order"`
		Source struct {
			Command []string `yaml:"command"`
		} `yaml:"source"`
	}
	_ = yaml.Unmarshal(b, &head)
	v.Title = head.Title
	if i := fleetapi.ShellTemplated(head.Source.Command); i >= 0 {
		v.Error = fmt.Sprintf("source.command[%d]: no {{ in a shell's script or options: pass the value as an argument after the script ($1)", i)
		return head.Order
	}
	js, err := json.Marshal(raw)
	if err != nil {
		v.Error = "the spec has keys JSON cannot hold: " + err.Error()
		return head.Order
	}
	v.Spec = js
	return head.Order
}

// ErrGone is a route served no more: 410.
var ErrGone = errors.New("gone")

// ViewOutput is served no more: a view's TUI reads its data as the viewer it is, a command's through PathViewRun
// and a file's through PathViewFile.
func (f *Fleet) ViewOutput(ctx context.Context, project, name string, now time.Time) ([]fleetapi.ViewData, error) {
	return nil, fmt.Errorf("%w: a view's data comes from POST %s (its command) or GET %s (its file)", ErrGone,
		fleetapi.PathViewRun, fleetapi.PathViewFile)
}
