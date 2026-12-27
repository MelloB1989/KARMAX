package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// whoOf is who makes a request on the tailnet listener, as a session is told: by the groups that count for it.
func whoOf(r *http.Request, groups []*Groups, w tailnet.Who, d fleetapi.Device, grants []Grant) who.Person {
	people := map[string]who.Entry{}
	for _, g := range groups {
		for login, e := range g.Config().People {
			people[login] = e
		}
	}
	role := who.Guest
	switch {
	case d.Role == fleetapi.RoleAdmin:
		role = who.Admin
	case len(grants) > 0:
		names := make([]string, len(grants))
		for i, g := range grants {
			names[i] = g.Name
		}
		role = who.Group(strings.Join(names, " + "))
	}
	return who.Of(people, w.Login, w.Name, role, wayOf(r))
}

// wayOf is how a request came: fleetctl is a Go program that gives no name of its own, and all else is somebody's app.
func wayOf(r *http.Request) string {
	if strings.HasPrefix(r.UserAgent(), "Go-http-client/") {
		return who.CLI
	}
	return who.App
}

// asking is ctx of a request of p's, which the daemon reads as it passes words on.
func asking(ctx context.Context, p who.Person) context.Context { return who.With(ctx, p) }

// typists is a desk whose sessions are told who typed (desk.Manager).
type typists interface {
	Typist(name string, by who.Person) func(keys []byte)
}

// typist is called with what a request types into a desk session, nil for
// another worker's terminal. A token's request is somebody's at the host.
func typist(r *http.Request, ops Ops, worker string) func(keys []byte) {
	say := typistLine(r, ops, worker)
	name, isDesk := fleetapi.DeskName(worker)
	m := deskMemoryOf(ops)
	if !isDesk || m == nil || say == nil {
		return say
	}
	return func(keys []byte) {
		m.types(r.Context(), name, keys)
		say(keys)
	}
}

// typistLine leaves the line that says who typed.
func typistLine(r *http.Request, ops Ops, worker string) func(keys []byte) {
	name, isDesk := fleetapi.DeskName(worker)
	d, ok := deskOf(ops).(typists)
	if !isDesk || !ok {
		return nil
	}
	if c := callerOf(r); c != nil {
		return d.Typist(name, c.Person)
	}
	by := who.Of(nil, who.Host, "", who.Admin, who.Terminal)
	if h, err := opsAs[interface{ AtHost() who.Person }](ops); err == nil {
		by = h.AtHost()
	}
	return d.Typist(name, by)
}
