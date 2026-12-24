package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// ViewFileOps reads a view's file: source on fleetd's machine.
type ViewFileOps interface {
	ViewFile(project, path string, guest bool) (*fleetapi.ViewFile, error)
}

// ViewRunOps runs a view's command on fleetd's machine once the operator approved it.
type ViewRunOps interface {
	ViewRun(ctx context.Context, in fleetapi.ViewRun, by string, ask bool, now time.Time) (*fleetapi.ViewRunResult, error)
}

var (
	_ ViewFileOps = (*daemon.Fleet)(nil)
	_ ViewRunOps  = (*daemon.Fleet)(nil)
)

// viewFileRoutes registers GET /v1/views/file and POST /v1/views/run for the
// full and console scopes, and a guest for a project one of its lent agents
// works on. A guest's run never asks for an approval: it reads approved
// commands' output only.
func viewFileRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	route("GET "+fleetapi.PathViewFile, func(w http.ResponseWriter, r *http.Request) (any, error) {
		project, path := r.URL.Query().Get("project"), r.URL.Query().Get("path")
		if err := guestProject(r, ops, project); err != nil {
			return nil, err
		}
		if err := leadProject(r, project); err != nil {
			return nil, err
		}
		v, err := opsAs[ViewFileOps](ops)
		if err != nil {
			return nil, err
		}
		if project == "" || path == "" {
			return nil, badRequest{errors.New("project and path are required")}
		}
		f, err := v.ViewFile(project, path, scopeOf(r) == guest)
		if errors.Is(err, daemon.ErrTooBig) {
			return nil, tooLarge{err}
		}
		return f, err
	}, and(readers, guest)...)
	route("POST "+fleetapi.PathViewRun, func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in fleetapi.ViewRun
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if err := guestProject(r, ops, in.Project); err != nil {
			return nil, err
		}
		v, err := opsAs[ViewRunOps](ops)
		if err != nil {
			return nil, err
		}
		by := string(scopeOf(r))
		if scopeOf(r) == full {
			by = ledger.Operator
		}
		if c := callerOf(r); c != nil {
			by = c.Login
		}
		return v.ViewRun(r.Context(), in, by, scopeOf(r) != guest, time.Now())
	}, and(readers, guest)...)
}

// guestProject refuses a guest a project none of its lent agents is working on.
func guestProject(r *http.Request, ops Ops, project string) error {
	if all, _ := lentAgents(r); all {
		return nil
	}
	refused := forbidden{fmt.Errorf("project %q has none of this device's lent agents", project)}
	p, err := opsAs[ProjectOps](ops)
	if err != nil {
		return refused
	}
	list, err := p.ProjectList(true)
	if err != nil {
		return err
	}
	for _, s := range list {
		if s.ID != project {
			continue
		}
		for _, a := range s.Agents {
			if maySee(r, ops, subject{Agent: a}) == nil { // at work there for the guest, not for somebody else
				return nil
			}
		}
	}
	return refused
}
