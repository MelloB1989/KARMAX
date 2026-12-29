// Package plan reads a project's plan.yaml into the ledger's import of it.
package plan

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// File is plan.yaml as written.
type File struct {
	Project string  `yaml:"project"`
	Base    string  `yaml:"base"`
	Specs   string  `yaml:"specs"`
	Checks  []Check `yaml:"checks"`
	// RequireChecks fails the merge gate of a plan with no checks, instead of skipping it.
	RequireChecks bool        `yaml:"require_checks"`
	Risky         []string    `yaml:"risky"`
	Skills        []string    `yaml:"skills"`
	Milestones    []Milestone `yaml:"milestones"`
}

// Check is one CI check: a command the merge gate runs as a job on a build host.
type Check struct {
	Name    string        `yaml:"name" json:"name"`
	Run     string        `yaml:"run" json:"run"`
	CPU     float64       `yaml:"cpu" json:"cpu,omitempty"`
	MemGB   float64       `yaml:"mem_gb" json:"mem_gb,omitempty"`
	DiskGB  float64       `yaml:"disk_gb" json:"disk_gb,omitempty"`
	Timeout time.Duration `yaml:"timeout" json:"timeout_ns,omitempty"`
}

// Milestone is a group of tasks that ship together.
type Milestone struct {
	ID       string `yaml:"id"`
	Title    string `yaml:"title"`
	Goal     string `yaml:"goal"`
	Contract string `yaml:"contract"`
	Tasks    []Task `yaml:"tasks"`
}

// Task is one task of the plan.
type Task struct {
	ID        string   `yaml:"id"`
	Title     string   `yaml:"title"`
	Brief     string   `yaml:"brief"`
	Repo      string   `yaml:"repo"`
	DependsOn []string `yaml:"depends_on"`
	Compute   *Compute `yaml:"compute"`
	Skills    []string `yaml:"skills"`
	Kind      string   `yaml:"kind"`   // what the fleet's rules know the work as (internal/rules)
	Branch    string   `yaml:"branch"` // an existing branch the work goes on with
}

// Compute is what a task's jobs ask for when they name nothing.
type Compute struct {
	CPU     float64       `yaml:"cpu" json:"cpu,omitempty"`
	MemGB   float64       `yaml:"mem_gb" json:"mem_gb,omitempty"`
	DiskGB  float64       `yaml:"disk_gb" json:"disk_gb,omitempty"`
	Timeout time.Duration `yaml:"timeout" json:"timeout_ns,omitempty"`
}

// Settings is the project-wide part of a plan, kept as JSON in ledger.Project.Settings.
type Settings struct {
	Project       string   `json:"project,omitempty"`
	Base          string   `json:"base,omitempty"`
	Specs         string   `json:"specs,omitempty"`
	Checks        []Check  `json:"checks,omitempty"`
	Risky         []string `json:"risky,omitempty"`
	RequireChecks bool     `json:"require_checks,omitempty"`
	Skills        []string `json:"skills,omitempty"`
}

// ReadSettings reads a project's settings as ImportPlan stored them; "" is none.
func ReadSettings(s string) (Settings, error) {
	var out Settings
	if strings.TrimSpace(s) == "" {
		return out, nil
	}
	return out, json.Unmarshal([]byte(s), &out)
}

// ReadCompute reads a plan task's compute as ImportPlan stored it; "" is nil.
func ReadCompute(s string) (*Compute, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	var c Compute
	return &c, json.Unmarshal([]byte(s), &c)
}

var idPat = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Parse reads and validates plan.yaml; commit is the base commit it came from.
func Parse(data []byte, commit string) (ledger.Plan, Settings, error) {
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return ledger.Plan{}, Settings{}, fmt.Errorf("plan: %w", err)
	}
	if err := f.Validate(); err != nil {
		return ledger.Plan{}, Settings{}, err
	}
	return f.Ledger(commit)
}

