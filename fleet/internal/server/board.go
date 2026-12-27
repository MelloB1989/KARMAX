package server

import (
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// The board: who is at work on what, in a line each, for a group that may see
// no more of the fleet than that.

func boardRoute(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	route("GET "+fleetapi.PathBoard, func(http.ResponseWriter, *http.Request) (any, error) {
		return board(ops, []allow.Rule{{API: allow.FleetBoard}}, time.Now())
	}, fullOnly...)
}

func (m members) board(_ http.ResponseWriter, _ *http.Request, c *Caller) (any, error) {
	var rules []allow.Rule
	for _, r := range c.rules(allow.FleetBoard) {
		rules = append(rules, r.Rule)
	}
	return board(m.ops, rules, time.Now())
}

// board is the rows that rules show. A task outside an entry's projects: is
// not on it: its agent only works.
func board(ops Ops, rules []allow.Rule, now time.Time) (fleetapi.Board, error) {
	out := fleetapi.Board{Agents: []fleetapi.BoardRow{}}
	open, err := ops.Tasks(true, "", "", 0)
	if err != nil {
		return out, err
	}
	tasks := map[string]ledger.Task{}
	for _, t := range open {
		tasks[t.ID] = t
	}
	type plan struct{ project, title string }
	plans := map[string]plan{}
	if p, err := opsAs[ProjectOps](ops); err == nil { // a fleet may have no projects
		l, err := p.ProjectList(false)
		if err != nil {
			return out, err
		}
		for _, x := range l {
			d, err := p.ProjectDetail(x.ID)
			if err != nil {
				return out, err
			}
			for _, t := range d.Tasks {
				if t.Task != "" {
					plans[t.Task] = plan{x.ID, t.Title}
				}
			}
		}
	}
	for _, row := range ops.Status(now) {
		base := identity.Base(row.Agent)
		p := plans[row.Task]
		shown, whole := false, false
		for _, r := range rules {
			if allow.Has(r.Agents, base) {
				shown = true
				whole = whole || allow.Has(r.Projects, p.project)
			}
		}
		if !shown {
			continue
		}
		b := fleetapi.BoardRow{Name: row.Agent, State: row.State}
		if row.Task == "" {
			b.Since = now.Add(-time.Duration(row.IdleS) * time.Second).UTC().Truncate(time.Second)
		} else if t := tasks[row.Task]; whole {
			b.Since, b.Repo, b.Project, b.Title = t.Assigned, t.Repo, p.project, p.title
			if b.Title == "" {
				b.Title = taskTitle(row.Task)
			}
		}
		out.Agents = append(out.Agents, b)
	}
	slices.SortStableFunc(out.Agents, func(a, b fleetapi.BoardRow) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

var taskIDParts = regexp.MustCompile(`^\d{8}-(.+?)(-[0-9a-f]{4})?$`)

// taskTitle is a task's id as a title: the name its giver chose, or the few
// words daemon.TaskID made it of. It has no other.
func taskTitle(id string) string {
	if g := taskIDParts.FindStringSubmatch(id); g != nil {
		id = g[1]
	}
	return strings.ReplaceAll(id, "-", " ")
}
