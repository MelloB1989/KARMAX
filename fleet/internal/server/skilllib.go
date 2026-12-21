package server

import (
	"io"
	"net/http"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/skills"
)

// SkillLibOps is a project's skills library on fleetd's machine. from is the
// caller as it proved itself (its key), else the operator: never a name it
// only says.
type SkillLibOps interface {
	LibSkills(project, from string) ([]skills.Skill, error)
	AddLibSkill(project, from string, tgz io.Reader) (skills.Skill, error)
	RemoveLibSkill(project, from, name string) error
}

// skillLibRoutes registers a project's library: GET lists it, POST takes one
// skill as a gzipped tar (skills.Registry.Pack's), DELETE drops one. The full
// scope only; fleetd checks that the caller may use that project's.
func skillLibRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	from := func(r *http.Request) string {
		if name, ok := verifiedAgent(r); ok {
			return name
		}
		return ledger.Operator
	}
	route("GET "+fleetapi.PathProject+"{id}/skills", func(w http.ResponseWriter, r *http.Request) (any, error) {
		l, err := opsAs[SkillLibOps](ops)
		if err != nil {
			return nil, err
		}
		return l.LibSkills(r.PathValue("id"), from(r))
	}, fullOnly...)
	route("POST "+fleetapi.PathProject+"{id}/skills", func(w http.ResponseWriter, r *http.Request) (any, error) {
		l, err := opsAs[SkillLibOps](ops)
		if err != nil {
			return nil, err
		}
		return l.AddLibSkill(r.PathValue("id"), from(r), r.Body)
	}, fullOnly...)
	route("DELETE "+fleetapi.PathProject+"{id}/skills/{name}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		l, err := opsAs[SkillLibOps](ops)
		if err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, l.RemoveLibSkill(r.PathValue("id"), from(r), r.PathValue("name"))
	}, fullOnly...)
}