// Validate rejects bad ids, duplicate ids, unknown depends_on and cycles.
func (f File) Validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf("plan: "+format, a...)) }
	if f.Project != "" && !idPat.MatchString(f.Project) {
		bad("project %q: want letters, digits, . _ -", f.Project)
	}
	seenC := map[string]bool{}
	for i, c := range f.Checks {
		switch {
		case c.Name == "" || strings.TrimSpace(c.Run) == "":
			bad("checks[%d]: needs name and run", i)
		case seenC[c.Name]:
			bad("checks: %q twice", c.Name)
		case c.CPU < 0 || c.MemGB < 0 || c.DiskGB < 0 || c.Timeout < 0:
			bad("checks: %s: compute below 0", c.Name)
		}
		seenC[c.Name] = true
	}
	seenM, tasks := map[string]bool{}, map[string]Task{}
	var order []string
	for i, m := range f.Milestones {
		if !idPat.MatchString(m.ID) {
			bad("milestones[%d]: id %q: want letters, digits, . _ -", i, m.ID)
		} else if seenM[m.ID] {
			bad("milestone %q twice", m.ID)
		}
		seenM[m.ID] = true
		for j, t := range m.Tasks {
			switch {
			case !idPat.MatchString(t.ID):
				bad("%s: tasks[%d]: id %q: want letters, digits, . _ -", m.ID, j, t.ID)
			case tasks[t.ID].ID != "":
				bad("task %q twice", t.ID)
			case strings.Contains(t.Repo, "..") || strings.HasPrefix(t.Repo, "/"):
				bad("task %s: repo %q: want a name relative to the code directory", t.ID, t.Repo)
			case t.Branch != "" && safegit.CheckBranch(t.Branch) != nil:
				bad("task %s: branch %q is not a branch name", t.ID, t.Branch)
			case t.Compute != nil && (t.Compute.CPU < 0 || t.Compute.MemGB < 0 || t.Compute.DiskGB < 0 || t.Compute.Timeout < 0):
				bad("task %s: compute below 0", t.ID)
			default:
				tasks[t.ID] = t
				order = append(order, t.ID)
			}
		}
	}
	for _, id := range order {
		for _, d := range tasks[id].DependsOn {
			if _, ok := tasks[d]; !ok {
				bad("task %s: depends_on %q: no such task", id, d)
			}
		}
	}
	if len(errs) == 0 {
		if ring := cycle(order, func(id string) []string { return tasks[id].DependsOn }); ring != nil {
			bad("depends_on loop: %s", strings.Join(ring, " -> "))
		}
	}
	return errors.Join(errs...)
}

// cycle returns one ring of ids (first repeated last) reachable through next, or nil.
func cycle(ids []string, next func(string) []string) []string {
	const (
		white = iota
		grey
		black
	)
	color := map[string]int{}
	var path []string
	var ring []string
	var visit func(string) bool
	visit = func(id string) bool {
		color[id] = grey
		path = append(path, id)
		for _, d := range next(id) {
			switch color[d] {
			case grey:
				ring = append(slices.Clone(path[slices.Index(path, d):]), d)
				return true
			case white:
				if visit(d) {
					return true
				}
			}
		}
		path = path[:len(path)-1]
		color[id] = black
		return false
	}
	for _, id := range ids {
		if color[id] == white && visit(id) {
			return ring
		}
	}
	return nil
}

// Ledger turns a valid plan into the ledger's import and its settings.
// A task's skills are the plan's default skills plus its own.
func (f File) Ledger(commit string) (ledger.Plan, Settings, error) {
	s := Settings{Project: f.Project, Base: f.Base, Specs: f.Specs, Checks: f.Checks, Risky: f.Risky, Skills: f.Skills, RequireChecks: f.RequireChecks}
	sj, err := json.Marshal(s)
	if err != nil {
		return ledger.Plan{}, s, err
	}
	p := ledger.Plan{Commit: commit, Settings: string(sj)}
	for i, m := range f.Milestones {
		p.Milestones = append(p.Milestones, ledger.Milestone{ID: m.ID, Ord: i + 1, Title: firstOf(m.Title, m.ID), Goal: m.Goal, Contract: m.Contract})
		for j, t := range m.Tasks {
			pt := ledger.PlanTask{ID: t.ID, Milestone: m.ID, Ord: j + 1, Title: firstOf(t.Title, t.ID), Brief: t.Brief, Repo: t.Repo, Kind: t.Kind, Branch: t.Branch}
			if t.Compute != nil {
				cj, err := json.Marshal(t.Compute)
				if err != nil {
					return ledger.Plan{}, s, err
				}
				pt.Compute = string(cj)
			}
			for _, sk := range append(slices.Clone(f.Skills), t.Skills...) {
				if sk = strings.TrimSpace(sk); sk != "" && sk != "fleet" && !slices.Contains(pt.Skills, sk) {
					pt.Skills = append(pt.Skills, sk)
				}
			}
			p.Tasks = append(p.Tasks, pt)
			for _, d := range t.DependsOn {
				p.Depends = append(p.Depends, ledger.TaskLink{Src: t.ID, Dst: d, Kind: ledger.LinkDependsOn})
			}
		}
	}
	return p, s, nil
}

// Cycles finds the rings in a set of waits-on edges (src waits on dst), each once, each starting at its smallest id.
func Cycles(edges map[string][]string) [][]string {
	ids := make([]string, 0, len(edges))
	for id := range edges {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	seen := map[string]bool{}
	var out [][]string
	// Each node is the start of a search over edges whose ends sort after it, so every ring is found from its smallest member.
	for _, start := range ids {
		var path []string
		on := map[string]bool{}
		var walk func(string)
		walk = func(id string) {
			path = append(path, id)
			on[id] = true
			for _, d := range edges[id] {
				switch {
				case d == start:
					ring := slices.Clone(path)
					if k := strings.Join(ring, "\x00"); !seen[k] {
						seen[k] = true
						out = append(out, ring)
					}
				case d > start && !on[d]:
					walk(d)
				}
			}
			path = path[:len(path)-1]
			on[id] = false
		}
		walk(start)
	}
	return out
}

func firstOf(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
