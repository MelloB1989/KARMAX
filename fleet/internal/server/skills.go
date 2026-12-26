package server

import (
	"errors"
	"net/http"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/skills"
)

// WithSkills is ops with the skills fleetd publishes.
func WithSkills(ops Ops, s *skills.Registry) Ops { return withSkills{Ops: ops, skills: s} }

type withSkills struct {
	Ops
	skills *skills.Registry
}

func skillsOf(ops Ops) *skills.Registry {
	for {
		switch w := ops.(type) {
		case withSkills:
			return w.skills
		case withDesk:
			ops = w.Ops
		case withFiles:
			ops = w.Ops
		case withKarmaxNotes:
			ops = w.Ops
		case withAccess:
			ops = w.Ops
		default:
			return nil
		}
	}
}

// skillRoutes registers the skills: their list, and each one as a gzipped
// tar. They are the operator's, for the operator's side: the operator and the
// orchestrator, the console, and agents (a sandbox, lent to a guest, has
// another scope and is refused, as a guest device is).
func skillRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	reg := skillsOf(ops)
	off := notFound{errors.New("fleetd publishes no skills (fleet.yaml skills.enabled)")}
	route("GET "+fleetapi.PathSkills, func(w http.ResponseWriter, r *http.Request) (any, error) {
		if reg == nil {
			return nil, off
		}
		list := reg.List()
		if list == nil {
			list = []skills.Skill{}
		}
		return fleetapi.SkillList{Skills: list}, nil
	}, everyone...)
	route("GET "+fleetapi.PathSkills+"/{name}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		if reg == nil {
			return nil, off
		}
		name := r.PathValue("name")
		s, err := reg.Get(name)
		if err != nil {
			return nil, notFound{err}
		}
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set(fleetapi.HeaderSkillSum, s.Sum)
		if err := reg.Pack(name, w); err != nil {
			// The headers are gone: all that can be done is to end the
			// stream short, which the client's gzip reader refuses.
			panic(http.ErrAbortHandler)
		}
		return streamed{}, nil
	}, everyone...)
}
