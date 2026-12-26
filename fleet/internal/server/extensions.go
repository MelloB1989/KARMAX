package server

import (
	"errors"
	"net/http"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/exthost"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// WithExtensions is ops with the extensions that run (fleet/ext).
func WithExtensions(ops Ops, hs *exthost.Hosts) Ops { return withExtensions{Ops: ops, hosts: hs} }

type withExtensions struct {
	Ops
	hosts *exthost.Hosts
}

func extensionsOf(ops Ops) *exthost.Hosts {
	for {
		switch w := ops.(type) {
		case withExtensions:
			return w.hosts
		case withAccess:
			ops = w.Ops
		case withDesk:
			ops = w.Ops
		case withFiles:
			ops = w.Ops
		case withSkills:
			ops = w.Ops
		case withKarmaxNotes:
			ops = w.Ops
		default:
			return nil
		}
	}
}

// eachExtensionRoute is every route of the registered extensions, once: its
// pattern in the mux and its handler, which is the same for all callers.
func eachExtensionRoute(ops Ops, f func(pattern string, h func(http.ResponseWriter, *http.Request) (any, error))) {
	hosts := extensionsOf(ops)
	for _, e := range ext.All() {
		seen := map[string]bool{}
		for _, a := range e.APIs {
			for _, route := range a.Routes {
				if seen[route] {
					continue
				}
				seen[route] = true
				f(e.Pattern(route), func(w http.ResponseWriter, r *http.Request) (any, error) {
					err := hosts.Serve(w, r, e.Name, route, personOf(r))
					code := 0
					switch {
					case err == nil:
						return streamed{}, nil
					case errors.Is(err, exthost.ErrOff):
						return nil, notFound{err}
					case errors.Is(err, exthost.ErrStarting), errors.Is(err, exthost.ErrFailed), errors.Is(err, exthost.ErrBusy):
						code = http.StatusServiceUnavailable
					case errors.Is(err, exthost.ErrSlow):
						code = http.StatusGatewayTimeout
					case r.Context().Err() != nil:
						return nil, err
					default:
						code = http.StatusInternalServerError
					}
					writeErr(w, code, err)
					return streamed{}, nil
				})
			}
		}
	}
}

// extensionMembers adds the extensions' routes to the members' own.
func extensionMembers(ops Ops, to map[string]memberHandler) {
	open := &held{} // so that one person does not take every place an extension has
	eachExtensionRoute(ops, func(pattern string, h func(http.ResponseWriter, *http.Request) (any, error)) {
		to[pattern] = func(w http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
			leave, err := open.enter(c.Login, "requests to extensions")
			if err != nil {
				return nil, err
			}
			defer leave()
			return h(w, r)
		}
	})
}

// extensionRoutes are GET /v1/x and the extensions' own routes. A long poll of
// theirs ends with fleetd, and with its caller's rights.
func extensionRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops,
	long func(func(http.ResponseWriter, *http.Request) (any, error)) func(http.ResponseWriter, *http.Request) (any, error)) {
	route(allow.Extensions, func(_ http.ResponseWriter, r *http.Request) (any, error) {
		c, admin := callerOf(r), scopeOf(r) == full
		return extensionsOf(ops).List(func(api string) bool { return admin || len(c.rules(api)) > 0 }), nil
	}, full, guest, member)
	eachExtensionRoute(ops, func(pattern string, h func(http.ResponseWriter, *http.Request) (any, error)) {
		route(pattern, long(live(h)), full)
	})
}

// personOf is who made a request, for an extension.
func personOf(r *http.Request) ext.Person {
	c := callerOf(r)
	if c == nil {
		return ext.Person{Name: "operator", Admin: scopeOf(r) == full}
	}
	p := ext.Person{Login: c.Login, Name: c.Name, Device: c.Device, Admin: c.Role == string(fleetapi.RoleAdmin)}
	for _, g := range c.Groups {
		p.Groups = append(p.Groups, g.Name)
	}
	return p
}
