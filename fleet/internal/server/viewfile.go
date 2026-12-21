package server

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// ViewFileOps reads a view's file: source on fleetd's machine.
type ViewFileOps interface {
	ViewFile(project, path string) (*fleetapi.ViewFile, error)
}

var _ ViewFileOps = (*daemon.Fleet)(nil)

// viewFileRoutes registers GET /v1/views/file for the full and console
// scopes, and a guest for a project one of its lent agents works on.
func viewFileRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	route("GET "+fleetapi.PathViewFile, func(w http.ResponseWriter, r *http.Request) (any, error) {
		project, path := r.URL.Query().Get("project"), r.URL.Query().Get("path")
		if err := guestProject(r, ops, project); err != nil {
			return nil, err
		}
		v, err := opsAs[ViewFileOps](ops)
		if err != nil {
			return nil, err
		}
		if project == "" || path == "" {
			return nil, badRequest{errors.New("project and path are required")}
		}
		f, err := v.ViewFile(project, path)
		if errors.Is(err, daemon.ErrTooBig) {
			return nil, tooLarge{err}
		}
		return f, err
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
			if mayUseAgent(r, a) {
				return nil
			}
		}
	}
	return refused
}
